package parser

import (
	"strings"
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Tests for the PostgreSQL 18 grammar pqlite added to the fork
// (greppable as "pqlite: PG18").

func pg18Stmt(t *testing.T, sql string) nodes.Node {
	t.Helper()
	list, err := Parse(sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("%s: %d statements", sql, len(list.Items))
	}
	return list.Items[0].(*nodes.RawStmt).Stmt
}

func pg18Err(t *testing.T, sql string) *ParseError {
	t.Helper()
	_, err := Parse(sql)
	pe, ok := err.(*ParseError)
	if !ok {
		t.Fatalf("%s: got %v, want *ParseError", sql, err)
	}
	return pe
}

func pg18Names(l *nodes.List) string {
	var names []string
	if l != nil {
		for _, it := range l.Items {
			names = append(names, it.(*nodes.String).Str)
		}
	}
	return strings.Join(names, ",")
}

// tableConstraint returns the single table-level constraint of a CREATE TABLE.
func tableConstraint(t *testing.T, sql string) *nodes.Constraint {
	t.Helper()
	var found []*nodes.Constraint
	for _, it := range pg18Stmt(t, sql).(*nodes.CreateStmt).TableElts.Items {
		if c, ok := it.(*nodes.Constraint); ok {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: want one table constraint, got %d", sql, len(found))
	}
	return found[0]
}

// columnConstraints returns the constraints of the first column of a CREATE TABLE.
func columnConstraints(t *testing.T, sql string) []*nodes.Constraint {
	t.Helper()
	col := pg18Stmt(t, sql).(*nodes.CreateStmt).TableElts.Items[0].(*nodes.ColumnDef)
	var out []*nodes.Constraint
	if col.Constraints != nil {
		for _, it := range col.Constraints.Items {
			out = append(out, it.(*nodes.Constraint))
		}
	}
	return out
}

// alterCmd returns the Def of the single command of an ALTER TABLE.
func alterCmd(t *testing.T, sql string) *nodes.AlterTableCmd {
	t.Helper()
	cmds := pg18Stmt(t, sql).(*nodes.AlterTableStmt).Cmds
	if len(cmds.Items) != 1 {
		t.Fatalf("%s: want one command, got %d", sql, len(cmds.Items))
	}
	return cmds.Items[0].(*nodes.AlterTableCmd)
}

// pqlite: PG18 WITHOUT OVERLAPS
func TestPG18WithoutOverlaps(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		typ  nodes.ConstrType
		keys string
	}{
		{"CREATE TABLE t (id int, v daterange, PRIMARY KEY (id, v WITHOUT OVERLAPS))", nodes.CONSTR_PRIMARY, "id,v"},
		{"CREATE TABLE t (id int, v daterange, CONSTRAINT u UNIQUE (id, v WITHOUT OVERLAPS) INCLUDE (id))", nodes.CONSTR_UNIQUE, "id,v"},
		{"CREATE TABLE t (id int, v daterange, UNIQUE NULLS NOT DISTINCT (v WITHOUT OVERLAPS) DEFERRABLE)", nodes.CONSTR_UNIQUE, "v"},
		{"ALTER TABLE t ADD PRIMARY KEY (id, v WITHOUT OVERLAPS)", nodes.CONSTR_PRIMARY, "id,v"},
	} {
		var c *nodes.Constraint
		if strings.HasPrefix(tc.sql, "ALTER") {
			c = alterCmd(t, tc.sql).Def.(*nodes.Constraint)
		} else {
			c = tableConstraint(t, tc.sql)
		}
		if c.Contype != tc.typ || !c.WithoutOverlaps || pg18Names(c.Keys) != tc.keys {
			t.Errorf("%s: got type %v overlaps %v keys %q", tc.sql, c.Contype, c.WithoutOverlaps, pg18Names(c.Keys))
		}
	}
	if c := tableConstraint(t, "CREATE TABLE t (a int, PRIMARY KEY (a))"); c.WithoutOverlaps {
		t.Error("plain key reports WITHOUT OVERLAPS")
	}
	for _, sql := range []string{
		"CREATE TABLE t (a int, PRIMARY KEY (a WITHOUT))",
		"CREATE TABLE t (a int, PRIMARY KEY (a WITHOUT OVERLAPS, b))",
	} {
		pg18Err(t, sql)
	}
}

// pqlite: PG18 PERIOD
func TestPG18ForeignKeyPeriod(t *testing.T) {
	for _, tc := range []struct {
		sql          string
		fk, pk       string
		fkPer, pkPer bool
	}{
		{"CREATE TABLE t (id int, v daterange, FOREIGN KEY (id, PERIOD v) REFERENCES p (id, PERIOD v))", "id,v", "id,v", true, true},
		{"CREATE TABLE t (id int, v daterange, FOREIGN KEY (id, PERIOD v) REFERENCES p)", "id,v", "", true, false},
		{"CREATE TABLE t (id int, v daterange, FOREIGN KEY (id) REFERENCES p (id, PERIOD v))", "id", "id,v", false, true},
		// PERIOD is an unreserved keyword: a column may be named so.
		{"CREATE TABLE t (a int, period int, FOREIGN KEY (a, period) REFERENCES p (a, period))", "a,period", "a,period", false, false},
		{"CREATE TABLE t (a int, period int, FOREIGN KEY (a, period period) REFERENCES p (a, period period))", "a,period", "a,period", true, true},
	} {
		c := tableConstraint(t, tc.sql)
		if pg18Names(c.FkAttrs) != tc.fk || pg18Names(c.PkAttrs) != tc.pk || c.FkWithPeriod != tc.fkPer || c.PkWithPeriod != tc.pkPer {
			t.Errorf("%s: got fk %q/%v pk %q/%v", tc.sql, pg18Names(c.FkAttrs), c.FkWithPeriod, pg18Names(c.PkAttrs), c.PkWithPeriod)
		}
	}
	c := alterCmd(t, "ALTER TABLE t ADD CONSTRAINT fk FOREIGN KEY (id, PERIOD v) REFERENCES p (id, PERIOD v) NOT ENFORCED").Def.(*nodes.Constraint)
	if !c.FkWithPeriod || !c.PkWithPeriod || c.IsEnforced {
		t.Errorf("ALTER TABLE ADD FOREIGN KEY with PERIOD: %+v", c)
	}
	pg18Err(t, "CREATE TABLE t (a int, FOREIGN KEY (PERIOD v) REFERENCES p)")
}

// pqlite: PG18 VIRTUAL generated columns
func TestPG18GeneratedKind(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		kind byte
	}{
		{"CREATE TABLE t (a int GENERATED ALWAYS AS (1) VIRTUAL)", 'v'},
		{"CREATE TABLE t (a int GENERATED ALWAYS AS (1) STORED)", 's'},
		{"CREATE TABLE t (a int GENERATED ALWAYS AS (1))", 'v'},
		{"CREATE TABLE t (a int GENERATED ALWAYS AS (a * 2) VIRTUAL NOT NULL)", 'v'},
	} {
		col := pg18Stmt(t, tc.sql).(*nodes.CreateStmt).TableElts.Items[0].(*nodes.ColumnDef)
		var got byte
		for _, it := range col.Constraints.Items {
			if c := it.(*nodes.Constraint); c.Contype == nodes.CONSTR_GENERATED {
				got = c.GeneratedKind
			}
		}
		if got != tc.kind {
			t.Errorf("%s: GeneratedKind %q, want %q", tc.sql, got, tc.kind)
		}
	}
	add := alterCmd(t, "ALTER TABLE t ADD COLUMN c int GENERATED ALWAYS AS (a * 2) VIRTUAL").Def.(*nodes.ColumnDef)
	if c := add.Constraints.Items[0].(*nodes.Constraint); c.GeneratedKind != 'v' {
		t.Errorf("ALTER TABLE ADD COLUMN: GeneratedKind %q", c.GeneratedKind)
	}
	// virtual is an unreserved keyword.
	pg18Stmt(t, "CREATE TABLE virtual (virtual int, enforced int, period int, objects int)")
	pg18Stmt(t, "SELECT virtual, enforced, period, objects FROM virtual")
}

// pqlite: PG18 NOT ENFORCED
func TestPG18Enforced(t *testing.T) {
	// A column's ENFORCED and NOT ENFORCED are constraint attributes in the list, as in gram.y.
	cs := columnConstraints(t, "CREATE TABLE t (a int CHECK (a > 0) NOT ENFORCED UNIQUE ENFORCED)")
	var types []nodes.ConstrType
	for _, c := range cs {
		types = append(types, c.Contype)
	}
	want := []nodes.ConstrType{nodes.CONSTR_CHECK, nodes.CONSTR_ATTR_NOT_ENFORCED, nodes.CONSTR_UNIQUE, nodes.CONSTR_ATTR_ENFORCED}
	if len(types) != len(want) {
		t.Fatalf("column constraints %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("column constraints %v, want %v", types, want)
		}
	}

	// After a column's REFERENCES they are attributes of their own, too.
	cs = columnConstraints(t, "CREATE TABLE t (a int REFERENCES p ON UPDATE CASCADE NOT ENFORCED ENFORCED)")
	if len(cs) != 3 || cs[0].Contype != nodes.CONSTR_FOREIGN || !cs[0].IsEnforced ||
		cs[1].Contype != nodes.CONSTR_ATTR_NOT_ENFORCED || cs[2].Contype != nodes.CONSTR_ATTR_ENFORCED {
		t.Errorf("column REFERENCES NOT ENFORCED ENFORCED: %+v", cs)
	}

	for _, tc := range []struct {
		sql      string
		enforced bool
		skip     bool
	}{
		{"CREATE TABLE t (a int, CHECK (a > 0) NOT ENFORCED)", false, true},
		{"CREATE TABLE t (a int, CHECK (a > 0) ENFORCED)", true, false},
		{"CREATE TABLE t (a int, CHECK (a > 0))", true, false},
		{"CREATE TABLE t (a int, FOREIGN KEY (a) REFERENCES p NOT ENFORCED)", false, true},
		{"CREATE TABLE t (a int, FOREIGN KEY (a) REFERENCES p NOT VALID NOT ENFORCED)", false, true},
		{"CREATE TABLE t (a int, FOREIGN KEY (a) REFERENCES p ENFORCED)", true, false},
	} {
		c := tableConstraint(t, tc.sql)
		if c.IsEnforced != tc.enforced || c.SkipValidation != tc.skip || c.InitiallyValid == tc.skip {
			t.Errorf("%s: enforced %v skip %v valid %v", tc.sql, c.IsEnforced, c.SkipValidation, c.InitiallyValid)
		}
	}

	for _, tc := range []struct {
		sql, msg string
		pos      int
	}{
		{"CREATE TABLE t (a int, UNIQUE (a) NOT ENFORCED)", "UNIQUE constraints cannot be marked NOT ENFORCED", 34},
		{"CREATE TABLE t (a int, PRIMARY KEY (a) ENFORCED)", "PRIMARY KEY constraints cannot be marked ENFORCED", 39},
		{"CREATE TABLE t (a int, NOT NULL a NOT ENFORCED)", "NOT NULL constraints cannot be marked NOT ENFORCED", 34},
		{"CREATE TABLE t (a int, CHECK (a > 0) ENFORCED NOT ENFORCED)", "conflicting constraint properties", 46},
		{"ALTER DOMAIN d ADD CONSTRAINT c CHECK (VALUE > 0) ENFORCED", "CHECK constraints cannot be marked ENFORCED", 50},
		{"ALTER DOMAIN d ADD CONSTRAINT c CHECK (VALUE > 0) NOT ENFORCED", "CHECK constraints cannot be marked NOT ENFORCED", 50},
	} {
		if pe := pg18Err(t, tc.sql); pe.Message != tc.msg || pe.Position != tc.pos {
			t.Errorf("%s: got %q at %d, want %q at %d", tc.sql, pe.Message, pe.Position, tc.msg, tc.pos)
		}
	}
	pg18Stmt(t, "CREATE DOMAIN d AS int CONSTRAINT c CHECK (VALUE > 0) NOT ENFORCED")
}

// pqlite: PG18 named NOT NULL constraints and NO INHERIT
func TestPG18NotNull(t *testing.T) {
	cs := columnConstraints(t, "CREATE TABLE t (a int NOT NULL NO INHERIT)")
	if len(cs) != 1 || cs[0].Contype != nodes.CONSTR_NOTNULL || !cs[0].IsNoInherit || !cs[0].IsEnforced {
		t.Errorf("column NOT NULL NO INHERIT: %+v", cs)
	}
	cs = columnConstraints(t, "CREATE TABLE t (a int CONSTRAINT foo NOT NULL NO INHERIT PRIMARY KEY)")
	if len(cs) != 2 || cs[0].Conname != "foo" || !cs[0].IsNoInherit || cs[1].Contype != nodes.CONSTR_PRIMARY {
		t.Errorf("named column NOT NULL NO INHERIT: %+v", cs)
	}
	cs = columnConstraints(t, "CREATE TABLE t (a int NOT NULL NOT DEFERRABLE)")
	if len(cs) != 2 || cs[1].Contype != nodes.CONSTR_ATTR_NOT_DEFERRABLE {
		t.Errorf("NOT NULL NOT DEFERRABLE: %+v", cs)
	}

	for _, tc := range []struct {
		sql              string
		name             string
		noInherit, valid bool
	}{
		{"CREATE TABLE t (a int, NOT NULL a)", "", false, true},
		{"CREATE TABLE t (a int, CONSTRAINT foo NOT NULL a NO INHERIT)", "foo", true, true},
		{"CREATE TABLE t (a int, NOT NULL a NO INHERIT NOT VALID)", "", true, false},
		{"CREATE TABLE t (a int, CONSTRAINT nn NOT NULL a NOT VALID)", "nn", false, false},
	} {
		c := tableConstraint(t, tc.sql)
		if c.Contype != nodes.CONSTR_NOTNULL || c.Conname != tc.name || pg18Names(c.Keys) != "a" ||
			c.IsNoInherit != tc.noInherit || c.InitiallyValid != tc.valid || c.SkipValidation == tc.valid {
			t.Errorf("%s: got %+v", tc.sql, c)
		}
	}
	for _, sql := range []string{
		"ALTER TABLE t ADD CONSTRAINT nn NOT NULL a NOT VALID",
		"ALTER TABLE t ADD NOT NULL a NO INHERIT",
		"ALTER TABLE t ADD COLUMN b INT, ADD NOT NULL b",
	} {
		list := pg18Stmt(t, sql).(*nodes.AlterTableStmt).Cmds
		c := list.Items[len(list.Items)-1].(*nodes.AlterTableCmd).Def.(*nodes.Constraint)
		if c.Contype != nodes.CONSTR_NOTNULL || len(c.Keys.Items) != 1 {
			t.Errorf("%s: got %+v", sql, c)
		}
	}

	for _, tc := range []struct {
		sql, msg string
		pos      int
	}{
		{"CREATE TABLE t (a int, NOT NULL a DEFERRABLE)", "NOT NULL constraints cannot be marked DEFERRABLE", 34},
		{"CREATE TABLE t (a int, NOT NULL)", `syntax error at or near ")"`, 31},
		{"CREATE TABLE t (a int, NOT NULL a NO)", `syntax error at or near ")"`, 36},
	} {
		if pe := pg18Err(t, tc.sql); pe.Message != tc.msg || pe.Position != tc.pos {
			t.Errorf("%s: got %q at %d, want %q at %d", tc.sql, pe.Message, pe.Position, tc.msg, tc.pos)
		}
	}
}

// pqlite: PG18 ALTER CONSTRAINT variants
func TestPG18AlterConstraint(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want nodes.ATAlterConstraint
	}{
		{"ALTER TABLE t ALTER CONSTRAINT c ENFORCED", nodes.ATAlterConstraint{Conname: "c", AlterEnforceability: true, IsEnforced: true}},
		{"ALTER TABLE t ALTER CONSTRAINT c NOT ENFORCED", nodes.ATAlterConstraint{Conname: "c", AlterEnforceability: true}},
		{"ALTER TABLE t ALTER CONSTRAINT c NO INHERIT", nodes.ATAlterConstraint{Conname: "c", IsEnforced: true, AlterInheritability: true, Noinherit: true}},
		{"ALTER TABLE t ALTER CONSTRAINT c INHERIT", nodes.ATAlterConstraint{Conname: "c", AlterInheritability: true}},
		{"ALTER TABLE t ALTER CONSTRAINT c NOT ENFORCED NOT DEFERRABLE", nodes.ATAlterConstraint{Conname: "c", AlterEnforceability: true, AlterDeferrability: true}},
		{"ALTER TABLE t ALTER CONSTRAINT c DEFERRABLE INITIALLY DEFERRED", nodes.ATAlterConstraint{Conname: "c", IsEnforced: true, AlterDeferrability: true, Deferrable: true, Initdeferred: true}},
	} {
		cmd := alterCmd(t, tc.sql)
		got, ok := cmd.Def.(*nodes.ATAlterConstraint)
		if cmd.Subtype != int(nodes.AT_AlterConstraint) || !ok {
			t.Errorf("%s: subtype %d def %T", tc.sql, cmd.Subtype, cmd.Def)
			continue
		}
		g := *got
		g.Loc = nodes.Loc{}
		if g != tc.want {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.sql, g, tc.want)
		}
	}
	for _, tc := range []struct {
		sql, msg string
		pos      int
	}{
		{"ALTER TABLE t ALTER CONSTRAINT c NOT VALID", "constraints cannot be altered to be NOT VALID", 33},
		{"ALTER TABLE t ALTER CONSTRAINT c ENFORCED NOT ENFORCED", "conflicting constraint properties", 42},
		{"ALTER TABLE t ALTER CONSTRAINT c INHERIT NO INHERIT", `syntax error at or near "NO"`, 41},
	} {
		if pe := pg18Err(t, tc.sql); pe.Message != tc.msg || pe.Position != tc.pos {
			t.Errorf("%s: got %q at %d, want %q at %d", tc.sql, pe.Message, pe.Position, tc.msg, tc.pos)
		}
	}
}

// pqlite: PG18 RETURNING OLD/NEW
func TestPG18ReturningWith(t *testing.T) {
	for _, sql := range []string{
		"INSERT INTO t VALUES (1) RETURNING WITH (OLD AS o, NEW AS n) o.a, n.a",
		"UPDATE t SET a = 1 RETURNING WITH (NEW AS n) n.*",
		"DELETE FROM t RETURNING WITH (old AS o) *",
		"MERGE INTO t USING s ON t.a = s.a WHEN MATCHED THEN DO NOTHING RETURNING WITH (OLD AS o, NEW AS n) *",
		"WITH x AS (UPDATE t SET a = a + 1 RETURNING WITH (OLD AS o) o.a) SELECT * FROM x",
		"INSERT INTO t VALUES (1) ON CONFLICT (a) DO UPDATE SET b = 2 RETURNING WITH (OLD AS o) o.b",
	} {
		stmt := pg18Stmt(t, sql)
		var opts *nodes.List
		switch s := stmt.(type) {
		case *nodes.InsertStmt:
			opts = s.ReturningOptions
		case *nodes.UpdateStmt:
			opts = s.ReturningOptions
		case *nodes.DeleteStmt:
			opts = s.ReturningOptions
		case *nodes.MergeStmt:
			opts = s.ReturningOptions
		case *nodes.SelectStmt:
			continue
		}
		if opts == nil || len(opts.Items) == 0 {
			t.Errorf("%s: no RETURNING options", sql)
		}
	}
	ins := pg18Stmt(t, "INSERT INTO t VALUES (1) RETURNING WITH (OLD AS o, NEW AS n) o.a").(*nodes.InsertStmt)
	o := ins.ReturningOptions.Items[0].(*nodes.ReturningOption)
	n := ins.ReturningOptions.Items[1].(*nodes.ReturningOption)
	if o.Option != nodes.RETURNING_OPTION_OLD || o.Value != "o" || n.Option != nodes.RETURNING_OPTION_NEW || n.Value != "n" {
		t.Errorf("options %+v %+v", o, n)
	}
	if ins.ReturningList == nil || len(ins.ReturningList.Items) != 1 {
		t.Errorf("RETURNING targets: %+v", ins.ReturningList)
	}
	// Without the clause there are no options, and old/new stay ordinary names.
	ins = pg18Stmt(t, "INSERT INTO t VALUES (1) RETURNING old.a, new.*").(*nodes.InsertStmt)
	if ins.ReturningOptions != nil || len(ins.ReturningList.Items) != 2 {
		t.Errorf("plain RETURNING: %+v", ins)
	}
	for _, tc := range []struct{ sql, msg string }{
		{"INSERT INTO t DEFAULT VALUES RETURNING WITH (nonsuch AS x) *", `syntax error at or near "nonsuch"`},
		{"INSERT INTO t DEFAULT VALUES RETURNING WITH (OLD x) *", `syntax error at or near "x"`},
		{"INSERT INTO t DEFAULT VALUES RETURNING WITH () *", `syntax error at or near ")"`},
	} {
		if pe := pg18Err(t, tc.sql); pe.Message != tc.msg {
			t.Errorf("%s: got %q, want %q", tc.sql, pe.Message, tc.msg)
		}
	}
}

// pqlite: PG18 VACUUM/ANALYZE ONLY
func TestPG18VacuumOnly(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		inh  bool
		cols string
	}{
		{"VACUUM ONLY t", false, ""},
		{"ANALYZE ONLY t (a, b)", false, "a,b"},
		{"VACUUM (VERBOSE) ONLY s.t, u", false, ""},
		{"VACUUM t *", true, ""},
		{"ANALYZE t", true, ""},
	} {
		stmt := pg18Stmt(t, tc.sql).(*nodes.VacuumStmt)
		rel := stmt.Rels.Items[0].(*nodes.VacuumRelation)
		if rel.Relation.Inh != tc.inh || pg18Names(rel.VaCols) != tc.cols {
			t.Errorf("%s: Inh %v cols %q", tc.sql, rel.Relation.Inh, pg18Names(rel.VaCols))
		}
	}
	pg18Stmt(t, "VACUUM ONLY (t)")
}

// pqlite: PG18 ALTER DEFAULT PRIVILEGES ... LARGE OBJECTS
func TestPG18DefaultPrivilegesLargeObjects(t *testing.T) {
	for _, sql := range []string{
		"ALTER DEFAULT PRIVILEGES GRANT SELECT ON LARGE OBJECTS TO u",
		"ALTER DEFAULT PRIVILEGES REVOKE UPDATE ON LARGE OBJECTS FROM u",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON LARGE OBJECTS TO public",
	} {
		stmt := pg18Stmt(t, sql).(*nodes.AlterDefaultPrivilegesStmt)
		if stmt.Action == nil || stmt.Action.Objtype != nodes.OBJECT_LARGEOBJECT {
			t.Errorf("%s: %+v", sql, stmt.Action)
		}
	}
}

// pqlite: server mode
func TestParseServer(t *testing.T) {
	// A script lexes "\d" as a psql meta-command; the server rejects it.
	if _, err := Parse("\\d"); err != nil {
		t.Errorf("script mode: %v", err)
	}
	_, err := ParseServer("\\d")
	pe, ok := err.(*ParseError)
	if !ok || pe.Message != `syntax error at or near "\"` || pe.Position != 0 {
		t.Errorf("server mode: got %#v", err)
	}
	_, err = ParseServer("SELECT 1;\n\\d t")
	pe, ok = err.(*ParseError)
	if !ok || pe.Message != `syntax error at or near "\"` || pe.Position != 10 {
		t.Errorf("server mode, second statement: got %#v", err)
	}

	// A script takes the COPY data after the ";" as part of the statement;
	// the server ends the statement at its ";".
	sql := "COPY t FROM stdin;\n1\n\\.\nSELECT 2"
	list, err := Parse(sql)
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("script mode COPY: %v %v", list, err)
	}
	if got := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.CopyStmt).InlineData; got != "\n1\n\\.\n" {
		t.Errorf("script mode inline data %q", got)
	}
	_, err = ParseServer(sql)
	pe, ok = err.(*ParseError)
	if !ok || pe.Position != 19 {
		t.Errorf("server mode COPY: got %#v", err)
	}
	list, err = ParseServer("COPY t FROM stdin;")
	if err != nil || len(list.Items) != 1 ||
		list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.CopyStmt).InlineData != "" {
		t.Errorf("server mode COPY alone: %v %v", list, err)
	}
}

// pqlite: PG18 rejects GENERATED BY DEFAULT AS (expr) in the grammar action,
// at BY, after reading the whole constraint (gram.y ColConstraintElem).
func TestPG18GeneratedByDefaultExpr(t *testing.T) {
	const msg = "for a generated column, GENERATED ALWAYS must be specified"
	for _, sql := range []string{
		"CREATE TABLE t (a int, b int GENERATED BY DEFAULT AS (a + 1))",
		"CREATE TABLE t (a int, b int GENERATED BY DEFAULT AS (a + 1) STORED)",
		"CREATE TABLE t (a int, b int GENERATED BY DEFAULT AS (a + 1) VIRTUAL)",
	} {
		if pe := pg18Err(t, sql); pe.Code != "42601" || pe.Message != msg || pe.Position != 39 {
			t.Errorf("%s: got %s %q at %d, want 42601 %q at 39", sql, pe.Code, pe.Message, pe.Position, msg)
		}
	}
	// The expression's own syntax error comes first.
	if pe := pg18Err(t, "CREATE TABLE t (b int GENERATED BY DEFAULT AS (1 +))"); pe.Message != `syntax error at or near ")"` {
		t.Errorf("got %q", pe.Message)
	}
	pg18Stmt(t, "CREATE TABLE t (b int GENERATED BY DEFAULT AS IDENTITY)")
}

// pqlite: PG18 DomainConstraintElem NOT NULL takes no NO INHERIT.
func TestPG18DomainNotNullNoInherit(t *testing.T) {
	sql := "ALTER DOMAIN d ADD NOT NULL NO INHERIT"
	if pe := pg18Err(t, sql); pe.Message != "NOT NULL constraints cannot be marked NO INHERIT" || pe.Position != 28 {
		t.Errorf("%s: got %q at %d", sql, pe.Message, pe.Position)
	}
	pg18Stmt(t, "ALTER DOMAIN d ADD NOT NULL")
	pg18Stmt(t, "CREATE DOMAIN d AS int NOT NULL NO INHERIT")
}

// pqlite: PG18 has no RECHECK keyword, so CREATE OPERATOR CLASS reads it as
// the identifier it is.
func TestPG18NoRecheck(t *testing.T) {
	pg18Stmt(t, "CREATE TABLE recheck (recheck int)")
	if pe := pg18Err(t, "CREATE OPERATOR CLASS c FOR TYPE int USING btree AS OPERATOR 1 < RECHECK"); pe.Message != `syntax error at or near "RECHECK"` {
		t.Errorf("got %q at %d", pe.Message, pe.Position)
	}
}

// pqlite: PG18 reads the UTF-8 BOM as identifier bytes, which no statement
// starts with.
func TestPG18ServerBOM(t *testing.T) {
	_, err := ParseServer("\xEF\xBB\xBFSELECT 1")
	pe, ok := err.(*ParseError)
	if !ok || pe.Message != "syntax error at or near \"\xEF\xBB\xBFSELECT\"" || pe.Position != 0 {
		t.Errorf("got %#v", err)
	}
	if _, err := Parse("\xEF\xBB\xBFSELECT 1"); err != nil {
		t.Errorf("script mode: %v", err)
	}
}
