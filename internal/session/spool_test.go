package session

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/spool"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// fetched is what one Execute sent: the rows (NULL shows as "<null>", the columns joined by "|"), the command
// tags, and whether it ended with PortalSuspended.
type fetched struct {
	rows      []string
	raw       [][][]byte
	tags      []string
	suspended bool
}

func (f *fetched) RowDescription([]wire.Column) {}
func (f *fetched) DataRow(values [][]byte) error {
	cols := make([]string, len(values))
	raw := make([][]byte, len(values))
	for i, v := range values {
		cols[i] = "<null>"
		if v != nil {
			cols[i] = string(v)
			raw[i] = append([]byte{}, v...)
		}
	}
	f.rows = append(f.rows, strings.Join(cols, "|"))
	f.raw = append(f.raw, raw)
	return nil
}
func (f *fetched) Complete(tag string)   { f.tags = append(f.tags, tag) }
func (f *fetched) Empty()                {}
func (f *fetched) Notice(e *pgerr.Error) {}

func fetchErr(s *Session, portal string, max int) (*fetched, error) {
	f := &fetched{}
	var err error
	f.suspended, err = s.Execute(context.Background(), portal, max, f)
	return f, err
}

func fetch(t *testing.T, s *Session, portal string, max int) *fetched {
	t.Helper()
	f, err := fetchErr(s, portal, max)
	if err != nil {
		t.Fatalf("Execute %q %d: %v", portal, max, err)
	}
	return f
}

// wantFetch checks the rows of an Execute and how it ended: suspended, or complete with tag.
func wantFetch(t *testing.T, f *fetched, rows string, tag string) {
	t.Helper()
	got := strings.Join(f.rows, ";")
	switch {
	case got != rows:
		t.Errorf("rows %q, want %q", got, rows)
	case tag == "" && (!f.suspended || len(f.tags) != 0):
		t.Errorf("suspended %v, tags %q, want PortalSuspended and no tag", f.suspended, f.tags)
	case tag != "" && (f.suspended || !slices.Equal(f.tags, []string{tag})):
		t.Errorf("suspended %v, tags %q, want the tag %q", f.suspended, f.tags, tag)
	}
}

// spoolFiles lists the files of the spool directory.
func spoolFiles(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// forceFile makes the spools that s makes from now on go to a file at once: the budget has room for a few
// portals but not for the window of a spool.
func forceFile(s *Session) {
	s.retain.mu.Lock()
	s.retain.limit = s.retain.used + spool.Window/2
	s.retain.mu.Unlock()
}

func held(s *Session) int64 {
	s.retain.mu.Lock()
	defer s.retain.mu.Unlock()
	return s.retain.used
}

// spoolTwo opens two sessions of one handler whose spool directory is dir, and a table of five rows.
func spoolTwo(t *testing.T) (a, b *Session, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "spool")
	a, b = openTwoWith(t, Config{SpoolDir: dir})
	mustRun(t, a, "CREATE TABLE sp_t (a integer PRIMARY KEY, b text); INSERT INTO sp_t VALUES (1, 'x1'), (2, NULL), (3, ''), (4, 'x4'), (5, 'x5')")
	mustParse(t, a, "s", "SELECT a, b FROM sp_t ORDER BY a")
	mustParse(t, a, "bad", "SELECT 1/0")
	return a, b, dir
}

const all5 = "1|x1;2|<null>;3|;4|x4;5|x5"

func TestExecuteLimit(t *testing.T) {
	a, _, _ := spoolTwo(t)
	row := func(i int) string { return strings.Split(all5, ";")[i] }
	rows := func(from, to int) string {
		var out []string
		for i := from; i < to; i++ {
			out = append(out, row(i))
		}
		return strings.Join(out, ";")
	}
	for _, c := range []struct {
		name  string
		limit int
		want  []struct{ rows, tag string }
	}{
		{"below the row count", 2, []struct{ rows, tag string }{{rows(0, 2), ""}, {rows(2, 4), ""}, {rows(4, 5), "SELECT 1"}, {"", "SELECT 0"}, {"", "SELECT 0"}}},
		{"equal to the row count", 5, []struct{ rows, tag string }{{rows(0, 5), ""}, {"", "SELECT 0"}}},
		{"above the row count", 10, []struct{ rows, tag string }{{rows(0, 5), "SELECT 5"}, {"", "SELECT 0"}}},
		{"negative means all", -1, []struct{ rows, tag string }{{rows(0, 5), "SELECT 5"}}},
		{"zero means all", 0, []struct{ rows, tag string }{{rows(0, 5), "SELECT 5"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mustBind(t, a, "p", "s")
			for i, w := range c.want {
				f := fetch(t, a, "p", c.limit)
				t.Logf("Execute %d", i+1)
				wantFetch(t, f, w.rows, w.tag)
			}
			mustSync(t, a)
		})
	}
	t.Run("the limit of a later Execute is its own", func(t *testing.T) {
		mustBind(t, a, "p", "s")
		wantFetch(t, fetch(t, a, "p", 1), rows(0, 1), "")
		wantFetch(t, fetch(t, a, "p", 3), rows(1, 4), "")
		wantFetch(t, fetch(t, a, "p", 0), rows(4, 5), "SELECT 1")
		mustSync(t, a)
	})
}

// The rows that the spool keeps are in the result formats of the portal, NULL and the empty value included.
func TestExecuteLimitBinary(t *testing.T) {
	a, _, _ := spoolTwo(t)
	for _, mode := range []string{"memory", "file"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "file" {
				forceFile(a)
			}
			if err := a.Bind(context.Background(), "p", "s", nil, nil, []int16{1, 0}); err != nil {
				t.Fatal(err)
			}
			first := fetch(t, a, "p", 1)
			rest := fetch(t, a, "p", 0)
			if !first.suspended || len(first.raw) != 1 || len(rest.raw) != 4 {
				t.Fatalf("first %v rows %d, rest %d rows", first.suspended, len(first.raw), len(rest.raw))
			}
			for i, want := range [][2][]byte{
				{{0, 0, 0, 1}, []byte("x1")}, {{0, 0, 0, 2}, nil}, {{0, 0, 0, 3}, {}}, {{0, 0, 0, 4}, []byte("x4")}, {{0, 0, 0, 5}, []byte("x5")},
			} {
				got := append(first.raw, rest.raw...)[i]
				if string(got[0]) != string(want[0]) || (got[1] == nil) != (want[1] == nil) || string(got[1]) != string(want[1]) {
					t.Errorf("row %d = %q (NULL %v), want %q (NULL %v)", i+1, got, got[1] == nil, want, want[1] == nil)
				}
			}
			mustSync(t, a)
		})
	}
}

// A suspended portal has run its statement to the end: it holds no read slot, and it does not see what commits
// after its first Execute.
func TestSuspendedReleasesSlot(t *testing.T) {
	a, b, _ := spoolTwo(t)
	mustBind(t, a, "p", "s")
	wantFetch(t, fetch(t, a, "p", 1), "1|x1", "")
	// Both slots of the pool (two) are free at once.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l1, err := a.sched.AcquireRead(ctx, a.waitBudget)
	if err != nil {
		t.Fatalf("first slot: %v", err)
	}
	l2, err := a.sched.AcquireRead(ctx, a.waitBudget)
	if err != nil {
		t.Fatalf("second slot: %v", err)
	}
	a.sched.Release(l1)
	a.sched.Release(l2)
	mustRun(t, b, "DELETE FROM sp_t WHERE a > 2")
	wantFetch(t, fetch(t, a, "p", 0), "2|<null>;3|;4|x4;5|x5", "SELECT 4")
	mustSync(t, a)
}

// A session that holds the writer runs other statements on it while a portal is suspended; the portal keeps the
// rows of its first Execute.
func TestSuspendedInWriteTx(t *testing.T) {
	a, b, _ := spoolTwo(t)
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "INSERT INTO sp_t VALUES (6, 'x6')")
	if a.write == nil {
		t.Fatal("no writer")
	}
	mustBind(t, a, "p", "s")
	wantFetch(t, fetch(t, a, "p", 2), "1|x1;2|<null>", "")
	mustRun(t, a, "INSERT INTO sp_t VALUES (7, 'x7')")
	mustParse(t, a, "n", "SELECT count(*) FROM sp_t")
	mustBind(t, a, "q", "n")
	if f := fetch(t, a, "q", 0); strings.Join(f.rows, ";") != "7" {
		t.Errorf("the writer sees %v rows, want 7", f.rows)
	}
	if a.write == nil {
		t.Error("the writer was released")
	}
	wantFetch(t, fetch(t, a, "p", 0), "3|;4|x4;5|x5;6|x6", "SELECT 4")
	if got := rowsOf(t, b, "SELECT count(*) FROM sp_t"); got[0] != "5" {
		t.Errorf("another session sees %v rows before COMMIT, want 5", got)
	}
	mustRun(t, a, "COMMIT")
}

// INSERT ... RETURNING runs to its end at the first Execute whatever the limit is: all its rows are written.
func TestSuspendedReturning(t *testing.T) {
	a, b, _ := spoolTwo(t)
	mustRun(t, a, "CREATE TABLE sp_w (a integer PRIMARY KEY, b text)")
	mustParse(t, a, "r", "INSERT INTO sp_w VALUES ($1, 'x'), ($2, 'y'), ($3, 'z') RETURNING a")
	mustParse(t, a, "n", "SELECT count(*) FROM sp_w")
	mustBind(t, a, "p", "r", "1", "2", "3")
	wantFetch(t, fetch(t, a, "p", 1), "1", "")
	mustBind(t, a, "q", "n")
	if f := fetch(t, a, "q", 0); strings.Join(f.rows, ";") != "3" {
		t.Errorf("rows written after the first Execute: %v, want 3", f.rows)
	}
	wantFetch(t, fetch(t, a, "p", 1), "2", "")
	wantFetch(t, fetch(t, a, "p", 5), "3", "INSERT 0 1")
	wantFetch(t, fetch(t, a, "p", 5), "", "INSERT 0 0")
	mustSync(t, a)
	if got := rowsOf(t, b, "SELECT a FROM sp_w ORDER BY a"); strings.Join(got, ";") != "1;2;3" {
		t.Errorf("rows after Sync: %v", got)
	}
}

func TestLimitIgnoredWithoutRows(t *testing.T) {
	a, _, dir := spoolTwo(t)
	mustParse(t, a, "i", "INSERT INTO sp_t VALUES ($1, 'n')")
	mustParse(t, a, "set", "SET application_name = 'x'")
	mustBind(t, a, "p", "i", "10")
	wantFetch(t, fetch(t, a, "p", 1), "", "INSERT 0 1")
	_, err := fetchErr(a, "p", 1)
	wantErr(t, err, "55000", `portal "p" cannot be run`)
	mustSync(t, a)
	mustBind(t, a, "p", "set")
	wantFetch(t, fetch(t, a, "p", 1), "", "SET")
	mustSync(t, a)
	if n := spoolFiles(t, dir); len(n) != 0 {
		t.Errorf("spool files %v", n)
	}
}

// A suspended portal that is not in a transaction block ends with its transaction at Sync.
func TestSuspendedPortalDroppedAtSync(t *testing.T) {
	a, _, dir := spoolTwo(t)
	forceFile(a)
	mustBind(t, a, "p", "s")
	wantFetch(t, fetch(t, a, "p", 2), "1|x1;2|<null>", "")
	if n := spoolFiles(t, dir); len(n) != 1 {
		t.Fatalf("spool files %v while suspended, want one", n)
	}
	mustSync(t, a)
	_, err := fetchErr(a, "p", 2)
	wantErr(t, err, "34000", `portal "p" does not exist`)
	if n := spoolFiles(t, dir); len(n) != 0 {
		t.Errorf("spool files %v after Sync", n)
	}
	// In a block the portal survives Sync.
	mustRun(t, a, "BEGIN")
	mustBind(t, a, "p", "s")
	wantFetch(t, fetch(t, a, "p", 2), "1|x1;2|<null>", "")
	mustSync(t, a)
	wantFetch(t, fetch(t, a, "p", 5), "3|;4|x4;5|x5", "SELECT 3")
	mustRun(t, a, "COMMIT")
}

// Everything that ends a portal closes its spool: the file goes and the budget comes back.
func TestSpoolRemovedOnClose(t *testing.T) {
	for _, mode := range []string{"memory", "file"} {
		for _, c := range []struct {
			name   string
			portal string // the suspended portal
			block  bool   // inside BEGIN
			end    func(t *testing.T, a *Session)
		}{
			{"Close portal", "p", false, func(t *testing.T, a *Session) {
				if err := a.ClosePortal("p"); err != nil {
					t.Fatal(err)
				}
			}},
			{"Sync", "p", false, func(t *testing.T, a *Session) { mustSync(t, a) }},
			{"the unnamed portal is bound again", "", false, func(t *testing.T, a *Session) { mustBind(t, a, "", "s") }},
			{"the portal runs to its end", "p", true, func(t *testing.T, a *Session) { wantFetch(t, fetch(t, a, "p", 0), "3|;4|x4;5|x5", "SELECT 3") }},
			{"a simple query", "", false, func(t *testing.T, a *Session) { mustRun(t, a, "SELECT 1") }},
			{"COMMIT", "p", true, func(t *testing.T, a *Session) { mustRun(t, a, "COMMIT") }},
			{"ROLLBACK", "p", true, func(t *testing.T, a *Session) { mustRun(t, a, "ROLLBACK") }},
			{"an error in a block", "p", true, func(t *testing.T, a *Session) {
				if _, err := run(a, "SELECT 1/0"); err == nil || a.tx != txFailed {
					t.Fatalf("error %v, tx %d, want a failed transaction", err, a.tx)
				}
			}},
			{"an error outside a block", "p", false, func(t *testing.T, a *Session) {
				mustBind(t, a, "q", "bad")
				if _, err := fetchErr(a, "q", 0); err == nil || a.tx != txNone {
					t.Fatalf("error %v, tx %d, want the transaction rolled back", err, a.tx)
				}
			}},
			{"the session closes", "p", false, func(t *testing.T, a *Session) { a.Close() }},
		} {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				a, _, dir := spoolTwo(t)
				if c.block {
					mustRun(t, a, "BEGIN")
				}
				if mode == "file" {
					forceFile(a)
				}
				mustBind(t, a, c.portal, "s")
				bound := held(a)
				wantFetch(t, fetch(t, a, c.portal, 2), "1|x1;2|<null>", "")
				if n := spoolFiles(t, dir); (mode == "file") != (len(n) == 1) {
					t.Fatalf("spool files %v while suspended in the %s mode", n, mode)
				}
				if mode == "memory" && (held(a) <= bound || held(a) > bound+1024) {
					t.Fatalf("budget holds %d while suspended, want the few bytes of the three spooled rows above the %d of the portal", held(a), bound)
				}
				c.end(t, a)
				if n := spoolFiles(t, dir); len(n) != 0 {
					t.Errorf("spool files %v after the end", n)
				}
				if got := held(a); got > bound {
					t.Errorf("budget holds %d after the end, want at most the %d of the portal: the spool is released", got, bound)
				}
			})
		}
	}
}

// A statement that fails after the first Execute's rows were sent and spooled reports the error at that Execute and
// leaves no spool (D5).
func TestSuspendedExecuteError(t *testing.T) {
	for _, mode := range []string{"memory", "file"} {
		t.Run(mode, func(t *testing.T) {
			a, _, dir := spoolTwo(t)
			mustParse(t, a, "late", "SELECT 10 / (a - 4) FROM sp_t ORDER BY a")
			if mode == "file" {
				forceFile(a)
			}
			mustBind(t, a, "p", "late")
			bound := held(a)
			f, err := fetchErr(a, "p", 1)
			wantErr(t, err, "22012", "division by zero")
			if len(f.rows) != 1 || f.suspended {
				t.Errorf("rows %v suspended %v, want the one row that was sent", f.rows, f.suspended)
			}
			if n := spoolFiles(t, dir); len(n) != 0 {
				t.Errorf("spool files %v after the error", n)
			}
			if got := held(a); got > bound {
				t.Errorf("budget holds %d after the error, want at most %d", got, bound)
			}
		})
	}
}

// Session.Close, which a lost connection ends in, removes the spool files of its portals (R14).
func TestSpoolRemovedOnDisconnect(t *testing.T) {
	a, _, dir := spoolTwo(t)
	forceFile(a)
	for _, p := range []string{"", "p1", "p2"} {
		mustBind(t, a, p, "s")
		wantFetch(t, fetch(t, a, p, 1), "1|x1", "")
	}
	if n := spoolFiles(t, dir); len(n) != 3 {
		t.Fatalf("spool files %v, want 3", n)
	}
	a.Close()
	if n := spoolFiles(t, dir); len(n) != 0 {
		t.Errorf("spool files %v after Close", n)
	}
	if got := held(a); got != 0 {
		t.Errorf("budget holds %d after Close, want 0", got)
	}
}

// A later Execute stops at a cancel request or the statement timeout, as the first does.
func TestFetchCancelled(t *testing.T) {
	a, _, _ := spoolTwo(t)
	mustBind(t, a, "p", "s")
	wantFetch(t, fetch(t, a, "p", 1), "1|x1", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.Execute(ctx, "p", 1, &fetched{})
	wantErr(t, err, "57014", "canceling statement due to user request")
}

// Spools do not take the budget of the statements: a window is granted only while the budget is at most half used,
// and a spool that stays in memory holds the size of its rows, not the window.
func TestSpoolWindowsLeaveBudget(t *testing.T) {
	a, _, dir := spoolTwo(t)
	big := strings.Repeat("b", 60<<10)
	mustRun(t, a, "CREATE TABLE sp_big (a integer PRIMARY KEY, b text); INSERT INTO sp_big VALUES (1, '"+big+"'), (2, '"+big+"'), (3, '"+big+"'), (4, '"+big+"')")
	mustParse(t, a, "big", "SELECT a, b FROM sp_big ORDER BY a")
	base := held(a)
	a.retain.mu.Lock()
	a.retain.limit = 2 * (base + 500<<10) // half of it: room for the portals and about two spools of three rows
	a.retain.mu.Unlock()
	var sizes []int64
	for i, p := range []string{"p1", "p2", "p3", "p4"} {
		mustBind(t, a, p, "big")
		before := held(a)
		if f := fetch(t, a, p, 1); !f.suspended || len(f.rows) != 1 {
			t.Fatalf("%s: suspended %v, %d rows", p, f.suspended, len(f.rows))
		}
		sizes = append(sizes, held(a)-before)
		if n := len(spoolFiles(t, dir)); n != []int{0, 0, 1, 2}[i] {
			t.Errorf("after %d spools: %d files, want %d", i+1, n, []int{0, 0, 1, 2}[i])
		}
		mustParse(t, a, "x"+p, "SELECT "+strings.Repeat("1", i+1)) // a statement still fits
	}
	if sizes[0] < 3*60<<10 || sizes[0] > 4*60<<10 || sizes[1] != sizes[0] {
		t.Errorf("the first spools hold %v, want the three rows (about 180 KB) each", sizes)
	}
	if sizes[2] != 0 || sizes[3] != 0 {
		t.Errorf("the spools that did not fit in memory hold %v, want 0", sizes[2:])
	}
	if n := spoolFiles(t, dir); len(n) != 2 {
		t.Errorf("spool files %v, want two", n)
	}
	// The rows of every portal are intact.
	for _, p := range []string{"p1", "p2", "p3", "p4"} {
		if f := fetch(t, a, p, 0); len(f.rows) != 3 || len(f.rows[2]) != len("4|")+60<<10 || f.tags[0] != "SELECT 3" {
			t.Errorf("%s: %d rows, tags %v", p, len(f.rows), f.tags)
		}
	}
}

// SHOW has a tag without a count: a suspended SHOW completes with SHOW, and so does every Execute after it (pquery.c:763).
func TestSuspendedShow(t *testing.T) {
	a, _, _ := spoolTwo(t)
	mustParse(t, a, "show", "SHOW application_name")
	mustBind(t, a, "p", "show")
	if f := fetch(t, a, "p", 1); len(f.rows) != 1 || !f.suspended {
		t.Errorf("first Execute: %d rows, suspended %v", len(f.rows), f.suspended)
	}
	wantFetch(t, fetch(t, a, "p", 1), "", "SHOW")
	wantFetch(t, fetch(t, a, "p", 1), "", "SHOW")
	mustSync(t, a)
}
