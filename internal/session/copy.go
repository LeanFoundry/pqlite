package session

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	copycodec "github.com/LeanFoundry/pqlite/internal/copy"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// execCopy is DoCopy (copy.c:62): COPY of a table or a query to STDOUT or a file, or of STDIN or a file into a
// table, in the text format. A COPY whose plan writes returns errNeedWriter before it sends or reads anything,
// and runs again on the writer (execQuery).
func (s *Session) execCopy(ctx context.Context, st stmt, n *nodes.CopyStmt, w wire.Results) (string, error) {
	do := s.copyTo
	if n.IsFrom {
		do = s.copyFrom
	}
	tag, err := do(ctx, st, n, w)
	if err != errNeedWriter {
		return tag, err
	}
	if _, err := s.writer(ctx); err != nil {
		return "", err
	}
	return do(ctx, st, n, w)
}

// copyTo analyses and plans what COPY TO writes, and runs it. Everything that PostgreSQL reports before the
// first byte goes out (the relation, the column list, the options, the file) is checked before CopyOutResponse
// or the file; a plan that needs the writer returns errNeedWriter before it does either (execQuery).
func (s *Session) copyTo(ctx context.Context, st stmt, n *nodes.CopyStmt, w wire.Results) (tag string, err error) {
	err = s.withSnapshot(ctx, func(x *stmtEnv) (err error) {
		plan, opts, err := s.copyToPlan(ctx, x, st, n)
		if err != nil {
			return err
		}
		if s.needsWriter(plan) {
			return errNeedWriter
		}
		sink := &copySink{Results: w, ctx: ctx, opts: opts}
		switch {
		case n.IsProgram:
			return pgerr.Unsupported("COPY PROGRAM")
		case n.Filename == "":
			cp, ok := copier(w)
			if !ok {
				return pgerr.New(pgerr.FeatureNotSupported, "COPY to STDOUT is not available on this connection")
			}
			cp.CopyOut(len(plan.Result))
			sink.send = cp.CopyData
		default:
			cf, oerr := openCopyFile(n.Filename)
			if oerr != nil {
				return oerr
			}
			sink.send = cf.write
			// The file is written and closed when the COPY fails too (AtEOXact_Files); only a COPY that
			// succeeded reports what that gives.
			defer func() {
				if ferr := cf.finish(err != nil); err == nil {
					err = ferr
				}
			}()
		}
		if opts.Header != copycodec.HeaderOff {
			names := make([]string, len(plan.Result))
			for i, c := range plan.Result {
				names[i] = c.Name
			}
			if err := sink.send(opts.AppendHeader(nil, names)); err != nil {
				return err
			}
		}
		if _, err = s.runPlan(ctx, x.conn, x.fctx, plan, nil, nil, sink); err != nil {
			return err
		}
		if n.Filename == "" {
			cp, _ := copier(w)
			cp.CopyDone()
		}
		tag = "COPY " + strconv.FormatInt(sink.rows, 10)
		return nil
	})
	return tag, err
}

// copyToPlan is what COPY TO checks before it writes: its options and its source, as BeginCopyTo does
// (copyto.c:600-930), and the plan of the source, which is not cached.
func (s *Session) copyToPlan(ctx context.Context, x *stmtEnv, st stmt, n *nodes.CopyStmt) (*rewrite.Plan, *copycodec.Options, error) {
	if n.Relation != nil {
		sel, err := s.copyTable(ctx, x, n)
		if err != nil {
			return nil, nil, err
		}
		opts, err := copyOptions(st.sql, n)
		if err != nil {
			return nil, nil, err
		}
		plan, err := s.buildPlan(ctx, x, stmt{sql: st.sql, node: sel}, nil, nil)
		return plan, opts, err
	}
	opts, err := copyOptions(st.sql, n)
	if err != nil {
		return nil, nil, err
	}
	// PostgreSQL analyses SELECT INTO first and then refuses it; the analyzer here refuses it itself.
	if sel, ok := n.Query.(*nodes.SelectStmt); ok && sel.IntoClause != nil {
		return nil, nil, pgerr.New(pgerr.FeatureNotSupported, "COPY (SELECT INTO) is not supported")
	}
	// The RETURNING check follows analysis at once, before the read-only check, folding and the rewriter.
	plan, err := s.buildPlan(ctx, x, stmt{sql: st.sql, node: n.Query}, nil, func(q *analyze.Query) error {
		if q.CommandType != analyze.CmdSelect && len(q.ReturningList) == 0 {
			return pgerr.New(pgerr.FeatureNotSupported, "COPY query must have a RETURNING clause")
		}
		return nil
	})
	return plan, opts, err
}

// copyOptions is ParseOptions with the position of its error converted from a byte offset (the location of
// the option, plus one) to the character position that ErrorResponse has.
func copyOptions(sql string, n *nodes.CopyStmt) (*copycodec.Options, error) {
	opts, err := copycodec.ParseOptions(n)
	var pe *pgerr.Error
	if errors.As(err, &pe) && pe.Position > 0 {
		pe.Position = utf8.RuneCountInString(sql[:min(pe.Position-1, len(sql))]) + 1
	}
	return opts, err
}

// copyTable is the table of COPY table [(columns)] TO: DoCopy opens it (table_openrv) and checks the column
// list (CopyGetAttnums, copy.c:986), then BeginCopyTo checks its kind. It returns SELECT columns FROM ONLY
// table, which the plan is made of; the columns are those of the list, or without a list all that are neither
// dropped nor generated.
func (s *Session) copyTable(ctx context.Context, x *stmtEnv, n *nodes.CopyStmt) (*nodes.SelectStmt, error) {
	relid, cl, err := s.copyRelation(ctx, x, n.Relation)
	if err != nil {
		return nil, err
	}
	attrs, err := s.copyColumns(ctx, x, relid, cl, n.Attlist)
	if err != nil {
		return nil, err
	}
	switch cl.Kind {
	case 'r':
	case 'v':
		e := pgerr.New(pgerr.WrongObjectType, `cannot copy from view "%s"`, cl.Name)
		e.Hint = "Try the COPY (SELECT ...) TO variant."
		return nil, e
	case 'p':
		e := pgerr.New(pgerr.WrongObjectType, `cannot copy from partitioned table "%s"`, cl.Name)
		e.Hint = "Try the COPY (SELECT ...) TO variant."
		return nil, e
	case 'S':
		return nil, pgerr.New(pgerr.WrongObjectType, `cannot copy from sequence "%s"`, cl.Name)
	default:
		return nil, pgerr.New(pgerr.WrongObjectType, `cannot copy from non-table relation "%s"`, cl.Name)
	}
	rv := *n.Relation
	rv.Inh = false
	sel := &nodes.SelectStmt{TargetList: &nodes.List{}, FromClause: &nodes.List{Items: []nodes.Node{&rv}}, Loc: nodes.NoLoc()}
	for _, at := range attrs {
		col := &nodes.ColumnRef{Fields: &nodes.List{Items: []nodes.Node{&nodes.String{Str: at.Name}}}, Loc: nodes.NoLoc()}
		sel.TargetList.Items = append(sel.TargetList.Items, &nodes.ResTarget{Val: col, Loc: nodes.NoLoc()})
	}
	return sel, nil
}

// lookupRelation is RangeVarGetRelid (namespace.c:442): the class of the relation that rv names, or 42P01.
func lookupRelation(ctx context.Context, x *stmtEnv, database string, rv *nodes.RangeVar) (*catalog.Class, error) {
	if rv.Catalogname != "" && rv.Catalogname != database {
		return nil, pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: "%s.%s.%s"`, rv.Catalogname, rv.Schemaname, rv.Relname)
	}
	relid, err := x.snap.RelationID(ctx, x.path, rv.Schemaname, rv.Relname)
	if err != nil {
		return nil, err
	}
	if relid == 0 {
		name := rv.Relname
		if rv.Schemaname != "" {
			name = rv.Schemaname + "." + name
		}
		return nil, pgerr.New(pgerr.UndefinedTable, `relation "%s" does not exist`, name)
	}
	return x.snap.Class(ctx, relid)
}

// copyRelation is table_openrv for COPY: the relation and its class. It refuses what has no rows to scan
// (internal/analyze/relation.go).
func (s *Session) copyRelation(ctx context.Context, x *stmtEnv, rv *nodes.RangeVar) (uint32, *catalog.Class, error) {
	cl, err := lookupRelation(ctx, x, s.database, rv)
	if err != nil {
		return 0, nil, err
	}
	relid := cl.OID
	switch cl.Kind {
	case 'i', 'I':
		e := pgerr.New(pgerr.WrongObjectType, `cannot open relation "%s"`, cl.Name)
		e.Detail = "This operation is not supported for indexes."
		return 0, nil, e
	case 'c':
		e := pgerr.New(pgerr.WrongObjectType, `cannot open relation "%s"`, cl.Name)
		e.Detail = "This operation is not supported for composite types."
		return 0, nil, e
	}
	return relid, cl, nil
}

// copyColumns is CopyGetAttnums (copy.c:986): the columns of the list in its order, or without a list all
// that are neither dropped nor generated.
func (s *Session) copyColumns(ctx context.Context, x *stmtEnv, relid uint32, cl *catalog.Class, list *nodes.List) ([]*catalog.Attribute, error) {
	all, err := x.snap.Attributes(ctx, relid)
	if err != nil {
		return nil, err
	}
	var attrs []*catalog.Attribute
	if list == nil {
		for _, at := range all {
			if at.Num > 0 && !at.IsDropped && at.Generated == 0 {
				attrs = append(attrs, at)
			}
		}
		return attrs, nil
	}
	for _, it := range list.Items {
		name := it.(*nodes.String).Str
		var found *catalog.Attribute
		for _, at := range all {
			if at.Num > 0 && !at.IsDropped && at.Name == name {
				found = at
				break
			}
		}
		if found == nil {
			return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, name, cl.Name)
		}
		if found.Generated != 0 {
			e := pgerr.New(pgerr.InvalidColumnReference, `column "%s" is a generated column`, name)
			e.Detail = "Generated columns cannot be used in COPY."
			return nil, e
		}
		for _, prev := range attrs {
			if prev == found {
				return nil, pgerr.New(pgerr.DuplicateColumn, `column "%s" specified more than once`, name)
			}
		}
		attrs = append(attrs, found)
	}
	return attrs, nil
}

// needsWriter says that runPlan would return errNeedWriter for plan.
func (s *Session) needsWriter(plan *rewrite.Plan) bool {
	if s.write != nil {
		return false
	}
	return plan.Tag != "SELECT" || (plan.Writes || len(plan.RowLocks) > 0) && s.vars[txReadOnly].val != "on"
}

// copier is the wire.Copier that w is, or wraps (badFormat).
func copier(w wire.Results) (wire.Copier, bool) {
	for {
		if c, ok := w.(wire.Copier); ok {
			return c, true
		}
		u, ok := w.(interface{ Unwrap() wire.Results })
		if !ok {
			return nil, false
		}
		w = u.Unwrap()
	}
}

// copySink is the Results that the plan of COPY TO sends its rows to: each DataRow becomes a line of text
// for send. It checks for an interrupt per row, as CopyOneRowTo does (CHECK_FOR_INTERRUPTS, copyto.c:1087).
type copySink struct {
	wire.Results
	ctx  context.Context
	opts *copycodec.Options
	send func(p []byte) error
	buf  []byte
	rows int64
}

func (c *copySink) RowDescription([]wire.Column) {}

func (c *copySink) DataRow(values [][]byte) error {
	if err := c.ctx.Err(); err != nil {
		return sqlitex.MapError(context.Cause(c.ctx))
	}
	c.buf = c.opts.AppendRow(c.buf[:0], values)
	c.rows++
	return c.send(c.buf)
}

// copyFile is the file that COPY TO writes, buffered as stdio buffers it.
type copyFile struct {
	f    *os.File
	bw   *bufio.Writer
	name string
}

// openCopyFile creates or truncates the file that COPY TO writes: a path must be absolute, and a new file
// has the mode 0644 that umask 022 gives (BeginCopyTo, copyto.c:952-990).
func openCopyFile(name string) (*copyFile, error) {
	if !filepath.IsAbs(name) {
		return nil, pgerr.New(pgerr.InvalidName, "relative path not allowed for COPY to file")
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err == nil {
		err = f.Chmod(0o644)
	} else if errors.Is(err, fs.ErrExist) {
		f, err = os.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	}
	if err != nil {
		if f != nil {
			f.Close()
		}
		e := fileError(err, `could not open file "%s" for writing`, name)
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.EACCES) {
			e.Hint = "COPY TO instructs the PostgreSQL server process to write a file. You may want a client-side facility such as psql's \\copy."
		}
		return nil, e
	}
	return &copyFile{f: f, bw: bufio.NewWriterSize(f, 64<<10), name: name}, nil
}

func (c *copyFile) write(p []byte) error {
	if _, err := c.bw.Write(p); err != nil {
		return fileError(err, "could not write to COPY file")
	}
	return nil
}

// finish writes what is buffered and closes the file. A failed COPY ignores the errors of both; the rest
// reports them as fclose does (EndCopy, copyto.c:595).
func (c *copyFile) finish(failed bool) error {
	err := c.bw.Flush()
	if cerr := c.f.Close(); err == nil {
		err = cerr
	}
	if err == nil || failed {
		return nil
	}
	return fileError(err, `could not close file "%s"`, c.name)
}

// fileError is the error of a failed file operation: msg and the text of the system error (%m), and the code
// that errcode_for_file_access gives it (elog.c:884).
func fileError(err error, format string, args ...any) *pgerr.Error {
	text := err.Error()
	code := pgerr.InternalError
	var errno syscall.Errno
	if errors.As(err, &errno) {
		text = strings.ToUpper(errno.Error()[:1]) + errno.Error()[1:] // strerror capitalizes where Go does not
		switch errno {
		case syscall.EPERM, syscall.EACCES, syscall.EROFS:
			code = pgerr.InsufficientPrivilege
		case syscall.ENOENT:
			code = pgerr.UndefinedFile
		case syscall.EEXIST:
			code = pgerr.DuplicateFile
		case syscall.ENOTDIR, syscall.EISDIR, syscall.ENOTEMPTY:
			code = pgerr.WrongObjectType
		case syscall.ENOSPC:
			code = pgerr.DiskFull
		case syscall.ENOMEM:
			code = pgerr.OutOfMemory
		case syscall.ENFILE, syscall.EMFILE:
			code = pgerr.InsufficientResources
		case syscall.EIO:
			code = pgerr.IoError
		case syscall.ENAMETOOLONG:
			code = pgerr.FileNameTooLong
		}
	}
	return pgerr.New(code, "%s: %s", fmt.Sprintf(format, args...), text)
}
