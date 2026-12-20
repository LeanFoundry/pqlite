package pgtypes

import (
	"encoding/hex"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
)

// bindSuffix is the context PostgreSQL's Bind handler appends to a receive error; the caller of
// Recv adds it, not the type.
var bindSuffix = regexp.MustCompile(` in bind parameter \d+$`)

// nanSend is the send bytes of the one stored NaN.
var nanSend = map[string]string{"float8": "7ff8000000000000", "float4": "7fc00000"}

// wantErr is the recorded "code: message" of an err record.
func wantErr(t *testing.T, row []string, i int) string {
	t.Helper()
	return row[i] + ": " + bindSuffix.ReplaceAllString(unquote(t, row[i+1]), "")
}

// TestRecordedIO runs every record of testdata/io.tsv: input text, typmod and settings go in, the
// output text, the send bytes or the error must come out as PostgreSQL 18.7 printed them. The
// send bytes are fed back to Recv.
func TestRecordedIO(t *testing.T) {
	failed := 0
	for _, row := range tsv(t, "io.tsv") {
		name, typmod, efd, bo, in := row[0], atoi(t, row[1]), atoi(t, row[2]), row[3], unquote(t, row[4])
		ty := typeOf(t, name)
		env := &Env{ExtraFloatDigits: efd, ByteaOutput: bo}
		fail := func(format string, args ...any) {
			t.Helper()
			failed++
			if failed <= 40 {
				t.Errorf("%s typmod %d efd %d %s %q: "+format, append([]any{name, typmod, efd, bo, in}, args...)...)
			}
		}
		d, err := ty.In(in, int32(typmod), env)
		if nl, ok := err.(*NameLookup); ok {
			// Deferred: a name needs the catalog of WP2.2; PostgreSQL looked one up here.
			if nl.Text != in {
				fail("NameLookup of %q", nl.Text)
			}
			continue
		}
		if row[5] == "err" {
			if got, want := errString(err), wantErr(t, row, 6); got != want {
				fail("In error = %q, want %q", got, want)
			}
			continue
		}
		if err != nil {
			fail("In: %v", err)
			continue
		}
		out, err := ty.Out(d, env)
		if want := unquote(t, row[6]); err != nil || out != want {
			fail("Out(%#v) = %q, %v; want %q", d, out, err, want)
			continue
		}
		if row[7] == "-" {
			if _, err := ty.Send(d, env); err == nil {
				fail("Send succeeded for a type without binary output")
			}
			continue
		}
		want := row[7]
		if w, ok := nanSend[name]; ok && out == "NaN" {
			// NaN is one stored value; PostgreSQL keeps the sign bit and payload of the NaN it read.
			want = w
		}
		sent, err := ty.Send(d, env)
		if err != nil || hex.EncodeToString(sent) != want {
			fail("Send(%#v) = %x, %v; want %s", d, sent, err, want)
			continue
		}
		if v, ok := d.([]byte); ok && strings.HasSuffix(name, "vector") && len(v) == 6+8 {
			// PostgreSQL's Recv rejects an empty vector (see recv.tsv).
			continue
		}
		back, err := ty.Recv(sent, int32(typmod), env)
		if err != nil || !sameDatum(back, d) {
			fail("Recv(%x) = %#v, %v; want %#v", sent, back, err, d)
		}
	}
	if failed > 0 {
		t.Errorf("%d records failed", failed)
	}
}

// TestRecordedRecv runs testdata/recv.tsv: binary input, valid and invalid.
func TestRecordedRecv(t *testing.T) {
	failed := 0
	for _, row := range tsv(t, "recv.tsv") {
		name, typmod, b := row[0], atoi(t, row[1]), unhex(t, row[2])
		if !hasTestType(name) {
			continue
		}
		ty := typeOf(t, name)
		fail := func(format string, args ...any) {
			t.Helper()
			failed++
			if failed <= 40 {
				t.Errorf("%s typmod %d recv %x: "+format, append([]any{name, typmod, b}, args...)...)
			}
		}
		env := DefaultEnv()
		d, err := ty.Recv(b, int32(typmod), env)
		if row[3] == "err" {
			if got, want := errString(err), wantErr(t, row, 4); got != want {
				fail("error = %q, want %q", got, want)
			}
			continue
		}
		if err != nil {
			fail("Recv: %v", err)
			continue
		}
		out, err := ty.Out(d, env)
		if want := unquote(t, row[4]); err != nil || out != want {
			fail("Out(%#v) = %q, %v; want %q", d, out, err, want)
			continue
		}
		sent, err := ty.Send(d, env)
		want := row[5]
		if w, ok := nanSend[name]; ok && out == "NaN" {
			want = w
		}
		if err != nil || hex.EncodeToString(sent) != want {
			fail("Send(%#v) = %x, %v; want %s", d, sent, err, want)
		}
	}
	if failed > 0 {
		t.Errorf("%d records failed", failed)
	}
}

// TestRecordedOrder is the ordering of testdata/order.tsv, from PostgreSQL's comparison
// functions, against SQLite's comparison of the stored values (sqlite_test.go).
func TestRecordedOrder(t *testing.T) {
	values := map[string][]Datum{}
	rows := tsv(t, "order.tsv")
	type pair struct{ i, j int }
	cmps := map[string]map[pair]int{}
	var order []string
	for _, row := range rows {
		if !hasTestType(row[1]) {
			continue
		}
		switch row[0] {
		case "values":
			ty := typeOf(t, row[1])
			for _, f := range row[2:] {
				d, err := ty.In(unquote(t, f), -1, DefaultEnv())
				if err != nil {
					t.Fatalf("%s: In(%s): %v", row[1], f, err)
				}
				values[row[1]] = append(values[row[1]], d)
			}
			cmps[row[1]] = map[pair]int{}
			order = append(order, row[1])
		case "cmp":
			cmps[row[1]][pair{atoi(t, row[2]), atoi(t, row[3])}] = atoi(t, row[4])
		}
	}
	for _, name := range order {
		t.Run(name, func(t *testing.T) {
			ty := typeOf(t, name)
			vals := values[name]
			var a, b []Datum
			var ps []pair
			for i := range vals {
				for j := range vals {
					a, b = append(a, vals[i]), append(b, vals[j])
					ps = append(ps, pair{i, j})
				}
			}
			lt, eq := sqliteCompare(t, ty, a, b)
			bad := 0
			for k, p := range ps {
				got := 0
				switch {
				case lt[k]:
					got = -1
				case !eq[k]:
					got = 1
				}
				if want := cmps[name][p]; got != want {
					bad++
					if bad <= 10 {
						t.Errorf("%s: compare(%#v, %#v): SQLite %d, PostgreSQL %d", name, vals[p.i], vals[p.j], got, want)
					}
				}
			}
			if bad > 0 {
				t.Errorf("%d of %d pairs differ", bad, len(ps))
			}
		})
	}
	if len(order) < 12 {
		t.Errorf("order.tsv covers %d types: %s", len(order), strings.Join(order, " "))
	}
}

// TestRecordedDT runs the date, timestamp, timestamptz, interval, time and timetz rows of the blocks core, style,
// bound, zone, time and abbrev of ../pgdt/testdata/dtio.tsv, which the pgdt test reads too. The text, the typmod and the settings
// of a row go in; the output text, the send bytes or the error must come out as PostgreSQL 18.7 printed
// them, and Recv of the send bytes must give the value back.
func TestRecordedDT(t *testing.T) {
	const file = "../../pgdt/testdata/dtio.tsv"
	types := map[string]bool{"date": true, "timestamp": true, "timestamptz": true, "interval": true, "time": true, "timetz": true}
	byBlock := map[string][][]string{}
	var blocks []string
	counts := map[string]int{}
	for _, row := range tsv(t, file) {
		if !types[row[1]] {
			continue
		}
		if byBlock[row[0]] == nil {
			blocks = append(blocks, row[0])
		}
		byBlock[row[0]] = append(byBlock[row[0]], row)
	}
	for _, block := range blocks {
		t.Run(block, func(t *testing.T) {
			failed := 0
			for _, row := range byBlock[block] {
				name, typmod, input := row[1], atoi(t, row[2]), unquote(t, row[7])
				ty := typeOf(t, name)
				env := &Env{DateStyle: row[3], IntervalStyle: row[4], Abbrevs: row[6], ByteaOutput: "hex"}
				var ok bool
				if env.Zone, ok = pgdt.LookupZone(row[5]); !ok {
					t.Fatalf("zone %q of the corpus is not found", row[5])
				}
				fail := func(format string, args ...any) {
					t.Helper()
					if failed++; failed <= 20 {
						t.Errorf("%s typmod %d %q (%s, %s, %s): "+format, append([]any{name, typmod, input, row[3], row[5], row[6]}, args...)...)
					}
				}
				d, err := ty.In(input, int32(typmod), env)
				if row[8] == "err" {
					if got, want := errString(err), row[9]+": "+unquote(t, row[10]); got != want {
						fail("In error = %q, want %q", got, want)
					}
					counts["err "+name]++
					continue
				}
				if err != nil {
					fail("In: %v", err)
					continue
				}
				out, err := ty.Out(d, env)
				if want := unquote(t, row[9]); err != nil || out != want {
					fail("Out(%#v) = %q, %v; want %q", d, out, err, want)
					continue
				}
				sent, err := ty.Send(d, env)
				if err != nil || hex.EncodeToString(sent) != row[10] {
					fail("Send(%#v) = %x, %v; want %s", d, sent, err, row[10])
					continue
				}
				back, err := ty.Recv(sent, int32(typmod), env)
				if v, _ := d.(int64); name != "date" && name != "interval" && v != pgdt.TimestampInfinity && v != pgdt.TimestampMinusInfinity && !pgdt.IsValidTimestamp(v) {
					// A typmod rounds 294276-12-31 23:59:59.999999 up to 294277-01-01 without a range check, as
					// PostgreSQL does, and its Recv refuses what it stored.
					if got, want := errString(err), "22008: timestamp out of range"; got != want {
						fail("Recv(%x) error = %q, want %q", sent, got, want)
					}
					counts["ok out of range "+name]++
					continue
				}
				if err != nil || !sameDatum(back, d) {
					fail("Recv(%x) = %#v, %v; want %#v", sent, back, err, d)
					continue
				}
				counts["ok "+name]++
			}
			if failed > 0 {
				t.Errorf("%d rows failed", failed)
			}
		})
	}
	t.Logf("rows %v", counts)
	want := map[string]int{
		"ok date": 1321, "ok timestamp": 1462, "ok timestamptz": 9274, "ok interval": 2075,
		"err date": 359, "err timestamp": 392, "err timestamptz": 553, "err interval": 172,
		"ok out of range timestamp": 6, "ok out of range timestamptz": 2,
		"ok time": 1040, "ok timetz": 1754, "err time": 344, "err timetz": 414,
	}
	if !maps.Equal(counts, want) {
		t.Errorf("rows covered %v, want %v", counts, want)
	}
}
