package session

import (
	"context"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestExtendedNumericBinary: a numeric parameter in binary and a binary result go through "SELECT $1" in the four
// combinations of formats. Every typmod -1 row of internal/pgtypes/testdata/recv.tsv (recorded from PostgreSQL 18.7:
// NaN, the infinities, negative values, hidden digits, scales from -4 digits to 16383) gives the text and the
// canonical bytes, and each bad row gives its error at Bind.
func TestExtendedNumericBinary(t *testing.T) {
	data, err := os.ReadFile("../pgtypes/testdata/recv.tsv")
	if err != nil {
		t.Fatal(err)
	}
	s := open(t, nil)
	mustParse(t, s, "", "SELECT $1", 1700)
	ctx := context.Background()
	var ok, bad int
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 6 || f[0] != "numeric" || f[1] != "-1" {
			continue
		}
		in, err := hex.DecodeString(f[2])
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if f[3] == "err" {
			bad++
			msg, err := strconv.Unquote(f[5])
			if err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			wantErr(t, s.Bind(ctx, "", "", []int16{1}, [][]byte{in}, nil), f[4], msg)
			continue
		}
		ok++
		text, _ := strconv.Unquote(f[4])
		canon, _ := hex.DecodeString(f[5])
		for _, fm := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
			param, want := []byte(text), text
			if fm[0] == 1 {
				param = in
			}
			if fm[1] == 1 {
				want = string(canon)
			}
			if got := bindPass(t, s, param, fm[0], fm[1]); got != want {
				t.Errorf("%s with parameter format %d, result format %d: %q, want %q", f[2], fm[0], fm[1], got, want)
			}
		}
	}
	if ok < 50 || bad < 30 {
		t.Fatalf("recv.tsv gave %d good and %d bad numeric rows", ok, bad)
	}
	for _, fm := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		if got := bindPass(t, s, nil, fm[0], fm[1]); got != "<null>" {
			t.Errorf("NULL with parameter format %d, result format %d: %q", fm[0], fm[1], got)
		}
	}

	// Arithmetic on binary parameters: 1.50 * 2 is 3.00; the result of numeric + numeric keeps the larger scale.
	mustParse(t, s, "mul", "SELECT $1 * $2", 1700, 1700)
	three00 := []byte{0, 1, 0, 0, 0, 0, 0, 2, 0, 3}
	one50 := []byte{0, 2, 0, 0, 0, 0, 0, 2, 0, 1, 0x13, 0x88}
	two := []byte{0, 1, 0, 0, 0, 0, 0, 0, 0, 2}
	if err := s.Bind(ctx, "", "mul", []int16{1}, [][]byte{one50, two}, []int16{1}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != string(three00) {
		t.Errorf("1.50 * 2 in binary: %x", rows)
	}

	// A typmod column: the binary value is rounded to the scale of numeric(10,2) (io.tsv: 1.5 gives
	// 000200000000000200011388), and an overflow is 22003 (recv.tsv: 100000000 for typmod 655366).
	mustRun(t, s, "CREATE TABLE num_bin (n numeric(10,2))")
	mustParse(t, s, "ins", "INSERT INTO num_bin VALUES ($1)", 1700)
	one5 := []byte{0, 2, 0, 0, 0, 0, 0, 1, 0, 1, 0x13, 0x88}
	if err := s.Bind(ctx, "", "ins", []int16{1}, [][]byte{one5}, nil); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, "")
	mustSync(t, s)
	if err := s.Bind(ctx, "", "ins", []int16{1}, [][]byte{{0, 1, 0, 2, 0, 0, 0, 0, 0, 1}}, nil); err != nil {
		t.Fatal(err)
	}
	_, err = execPortal(s, "")
	wantErr(t, err, "22003", "numeric field overflow")
	mustSync(t, s)
	mustParse(t, s, "sel", "SELECT n FROM num_bin")
	if err := s.Bind(ctx, "", "sel", nil, nil, []int16{1}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != "\x00\x02\x00\x00\x00\x00\x00\x02\x00\x01\x13\x88" {
		t.Errorf("stored numeric(10,2) in binary: %x", rows)
	}
}
