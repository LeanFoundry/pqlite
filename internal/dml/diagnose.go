// Package dml has the parts of INSERT, UPDATE and DELETE that run beside SQLite's own statement. When
// SQLite rejects a row, the replay of the statement (WP2.6 Part E) hands that row to diagnose, which finds
// the constraint that PostgreSQL would have reported and writes its message.
package dml

import (
	"cmp"
	"context"
	"database/sql/driver"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// maxFieldLen is the longest value that the DETAIL of a failing row shows whole; ExecConstraints passes
// 64 to ExecBuildSlotValueDescription (execMain.c:2064, 2216).
const maxFieldLen = 64

// Ctx is what diagnosis runs with: the writer connection, inside the statement's transaction and with the
// function context that CHECK constraints and index expressions call into set in Conn.Data; a catalog
// snapshot that sees the transaction's writes; the session settings that the output of a value follows (nil
// for the defaults); and the statement's accountant for what Go holds (nil for no limit).
type Ctx struct {
	Conn *sqlitex.Conn
	Cat  *catalog.Snapshot
	Env  *pgtypes.Env
	Mem  *pgfunc.Accountant
	// Defer is the state of SET CONSTRAINTS in the transaction, nil if none has run.
	Defer *Deferral
	// Path is the search path of the session, which the key of a violation is written with; nil is "public".
	Path *catalog.SearchPath
	// TempDepth, when > 0, namespaces SQLite temp table names as pqlite_n<depth>_* to match rewrite.Rewriter.TempDepth.
	TempDepth int
	// Left, if not nil, is called when a scratch table of a MERGE could not be dropped (another statement of the connection was
	// reading) and stays, empty, for the next call or for the caller to drop.
	Left func()
}

func (c *Ctx) tempTable(base string) string {
	return "temp." + c.tempBare(base)
}

func (c *Ctx) tempBare(base string) string {
	if c == nil || c.TempDepth == 0 {
		return "pqlite_" + base
	}
	return "pqlite_n" + strconv.Itoa(c.TempDepth) + "_" + base
}

// reserve takes n bytes from the accountant, if there is one.
func (rc *Ctx) reserve(n int64) error {
	if rc.Mem == nil {
		return nil
	}
	return rc.Mem.Reserve(n)
}

// release gives n bytes back.
func (rc *Ctx) release(n int64) {
	if rc.Mem != nil {
		rc.Mem.Release(n)
	}
}

// size is the bytes that Go holds for vals: 16 for each value and the bytes of a text or blob.
func size(vals []driver.Value) int64 {
	n := int64(16 * len(vals))
	for _, v := range vals {
		switch v := v.(type) {
		case string:
			n += int64(len(v))
		case []byte:
			n += int64(len(v))
		}
	}
	return n
}

// diagnose finds why SQLite rejected the row in temp.pqlite_x for the table rel, as PostgreSQL's executor
// would report it: the first NOT NULL violation in column order, else the first CHECK in the order of the
// constraint names, else the first unique index in OID order that already holds the key (ExecConstraints,
// execMain.c:2000, and then ExecInsertIndexTuples, execIndexing.c:311). selfRowid is the SQLite row that an
// UPDATE changes, which no key conflicts with; nil for an INSERT. exclude holds the unique indexes that
// are not tested: ON CONFLICT's arbiters, which would not have raised an error (R9). part is the partition that
// the statement names, 0 if it names rel, whose row has to meet its partition constraint: an UPDATE tests it first
// (ExecUpdateAct, nodeModifyTable.c:2209), an INSERT into a partitioned partition tests it when ExecFindPartition
// starts (execPartition.c:291), and an INSERT into a leaf after the constraints (ExecInsert, nodeModifyTable.c:1106).
// Nothing found is nil, and the caller reports the error that SQLite gave. The caller has set Conn.Data.
func diagnose(ctx context.Context, rc *Ctx, rel, part uint32, selfRowid *int64, exclude map[uint32]bool) error {
	cl, err := rc.Cat.Class(ctx, rel)
	if err != nil {
		return err
	}
	if cl == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", rel)
	}
	tgt := cl
	if part != 0 && part != rel {
		if tgt, err = rc.Cat.Class(ctx, part); err != nil {
			return err
		}
		if tgt == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", part)
		}
	}
	attrs, err := rc.Cat.Attributes(ctx, rel)
	if err != nil {
		return err
	}
	d := &diagnosis{rc: rc, attrs: attrs, self: selfRowid}
	if err := d.setClass(ctx, cl); err != nil {
		return err
	}
	if err := d.readRow(ctx); err != nil {
		return err
	}
	defer rc.release(d.held)
	if err := d.setClass(ctx, tgt); err != nil {
		return err
	}
	first := part != 0 && (selfRowid != nil || tgt.Kind == 'p')
	if first {
		if err := d.partition(ctx); err != nil {
			return err
		}
	}
	if tgt.Kind == 'p' {
		// The row went to a partition, whose name the errors give.
		leaf, err := d.route(ctx)
		if err != nil {
			return err
		}
		if err := d.setClass(ctx, leaf); err != nil {
			return err
		}
	}
	if err := d.notNull(ctx); err != nil {
		return err
	}
	if err := d.check(ctx); err != nil {
		return err
	}
	if part != 0 && !first {
		if err := d.partition(ctx); err != nil {
			return err
		}
	}
	return d.unique(ctx, exclude)
}

// partition is the partition constraint of the table d.cl, a partition, that the row in temp.pqlite_x has to meet (ExecPartitionCheck,
// execMain.c:1876): false is 23514 with the row, NULL passes, as it does for a CHECK.
func (d *diagnosis) partition(ctx context.Context) error {
	sql, err := rewrite.PartitionQualSQL(ctx, d.rc.Cat, d.cl)
	if err != nil || sql == "" {
		return err
	}
	row, err := d.rc.first(ctx, 1, "SELECT ("+sql+") FROM "+d.rc.tempTable("x"))
	if err != nil {
		return err
	}
	if len(row) == 1 && row[0] == int64(0) {
		return d.failure(pgerr.CheckViolation, d.rowDetail(), `new row for relation "%s" violates partition constraint`, d.cl.Name)
	}
	return nil
}

// setClass makes cl the table that the errors name, in its schema.
func (d *diagnosis) setClass(ctx context.Context, cl *catalog.Class) error {
	nsp, err := d.rc.Cat.Namespace(ctx, cl.Namespace)
	if err != nil {
		return err
	}
	if nsp == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", cl.Namespace)
	}
	d.cl, d.schema = cl, nsp.Name
	return nil
}

// diagnosis is the state of one call of diagnose: the table, and the row in temp.pqlite_x with a value for
// each of attrs (nil for a dropped column). held is what the row has reserved from the accountant.
type diagnosis struct {
	rc     *Ctx
	cl     *catalog.Class
	schema string
	attrs  []*catalog.Attribute
	self   *int64
	vals   []driver.Value
	held   int64
}

// first returns the first row of a query, or nil if it has none.
func (rc *Ctx) first(ctx context.Context, ncols int, sql string, args ...driver.Value) ([]driver.Value, error) {
	r, err := rc.Conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	row := make([]driver.Value, ncols)
	if err := r.Next(row); err != nil {
		if err == io.EOF {
			return nil, nil
		}
		return nil, err
	}
	return row, nil
}

// readRow reads the row of temp.pqlite_x and reserves what it holds.
func (d *diagnosis) readRow(ctx context.Context) error {
	cols := make([]string, len(d.attrs))
	for i, a := range d.attrs {
		cols[i] = catalog.PhysColumn(d.cl, a)
	}
	sc := d.rc.tempTable("x")
	row, err := d.rc.first(ctx, len(cols), "SELECT "+strings.Join(cols, ", ")+" FROM "+sc)
	if err != nil {
		return err
	}
	if row == nil {
		return pgerr.New(pgerr.InternalError, "the replay has no row in %s", sc)
	}
	n := size(row)
	if err := d.rc.reserve(n); err != nil {
		return err
	}
	d.held = n
	d.vals = row
	return nil
}

// route is ExecFindPartition (execPartition.c:268) for the row in temp.pqlite_x of the partitioned table d.cl: the
// partition that takes it, the default one when no other does, and so on down the partitioned tables among them to the
// table that holds the row. A row that no partition of a level takes is 23514 with the key of the row at that level
// (ExecPartitionCheck's no-partition branch, execPartition.c:392-408), which names the partitioned table of the level.
func (d *diagnosis) route(ctx context.Context) (*catalog.Class, error) {
	cur := d.cl
	for cur.Kind == 'p' {
		parts, err := d.rc.Cat.PartitionsOf(ctx, cur.OID)
		if err != nil {
			return nil, err
		}
		var dflt, found *catalog.Class
		for _, p := range parts {
			spec, err := analyze.PartitionBound(p)
			if err != nil {
				return nil, err
			}
			if spec.IsDefault {
				dflt = p
				continue
			}
			qual, err := analyze.PartitionQual(ctx, d.rc.Cat, p)
			if err != nil {
				return nil, err
			}
			sql, err := rewrite.RelExprSQL(ctx, d.rc.Cat, p, qual)
			if err != nil {
				return nil, err
			}
			row, err := d.rc.first(ctx, 1, "SELECT ("+sql+") FROM "+d.rc.tempTable("x"))
			if err != nil {
				return nil, err
			}
			if len(row) == 1 && row[0] == int64(1) {
				found = p
				break
			}
		}
		if found == nil {
			found = dflt
		}
		if found == nil {
			return nil, d.noPartition(ctx, cur)
		}
		cur = found
	}
	return cur, nil
}

// noPartition is the error of a row that no partition of the partitioned table cl takes.
func (d *diagnosis) noPartition(ctx context.Context, cl *catalog.Class) error {
	pt, err := d.rc.Cat.PartitionedTable(ctx, cl.OID)
	if err != nil {
		return err
	}
	if err := d.setClass(ctx, cl); err != nil {
		return err
	}
	var names []string
	var attrs []*catalog.Attribute
	var vals []driver.Value
	for _, n := range pt.Attrs {
		for i, a := range d.attrs {
			if a.Num == n {
				names, attrs, vals = append(names, a.Name), append(attrs, a), append(vals, d.vals[i])
			}
		}
	}
	return d.failure(pgerr.CheckViolation, "Partition key of the failing row contains ("+strings.Join(names, ", ")+") = "+rowDescription(d.rc.Env, attrs, vals)+".",
		`no partition of relation "%s" found for row`, cl.Name)
}

// failure is the error of a violated constraint of the row: code, message, and DETAIL as given.
func (d *diagnosis) failure(code, detail string, format string, args ...any) *pgerr.Error {
	pe := pgerr.New(code, format, args...)
	pe.Detail = detail
	pe.Schema, pe.Table = d.schema, d.cl.Name
	return pe
}

// rowDetail is the DETAIL of a row that breaks a NOT NULL or CHECK constraint.
func (d *diagnosis) rowDetail() string {
	return "Failing row contains " + rowDescription(d.rc.Env, d.attrs, d.vals) + "."
}

// notNull is the NOT NULL test of ExecConstraints (execMain.c:2019-2027), by attnum, and
// ReportNotNullViolationError (execMain.c:2179-2236). The row is tested with the columns of the table that holds it, a partition,
// whose NOT NULL need not be that of the root; the message shows the row as the root has it.
func (d *diagnosis) notNull(ctx context.Context) error {
	own := d.attrs
	if d.cl.IsPartition {
		var err error
		if own, err = d.rc.Cat.Attributes(ctx, d.cl.OID); err != nil {
			return err
		}
	}
	for i, a := range d.attrs {
		if j := slices.IndexFunc(own, func(o *catalog.Attribute) bool { return o.Num == a.Num }); j >= 0 {
			a = own[j]
		}
		if !a.IsDropped && a.NotNull && d.vals[i] == nil {
			pe := d.failure(pgerr.NotNullViolation, d.rowDetail(), `null value in column "%s" of relation "%s" violates not-null constraint`, a.Name, d.cl.Name)
			pe.Column = a.Name
			return pe
		}
	}
	return nil
}

// check is ExecRelCheck (execMain.c:1798-1866): the enforced CHECK constraints in the order of their names
// (CheckConstraintCmp, relcache.c:4764), of which one that gives false fails and one that gives NULL passes;
// the error is that of ExecConstraints (execMain.c:2092-2097).
func (d *diagnosis) check(ctx context.Context) error {
	cons, err := d.rc.Cat.ConstraintsOf(ctx, d.cl.OID)
	if err != nil {
		return err
	}
	cons = slices.DeleteFunc(slices.Clone(cons), func(c *catalog.Constraint) bool { return c.Type != 'c' || !c.Enforced })
	slices.SortFunc(cons, func(a, b *catalog.Constraint) int { return cmp.Compare(a.Name, b.Name) })
	for _, c := range cons {
		n, err := analyze.UnmarshalNode(c.Bin)
		if err != nil {
			return err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", c.OID, n)
		}
		sql, err := rewrite.RelExprSQL(ctx, d.rc.Cat, d.cl, e)
		if err != nil {
			return err
		}
		row, err := d.rc.first(ctx, 1, "SELECT ("+sql+") FROM "+d.rc.tempTable("x"))
		if err != nil {
			return err
		}
		if len(row) == 1 && row[0] == int64(0) {
			pe := d.failure(pgerr.CheckViolation, d.rowDetail(), `new row for relation "%s" violates check constraint "%s"`, d.cl.Name, c.Name)
			pe.Constraint = c.Name
			return pe
		}
	}
	return nil
}

// unique tests the unique indexes of the table: the immediate ones first and the deferrable ones after them,
// whose conflict PostgreSQL does not raise at the insert but rechecks at the end of the statement
// (UNIQUE_CHECK_PARTIAL, execIndexing.c:434-438, 503), each group in OID order (RelationGetIndexList, relcache.c:4988). A key with a NULL
// conflicts with nothing, unless the index is NULLS NOT DISTINCT, and a row that a partial index does not hold
// is not in it. The error is that of nbtinsert.c:668-670 with the key as BuildIndexValueDescription writes it
// (genam.c:178-272), which names the index and not SQLite's second index i<oid>n of a NULLS NOT DISTINCT one.
func (d *diagnosis) unique(ctx context.Context, exclude map[uint32]bool) error {
	tree := d.cl.OID
	if d.cl.IsPartition {
		tree = d.cl.TreeRoot() // a partition has no unique index of its own (D7, D8): the root's tests it
	}
	ixs, err := d.rc.Cat.IndexesOf(ctx, tree)
	if err != nil {
		return err
	}
	ixs = slices.DeleteFunc(slices.Clone(ixs), func(x *catalog.Index) bool { return !x.Unique || exclude[x.IndexRelID] })
	slices.SortFunc(ixs, func(a, b *catalog.Index) int {
		if a.Immediate != b.Immediate {
			if a.Immediate {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.IndexRelID, b.IndexRelID)
	})
	for _, ix := range ixs {
		if err := d.uniqueIndex(ctx, ix); err != nil {
			return err
		}
	}
	return nil
}

// uniqueIndex is the test of one unique index. A key is read from the row only once the partial index's
// predicate is true for it, and the probe over the table tests the key only of rows that the predicate holds,
// by a CASE that SQLite evaluates in order; a key expression may fail on a row that the index does not hold.
func (d *diagnosis) uniqueIndex(ctx context.Context, ix *catalog.Index) error {
	keys, pred, err := ddl.PhysIndexKeys(ctx, d.rc.Cat, ix, d.cl)
	if err != nil {
		return err
	}
	names, err := ddl.IndexColumnsDef(ctx, d.rc.Cat, ix, d.rc.Env, d.rc.Path)
	if err != nil {
		return err
	}
	sc := d.rc.tempTable("x")
	pred = strings.TrimPrefix(pred, " WHERE ")
	if pred != "" {
		in, err := d.rc.first(ctx, 1, "SELECT ("+pred+") FROM "+sc)
		if err != nil {
			return err
		}
		if in == nil || in[0] == nil || in[0] == int64(0) {
			return nil
		}
	}
	sel := make([]string, len(keys))
	for i, k := range keys {
		sel[i] = k.SQL
	}
	row, err := d.rc.first(ctx, len(sel), "SELECT "+strings.Join(sel, ", ")+" FROM "+sc)
	if err != nil || row == nil {
		return err
	}
	if !ix.NullsNotDistinct && slices.Contains(row, nil) {
		return nil
	}
	n := size(row)
	if err := d.rc.reserve(n); err != nil {
		return err
	}
	defer d.rc.release(n)
	// The probe finds a row of the table that has the key; of a NULL key, only NULLS NOT DISTINCT gets here.
	var terms []string
	args := slices.Clone(row)
	for _, k := range keys {
		lhs := k.Cmp
		if k.Expr {
			lhs = "(" + lhs + ")"
			if k.RTrim {
				lhs += " COLLATE RTRIM"
			}
		}
		terms = append(terms, lhs+" IS "+k.Probe)
	}
	where := strings.Join(terms, " AND ")
	if pred != "" {
		// The first term lets SQLite use the partial index; the CASE is what keeps the key off the other rows.
		where = "(" + pred + ") AND CASE WHEN (" + pred + ") THEN " + where + " END"
	}
	if d.self != nil {
		where += " AND rowid <> ?"
		args = append(args, *d.self)
	}
	hit, err := d.rc.first(ctx, 1, "SELECT 1 FROM "+catalog.PhysTable(d.cl)+" WHERE "+where+" LIMIT 1", args...)
	if err != nil || hit == nil {
		return err
	}
	icl, err := d.rc.Cat.Class(ctx, ix.IndexRelID)
	if err != nil {
		return err
	}
	iattrs, err := d.rc.Cat.Attributes(ctx, ix.IndexRelID)
	if err != nil {
		return err
	}
	if icl == nil || len(iattrs) < len(keys) {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for index %d", ix.IndexRelID)
	}
	types := make([]uint32, len(keys))
	for i := range keys {
		types[i] = iattrs[i].TypeID
	}
	pe := d.failure(pgerr.UniqueViolation, "Key "+ddl.KeyDescription(d.rc.Env, names, types, row)+" already exists.", `duplicate key value violates unique constraint "%s"`, icl.Name)
	pe.Constraint = icl.Name
	return pe
}

// RowDescription is rowDescription of a row that a trigger sees.
func RowDescription(env *pgtypes.Env, attrs []*catalog.Attribute, row []pgtypes.Datum) string {
	return rowDescription(env, attrs, values(row))
}

// rowDescription is the value of a failing row that the DETAIL shows, ExecBuildSlotValueDescription
// (execMain.c:2417-2548): "(" the values of the columns that are not dropped in their output form under env, null for
// NULL, joined by ", " and ")". A value of more than 64 bytes is cut at a character boundary and has
// "..." after it (pg_mbcliplen).
func rowDescription(env *pgtypes.Env, attrs []*catalog.Attribute, vals []driver.Value) string {
	var out []string
	for i, a := range attrs {
		if a.IsDropped {
			continue
		}
		v := ddl.KeyValue(env, a.TypeID, vals[i])
		if len(v) > maxFieldLen {
			n := maxFieldLen
			for n > 0 && !utf8.RuneStart(v[n]) {
				n--
			}
			v = v[:n] + "..."
		}
		out = append(out, v)
	}
	return "(" + strings.Join(out, ", ") + ")"
}
