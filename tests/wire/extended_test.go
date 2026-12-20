package wire

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
	"github.com/LeanFoundry/pqlite/tests/wire/extscript"
	"github.com/jackc/pgx/v5/pgproto3"
)

// extTraceDir holds the traces that tests/golden/wire/record.sh records from
// the reference PostgreSQL 18.7.
const extTraceDir = "../golden/wire/ext"

// extSkips are the scripts that pqlite does not pass yet, each with the part
// of WP2.9 that makes it pass. That part deletes the entry.
var extSkips = map[string]string{}

// extKnown are the steps ("script/step") whose replies differ from
// PostgreSQL's on purpose. The value names the D-number of the WP2.9 plan or
// the section of docs/differences.md that explains it. The step is still
// played, so the rest of the script sees its effects, but its replies are not
// compared.
var extKnown = map[string]string{
	"skip/an error after Executes that completed": "plan R15: folding and planning errors (1/0 of constants) are reported by Execute, not Bind",
	"tx/insert and error":                         "plan R15: folding and planning errors (1/0 of constants) are reported by Execute, not Bind",
	"utility/TRUNCATE":                            "plan.html WP4.9: TRUNCATE is not implemented, it is 0A000 at Parse (and in the simple protocol)",
	"text_types/regtype":                          "plan Part E step 2: Bind resolves only regclass names; other reg* names are 0A000 as in the analyzer",
	"text_types/regnamespace":                     "plan Part E step 2: Bind resolves only regclass names; other reg* names are 0A000 as in the analyzer",
	"binary_types/regtype":                        "plan Part E step 2: Bind resolves only regclass names; the text name 'integer' is 0A000, as in text_types/regtype",
	"binary_types/regnamespace":                   "session RegName names only regclass, regtype and regproc values: a regnamespace prints as its number in text; binary is as PostgreSQL's, and the text name is 0A000 as in text_types/regnamespace",
}

var skipReason = regexp.MustCompile(`^needs WP2\.9 part [A-K][12]?$`)

// traceOf says what to do with a script: skip it for the reason in skips, or
// compare it with its trace. A script that is not skipped and has no trace
// file is an error, never a skip.
func traceOf(dir, name string, skips map[string]string) (skip string, trace []extscript.StepResult, err error) {
	if reason := skips[name]; reason != "" {
		return reason, nil, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, name+".trace"))
	if err != nil {
		return "", nil, fmt.Errorf("script %s has no recorded trace (tests/golden/wire/record.sh records it): %w", name, err)
	}
	trace, err = extscript.ParseTrace(string(b))
	return "", trace, err
}

// compareTrace returns the differences between what a script got and its
// trace. A difference in a step of known is returned as a note instead.
func compareTrace(script string, got, want []extscript.StepResult, known map[string]string) (diffs, notes []string) {
	for i := 0; i < len(got) || i < len(want); i++ {
		switch {
		case i >= len(got):
			diffs = append(diffs, fmt.Sprintf("step %q of the trace did not run", want[i].Name))
			continue
		case i >= len(want):
			diffs = append(diffs, fmt.Sprintf("step %q is not in the trace: record it again", got[i].Name))
			continue
		}
		d := stepDiff(got[i], want[i])
		if d == "" {
			continue
		}
		if why, ok := known[script+"/"+want[i].Name]; ok {
			notes = append(notes, fmt.Sprintf("step %q differs as known (%s): %s", want[i].Name, why, d))
		} else {
			diffs = append(diffs, fmt.Sprintf("step %q: %s", want[i].Name, d))
		}
	}
	return diffs, notes
}

// stepDiff describes the first line in which two results differ, or returns "".
func stepDiff(got, want extscript.StepResult) string {
	if got.Name != want.Name {
		return fmt.Sprintf("name %q, trace has %q", got.Name, want.Name)
	}
	for i := 0; i < len(got.Lines) || i < len(want.Lines); i++ {
		var g, w string
		if i < len(got.Lines) {
			g = got.Lines[i]
		} else {
			g = "(nothing)"
		}
		if i < len(want.Lines) {
			w = want.Lines[i]
		} else {
			w = "(nothing)"
		}
		if g != w {
			return fmt.Sprintf("line %d\n  got:  %s\n  want: %s", i+1, g, w)
		}
	}
	return ""
}

// TestExtendedScripts checks the scripts and the skip and known-difference
// tables, without a server.
func TestExtendedScripts(t *testing.T) {
	steps := map[string]bool{}
	names := map[string]bool{}
	for _, s := range extscript.Scripts {
		if names[s.Name] || s.Name == "" || strings.ContainsAny(s.Name, "/ \n") {
			t.Errorf("script name %q is empty, repeated or not a file name", s.Name)
		}
		names[s.Name] = true
		for _, st := range s.Steps {
			key := s.Name + "/" + st.Name
			if steps[key] || st.Name == "" || strings.Contains(st.Name, "\n") {
				t.Errorf("step %q is empty, repeated or has a newline", key)
			}
			steps[key] = true
			if len(st.Send) == 0 {
				t.Errorf("step %q sends nothing", key)
			}
		}
	}
	for name, reason := range extSkips {
		if !names[name] {
			t.Errorf("skip entry %q is not a script", name)
		}
		if !skipReason.MatchString(reason) {
			t.Errorf("skip reason of %q is %q, want %q", name, reason, "needs WP2.9 part X")
		}
	}
	for key, why := range extKnown {
		if !steps[key] {
			t.Errorf("known difference %q is not a step", key)
		}
		if why == "" {
			t.Errorf("known difference %q does not name its D-number or section", key)
		}
	}
}

// TestExtendedMissingTrace: a script without a trace file fails, it is not
// skipped; only an entry of the skip map skips it.
func TestExtendedMissingTrace(t *testing.T) {
	dir := t.TempDir()
	skip, _, err := traceOf(dir, "basic", nil)
	if err == nil || skip != "" {
		t.Errorf("script without a trace: skip %q, error %v, want an error", skip, err)
	}
	skip, _, err = traceOf(dir, "basic", map[string]string{"basic": "needs WP2.9 part E1"})
	if err != nil || skip == "" {
		t.Errorf("skipped script: skip %q, error %v, want a skip", skip, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "basic.trace"), []byte("## one\n> Sync\n< Ready I\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if skip, trace, err := traceOf(dir, "basic", nil); err != nil || skip != "" || len(trace) != 1 {
		t.Errorf("script with a trace: skip %q, %d steps, error %v", skip, len(trace), err)
	}
}

func TestExtendedCompare(t *testing.T) {
	want := []extscript.StepResult{{Name: "a", Lines: []string{"> Sync", "< Ready I"}}, {Name: "b", Lines: []string{"< NoData"}}}
	if rt, err := extscript.ParseTrace(extscript.Format(want)); err != nil || fmt.Sprint(rt) != fmt.Sprint(want) {
		t.Errorf("Format and ParseTrace do not round-trip: %v, %v", rt, err)
	}
	got := []extscript.StepResult{{Name: "a", Lines: []string{"> Sync", "< Ready T"}}, {Name: "b", Lines: []string{"< NoData"}}}
	if diffs, notes := compareTrace("s", got, want, nil); len(diffs) != 1 || len(notes) != 0 {
		t.Errorf("a differing step: diffs %q, notes %q, want one diff", diffs, notes)
	}
	if diffs, notes := compareTrace("s", got, want, map[string]string{"s/a": "D99"}); len(diffs) != 0 || len(notes) != 1 {
		t.Errorf("a known difference: diffs %q, notes %q, want one note", diffs, notes)
	}
	if diffs, _ := compareTrace("s", got[:1], want, map[string]string{"s/a": "D99"}); len(diffs) != 1 {
		t.Errorf("a step that did not run: diffs %q, want one", diffs)
	}
}

// TestExtendedTraces plays every script against pqlite and compares the
// replies with the trace recorded from PostgreSQL 18.7.
func TestExtendedTraces(t *testing.T) {
	var srv *harness.Server
	for _, s := range extscript.Scripts {
		if extSkips[s.Name] == "" {
			srv = harness.Start(t)
			break
		}
	}
	for _, s := range extscript.Scripts {
		t.Run(s.Name, func(t *testing.T) {
			skip, want, err := traceOf(extTraceDir, s.Name, extSkips)
			if skip != "" {
				t.Skip(skip)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, runErr := extscript.Run(srv.Addr(), harness.User, harness.Database, s, 10*time.Second)
			diffs, notes := compareTrace(s.Name, got, want, extKnown)
			for _, n := range notes {
				t.Log(n)
			}
			for _, d := range diffs {
				t.Error(d)
			}
			if runErr != nil {
				t.Error(runErr)
			}
		})
	}
}

// TestExtendedRun plays a small script against a fake backend: result
// formats decide how a DataRow is printed, a Flush step reads its number of
// replies, and an error prints all its fields.
func TestExtendedRun(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		be := pgproto3.NewBackend(conn, conn)
		if _, err := be.ReceiveStartupMessage(); err != nil {
			return
		}
		be.Send(&pgproto3.AuthenticationOk{})
		be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		be.Flush()
		for {
			m, err := be.Receive()
			if err != nil {
				return
			}
			switch m := m.(type) {
			case *pgproto3.Parse:
				if m.Name == "bad" {
					be.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42P18", Message: "line one\nline two", Detail: "d", Position: 8})
				} else {
					be.Send(&pgproto3.ParseComplete{})
				}
			case *pgproto3.Bind:
				be.Send(&pgproto3.BindComplete{})
			case *pgproto3.Execute:
				be.Send(&pgproto3.DataRow{Values: [][]byte{{0, 0, 0, 1}, nil, []byte("a\"b")}})
				be.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			case *pgproto3.Flush:
			case *pgproto3.Sync:
				be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			}
			be.Flush()
		}
	}()
	got, err := extscript.Run(ln.Addr().String(), "u", "d", extscript.Script{Name: "fake", Steps: []extscript.Step{
		{Name: "flush", Replies: 2, Send: []pgproto3.FrontendMessage{
			&pgproto3.Parse{Query: "SELECT $1", ParameterOIDs: []uint32{23}},
			&pgproto3.Bind{ParameterFormatCodes: []int16{1}, Parameters: [][]byte{{0, 0, 0, 1}}, ResultFormatCodes: []int16{1, 0, 0}}}},
		{Name: "execute", Send: []pgproto3.FrontendMessage{&pgproto3.Execute{MaxRows: 0xffffffff}, &pgproto3.Sync{}}},
		{Name: "error", Send: []pgproto3.FrontendMessage{&pgproto3.Parse{Name: "bad"}, &pgproto3.Sync{}}},
	}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const want = `## flush
> Parse "" "SELECT $1" [23]
> Bind "" "" pformats=[1] params=[0x00000001] rformats=[1,0,0]
> Flush
< ParseComplete
< BindComplete
## execute
> Execute "" -1
> Sync
< DataRow 0x00000001|NULL|"a\"b"
< CommandComplete SELECT 1
< Ready I
## error
> Parse "bad" "" []
> Sync
< Error ERROR 42P18 line one\nline two | d |  |  | 8
< Ready I
`
	if text := extscript.Format(got); text != want {
		t.Errorf("trace:\n%s\nwant:\n%s", text, want)
	}
}
