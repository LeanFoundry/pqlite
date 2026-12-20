package session

import (
	"context"
	"database/sql/driver"
	"encoding/binary"
	"math"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/spool"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// cursor is a cursor that DECLARE made, PostgreSQL's portal of a cursor. DECLARE runs the query to its end, as the first
// Execute of a portal does (D5), and keeps the rows in a spool, as SQLite gave them: they are the rows of the snapshot of
// the DECLARE, which is what a cursor of PostgreSQL shows too, and they wait in memory up to the window of the spool and in
// its file beyond that. FETCH puts them in the format of the cursor with the settings that it finds, and a function reads
// the values themselves. A cursor WITH HOLD is that already, so that the commit has nothing to do for it.
type cursor struct {
	name    string
	query   string // the text of the DECLARE
	cols    []wire.Column
	desc    []rewrite.Column
	res     []rewrite.Column // the columns of the rows in the spool, which hold the values as SQLite gave them
	rows    *spool.Spool
	n       int64 // the rows
	pos     int64 // the row that the cursor is on, 1 to n: 0 is before the first, n+1 after the last
	noScrol bool  // NO SCROLL: backward moves are 55000
	hold    bool
	binary  bool
	kept    bool // WITH HOLD, and the transaction that made it has committed
	failed  bool // a FETCH of it failed: it cannot run again (MarkPortalFailed, PortalRunFetch)
	depth   int  // the savepoints that were open at the DECLARE, as portal.depth
}

// cursorSink is the Results of the run of a DECLARE: it keeps the columns, and lets the notices through. The rows go to
// the spool through ExecCtx.Tap.
type cursorSink struct {
	wire.Results
	c      *cursor
	binary bool
}

func (k *cursorSink) RowDescription(cols []wire.Column) {
	k.c.cols = append([]wire.Column(nil), cols...)
	if k.binary {
		for i := range k.c.cols {
			k.c.cols[i].Format = 1
		}
	}
}
func (k *cursorSink) Complete(string) {}
func (k *cursorSink) Empty()          {}

// packRow is a row of values as SQLite gives them, in the form of the spool: a tag byte and the value, nil for NULL.
func packRow(row []driver.Value, out [][]byte) ([][]byte, error) {
	out = out[:0]
	for _, v := range row {
		var b []byte
		switch v := v.(type) {
		case nil:
		case int64:
			b = binary.LittleEndian.AppendUint64([]byte{'i'}, uint64(v))
		case float64:
			b = binary.LittleEndian.AppendUint64([]byte{'f'}, math.Float64bits(v))
		case bool:
			b = []byte{'o', 0}
			if v {
				b[1] = 1
			}
		case string:
			b = append([]byte{'s'}, v...)
		case []byte:
			b = append([]byte{'b'}, v...)
		default:
			return nil, pgerr.New(pgerr.InternalError, "a cursor cannot keep a value of type %T", v)
		}
		out = append(out, b)
	}
	return out, nil
}

// unpackRow is the values that packRow made, which point into vals for a string or bytes.
func unpackRow(vals [][]byte, out []driver.Value) []driver.Value {
	out = out[:0]
	for _, b := range vals {
		var v driver.Value
		if b != nil {
			switch b[0] {
			case 'i':
				v = int64(binary.LittleEndian.Uint64(b[1:]))
			case 'f':
				v = math.Float64frombits(binary.LittleEndian.Uint64(b[1:]))
			case 'o':
				v = b[1] == 1
			case 's':
				v = string(b[1:])
			case 'b':
				v = append([]byte{}, b[1:]...)
			}
		}
		out = append(out, v)
	}
	return out
}

// lockStrength is LCS_asString: the clause that a row mark of the strength came from.
func lockStrength(b byte) string {
	return [...]string{"", "FOR KEY SHARE", "FOR SHARE", "FOR NO KEY UPDATE", "FOR UPDATE"}[b]
}

// execDeclare is DECLARE CURSOR: transformDeclareCursorStmt, then PerformCursorOpen. A cursor not WITH HOLD needs a
// transaction block. A cursor is scrollable unless NO SCROLL or a locking query makes it not; PostgreSQL decides by the
// plan for a cursor that says neither, which pqlite does not, so every other cursor is scrollable.
func (s *Session) execDeclare(ctx context.Context, st stmt, n *nodes.DeclareCursorStmt, single bool, w wire.Results) (string, error) {
	hold := n.Options&nodes.CURSOR_OPT_HOLD != 0
	check := func(q *analyze.Query) error {
		if n.Options&nodes.CURSOR_OPT_SCROLL != 0 && n.Options&nodes.CURSOR_OPT_NO_SCROLL != 0 {
			return pgerr.New(pgerr.InvalidCursorDefinition, "cannot specify both %s and %s", "SCROLL", "NO SCROLL")
		}
		if n.Options&nodes.CURSOR_OPT_ASENSITIVE != 0 && n.Options&nodes.CURSOR_OPT_INSENSITIVE != 0 {
			return pgerr.New(pgerr.InvalidCursorDefinition, "cannot specify both %s and %s", "ASENSITIVE", "INSENSITIVE")
		}
		if q.HasModifyingCTE {
			return pgerr.New(pgerr.FeatureNotSupported, "DECLARE CURSOR must not contain data-modifying statements in WITH")
		}
		if len(q.RowMarks) == 0 {
			return nil
		}
		strength := lockStrength(q.RowMarks[0].Strength)
		var e *pgerr.Error
		switch {
		case hold:
			e = pgerr.New(pgerr.FeatureNotSupported, "DECLARE CURSOR WITH HOLD ... %s is not supported", strength)
			e.Detail = "Holdable cursors must be READ ONLY."
		case n.Options&nodes.CURSOR_OPT_SCROLL != 0:
			e = pgerr.New(pgerr.FeatureNotSupported, "DECLARE SCROLL CURSOR ... %s is not supported", strength)
			e.Detail = "Scrollable cursors must be READ ONLY."
		case n.Options&nodes.CURSOR_OPT_INSENSITIVE != 0:
			e = pgerr.New(pgerr.InvalidCursorDefinition, "DECLARE INSENSITIVE CURSOR ... %s is not valid", strength)
			e.Detail = "Insensitive cursors must be READ ONLY."
		}
		if e != nil {
			return e
		}
		return nil
	}
	var c *cursor
	_, err := s.runWithWriter(ctx, func() (string, error) {
		c = nil
		err := s.withSnapshot(ctx, func(x *stmtEnv) error {
			var rowMarks bool
			plan, err := s.buildPlan(ctx, x, stmt{sql: st.sql, idx: st.idx, node: n.Query}, nil, func(q *analyze.Query) error {
				rowMarks = len(q.RowMarks) > 0
				return check(q)
			})
			if err != nil {
				return err
			}
			if n.Portalname == "" {
				return pgerr.New(pgerr.InvalidCursorName, "invalid cursor name: must not be empty")
			}
			if !hold && !s.inBlock(single) {
				return pgerr.New(pgerr.NoActiveSqlTransaction, "DECLARE CURSOR can only be used in transaction blocks")
			}
			if s.sqlCursors[n.Portalname] != nil || s.portals[nameKey(n.Portalname)] != nil {
				return pgerr.New(pgerr.DuplicateCursor, `cursor "%s" already exists`, n.Portalname)
			}
			c = &cursor{name: n.Portalname, query: st.sql, desc: plan.Described, res: plan.Result, rows: spool.New(s.spoolDir, s.retain), hold: hold,
				binary: n.Options&nodes.CURSOR_OPT_BINARY != 0, noScrol: n.Options&nodes.CURSOR_OPT_NO_SCROLL != 0 || rowMarks && n.Options&nodes.CURSOR_OPT_SCROLL == 0,
				depth: len(s.frames)}
			var packed [][]byte
			s.tap = func(row []driver.Value) (err error) {
				if packed, err = packRow(row, packed); err == nil {
					err = c.rows.Append(packed)
				}
				return err
			}
			if _, err := s.runPlan(ctx, x.conn, x.fctx, plan, nil, nil, &cursorSink{Results: w, c: c, binary: c.binary}); err != nil {
				return err
			}
			c.n = c.rows.Len()
			return c.rows.Rewind()
		})
		if err != nil && c != nil {
			c.rows.Close()
		}
		return "", err
	})
	if err != nil {
		return "", err
	}
	if s.sqlCursors == nil {
		s.sqlCursors = map[string]*cursor{}
	}
	s.sqlCursors[c.name] = c
	return "DECLARE CURSOR", nil
}

// lookupCursor is GetPortalByName of FETCH, MOVE and CLOSE: the cursor, or 34000.
func (s *Session) lookupCursor(name string) (*cursor, error) {
	if name == "" {
		return nil, pgerr.New(pgerr.InvalidCursorName, "invalid cursor name: must not be empty")
	}
	c := s.sqlCursors[name]
	if c == nil {
		return nil, pgerr.New(pgerr.UndefinedCursor, `cursor "%s" does not exist`, name)
	}
	return c, nil
}

// execFetch is FETCH and MOVE (PerformPortalFetch).
func (s *Session) execFetch(ctx context.Context, n *nodes.FetchStmt, w wire.Results) (string, error) {
	c, err := s.lookupCursor(n.Portalname)
	if err != nil {
		return "", err
	}
	if c.failed {
		return "", pgerr.New(pgerr.ObjectNotInPrerequisiteState, `portal "%s" cannot be run`, c.name)
	}
	if !n.Ismove {
		for _, col := range c.res {
			if col.Type >= firstUserOID { // an enum: its labels come from the catalog, as of now like PostgreSQL's
				s.lookupOnly = true // the lookup takes no snapshot of the transaction
				defer func() { s.lookupOnly = false }()
				var tag string
				err := s.withSnapshot(ctx, func(*stmtEnv) (err error) {
					tag, err = s.fetchFrom(ctx, c, n, w)
					return err
				})
				return tag, err
			}
		}
	}
	return s.fetchFrom(ctx, c, n, w)
}

// firstUserOID is the first OID of a type that a user made (FirstNormalObjectId).
const firstUserOID = 16384

// fetchFrom runs FETCH or MOVE n on the cursor c.
func (s *Session) fetchFrom(ctx context.Context, c *cursor, n *nodes.FetchStmt, w wire.Results) (string, error) {
	var send func(int64) error
	if !n.Ismove {
		env, _ := s.env()
		var formats []int16
		if c.binary {
			formats = []int16{1}
		}
		enc, err := exec.NewEncoder(ctx, c.res, env, s, formats)
		if err != nil {
			return "", err
		}
		w.RowDescription(c.cols)
		var vals []driver.Value
		send = func(i int64) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := c.rows.SeekRow(i); err != nil {
				return err
			}
			row, ok, err := c.rows.Next()
			if err != nil || !ok {
				return err
			}
			vals = unpackRow(row, vals)
			out, err := enc.Row(vals)
			if err != nil {
				return err
			}
			return w.DataRow(out)
		}
	}
	done, err := c.run(n.Direction, n.HowMany, send)
	c.rows.Suspend()
	if err != nil {
		c.failed = true
		return "", err
	}
	if n.Ismove {
		return "MOVE " + strconv.FormatInt(done, 10), nil
	}
	return "FETCH " + strconv.FormatInt(done, 10), nil
}

// execClose is CLOSE, PerformPortalClose.
func (s *Session) execClose(n *nodes.ClosePortalStmt) (string, error) {
	if n.Portalname == "" {
		for name := range s.sqlCursors {
			s.dropCursor(name)
		}
		return "CLOSE CURSOR ALL", nil
	}
	if _, err := s.lookupCursor(n.Portalname); err != nil {
		return "", err
	}
	s.dropCursor(n.Portalname)
	return "CLOSE CURSOR", nil
}

// dropCursor closes the cursor name and gives back what it holds.
func (s *Session) dropCursor(name string) {
	if c := s.sqlCursors[name]; c != nil {
		if s.plActive == c {
			s.plActive = nil
		}
		c.rows.Close()
		delete(s.sqlCursors, name)
	}
}

// endCursors is what the end of a transaction does to the cursors (PreCommit_Portals, AtAbort_Portals): the cursors WITH
// HOLD of a commit stay, and every other cursor goes, as does a cursor WITH HOLD that the transaction made and
// rolled back.
func (s *Session) endCursors(commit bool) {
	for name, c := range s.sqlCursors {
		if commit && c.hold {
			c.kept, c.depth = true, 0
		} else if !c.kept {
			s.dropCursor(name)
		}
	}
}

// reassignCursors moves the cursors made below level depth to it (RELEASE of a savepoint, AtSubCommit_Portals).
func (s *Session) reassignCursors(depth int) {
	for _, c := range s.sqlCursors {
		c.depth = min(c.depth, depth)
	}
}

// dropCursorsAbove drops the cursors made below level depth (ROLLBACK TO, AtSubAbort_Portals).
func (s *Session) dropCursorsAbove(depth int) {
	for name, c := range s.sqlCursors {
		if c.depth > depth {
			s.dropCursor(name)
		}
	}
}

func (c *cursor) atEnd() bool { return c.pos == c.n+1 }

// portalPos is the portalPos of PostgreSQL: the number of the row that the cursor is on, which at the end is the last.
func (c *cursor) portalPos() int64 {
	if c.atEnd() {
		return c.n
	}
	return c.pos
}

var errForwardOnly = func() *pgerr.Error {
	e := pgerr.New(pgerr.ObjectNotInPrerequisiteState, "cursor can only scan forward")
	e.Hint = "Declare it with SCROLL option to enable backward scan."
	return e
}

// step is PortalRunSelect: it moves count rows forward or backward (all of them for fetchAll) and sends them, in the
// order of the move, to send if it is not nil. It returns the number of rows that it moved over.
func (c *cursor) step(forward bool, count int64, send func(int64) error) (int64, error) {
	if forward {
		if c.atEnd() || count <= 0 {
			return 0, nil
		}
		k := min(count, c.n-c.pos)
		for i := int64(0); send != nil && i < k; i++ {
			if err := send(c.pos + i); err != nil {
				return 0, err
			}
		}
		c.pos += k
		if count == nodes.FETCH_ALL || k < count {
			c.pos = c.n + 1
		}
		return k, nil
	}
	if c.noScrol {
		return 0, errForwardOnly()
	}
	if c.pos == 0 || count <= 0 {
		return 0, nil
	}
	k := min(count, c.pos-1)
	for i := int64(0); send != nil && i < k; i++ {
		if err := send(c.pos - 2 - i); err != nil {
			return 0, err
		}
	}
	if count == nodes.FETCH_ALL || k < count {
		c.pos = 0
	} else {
		c.pos -= k
	}
	return k, nil
}

// rewind is DoPortalRewind.
func (c *cursor) rewind() error {
	if c.pos == 0 {
		return nil
	}
	if c.noScrol {
		return errForwardOnly()
	}
	c.pos = 0
	return nil
}

// run is DoPortalRunFetch: the move of FETCH or MOVE in the direction dir by count, which send is called for with the
// index of each row of the last step, from 0, and the number of rows of that step. send is nil for MOVE.
func (c *cursor) run(dir nodes.FetchDirection, count int64, send func(int64) error) (int64, error) {
	switch dir {
	case nodes.FETCH_FORWARD:
		if count < 0 {
			dir, count = nodes.FETCH_BACKWARD, -count
		}
	case nodes.FETCH_BACKWARD:
		if count < 0 {
			dir, count = nodes.FETCH_FORWARD, -count
		}
	case nodes.FETCH_ABSOLUTE:
		switch {
		case count > 0:
			// Rewind to the start and advance count-1 rows, or move from here if the row is nearer (pquery.c:1536).
			pos := c.portalPos()
			if uint64(count-1) <= uint64(pos)/2 || pos >= math.MaxInt64 {
				if err := c.rewind(); err != nil {
					return 0, err
				}
				if count > 1 {
					if _, err := c.step(true, count-1, nil); err != nil {
						return 0, err
					}
				}
			} else {
				if c.atEnd() {
					pos++
				}
				var err error
				if count <= pos {
					_, err = c.step(false, pos-count+1, nil)
				} else if count > pos+1 {
					_, err = c.step(true, count-pos-1, nil)
				}
				if err != nil {
					return 0, err
				}
			}
			return c.step(true, 1, send)
		case count < 0:
			// Advance to the end, back up -count-1 rows and return the prior row.
			if _, err := c.step(true, nodes.FETCH_ALL, nil); err != nil {
				return 0, err
			}
			if count < -1 {
				if _, err := c.step(false, -count-1, nil); err != nil {
					return 0, err
				}
			}
			return c.step(false, 1, send)
		}
		if err := c.rewind(); err != nil {
			return 0, err
		}
		return c.step(true, 0, send)
	case nodes.FETCH_RELATIVE:
		switch {
		case count > 0:
			if count > 1 {
				if _, err := c.step(true, count-1, nil); err != nil {
					return 0, err
				}
			}
			return c.step(true, 1, send)
		case count < 0:
			if count < -1 {
				if _, err := c.step(false, -count-1, nil); err != nil {
					return 0, err
				}
			}
			return c.step(false, 1, send)
		}
		dir = nodes.FETCH_FORWARD
	}
	forward := dir == nodes.FETCH_FORWARD
	if count == 0 {
		// Zero re-fetches the current row, if the cursor is on one.
		onRow := c.pos > 0 && !c.atEnd()
		if send == nil {
			if onRow {
				return 1, nil
			}
			return 0, nil
		}
		if onRow {
			if _, err := c.step(false, 1, nil); err != nil {
				return 0, err
			}
			count, forward = 1, true
		}
	}
	if !forward && count == nodes.FETCH_ALL && send == nil { // MOVE BACKWARD ALL is a rewind
		moved := c.portalPos()
		if moved > 0 && !c.atEnd() {
			moved--
		}
		return moved, c.rewind()
	}
	return c.step(forward, count, send)
}
