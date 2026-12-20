package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"

	"github.com/LeanFoundry/pqlite/replication/engine"
)

// ErrNondeterministic is wrapped by the Commit error of a transaction that
// changes the schema and also calls a function that can differ between
// nodes. Such a transaction replicates as a statement list, and every node
// would compute its own result.
var ErrNondeterministic = errors.New("sqlite: nondeterministic function in a transaction that changes the schema")

// Draft starts the leader side of a driver write transaction: a transaction
// on the writer connection with a session attached to every table. It holds
// the write lock until Commit or Rollback, and the transaction never
// commits.
func (s *Store) Draft(ctx context.Context) (engine.Draft, error) {
	if err := s.lockWriter(ctx); err != nil {
		return nil, err
	}
	d, err := s.beginDraft(ctx)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// beginDraft releases the write lock itself when it fails.
func (s *Store) beginDraft(ctx context.Context) (*draft, error) {
	conn, h, err := s.writerConn(ctx)
	if err != nil {
		s.unlockWriter()
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		conn.Close()
		s.unlockWriter()
		return nil, err
	}
	d := &draft{s: s, conn: conn, h: h}
	if d.sess, err = newSession(h); err != nil {
		d.discard()
		return nil, err
	}
	d.auth = setAuthorizer(h, modeRecord)
	return d, nil
}

// draft is one open driver write transaction. It records every statement
// that writes, with its arguments, so a transaction that changes the schema
// can replicate as a statement list.
type draft struct {
	s    *Store
	conn *sql.Conn
	h    handle
	sess *session
	auth *authState
	done bool

	stmts []engine.Statement
	ddl   bool
	// denied names the first nondeterministic function that a recorded
	// statement called.
	denied string
	// suspect is set when a statement that wrote failed and may have run
	// partly because it held several statements; a statement list cannot
	// reproduce that.
	suspect bool
}

var errDraftDone = errors.New("sqlite: draft is finished")

// normalizeArgs reduces query arguments to nil, int64, float64, string and
// []byte, the types a Statement may carry.
func normalizeArgs(args []any) ([]any, error) {
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case nil, int64, float64, string, []byte:
			out[i] = v
			continue
		case time.Time:
			out[i] = v.String()
			continue
		}
		cv, err := driver.DefaultParameterConverter.ConvertValue(a)
		if err != nil {
			return nil, fmt.Errorf("sqlite: argument %d: %w", i+1, err)
		}
		switch v := cv.(type) {
		case nil, int64, float64, string, []byte:
			out[i] = v
		case bool:
			if v {
				out[i] = int64(1)
			} else {
				out[i] = int64(0)
			}
		case time.Time:
			out[i] = v.String()
		default:
			return nil, fmt.Errorf("sqlite: argument %d has unsupported type %T", i+1, a)
		}
	}
	return out, nil
}

// manyStatements reports whether q may hold more than one statement.
func manyStatements(q string) bool {
	return strings.Contains(strings.TrimRight(strings.TrimSpace(q), "; \t\r\n"), ";")
}

func (d *draft) prepare(args []any) ([]any, error) {
	if d.done {
		return nil, errDraftDone
	}
	nargs, err := normalizeArgs(args)
	if err != nil {
		return nil, err
	}
	d.auth.flags, d.auth.fn = 0, 0
	return nargs, nil
}

// note records a statement after it ran, using what the authorizer saw while
// SQLite compiled it. Statements that only read are not recorded.
func (d *draft) note(q string, args []any, err error) {
	st := d.auth
	if err != nil {
		if st.flags&flagWrite != 0 && manyStatements(q) {
			d.suspect = true
		}
		return
	}
	if st.flags&flagWrite == 0 {
		return
	}
	d.stmts = append(d.stmts, engine.Statement{SQL: q, Args: args})
	if st.flags&flagDDL != 0 {
		d.ddl = true
	}
	if st.fn != 0 && d.denied == "" {
		d.denied = nondeterministic[st.fn-1]
	}
}

// classify marks a SQLite constraint violation with the engine's error for its
// kind, so it keeps its identity on the way to a follower. The SQLite error
// stays in the chain for callers on the leader.
func classify(err error) error {
	var se *sqlite.Error
	if err == nil || !errors.As(err, &se) || se.Code() != sqlite.CONSTRAINT {
		return err
	}
	switch se.ExtendedCode() {
	case 1555, 2067: // SQLITE_CONSTRAINT_PRIMARYKEY, SQLITE_CONSTRAINT_UNIQUE
		return fmt.Errorf("%w: %w", engine.ErrUnique, err)
	case 787, 1811: // SQLITE_CONSTRAINT_FOREIGNKEY; a restrict trigger reports SQLITE_CONSTRAINT_TRIGGER
		return fmt.Errorf("%w: %w", engine.ErrForeignKey, err)
	}
	return fmt.Errorf("%w: %w", engine.ErrConstraint, err)
}

func (d *draft) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	nargs, err := d.prepare(args)
	if err != nil {
		return nil, err
	}
	res, err := d.conn.ExecContext(ctx, query, nargs...)
	d.note(query, nargs, err)
	return res, classify(err)
}

// QueryContext records a statement that writes and returns rows, such as
// INSERT ... RETURNING, when the query starts. A failure while the rows are
// read is not seen here.
func (d *draft) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	nargs, err := d.prepare(args)
	if err != nil {
		return nil, err
	}
	rows, err := d.conn.QueryContext(ctx, query, nargs...)
	d.note(query, nargs, err)
	return rows, classify(err)
}

// discard ends the transaction without a result and releases everything.
func (d *draft) discard() {
	d.done = true
	if d.sess != nil {
		d.sess.close()
		d.sess = nil
	}
	if d.auth != nil {
		clearAuthorizer(d.h)
		d.auth = nil
	}
	// An interrupted statement can already have ended the transaction.
	d.conn.ExecContext(context.Background(), `ROLLBACK`)
	d.conn.Close()
	d.s.unlockWriter()
}

// Commit returns what the transaction changed and rolls it back. A
// transaction that changed the schema returns every statement that wrote, to
// be run on each node; any other transaction returns a changeset.
func (d *draft) Commit() (engine.Change, error) {
	if d.done {
		return engine.Change{}, errDraftDone
	}
	defer d.discard()
	if d.ddl {
		if d.denied != "" {
			return engine.Change{}, fmt.Errorf("%w: %s()", ErrNondeterministic, d.denied)
		}
		if err := d.checkDefaults(context.Background()); err != nil {
			return engine.Change{}, err
		}
		if err := d.checkChanged(context.Background()); err != nil {
			return engine.Change{}, err
		}
		if d.suspect {
			return engine.Change{}, errors.New("sqlite: a failed multi-statement call cannot replicate in a transaction that changes the schema")
		}
		return engine.Change{Kind: engine.Statements, Stmts: d.stmts}, nil
	}
	cs, err := d.sess.changeset()
	if err != nil {
		return engine.Change{}, err
	}
	if len(cs) == 0 {
		return engine.Change{Kind: engine.NoChange}, nil
	}
	return engine.Change{Kind: engine.Changeset, Data: cs}, nil
}

// checkDefaults refuses a statement list that inserts into a table whose
// column defaults call a nondeterministic function, because every node would
// compute its own value.
func (d *draft) checkDefaults(ctx context.Context) error {
	for _, table := range d.auth.inserted {
		if err := d.refuseDefaults(ctx, table, `SELECT name, dflt_value FROM pragma_table_xinfo(?) WHERE dflt_value IS NOT NULL`, table); err != nil {
			return err
		}
	}
	return nil
}

// checkChanged refuses a statement list whose updates or deletes can run a
// column default that calls a nondeterministic function: a foreign key ON
// DELETE or ON UPDATE SET DEFAULT sets the referencing column to its
// default, and REPLACE sets a NOT NULL column that gets NULL to its
// default. REPLACE counts wherever the word appears in a statement of the
// list, the table's schema or a trigger.
func (d *draft) checkChanged(ctx context.Context) error {
	changed := d.auth.changed
	if len(changed) == 0 {
		return nil
	}
	replace := false
	for _, st := range d.stmts {
		replace = replace || strings.Contains(strings.ToLower(st.SQL), "replace")
	}
	for _, table := range changed {
		rows, err := d.conn.QueryContext(ctx, `SELECT m.name, f."from" FROM sqlite_schema m, pragma_foreign_key_list(m.name) f
			WHERE m.type = 'table' AND f."table" = ? COLLATE NOCASE AND 'SET DEFAULT' IN (f.on_delete, f.on_update)`, table)
		if err != nil {
			return err
		}
		var refs [][2]string
		for rows.Next() {
			var r [2]string
			if err := rows.Scan(&r[0], &r[1]); err != nil {
				rows.Close()
				return err
			}
			refs = append(refs, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, r := range refs {
			if err := d.refuseDefaults(ctx, r[0], `SELECT name, dflt_value FROM pragma_table_xinfo(?) WHERE name = ? AND dflt_value IS NOT NULL`, r[0], r[1]); err != nil {
				return err
			}
		}
		var n int
		if err := d.conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE (type = 'trigger' OR name = ? COLLATE NOCASE) AND lower(sql) LIKE '%replace%'`, table).Scan(&n); err != nil {
			return err
		}
		if replace || n > 0 {
			if err := d.refuseDefaults(ctx, table, `SELECT name, dflt_value FROM pragma_table_xinfo(?) WHERE "notnull" AND dflt_value IS NOT NULL`, table); err != nil {
				return err
			}
		}
	}
	return nil
}

// refuseDefaults returns ErrNondeterministic for the first column of table,
// among the rows (name, default) of query, whose default calls a
// nondeterministic function.
func (d *draft) refuseDefaults(ctx context.Context, table, query string, args ...any) error {
	rows, err := d.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var col, expr string
		if err := rows.Scan(&col, &expr); err != nil {
			return err
		}
		if fn := nondeterministicDefault(expr); fn != "" {
			return fmt.Errorf("%w: %s() in the default of %s.%s", ErrNondeterministic, fn, table, col)
		}
	}
	return rows.Err()
}

func (d *draft) Rollback() error {
	if d.done {
		return nil
	}
	d.discard()
	return nil
}
