package sqlitex

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// Segment is part of the change of a write transaction, as StartCapture records it: the rows of Changeset, then the
// statement DDL with Args, which changed the schema of main. DDL is "" in the last segment, and after a DDL statement
// that failed. A copy of the database before the transaction becomes one after it by applying each Changeset and
// running each DDL, in order. Temp holds the rows of the tables that StartCapture's temp names, which Changeset
// leaves out.
type Segment struct {
	Changeset []byte
	Temp      []byte
	DDL       string
	Args      []driver.Value
}

// errCaptureQuery is the error of a statement that changes the schema through Query while a capture runs: only Exec
// cuts a segment.
var errCaptureQuery = errors.New("sqlitex: a statement that changes the schema runs through Exec while a capture runs")

// ErrCaptureLost is the error of EndCapture after a ROLLBACK TO undid part of a segment that was already cut.
var ErrCaptureLost = errors.New("sqlitex: ROLLBACK TO undid a schema change that the capture had already recorded")

// schemaActions are the SQLITE_* actions of the authorizer that change a schema other than temp (sqlite3.h): CREATE
// and DROP of an index, a table, a trigger, a view and a virtual table, and ALTER TABLE.
var schemaActions = map[int]bool{1: true, 2: true, 7: true, 8: true, 10: true, 11: true, 16: true, 17: true, 26: true, 29: true, 30: true}

// changesMain reports whether a is an action that changes the schema of main, including a write of the rows of its
// sqlite_schema under writable_schema (SQLITE_DELETE, SQLITE_INSERT, SQLITE_UPDATE), as ddl.installDDL does.
func changesMain(a raw.Action) bool {
	if (a.Op == 9 || a.Op == 18 || a.Op == 23) && a.A == "sqlite_master" {
		return a.DB == "main"
	}
	if !schemaActions[a.Op] {
		return false
	}
	if a.Op == 26 { // SQLITE_ALTER_TABLE: A is the schema, B the table
		return a.A != "temp"
	}
	return a.DB != "temp"
}

// capture is the state of StartCapture.
type capture struct {
	temp func(table string) bool
	ses  sessions
	segs []Segment
	// savepoints are the savepoints open in the transaction, oldest first, with the number of segments cut when each
	// began.
	savepoints []savepoint
	lost       bool // see ErrCaptureLost
}

// sessions are the sessions of a capture: main records the tables that temp leaves, temp, if set, the others.
type sessions struct{ main, temp *raw.Session }

func (s *sessions) delete() {
	for _, x := range []*raw.Session{s.main, s.temp} {
		if x != nil {
			x.Delete()
		}
	}
	*s = sessions{}
}

func (s *sessions) reset() {
	for _, x := range []*raw.Session{s.main, s.temp} {
		if x != nil {
			x.Reset()
		}
	}
}

type savepoint struct {
	name string
	cuts int
}

// StartCapture records what the open write transaction of the writer changes in main from now on, until EndCapture:
// the rows, by SQLite's session extension, and the statements that change the schema, each of which closes a segment.
// Exec runs such a statement with no session, so its rows are not recorded: running it again rebuilds them. The rows
// of the tables that temp names, if temp is set, go to Segment.Temp.
func (c *Conn) StartCapture(temp func(table string) bool) error {
	if k := c.capture; k != nil {
		k.ses.delete()
	}
	c.capture = &capture{temp: temp}
	return c.capture.start(c)
}

// EndCapture ends the capture and returns its segments, the last one holding the rows since the last schema change.
// It returns nil when no capture runs.
func (c *Conn) EndCapture() ([]Segment, error) {
	k := c.capture
	if k == nil {
		return nil, nil
	}
	c.capture = nil
	ses, ddl := k.ses, len(k.segs) > 0
	k.ses = sessions{}
	err := k.cut(c, "", nil, ses)
	if err != nil {
		err = c.fail(err)
	}
	if k.lost {
		err = ErrCaptureLost
	}
	if err == nil && !ddl {
		// The next capture reuses the sessions. Not after a schema change, which a ROLLBACK after the hook can
		// still undo, leaving the sessions with the columns of tables that no longer exist.
		ses.reset()
		c.spare = ses
	} else {
		ses.delete()
	}
	return k.segs, err
}

// DropCapture ends the capture, if one runs, without its segments, and deletes the sessions kept for the next one.
func (c *Conn) DropCapture() {
	if k := c.capture; k != nil {
		c.capture = nil
		k.ses.delete()
	}
	c.spare.delete()
}

// ApplySegments applies the segments of a capture to the database of c, in the transaction the caller opened: each
// Changeset, then each DDL statement. A DDL statement runs under writable_schema, since it may write sqlite_schema
// itself, and then schema_version goes up so that SQLite reparses the schema. It stops at the first conflict.
// Triggers and foreign keys are off meanwhile: the segments hold what the capture's triggers and key actions did,
// and its commit checked the keys.
func (c *Conn) ApplySegments(ctx context.Context, segs []Segment) (err error) {
	for _, op := range []int{raw.DBConfigEnableTrigger, raw.DBConfigEnableFKey} {
		if err := c.h.DBConfigBool(op, false); err != nil {
			return err
		}
		defer func() {
			if on := c.h.DBConfigBool(op, true); err == nil {
				err = on
			}
		}()
	}
	for _, s := range segs {
		if err := c.h.ApplyChangeset(s.Changeset, raw.ApplyNoSavepoint); err != nil {
			return err
		}
		if s.DDL != "" {
			if err := c.applyDDL(ctx, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// Restore copies the database of the file at path over the connection's, as
// one write (SQLite's backup API). A connection reading in a transaction keeps
// its snapshot and sees the copy from its next transaction. The connection
// must have no transaction open.
func (c *Conn) Restore(path string) error { return c.h.Restore(path) }

func (c *Conn) applyDDL(ctx context.Context, s Segment) (err error) {
	if _, err := c.Exec(ctx, "PRAGMA writable_schema = ON"); err != nil {
		return err
	}
	defer func() {
		if _, off := c.Exec(context.WithoutCancel(ctx), "PRAGMA writable_schema = OFF"); err == nil {
			err = off
		}
	}()
	if _, err := c.Exec(ctx, s.DDL, s.Args...); err != nil {
		return err
	}
	r, err := c.Query(ctx, "PRAGMA schema_version")
	if err != nil {
		return err
	}
	v := make([]driver.Value, 1)
	err = r.Next(v)
	r.Close()
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, fmt.Sprintf("PRAGMA schema_version = %d", v[0].(int64)+1))
	return err
}

// start starts the next segment: with the sessions that the last capture kept, if they split the tables as k does,
// else with new ones.
func (k *capture) start(c *Conn) error {
	if c.spare.main != nil && (c.spare.temp != nil) == (k.temp != nil) {
		k.ses, c.spare = c.spare, sessions{}
		k.ses.reset() // what the writer changed between the captures
		return nil
	}
	c.spare.delete()
	var keep func(string) bool
	if temp := k.temp; temp != nil {
		keep = func(t string) bool { return !temp(t) }
	}
	var err error
	k.ses.main, err = newSession(c, keep)
	if err == nil && k.temp != nil {
		k.ses.temp, err = newSession(c, k.temp)
	}
	if err != nil {
		k.ses.delete()
	}
	return err
}

// newSession attaches a rowid session to every table of main that filter, if set, accepts.
func newSession(c *Conn, filter func(string) bool) (*raw.Session, error) {
	s, err := c.h.NewSession("main", true)
	if err != nil {
		return nil, err
	}
	if filter != nil {
		s.SetTableFilter(filter)
	}
	if err := s.Attach(""); err != nil {
		s.Delete()
		return nil, err
	}
	return s, nil
}

// cut closes the current segment of ses with ddl and its args.
func (k *capture) cut(c *Conn, ddl string, args []driver.Value, ses sessions) error {
	if ses.main == nil {
		return nil
	}
	seg := Segment{DDL: ddl, Args: args}
	cs, err := ses.main.Changeset()
	seg.Changeset = cs
	if ses.temp != nil && err == nil {
		seg.Temp, err = ses.temp.Changeset()
	}
	k.segs = append(k.segs, seg)
	return err
}

// before runs before Exec runs e: a statement that changes the schema closes the segment.
func (k *capture) before(c *Conn, e *stmtEntry, args []driver.Value) error {
	if !e.ddl {
		return nil
	}
	// The statement runs with no session, and the next segment starts with new ones: the columns of the tables may
	// change.
	err := k.cut(c, e.sql, args, k.ses)
	k.ses.delete()
	return err
}

// after runs after Exec ran e, ok if it succeeded: it starts the next segment after a schema change, and follows the
// savepoints.
func (k *capture) after(c *Conn, e *stmtEntry, ok bool) error {
	if e.ddl {
		if !ok {
			last := &k.segs[len(k.segs)-1]
			last.DDL, last.Args = "", nil
		}
		return k.start(c)
	}
	if !ok {
		return nil
	}
	switch name, verb := savepointOf(e.sql); verb {
	case "SAVEPOINT":
		k.savepoints = append(k.savepoints, savepoint{name, len(k.segs)})
	case "RELEASE", "ROLLBACK TO":
		i := len(k.savepoints) - 1
		for i >= 0 && !strings.EqualFold(k.savepoints[i].name, name) {
			i--
		}
		if i < 0 { // opened before the capture
			k.lost = k.lost || verb == "ROLLBACK TO" && len(k.segs) > 0
			return nil
		}
		if verb == "RELEASE" {
			k.savepoints = k.savepoints[:i]
		} else {
			k.savepoints = k.savepoints[:i+1] // ROLLBACK TO keeps the savepoint
			if k.savepoints[i].cuts != len(k.segs) {
				k.lost = true
			}
		}
	}
	return nil
}

// savepointOf returns the savepoint name and the verb of a SAVEPOINT, RELEASE or ROLLBACK TO statement, as pqlite
// writes them, and "" for any other statement.
func savepointOf(sql string) (name, verb string) {
	for _, v := range []string{"SAVEPOINT ", "RELEASE ", "ROLLBACK TO "} {
		if rest, ok := strings.CutPrefix(sql, v); ok {
			rest = strings.TrimPrefix(rest, "SAVEPOINT ")
			return strings.TrimSpace(rest), strings.TrimSpace(v)
		}
	}
	return "", ""
}
