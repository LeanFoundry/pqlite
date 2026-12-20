package ddl

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// PhysDDL is the CREATE TABLE statement of the SQLite table of the relation relid, as the catalog
// says it is: a function of pg_class, pg_attribute and pg_constraint alone, so that installDDL can
// rewrite it after any change. A column is c<attnum> with the storage class of its type, a
// bpchar one compared with RTRIM, a numeric one with PGNUM, and NOT NULL if attnotnull; a dropped column is its bare name. The
// constraints are the CHECKs and the FOREIGN KEYs, k<oid>, in the order of their OIDs. A default is
// not in it: the session fills it in, as PostgreSQL's executor does. A partitioned table has the table of all its
// partitions (Part P), with a CHECK, p<oid>, that a row has a partition to go to, unless a default partition takes any,
// and the constraints that its partitions have of their own, each guarded by the rows that the partition takes
// (guardedDDL). For a partition it is the statement of the root of its tree.
func PhysDDL(ctx context.Context, cat *catalog.Snapshot, relid uint32) (string, error) {
	cl, err := cat.Class(ctx, relid)
	if err != nil {
		return "", err
	}
	if cl == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	if cl.IsPartition {
		// A partition has the table of its root: that is what a change of the partition installs.
		relid = cl.TreeRoot()
		if cl, err = cat.Class(ctx, relid); err != nil {
			return "", err
		}
		if cl == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
		}
	}
	attrs, err := cat.Attributes(ctx, relid)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("CREATE TABLE " + catalog.PhysTable(cl) + " (")
	for i, a := range attrs {
		if i > 0 {
			b.WriteString(", ")
		}
		def, err := physColumnDef(ctx, cat, cl, a)
		if err != nil {
			return "", err
		}
		b.WriteString(def)
		if a.NotNull && !a.IsDropped {
			b.WriteString(" NOT NULL")
		}
	}
	cons, err := cat.ConstraintsOf(ctx, relid)
	if err != nil {
		return "", err
	}
	slices.SortFunc(cons, func(a, b *catalog.Constraint) int { return int(a.OID) - int(b.OID) })
	for _, c := range cons {
		if !c.Enforced {
			continue
		}
		switch c.Type {
		case 'c':
			n, err := analyze.UnmarshalNode(c.Bin)
			if err != nil {
				return "", err
			}
			e, ok := n.(analyze.Expr)
			if !ok {
				return "", pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", c.OID, n)
			}
			sql, err := rewrite.RelExprSQL(ctx, cat, cl, e)
			if err != nil {
				return "", err
			}
			b.WriteString(", CONSTRAINT k" + strconv.FormatUint(uint64(c.OID), 10) + " CHECK (" + pinCalls(sql) + ")")
		case 'f':
			fk, err := foreignKeyDDL(ctx, cat, cl, attrs, c)
			if err != nil {
				return "", err
			}
			b.WriteString(", " + fk)
		}
	}
	if cl.Kind == 'p' {
		if err := guardedDDL(ctx, cat, cl, &b); err != nil {
			return "", err
		}
		sql, ok, err := routingCheck(ctx, cat, cl)
		if err != nil {
			return "", err
		}
		if ok {
			b.WriteString(", CONSTRAINT p" + strconv.FormatUint(uint64(cl.OID), 10) + " CHECK (" + sql + ")")
		}
	}
	b.WriteString(")")
	return b.String(), nil
}

// guardedDDL writes the constraints that the partitions below the root of a tree have of their own: a CHECK or a NOT NULL
// of a partition that no table above it gives it (coninhcount 0), which holds for the rows that the partition takes and
// for no others, CHECK (CASE WHEN <what the partition takes> THEN <the condition> ELSE 1 END), k<oid> as the constraint is
// of the partition. What a partition inherits is in the constraints of the root already, or in those of the partition above
// it, unless the constraint above is NOT ENFORCED and merged with an enforced one of the partition, which then is written too.
func guardedDDL(ctx context.Context, cat *catalog.Snapshot, root *catalog.Class, b *strings.Builder) error {
	type guard struct {
		con  *catalog.Constraint
		part *catalog.Class
	}
	var guards []guard
	var walk func(cl *catalog.Class) error
	walk = func(cl *catalog.Class) error {
		parts, err := cat.PartitionsOf(ctx, cl.OID)
		if err != nil {
			return err
		}
		above, err := cat.ConstraintsOf(ctx, cl.OID)
		if err != nil {
			return err
		}
		for _, p := range parts {
			cons, err := cat.ConstraintsOf(ctx, p.OID)
			if err != nil {
				return err
			}
			for _, c := range cons {
				if c.Enforced && (c.Type == 'c' || c.Type == 'n') && (c.InhCount == 0 || !enforcedAbove(above, c)) {
					guards = append(guards, guard{c, p})
				}
			}
			if p.Kind == 'p' {
				if err := walk(p); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return err
	}
	slices.SortFunc(guards, func(a, b guard) int { return int(a.con.OID) - int(b.con.OID) })
	for _, g := range guards {
		var cond string
		if g.con.Type == 'n' {
			cond = "c" + strconv.Itoa(int(g.con.Key[0])) + " IS NOT NULL"
		} else {
			n, err := analyze.UnmarshalNode(g.con.Bin)
			if err != nil {
				return err
			}
			e, ok := n.(analyze.Expr)
			if !ok {
				return pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", g.con.OID, n)
			}
			if cond, err = rewrite.RelExprSQL(ctx, cat, root, e); err != nil {
				return err
			}
			cond = pinCalls(cond)
		}
		qual, err := analyze.PartitionQual(ctx, cat, g.part)
		if err != nil {
			return err
		}
		if qual != nil {
			when, err := rewrite.RelExprSQL(ctx, cat, root, qual)
			if err != nil {
				return err
			}
			cond = "CASE WHEN " + when + " THEN " + cond + " ELSE 1 END"
		}
		b.WriteString(", CONSTRAINT k" + strconv.FormatUint(uint64(g.con.OID), 10) + " CHECK (" + cond + ")")
	}
	return nil
}

// enforcedAbove reports whether the table above a partition enforces its inherited constraint c: a NOT NULL always does, a CHECK
// when the constraint of that name above is enforced, which is written for the root and guarded for a partition.
func enforcedAbove(above []*catalog.Constraint, c *catalog.Constraint) bool {
	if c.Type == 'n' {
		return true
	}
	return slices.ContainsFunc(above, func(a *catalog.Constraint) bool { return a.Type == 'c' && a.Name == c.Name && a.Enforced })
}

// physColumnDef is the declaration of the SQLite column of a, up to its constraints: c<attnum> with
// the storage class of its type, COLLATE RTRIM for a bpchar one and COLLATE PGNUM for a numeric one, which makes SQLite's own
// comparisons of the column, those of a foreign key among them, follow the value and not the text; then GENERATED ALWAYS AS (...) STORED
// for a stored generated column; or the bare name of a dropped column.
func physColumnDef(ctx context.Context, cat *catalog.Snapshot, cl *catalog.Class, a *catalog.Attribute) (string, error) {
	def := catalog.PhysColumn(cl, a)
	if a.IsDropped {
		return def, nil
	}
	t, ok, err := cat.Codec(ctx, a.TypeID)
	if err != nil {
		return "", err
	}
	if ok {
		if s := t.Storage(); s != "" {
			def += " " + s
		}
		if t.Compare() == pgtypes.NativeRTrim {
			def += " COLLATE RTRIM"
		}
		if pgtypes.BaseOID(t) == pgoid.NUMERICOID {
			def += " COLLATE PGNUM"
		}
	} else if rowType, err := isRowType(ctx, cat, a.TypeID); err != nil || !rowType {
		if err == nil {
			err = unsupportedType(ctx, cat, a.TypeID)
		}
		return "", err
	}
	if a.Generated == 's' {
		ad, err := cat.AttrDef(ctx, cl.OID, a.Num)
		if err != nil {
			return "", err
		}
		if ad == nil {
			return "", pgerr.New(pgerr.InternalError, "no generation expression for attribute %d of relation %d", a.Num, cl.OID)
		}
		n, err := analyze.UnmarshalNode(ad.Bin)
		if err != nil {
			return "", err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return "", pgerr.New(pgerr.InternalError, "adbin of attribute %d of relation %d is a %T", a.Num, cl.OID, n)
		}
		if e, err = plannedForSQLite(ctx, cat, e); err != nil {
			return "", err
		}
		sql, err := rewrite.RelExprSQL(ctx, cat, cl, e)
		if err != nil {
			return "", err
		}
		def += " GENERATED ALWAYS AS (" + pinCalls(sql) + ") STORED"
	}
	return def, nil
}

// pinCalls is the SQL sql with each call of pgi that it holds a call of pgg, which runs under the settings of a new
// session while a capture records (sqlitex.Conn.Pinned): a changeset has no generated column, so another node computes
// it again, and the value has to be one that no setting of the writing session changes. A literal and a quoted name are
// left as they are.
func pinCalls(sql string) string {
	var b strings.Builder
	for i := 0; i < len(sql); {
		switch c := sql[i]; {
		case c == '\'' || c == '"':
			j := i + 1
			for j < len(sql) && (sql[j] != c || j+1 < len(sql) && sql[j+1] == c) {
				if sql[j] == c {
					j++ // a doubled quote
				}
				j++
			}
			j = min(j+1, len(sql))
			b.WriteString(sql[i:j])
			i = j
		case strings.HasPrefix(sql[i:], "pgi(") && (i == 0 || !isIdentByte(sql[i-1])):
			b.WriteString("pgg(")
			i += len("pgi(")
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// plannedForSQLite is e planned (Analyzer.Planned) if it is not immutable. SQLite takes only a deterministic function in
// a generated column, an index expression or an index predicate, which a stable one that PostgreSQL inlines, as
// textanycat, is not. An immutable expression stays as it is stored, which is the text of the SQLite index that has it.
func plannedForSQLite(ctx context.Context, cat *catalog.Snapshot, e analyze.Expr) (analyze.Expr, error) {
	if analyze.Volatility(e) == 'i' {
		return e, nil
	}
	path, err := cat.ResolveSearchPath(ctx, []string{"public"}, "", 0)
	if err != nil {
		return nil, err
	}
	return (&analyze.Analyzer{Cat: cat, Path: path}).Planned(ctx, e)
}

// ScratchDDL is the CREATE TEMP TABLE statement of a scratch table called name that holds one row of the
// relation relid: the columns of PhysDDL without NOT NULL, CHECK and FOREIGN KEY, so that a row that
// breaks them can be held and diagnosed (WP2.6 Part E).
func ScratchDDL(ctx context.Context, cat *catalog.Snapshot, relid uint32, name string) (string, error) {
	cl, err := cat.Class(ctx, relid)
	if err != nil {
		return "", err
	}
	if cl == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	attrs, err := cat.Attributes(ctx, relid)
	if err != nil {
		return "", err
	}
	defs := make([]string, len(attrs))
	for i, a := range attrs {
		if defs[i], err = physColumnDef(ctx, cat, cl, a); err != nil {
			return "", err
		}
	}
	return "CREATE TEMP TABLE " + name + " (" + strings.Join(defs, ", ") + ")", nil
}

// ScratchIndexDDL is the CREATE INDEX statements for the scratch table name (made by ScratchDDL and filled) of the relation relid: the
// SQLite indexes of the table (PhysIndexDDL), not unique, over the table that name is, in the temp schema, for a copy that a lookup
// by a key searches. The caller makes them after it has filled the copy.
func ScratchIndexDDL(ctx context.Context, cat *catalog.Snapshot, relid uint32, name string) ([]string, error) {
	cl, err := cat.Class(ctx, relid)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	ixs, err := cat.IndexesOf(ctx, relid)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ix := range ixs {
		stmts, err := PhysIndexDDL(ctx, cat, ix.IndexRelID)
		if err != nil {
			return nil, err
		}
		for _, st := range stmts {
			// CREATE [UNIQUE] INDEX <name> ON <table> (<terms>)<predicate>
			st = strings.Replace(st, "CREATE UNIQUE INDEX ", "CREATE INDEX ", 1)
			on := " ON " + catalog.PhysTable(cl) + " ("
			i := strings.Index(st, on)
			if !strings.HasPrefix(st, "CREATE INDEX ") || i < 0 {
				return nil, pgerr.New(pgerr.InternalError, "index statement %q has an unexpected form", st)
			}
			out = append(out, "CREATE INDEX temp."+name+"_"+st[len("CREATE INDEX "):i]+" ON "+name+" ("+st[i+len(on):])
		}
	}
	return out, nil
}

// isRowType reports whether the type oid is the row type of a table. A column of one is declared and
// holds NULL, but has no codec for a value yet, so its SQLite column has no type.
func isRowType(ctx context.Context, cat *catalog.Snapshot, oid uint32) (bool, error) {
	t, err := cat.Type(ctx, oid)
	if err != nil || t == nil {
		return false, err
	}
	return t.Typtype == 'c', nil
}

// unsupportedType is the 0A000 for a column of a type that pqlite has no codec for.
func unsupportedType(ctx context.Context, cat *catalog.Snapshot, oid uint32) error {
	t, err := cat.Type(ctx, oid)
	if err != nil {
		return err
	}
	if t == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	return unsupportedTypeErr(ctx, cat, t)
}

// unsupportedTypeErr is the 0A000 for the type t, which an array of a domain is named by as format_type writes it, posint[], and not
// by the name of its type, _posint.
func unsupportedTypeErr(ctx context.Context, cat interface {
	Type(context.Context, uint32) (*catalog.Type, error)
}, t *catalog.Type) error {
	name := t.Name
	if t.Category == 'A' && t.Elem != 0 {
		el, err := cat.Type(ctx, t.Elem)
		if err != nil {
			return err
		}
		if el != nil && el.Typtype == 'd' {
			name = el.Name + "[]"
		}
	}
	return pgerr.Unsupported("type %s", name)
}

// foreignKeyDDL is the FOREIGN KEY clause of the foreign key constraint c of the table cl, which
// has the columns attrs. SQLite enforces it at the end of the statement, immediately or, for a
// DEFERRABLE INITIALLY DEFERRED one, at COMMIT, as PostgreSQL's RI triggers do.
func foreignKeyDDL(ctx context.Context, cat *catalog.Snapshot, cl *catalog.Class, attrs []*catalog.Attribute, c *catalog.Constraint) (string, error) {
	parent, pattrs := cl, attrs
	if c.FRelID != cl.OID {
		var err error
		if parent, err = cat.Class(ctx, c.FRelID); err != nil {
			return "", err
		}
		if parent == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", c.FRelID)
		}
		if pattrs, err = cat.Attributes(ctx, c.FRelID); err != nil {
			return "", err
		}
	}
	cols := func(rel *catalog.Class, as []*catalog.Attribute, nums []int16) (string, error) {
		names := make([]string, len(nums))
		for i, n := range nums {
			j := slices.IndexFunc(as, func(a *catalog.Attribute) bool { return a.Num == n })
			if j < 0 {
				return "", pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", n, rel.OID)
			}
			names[i] = catalog.PhysColumn(rel, as[j])
		}
		return strings.Join(names, ", "), nil
	}
	fcols, err := cols(cl, attrs, c.Key)
	if err != nil {
		return "", err
	}
	pcols, err := cols(parent, pattrs, c.FKey)
	if err != nil {
		return "", err
	}
	action := func(a byte) string {
		switch a {
		case 'r':
			return "RESTRICT"
		case 'c':
			return "CASCADE"
		case 'n':
			return "SET NULL"
		}
		return "NO ACTION"
	}
	s := "CONSTRAINT k" + strconv.FormatUint(uint64(c.OID), 10) + " FOREIGN KEY (" + fcols + ") REFERENCES " + catalog.PhysTable(parent) + "(" + pcols + ")" +
		" ON UPDATE " + action(c.UpdType) + " ON DELETE " + action(c.DelType)
	switch {
	case c.Deferred:
		s += " DEFERRABLE INITIALLY DEFERRED"
	case c.Deferrable:
		s += " DEFERRABLE INITIALLY IMMEDIATE"
	}
	return s, nil
}

// physIndexName is the SQLite name of the index relation relid; the second SQLite index that a NULLS NOT DISTINCT one
// has is that with "n" added, and the parent key index of a foreign key that a numeric one has is that with "f".
func physIndexName(relid uint32) string { return "i" + strconv.FormatUint(uint64(relid), 10) }

// PhysKey is a key of a SQLite index: its column or expression SQL, with whether it is an expression, whether its
// type is compared with RTRIM, whether it is DESC, and whether its type is numeric, which gives a column the PGNUM
// collation that a parent key index relies on (parentKeyTerms); it is also true for a numeric expression. Cmp is the term that SQLite indexes: SQL, or its sort key if the
// type has one (rewrite.KeySQL); Probe is the text that gives a value bound to ? in that form, to compare with Cmp.
type PhysKey struct {
	SQL   string
	Cmp   string
	Probe string
	Expr  bool
	RTrim bool
	Desc  bool
	PGNum bool
}

// indexable is whether SQLite can compare the values of t as PostgreSQL does in an index: natively, with RTRIM, or by
// a sort key (rewrite.KeySQL). An array has a sort key but is not indexed: its key can be long and fail with 54000.
func indexable(t pgtypes.Type) bool {
	_, keyed := rewrite.KeySQL(pgtypes.BaseOID(t), "")
	return keyed && !pgtypes.IsArray(t.OID()) || t.Compare() == pgtypes.Native || t.Compare() == pgtypes.NativeRTrim
}

// inlineUserFuncs is what RelationGetIndexPredicate does with the predicate of an index before it is used
// (eval_const_expressions, which inlines a simple SQL function): SQLite evaluates the predicate itself and cannot call
// a function that is defined in SQL, so an expression that calls one is folded, which inlines it. Any other expression
// stays as it is stored, because the predicate of an index that SQLite already has must keep its text for ON CONFLICT.
func inlineUserFuncs(ctx context.Context, cat *catalog.Snapshot, e analyze.Expr) (analyze.Expr, error) {
	user := false
	analyze.Walk(e, func(n analyze.Expr) bool {
		if f, ok := n.(*analyze.FuncExpr); ok && f.FuncID >= 16384 { // FirstNormalObjectId: the built-in functions run in Go
			user = true
		}
		return !user
	})
	if !user {
		return e, nil
	}
	path, err := cat.ResolveSearchPath(ctx, []string{"public"}, "", 0)
	if err != nil {
		return nil, err
	}
	env := pgtypes.DefaultEnv()
	env.Enums = snapEnums{ctx, cat}
	return (&analyze.Analyzer{Cat: cat, Path: path, Env: env}).Fold(ctx, e)
}

// snapEnums gives the codecs of enum types the labels from a catalog snapshot (the session's enumSource, for a snapshot
// alone).
type snapEnums struct {
	ctx context.Context
	cat *catalog.Snapshot
}

func (s snapEnums) Enum(oid uint32) (*pgtypes.EnumSet, error) { return s.cat.Enum(s.ctx, oid) }

func (s snapEnums) Codec(oid uint32) (pgtypes.Type, bool, error) { return s.cat.Codec(s.ctx, oid) }

func (s snapEnums) TypeName(oid uint32) string {
	if t, err := s.cat.Type(s.ctx, oid); err == nil && t != nil {
		return t.Name
	}
	return ""
}

// PhysIndexKeys is the keys of the index ix of the table tbl as SQLite has them, and its predicate as
// " WHERE ..." or "".
func PhysIndexKeys(ctx context.Context, cat *catalog.Snapshot, ix *catalog.Index, tbl *catalog.Class) ([]PhysKey, string, error) {
	attrs, err := cat.Attributes(ctx, ix.RelID)
	if err != nil {
		return nil, "", err
	}
	var exprs []analyze.Expr
	if ix.Exprs != "" {
		if exprs, err = analyze.UnmarshalExprs(ix.Exprs); err != nil {
			return nil, "", err
		}
	}
	var pred string
	if ix.Pred != "" {
		n, err := analyze.UnmarshalNode(ix.Pred)
		if err != nil {
			return nil, "", err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return nil, "", pgerr.New(pgerr.InternalError, "indpred of index %d is a %T", ix.IndexRelID, n)
		}
		if e, err = inlineUserFuncs(ctx, cat, e); err != nil {
			return nil, "", err
		}
		if e, err = plannedForSQLite(ctx, cat, e); err != nil {
			return nil, "", err
		}
		if pred, err = rewrite.RelExprSQL(ctx, cat, tbl, e); err != nil {
			return nil, "", err
		}
		pred = " WHERE " + pred
	}

	// A key is its column or expression, with the RTRIM collation that its type is compared by.
	var keys []PhysKey
	next := 0
	for i := 0; i < int(ix.NKeyAtts); i++ {
		k := PhysKey{Desc: i < len(ix.Option) && ix.Option[i]&indoptDesc != 0}
		var typ uint32
		if num := ix.Key[i]; num != 0 {
			j := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num == num })
			if j < 0 {
				return nil, "", pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", num, ix.RelID)
			}
			k.SQL, typ = catalog.PhysColumn(tbl, attrs[j]), attrs[j].TypeID
		} else {
			if next >= len(exprs) {
				return nil, "", pgerr.New(pgerr.InternalError, "index %d has no expression for its column %d", ix.IndexRelID, i+1)
			}
			e := exprs[next]
			next++
			var err error
			if e, err = plannedForSQLite(ctx, cat, e); err != nil {
				return nil, "", err
			}
			if k.SQL, err = rewrite.RelExprSQL(ctx, cat, tbl, e); err != nil {
				return nil, "", err
			}
			k.Expr, typ = true, analyze.ExprType(e)
		}
		t, ok, err := cat.Codec(ctx, typ)
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return nil, "", unsupportedType(ctx, cat, typ)
		}
		typ = pgtypes.BaseOID(t)
		k.RTrim, k.PGNum = t.Compare() == pgtypes.NativeRTrim, typ == pgoid.NUMERICOID
		k.Cmp, k.Probe = k.SQL, "?"
		if c, ok := rewrite.KeySQL(typ, k.SQL); ok {
			k.Cmp = c
			k.Probe, _ = rewrite.KeySQL(typ, "?")
		}
		keys = append(keys, k)
	}
	return keys, pred, nil
}

// physTerms are the terms of the SQLite indexes over keys, without DESC: those of the index itself, and those of the
// second index i<oid>n of a NULLS NOT DISTINCT one, (key IS NULL, ifnull(key, 0)) for each key, where the second term
// is the sort key of a type that has one. An expression is given the RTRIM collation that its type is compared by,
// which a column has of its own.
func physTerms(keys []PhysKey) (index, companion []string) {
	for _, k := range keys {
		t := k.Cmp
		if k.Expr && k.RTrim {
			t += " COLLATE RTRIM"
		}
		index = append(index, t)
		isnull, v := k.SQL, "ifnull("+k.Cmp+", 0)"
		if k.Expr {
			isnull = "(" + k.SQL + ")"
		}
		if k.RTrim {
			v += " COLLATE RTRIM"
		}
		companion = append(companion, isnull+" IS NULL", v)
	}
	return index, companion
}

// parentKeyTerms are the terms of the parent key index i<oid>f of an index with the keys keys, or nil if it has none. SQLite
// needs a unique index over exactly the columns of a foreign key, with their own collations, and an index over pgi(-20, c)
// is not one, so a unique index that PostgreSQL lets a foreign key reference (not partial, not deferrable, no expression)
// and that has a numeric key also gets a plain one (KD8). The index is made for every such index, referenced or not (QK2).
func parentKeyTerms(ix *catalog.Index, keys []PhysKey) []string {
	if !ix.Unique || !ix.Immediate || ix.Pred != "" || ix.Exprs != "" {
		return nil
	}
	var terms []string
	keyed := false
	for _, k := range keys {
		terms = append(terms, k.SQL)
		keyed = keyed || k.PGNum
	}
	if !keyed {
		return nil
	}
	return terms
}

// PhysConflictTargets is what an ON CONFLICT clause that names the unique index ix of the table tbl needs: the terms
// of the conflict target of each SQLite index that ix has, the index itself, then, for a NULLS NOT DISTINCT one, i<oid>n,
// and then its parent key index i<oid>f if it has one, and the predicate as " WHERE ..." or "". SQLite matches a target with an index by its terms and predicate, so they are
// the text that PhysIndexDDL gives the index, without the ordering.
func PhysConflictTargets(ctx context.Context, cat *catalog.Snapshot, ix *catalog.Index, tbl *catalog.Class) ([][]string, string, error) {
	keys, pred, err := PhysIndexKeys(ctx, cat, ix, tbl)
	if err != nil {
		return nil, "", err
	}
	index, companion := physTerms(keys)
	targets := [][]string{index}
	if ix.NullsNotDistinct {
		targets = append(targets, companion)
	}
	if terms := parentKeyTerms(ix, keys); terms != nil {
		targets = append(targets, terms)
	}
	return targets, pred, nil
}

// PhysIndexDDL is the CREATE INDEX statements of the SQLite indexes of the index relation relid, as
// the catalog says it is, or none if its access method has no SQLite index. The first is the index
// itself, over the key columns alone (an INCLUDE column is no key), in the order of PostgreSQL's
// btree, with DESC where the column has it; NULLS FIRST or LAST is the catalog's alone. A column of a
// type that is compared with RTRIM has that collation by its own, and an expression is given it; a key of a type with a
// sort key (numeric -20, interval -21) is indexed as that, pgi(-20, key) or pgi(-21, key). A
// NULLS NOT DISTINCT unique index has a second, i<oid>n, over (key IS NULL, ifnull(key, 0)) of each
// key, which makes two rows with NULLs in the same keys equal; the first stays, as the parent key of a
// foreign key must be a plain unique index of the columns. A unique index with a numeric key that a foreign key can
// reference has a last one, i<oid>f, over the plain columns, which compare as PGNUM (parentKeyTerms).
func PhysIndexDDL(ctx context.Context, cat *catalog.Snapshot, relid uint32) ([]string, error) {
	cl, err := cat.Class(ctx, relid)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	if cl.AM != btreeAM && cl.AM != hashAM {
		return nil, nil
	}
	ix, err := cat.Index(ctx, relid)
	if err != nil {
		return nil, err
	}
	if ix == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for index %d", relid)
	}
	tbl, err := cat.Class(ctx, ix.RelID)
	if err != nil {
		return nil, err
	}
	if tbl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", ix.RelID)
	}
	if tbl.IsPartition {
		return nil, nil // a partition has the SQLite table of its root, which its indexes would index in full
	}
	keys, pred, err := PhysIndexKeys(ctx, cat, ix, tbl)
	if err != nil {
		return nil, err
	}
	index, companion := physTerms(keys)
	for i, k := range keys {
		if k.Desc {
			index[i] += " DESC"
		}
	}
	create := "CREATE INDEX "
	if ix.Unique {
		create = "CREATE UNIQUE INDEX "
	}
	stmts := []string{create + physIndexName(relid) + " ON " + catalog.PhysTable(tbl) + " (" + strings.Join(index, ", ") + ")" + pred}
	if ix.Unique && ix.NullsNotDistinct {
		stmts = append(stmts, "CREATE UNIQUE INDEX "+physIndexName(relid)+"n ON "+catalog.PhysTable(tbl)+" ("+strings.Join(companion, ", ")+")"+pred)
	}
	if terms := parentKeyTerms(ix, keys); terms != nil {
		stmts = append(stmts, "CREATE UNIQUE INDEX "+physIndexName(relid)+"f ON "+catalog.PhysTable(tbl)+" ("+strings.Join(terms, ", ")+")")
	}
	return stmts, nil
}
