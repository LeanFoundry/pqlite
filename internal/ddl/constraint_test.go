package ddl

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The tests of UNIQUE, PRIMARY KEY and FOREIGN KEY run the cases of tests/golden/ddl/constraints.sql and
// data_constraints.sql, whose expected output was recorded from PostgreSQL 18.7.

// settle commits what the test has done, so that a statement that fails can be rolled back without it.
func (e *env) settle() {
	e.t.Helper()
	e.end("COMMIT")
	e.begin()
}

// wantFail runs a statement that must fail as wantExec says, and then rolls the transaction back, as
// the session does for a statement that fails after it has written. The test has settled before.
func (e *env) wantFail(sql, code, msg, at string) *pgerr.Error {
	e.t.Helper()
	pe := e.wantExec(sql, code, msg, at)
	e.end("ROLLBACK")
	e.begin()
	e.checkPhys()
	return pe
}

// depList is the pg_depend rows of an object as type, relation and column ("a:ddl_con_f.1"), sorted.
func (e *env) depList(obj catalog.ObjectAddress) []string {
	e.t.Helper()
	deps, err := e.x.Tx.References(context.Background(), obj)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, d := range deps {
		name := fmt.Sprint(d.Ref.ClassID, "/", d.Ref.ObjectID)
		if d.Ref.ClassID == relationRelationID {
			name = e.scalar(`SELECT relname FROM pg_class WHERE oid = ?`, int64(d.Ref.ObjectID))
		} else if d.Ref.ClassID == constraintRelationID {
			name = "constraint " + e.scalar(`SELECT conname FROM pg_constraint WHERE oid = ?`, int64(d.Ref.ObjectID))
		}
		out = append(out, fmt.Sprintf("%c:%s.%d", d.Type, name, d.Ref.SubID))
	}
	slices.Sort(out)
	return out
}

// eqOp is the OID of the operator = of the types left and right.
func (e *env) eqOp(left, right uint32) uint32 {
	e.t.Helper()
	var oid uint32
	fmt.Sscan(e.scalar(`SELECT oid FROM pg_operator WHERE oprname = '=' AND oprleft = ? AND oprright = ?`, int64(left), int64(right)), &oid)
	if oid == 0 {
		e.t.Fatalf("no operator = for types %d and %d", left, right)
	}
	return oid
}

// isCode reports whether err is a pgerr.Error of the code.
func isCode(err error, code string) bool {
	var pe *pgerr.Error
	return errors.As(err, &pe) && pe.Code == code
}

func TestUniqueAndPrimaryKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_con_p (a integer PRIMARY KEY, b text UNIQUE, c integer, d integer, UNIQUE (c, d))`)
	p := e.class("ddl_con_p")
	if !p.HasIndex {
		t.Error("relhasindex is false")
	}
	cons := e.constraints(p.OID)
	for _, w := range []struct {
		name  string
		typ   byte
		key   []int16
		index string
	}{
		{"ddl_con_p_a_not_null", 'n', []int16{1}, ""},
		{"ddl_con_p_b_key", 'u', []int16{2}, "ddl_con_p_b_key"},
		{"ddl_con_p_c_d_key", 'u', []int16{3, 4}, "ddl_con_p_c_d_key"},
		{"ddl_con_p_pkey", 'p', []int16{1}, "ddl_con_p_pkey"},
	} {
		c := cons[w.name]
		if c == nil {
			t.Errorf("no constraint %s in %v", w.name, cons)
			continue
		}
		var indid uint32
		if w.index != "" {
			indid = e.class(w.index).OID
		}
		want := catalog.Constraint{OID: c.OID, Name: w.name, Namespace: p.Namespace, Type: w.typ, Enforced: true, Validated: true, RelID: p.OID, IndID: indid,
			UpdType: ' ', DelType: ' ', MatchType: ' ', IsLocal: true, NoInherit: w.typ != 'n', Key: w.key}
		if got := *c; fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Errorf("%s: pg_constraint\n got  %+v\n want %+v", w.name, got, want)
		}
		if got := e.depList(con(c.OID)); w.typ == 'n' || w.typ == 'u' || w.typ == 'p' {
			var want []string
			for _, k := range w.key {
				want = append(want, fmt.Sprintf("a:ddl_con_p.%d", k))
			}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s: dependencies %v, want %v", w.name, got, want)
			}
		}
	}
	// The index depends on its constraint, internally and on nothing else; the constraint on its columns.
	for _, name := range []string{"ddl_con_p_b_key", "ddl_con_p_c_d_key", "ddl_con_p_pkey"} {
		ix := e.class(name)
		deps, err := e.x.Tx.References(ctx, rel(ix.OID))
		if err != nil || len(deps) != 1 || deps[0].Type != catalog.DepInternal || deps[0].Ref != con(cons[name].OID) {
			t.Errorf("%s: dependencies %v, %v, want one internal one on its constraint", name, deps, err)
		}
	}
	// The indexes: natts, unique, primary, immediate, the key columns and what they say.
	for _, w := range []struct {
		name         string
		natts        int16
		unique, prim bool
		key          []int16
		atts         string
	}{
		{"ddl_con_p_b_key", 1, true, false, []int16{2}, "b:text"},
		{"ddl_con_p_c_d_key", 2, true, false, []int16{3, 4}, "c:int4,d:int4"},
		{"ddl_con_p_pkey", 1, true, true, []int16{1}, "a:int4"},
	} {
		cl, ix := e.indexRow(w.name)
		if cl.NAtts != w.natts || ix.NAtts != w.natts || ix.NKeyAtts != w.natts || ix.Unique != w.unique || ix.Primary != w.prim || !ix.Immediate || ix.NullsNotDistinct ||
			!slices.Equal(ix.Key, w.key) || e.indexAtts(cl.OID) != w.atts || !ix.Valid || !ix.Ready || !ix.Live {
			t.Errorf("%s: pg_class %+v, pg_index %+v, attributes %s", w.name, *cl, *ix, e.indexAtts(cl.OID))
		}
	}
	// Only a PRIMARY KEY makes its columns NOT NULL.
	attrs, err := e.x.Tx.Attributes(ctx, p.OID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range attrs {
		if a.NotNull != (a.Name == "a") {
			t.Errorf("column %s: attnotnull %v", a.Name, a.NotNull)
		}
	}
	// OIDs follow PostgreSQL's order: the not-null constraints, then each index and its constraint.
	order := []uint32{cons["ddl_con_p_a_not_null"].OID, e.class("ddl_con_p_pkey").OID, cons["ddl_con_p_pkey"].OID, e.class("ddl_con_p_b_key").OID,
		cons["ddl_con_p_b_key"].OID, e.class("ddl_con_p_c_d_key").OID, cons["ddl_con_p_c_d_key"].OID}
	if !slices.IsSorted(order) {
		t.Errorf("OIDs %v are not in the order of creation", order)
	}

	// Deferrable, and NULLS NOT DISTINCT.
	e.run(`CREATE TABLE ddl_con_p2 (a integer, b integer, CONSTRAINT ddl_con_p2_pk PRIMARY KEY (a, b) DEFERRABLE INITIALLY DEFERRED)`)
	e.run(`CREATE TABLE ddl_con_u (a integer UNIQUE NULLS NOT DISTINCT, b integer UNIQUE DEFERRABLE, c integer CONSTRAINT ddl_con_u_named UNIQUE)`)
	for _, w := range []struct {
		table, name           string
		typ                   byte
		deferrable, deferred  bool
		immediate, nnd, index bool
	}{
		{"ddl_con_p2", "ddl_con_p2_a_not_null", 'n', false, false, false, false, false},
		{"ddl_con_p2", "ddl_con_p2_b_not_null", 'n', false, false, false, false, false},
		{"ddl_con_p2", "ddl_con_p2_pk", 'p', true, true, false, false, true},
		{"ddl_con_u", "ddl_con_u_a_key", 'u', false, false, true, true, true},
		{"ddl_con_u", "ddl_con_u_b_key", 'u', true, false, false, false, true},
		{"ddl_con_u", "ddl_con_u_named", 'u', false, false, true, false, true},
	} {
		c := e.constraints(e.class(w.table).OID)[w.name]
		if c == nil || c.Type != w.typ || c.Deferrable != w.deferrable || c.Deferred != w.deferred {
			t.Errorf("%s: %+v", w.name, c)
			continue
		}
		if !w.index {
			continue
		}
		ix := e.class(w.name)
		if c.IndID != ix.OID {
			t.Errorf("%s: conindid %d, want %d", w.name, c.IndID, ix.OID)
		}
		if _, row := e.indexRow(w.name); row.Immediate != w.immediate || row.NullsNotDistinct != w.nnd {
			t.Errorf("%s: pg_index %+v, want indimmediate %v, indnullsnotdistinct %v", w.name, *row, w.immediate, w.nnd)
		}
	}

	// PRIMARY KEY and NOT NULL together make one not-null constraint, whichever comes first.
	for i, sql := range []string{
		`CREATE TABLE ddl_con_n0 (a integer NOT NULL PRIMARY KEY)`,
		`CREATE TABLE ddl_con_n1 (a integer PRIMARY KEY NOT NULL)`,
		`CREATE TABLE ddl_con_n2 (a integer, NOT NULL a, PRIMARY KEY (a))`,
		`CREATE TABLE ddl_con_n3 (a integer, PRIMARY KEY (a), NOT NULL a)`,
		`CREATE TABLE ddl_con_n4 (a integer CONSTRAINT ddl_con_nn NOT NULL, PRIMARY KEY (a))`,
	} {
		e.run(sql)
		name := fmt.Sprintf("ddl_con_n%d", i)
		got := e.constraints(e.class(name).OID)
		var kinds []string
		for _, c := range got {
			kinds = append(kinds, string(c.Type))
		}
		slices.Sort(kinds)
		nn := name + "_a_not_null"
		if i == 4 {
			nn = "ddl_con_nn"
		}
		if strings.Join(kinds, "") != "np" || got[nn] == nil || got[nn].Type != 'n' {
			t.Errorf("%s: constraints %v, want one NOT NULL %s and the primary key", sql, got, nn)
		}
	}
	// A column of PRIMARY KEY of a table that names no not-null constraint for it gets one named after the table.
	e.run(`CREATE TABLE ddl_con_n5 (a integer, b text, PRIMARY KEY (b, a))`)
	if got := e.constraints(e.class("ddl_con_n5").OID); got["ddl_con_n5_b_not_null"] == nil || got["ddl_con_n5_a_not_null"] == nil || len(got) != 3 {
		t.Errorf("ddl_con_n5: constraints %v", got)
	}
	// A PRIMARY KEY with a UNIQUE on the same columns has one index; the other repeats a deferrable unique.
	e.run(`CREATE TABLE ddl_con_n6 (a integer PRIMARY KEY, UNIQUE (a))`)
	if got := e.scalar(`SELECT count(*) FROM pg_index WHERE indrelid = ?`, int64(e.class("ddl_con_n6").OID)); got != "1" {
		t.Errorf("PRIMARY KEY and UNIQUE of one column made %s indexes, want 1", got)
	}

	e.settle()
	for _, c := range []struct{ sql, code, msg, at string }{
		{`CREATE TABLE ddl_con_e (a integer PRIMARY KEY, b integer PRIMARY KEY)`, "42P16", `multiple primary keys for table "ddl_con_e" are not allowed`, "PRIMARY KEY)"},
		{`CREATE TABLE ddl_con_e (a integer PRIMARY KEY, PRIMARY KEY (a))`, "42P16", `multiple primary keys for table "ddl_con_e" are not allowed`, "PRIMARY KEY (a)"},
		{`CREATE TABLE ddl_con_e (a integer, PRIMARY KEY (ddl_con_nosuch))`, "42703", `column "ddl_con_nosuch" named in key does not exist`, "PRIMARY KEY"},
		{`CREATE TABLE ddl_con_e (a integer, UNIQUE (a, a))`, "42701", `column "a" appears twice in unique constraint`, "UNIQUE"},
		{`CREATE TABLE ddl_con_e (a integer, PRIMARY KEY (a, a))`, "42701", `column "a" appears twice in primary key constraint`, "PRIMARY KEY"},
		{`CREATE TABLE ddl_con_e (a integer CONSTRAINT ddl_con_k PRIMARY KEY, b integer CONSTRAINT ddl_con_k UNIQUE)`, "42P07", `relation "ddl_con_k" already exists`, ""},
		{`CREATE TABLE ddl_con_e (a integer CONSTRAINT ddl_con_p UNIQUE)`, "42P07", `relation "ddl_con_p" already exists`, ""},
		{`CREATE TABLE ddl_con_e (a integer, UNIQUE (a) INCLUDE (ddl_con_nosuch))`, "42703", `column "ddl_con_nosuch" named in key does not exist`, "UNIQUE"},
		{`CREATE TABLE ddl_con_e (a integer PRIMARY KEY NULL)`, "42601", `conflicting NULL/NOT NULL declarations for column "a" of table "ddl_con_e"`, "NULL)"},
		{`CREATE TABLE ddl_con_e (a integer NULL PRIMARY KEY)`, "42601", `conflicting NULL/NOT NULL declarations for column "a" of table "ddl_con_e"`, "PRIMARY"},
		{`CREATE TABLE ddl_con_e (a integer NOT NULL NO INHERIT PRIMARY KEY)`, "42601", `conflicting NO INHERIT declarations for not-null constraints on column "a"`, ""},
		{`CREATE TABLE ddl_con_e (a integer, UNIQUE (a) WITH (fillfactor = 70))`, "0A000", `index storage parameters are not supported in pqlite yet`, ""},
		{`CREATE TABLE ddl_con_e (a integer, UNIQUE (a) USING INDEX TABLESPACE ddl_con_nosuch)`, "42704", `tablespace "ddl_con_nosuch" does not exist`, ""},
		{`CREATE TABLE ddl_con_e (a integer, EXCLUDE USING btree (a WITH =))`, "0A000", `exclusion constraints are not supported in pqlite yet`, ""},
	} {
		e.wantFail(c.sql, c.code, c.msg, c.at)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_con_e%'`); got != "0" {
		t.Errorf("failed statements left %s relations", got)
	}
}

// TestDeferrableUniqueIsImmediate pins a known difference: the catalog of a deferrable UNIQUE or PRIMARY
// KEY is PostgreSQL's (condeferrable, condeferred, indimmediate = false), but the SQLite index enforces
// it at the statement, as PostgreSQL does for an immediate one, never at COMMIT.
func TestDeferrableUniqueIsImmediate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_df (a integer, b integer, UNIQUE (a) DEFERRABLE INITIALLY DEFERRED, CONSTRAINT ddl_df_pk PRIMARY KEY (b) DEFERRABLE)`)
	rel := e.class("ddl_df")
	for name, deferred := range map[string]bool{"ddl_df_a_key": true, "ddl_df_pk": false} {
		c := e.constraints(rel.OID)[name]
		if c == nil || !c.Deferrable || c.Deferred != deferred {
			t.Errorf("%s: %+v, want deferrable, initially deferred %v", name, c, deferred)
		}
		if _, ix := e.indexRow(name); ix.Immediate {
			t.Errorf("%s: indimmediate is true", name)
		}
	}
	e.end("COMMIT")
	tbl := fmt.Sprintf("t%d", rel.OID)
	for _, sql := range []string{`BEGIN`, fmt.Sprintf(`INSERT INTO %s VALUES (1, 1)`, tbl)} {
		if _, err := e.x.Conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	_, err := e.x.Conn.Exec(ctx, fmt.Sprintf(`INSERT INTO %s VALUES (1, 2)`, tbl))
	if !isCode(err, pgerr.UniqueViolation) {
		t.Errorf("duplicate of a deferred UNIQUE inside the transaction: %v, want 23505 at the statement (PostgreSQL waits for COMMIT)", err)
	}
	if _, err := e.x.Conn.Exec(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
}

func TestForeignKeyDDL(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_con_p (a integer PRIMARY KEY, b text UNIQUE, c integer, d integer, UNIQUE (c, d))`)
	e.run(`CREATE TABLE ddl_con_p2 (a integer, b integer, CONSTRAINT ddl_con_p2_pk PRIMARY KEY (a, b) DEFERRABLE INITIALLY DEFERRED)`)
	e.run(`CREATE TABLE ddl_con_u (a integer UNIQUE NULLS NOT DISTINCT, b integer UNIQUE DEFERRABLE, c integer CONSTRAINT ddl_con_u_named UNIQUE)`)
	e.run(`CREATE TABLE ddl_con_f (x integer REFERENCES ddl_con_p, y text REFERENCES ddl_con_p (b) ON DELETE CASCADE ON UPDATE SET NULL, z integer, w integer,
		v bigint CONSTRAINT ddl_con_f_v REFERENCES ddl_con_p (a) ON DELETE RESTRICT, FOREIGN KEY (z, w) REFERENCES ddl_con_p (c, d) DEFERRABLE INITIALLY DEFERRED)`)
	p, f := e.class("ddl_con_p"), e.class("ddl_con_f")
	cons := e.constraints(f.OID)
	if len(cons) != 4 {
		t.Fatalf("constraints of ddl_con_f: %v", cons)
	}
	int4, int8, text := uint32(23), uint32(20), uint32(25)
	eq4, eq8, eqText := e.eqOp(int4, int4), e.eqOp(int8, int8), e.eqOp(text, text)
	for _, w := range []struct {
		name                 string
		key, fkey            []int16
		index                string
		upd, del             byte
		deferrable, deferred bool
		pf, pp, ff           uint32
		deps                 []string
	}{
		{"ddl_con_f_x_fkey", []int16{1}, []int16{1}, "ddl_con_p_pkey", 'a', 'a', false, false, eq4, eq4, eq4,
			[]string{"a:ddl_con_f.1", "n:ddl_con_p.1", "n:ddl_con_p_pkey.0"}},
		{"ddl_con_f_y_fkey", []int16{2}, []int16{2}, "ddl_con_p_b_key", 'n', 'c', false, false, eqText, eqText, eqText,
			[]string{"a:ddl_con_f.2", "n:ddl_con_p.2", "n:ddl_con_p_b_key.0"}},
		{"ddl_con_f_v", []int16{5}, []int16{1}, "ddl_con_p_pkey", 'a', 'r', false, false, e.eqOp(int4, int8), eq4, eq8,
			[]string{"a:ddl_con_f.5", "n:ddl_con_p.1", "n:ddl_con_p_pkey.0"}},
		{"ddl_con_f_z_w_fkey", []int16{3, 4}, []int16{3, 4}, "ddl_con_p_c_d_key", 'a', 'a', true, true, eq4, eq4, eq4,
			[]string{"a:ddl_con_f.3", "a:ddl_con_f.4", "n:ddl_con_p.3", "n:ddl_con_p.4", "n:ddl_con_p_c_d_key.0"}},
	} {
		c := cons[w.name]
		if c == nil {
			t.Errorf("no constraint %s", w.name)
			continue
		}
		two := func(op uint32) []uint32 {
			if len(w.key) == 2 {
				return []uint32{op, op}
			}
			return []uint32{op}
		}
		want := catalog.Constraint{OID: c.OID, Name: w.name, Namespace: f.Namespace, Type: 'f', Deferrable: w.deferrable, Deferred: w.deferred, Enforced: true, Validated: true,
			RelID: f.OID, IndID: e.class(w.index).OID, FRelID: p.OID, UpdType: w.upd, DelType: w.del, MatchType: 's', IsLocal: true, NoInherit: true,
			Key: w.key, FKey: w.fkey, PFEqOp: two(w.pf), PPEqOp: two(w.pp), FFEqOp: two(w.ff)}
		if fmt.Sprintf("%+v", *c) != fmt.Sprintf("%+v", want) {
			t.Errorf("%s: pg_constraint\n got  %+v\n want %+v", w.name, *c, want)
		}
		if got := e.depList(con(c.OID)); !slices.Equal(got, w.deps) {
			t.Errorf("%s: dependencies %v, want %v", w.name, got, w.deps)
		}
	}
	// OIDs of the constraints follow the statement: the column constraints, then the table's.
	if !(cons["ddl_con_f_x_fkey"].OID < cons["ddl_con_f_y_fkey"].OID && cons["ddl_con_f_y_fkey"].OID < cons["ddl_con_f_v"].OID && cons["ddl_con_f_v"].OID < cons["ddl_con_f_z_w_fkey"].OID) {
		t.Errorf("OIDs of the foreign keys are not in the order of the statement")
	}

	// The SQLite table carries the foreign keys, in the order of the OIDs.
	got, err := PhysDDL(ctx, e.x.Tx.Snapshot, f.OID)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`CREATE TABLE t%[1]d (c1 INTEGER, c2 TEXT, c3 INTEGER, c4 INTEGER, c5 INTEGER, `+
		`CONSTRAINT k%[2]d FOREIGN KEY (c1) REFERENCES t%[6]d(c1) ON UPDATE NO ACTION ON DELETE NO ACTION, `+
		`CONSTRAINT k%[3]d FOREIGN KEY (c2) REFERENCES t%[6]d(c2) ON UPDATE SET NULL ON DELETE CASCADE, `+
		`CONSTRAINT k%[4]d FOREIGN KEY (c5) REFERENCES t%[6]d(c1) ON UPDATE NO ACTION ON DELETE RESTRICT, `+
		`CONSTRAINT k%[5]d FOREIGN KEY (c3, c4) REFERENCES t%[6]d(c3, c4) ON UPDATE NO ACTION ON DELETE NO ACTION DEFERRABLE INITIALLY DEFERRED)`,
		f.OID, cons["ddl_con_f_x_fkey"].OID, cons["ddl_con_f_y_fkey"].OID, cons["ddl_con_f_v"].OID, cons["ddl_con_f_z_w_fkey"].OID, p.OID)
	if got != want {
		t.Errorf("PhysDDL\n got  %s\n want %s", got, want)
	}

	// A self-reference, with the key of the table itself.
	e.run(`CREATE TABLE ddl_con_self (id integer PRIMARY KEY, parent integer REFERENCES ddl_con_self)`)
	self := e.class("ddl_con_self")
	if c := e.constraints(self.OID)["ddl_con_self_parent_fkey"]; c == nil || c.FRelID != self.OID || c.IndID != e.class("ddl_con_self_pkey").OID {
		t.Errorf("self-reference: %+v", c)
	}
	// The referenced columns in another order, a varchar column of a text key, and the actions of the other kinds.
	e.run(`CREATE TABLE ddl_con_g (z integer, w integer, s varchar(5) REFERENCES ddl_con_p (b) ON DELETE SET NULL ON UPDATE CASCADE, FOREIGN KEY (z, w) REFERENCES ddl_con_p (d, c))`)
	g := e.constraints(e.class("ddl_con_g").OID)
	if c := g["ddl_con_g_z_w_fkey"]; c == nil || !slices.Equal(c.FKey, []int16{4, 3}) || c.IndID != e.class("ddl_con_p_c_d_key").OID {
		t.Errorf("columns in another order: %+v", c)
	}
	if c := g["ddl_con_g_s_fkey"]; c == nil || c.DelType != 'n' || c.UpdType != 'c' || !slices.Equal(c.PFEqOp, []uint32{eqText}) || !slices.Equal(c.FFEqOp, []uint32{eqText}) {
		t.Errorf("varchar referencing text: %+v", c)
	}
	// A foreign key in a schema element, and one to a table in another schema.
	e.run(`CREATE SCHEMA ddl_con_s CREATE TABLE t (a integer PRIMARY KEY) CREATE TABLE u (a integer REFERENCES t)`)
	e.run(`CREATE TABLE ddl_con_h (a integer REFERENCES ddl_con_s.t)`)
	if c := e.constraints(e.class("ddl_con_h").OID)["ddl_con_h_a_fkey"]; c == nil || c.FRelID != e.classIn(e.namespace("ddl_con_s").OID, "t").OID {
		t.Errorf("foreign key to another schema: %+v", c)
	}

	e.settle()
	for _, c := range []struct{ sql, code, msg, at string }{
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_nosuch)`, "42P01", `relation "ddl_con_nosuch" does not exist`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p (c))`, "42830", `there is no unique constraint matching given keys for referenced table "ddl_con_p"`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p (ddl_con_nosuch))`, "42703", `column "ddl_con_nosuch" referenced in foreign key constraint does not exist`, ""},
		{`CREATE TABLE ddl_con_e (a integer, FOREIGN KEY (ddl_con_nosuch) REFERENCES ddl_con_p)`, "42703", `column "ddl_con_nosuch" referenced in foreign key constraint does not exist`, ""},
		{`CREATE TABLE ddl_con_e (a integer, FOREIGN KEY (ctid) REFERENCES ddl_con_p)`, "0A000", `system columns cannot be used in foreign keys`, ""},
		{`CREATE TABLE ddl_con_e (a integer, b integer, FOREIGN KEY (a, b) REFERENCES ddl_con_p (a))`, "42830", `number of referencing and referenced columns for foreign key disagree`, ""},
		{`CREATE TABLE ddl_con_e (a integer, b integer, FOREIGN KEY (a, b) REFERENCES ddl_con_p (a, a))`, "42830", `foreign key referenced-columns list must not contain duplicates`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p2)`, "55000", `cannot use a deferrable primary key for referenced table "ddl_con_p2"`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_u (b))`, "55000", `cannot use a deferrable unique constraint for referenced table "ddl_con_u"`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_u)`, "42704", `there is no primary key for referenced table "ddl_con_u"`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES pg_class)`, "42501", `permission denied: "pg_class" is a system catalog`, ""},
		{`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p_pkey)`, "42809", `referenced relation "ddl_con_p_pkey" is not a table`, ""},
	} {
		e.wantFail(c.sql, c.code, c.msg, c.at)
	}
	pe := e.wantFail(`CREATE TABLE ddl_con_e (a text REFERENCES ddl_con_p (a))`, "42804", `foreign key constraint "ddl_con_e_a_fkey" cannot be implemented`, "")
	if want := `Key columns "a" of the referencing table and "a" of the referenced table are of incompatible types: text and integer.`; pe.Detail != want {
		t.Errorf("DETAIL %q, want %q", pe.Detail, want)
	}
	pe = e.wantFail(`CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p (b))`, "42804", `foreign key constraint "ddl_con_e_a_fkey" cannot be implemented`, "")
	if want := `Key columns "a" of the referencing table and "b" of the referenced table are of incompatible types: integer and text.`; pe.Detail != want {
		t.Errorf("DETAIL %q, want %q", pe.Detail, want)
	}
}

// TestForeignKeyUnsupported: the foreign keys that SQLite cannot enforce as PostgreSQL does are 0A000.
func TestForeignKeyUnsupported(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_fu_p (a integer PRIMARY KEY, b integer)`)
	e.settle()
	for _, c := range []struct{ sql, msg string }{
		{`CREATE TABLE ddl_fu (a integer REFERENCES ddl_fu_p MATCH FULL)`, `MATCH FULL foreign keys are not supported in pqlite yet`},
		{`CREATE TABLE ddl_fu (a integer, FOREIGN KEY (a) REFERENCES ddl_fu_p MATCH FULL)`, `MATCH FULL foreign keys are not supported in pqlite yet`},
		{`CREATE TABLE ddl_fu (a integer REFERENCES ddl_fu_p ON DELETE SET DEFAULT)`, `ON DELETE SET DEFAULT is not supported in pqlite yet`},
		{`CREATE TABLE ddl_fu (a integer REFERENCES ddl_fu_p ON UPDATE SET DEFAULT)`, `ON UPDATE SET DEFAULT is not supported in pqlite yet`},
		{`CREATE TABLE ddl_fu (a integer, b integer, FOREIGN KEY (a, b) REFERENCES ddl_fu_p (a, b) ON DELETE SET NULL (b))`, `column lists in ON DELETE SET actions are not supported in pqlite yet`},
		{`CREATE TABLE ddl_fu (a integer, FOREIGN KEY (a, PERIOD b) REFERENCES ddl_fu_p (a, PERIOD b))`, `foreign keys with PERIOD are not supported in pqlite yet`},
	} {
		e.wantFail(c.sql, "0A000", c.msg, "")
	}
}

// TestSQLiteForeignKeyParentKey is V2: a foreign key of SQLite needs a parent key that is the exact column
// set of a plain unique index, whose collation is the column's. A PostgreSQL unique constraint therefore
// gets a plain index over its key columns, with no COLLATE of its own, so that a char(n) key, whose column
// is COLLATE RTRIM, qualifies; an expression or a partial unique index does not, and a PostgreSQL
// foreign key can reference neither.
func TestSQLiteForeignKeyParentKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.x.Conn
	for _, sql := range []string{
		`CREATE TABLE p (k TEXT COLLATE RTRIM, a INTEGER, b INTEGER)`,
		`CREATE UNIQUE INDEX pk ON p (k)`,
		`CREATE UNIQUE INDEX pab ON p (a, b)`,
		`CREATE UNIQUE INDEX pe ON p (b + 1)`,
		`CREATE UNIQUE INDEX pp ON p (b) WHERE b > 0`,
		`CREATE TABLE ck (k TEXT COLLATE RTRIM REFERENCES p (k))`,
		`CREATE TABLE cab (x INTEGER, y INTEGER, FOREIGN KEY (y, x) REFERENCES p (b, a))`,
		`CREATE TABLE cb (b INTEGER REFERENCES p (b))`,
		`INSERT INTO p VALUES ('b', 1, 2)`,
	} {
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, ok := range []string{`INSERT INTO ck VALUES ('b  ')`, `INSERT INTO cab VALUES (1, 2)`} {
		if _, err := c.Exec(ctx, ok); err != nil {
			t.Errorf("%s: %v, want the key found", ok, err)
		}
	}
	for _, bad := range []string{`INSERT INTO ck VALUES ('c')`, `INSERT INTO cab VALUES (2, 2)`} {
		if _, err := c.Exec(ctx, bad); !isCode(err, pgerr.ForeignKeyViolation) {
			t.Errorf("%s: %v, want a violation", bad, err)
		}
	}
	// A partial index or an expression is no parent key: SQLite does not look at it.
	if _, err := c.Exec(ctx, `INSERT INTO cb VALUES (2)`); err == nil || !strings.Contains(err.Error(), "foreign key mismatch") {
		t.Errorf("a key with only a partial index: %v, want foreign key mismatch", err)
	}
}

// TestIndexEnforcedInSQLite runs the statements of data_constraints.sql through SQLite itself: the tables
// that the DDL made enforce their keys without the session. A violation is the SQLSTATE of the
// constraint that SQLite names.
func TestIndexEnforcedInSQLite(t *testing.T) {
	// A table of the statements is a name of its own, one or two capitals.
	tableNames := regexp.MustCompile(`\b(P|U|F|KF|K|I|E|W|N|D)\b`)
	e := newEnv(t)
	ctx := context.Background()
	for _, sql := range []string{
		`CREATE TABLE ddl_dc_p (a integer PRIMARY KEY, b text UNIQUE, c integer, d integer, UNIQUE (c, d))`,
		`CREATE TABLE ddl_dc_u (a integer UNIQUE NULLS NOT DISTINCT, b char(3) UNIQUE)`,
		`CREATE TABLE ddl_dc_f (x integer REFERENCES ddl_dc_p ON DELETE CASCADE, y text REFERENCES ddl_dc_p (b) ON UPDATE SET NULL, z integer, w integer,
			FOREIGN KEY (z, w) REFERENCES ddl_dc_p (c, d) DEFERRABLE INITIALLY DEFERRED)`,
		// A char(n) key is a parent key too; an index may have INCLUDE columns, an expression, a predicate or NULLS NOT DISTINCT.
		`CREATE TABLE ddl_dc_k (k char(3) PRIMARY KEY)`,
		`CREATE TABLE ddl_dc_kf (k char(3) REFERENCES ddl_dc_k)`,
		`CREATE TABLE ddl_dc_i (a integer, b text, c integer)`,
		`CREATE UNIQUE INDEX ddl_dc_i_inc ON ddl_dc_i (a) INCLUDE (b)`,
		`CREATE TABLE ddl_dc_e (b text)`,
		`CREATE UNIQUE INDEX ddl_dc_e_lower ON ddl_dc_e (lower(b))`,
		`CREATE TABLE ddl_dc_w (c integer)`,
		`CREATE UNIQUE INDEX ddl_dc_w_pos ON ddl_dc_w (c) WHERE c > 0`,
		`CREATE TABLE ddl_dc_n (a integer, c integer)`,
		`CREATE UNIQUE INDEX ddl_dc_n_nn ON ddl_dc_n (a, c) NULLS NOT DISTINCT`,
		`CREATE TABLE ddl_dc_d (a integer, b integer)`,
		`CREATE UNIQUE INDEX ddl_dc_d_desc ON ddl_dc_d (a DESC NULLS FIRST, b)`,
	} {
		e.run(sql)
	}
	tbl := map[string]string{}
	for _, n := range []string{"p", "u", "f", "k", "kf", "i", "e", "w", "n", "d"} {
		tbl[n] = fmt.Sprintf("t%d", e.class("ddl_dc_"+n).OID)
	}
	e.x.Conn.Data = e.x.Fn // the expression index calls a function
	e.end("COMMIT")
	conn := e.x.Conn
	run := func(sql string, code string) {
		t.Helper()
		sql = tableNames.ReplaceAllStringFunc(sql, func(n string) string { return tbl[strings.ToLower(n)] })
		_, err := conn.Exec(ctx, sql)
		var pe *pgerr.Error
		ok := errors.As(err, &pe)
		switch {
		case code == "" && err != nil:
			t.Errorf("%s: %v", sql, err)
		case code != "" && (!ok || pe.Code != code):
			t.Errorf("%s: %v, want %s", sql, err, code)
		}
	}
	const (
		unique, notNull, fk = pgerr.UniqueViolation, pgerr.NotNullViolation, pgerr.ForeignKeyViolation
	)
	// The statements of data_constraints.sql, in order, with the SQLSTATE of data_constraints.out.
	run(`INSERT INTO P VALUES (1, 'x', 1, 1), (2, 'y', 1, 2), (3, NULL, NULL, 1), (4, NULL, NULL, 1)`, "")
	run(`INSERT INTO P VALUES (1, 'z', 5, 5)`, unique)
	run(`INSERT INTO P VALUES (NULL, 'z', 5, 5)`, notNull)
	run(`INSERT INTO P VALUES (5, 'x', 5, 5)`, unique)
	run(`INSERT INTO P VALUES (5, 'z', 1, 2)`, unique)
	run(`INSERT INTO U VALUES (NULL, 'a'), (1, 'b ')`, "")
	run(`INSERT INTO U VALUES (NULL, 'c')`, unique) // NULLS NOT DISTINCT
	run(`INSERT INTO U VALUES (2, 'b')`, unique)    // char(3): trailing blanks do not count
	run(`INSERT INTO F VALUES (1, 'x', 1, 1), (NULL, NULL, NULL, NULL), (2, 'y', 9, NULL)`, "")
	run(`INSERT INTO F VALUES (9, NULL, NULL, NULL)`, fk)
	run(`INSERT INTO F VALUES (NULL, 'q', NULL, NULL)`, fk)
	// The deferred foreign key is checked at COMMIT, which then fails and leaves the transaction open.
	run(`BEGIN`, "")
	run(`INSERT INTO F VALUES (NULL, NULL, 9, 9)`, "")
	if got := queryRows(t, conn, `SELECT count(*) FROM `+tbl["f"]); got[0][0] != "4" {
		t.Errorf("rows of ddl_dc_f in the transaction: %s, want 4", got[0][0])
	}
	run(`COMMIT`, fk)
	run(`ROLLBACK`, "")
	run(`DELETE FROM P WHERE c1 = 1`, "")
	run(`UPDATE P SET c2 = 'yy' WHERE c1 = 2`, "")
	got := queryRows(t, conn, `SELECT ifnull(c1, 'null'), ifnull(c2, 'null'), ifnull(c3, 'null'), ifnull(c4, 'null') FROM `+tbl["f"]+` ORDER BY 1`)
	if want := [][]string{{"2", "null", "9", "null"}, {"null", "null", "null", "null"}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rows of ddl_dc_f after the DELETE and the UPDATE: %v, want %v", got, want)
	}
	if got := queryRows(t, conn, `PRAGMA foreign_key_check`); len(got) != 0 {
		t.Errorf("foreign_key_check: %v", got)
	}

	// A char(n) key is the parent key of a char(n) column, whose trailing blanks do not count.
	run(`INSERT INTO K VALUES ('b')`, "")
	run(`INSERT INTO KF VALUES ('b  ')`, "")
	run(`INSERT INTO KF VALUES ('c')`, fk)
	run(`INSERT INTO K VALUES ('b  ')`, unique)
	// Only the key columns of a unique index with INCLUDE count.
	run(`INSERT INTO I VALUES (1, 'x', 1), (2, 'x', 1)`, "")
	run(`INSERT INTO I VALUES (1, 'y', 1)`, unique)
	// An expression and a predicate: the callback runs in the statement.
	run(`INSERT INTO E VALUES ('A')`, "")
	run(`INSERT INTO E VALUES ('a')`, unique)
	run(`INSERT INTO W VALUES (-1), (-1), (1)`, "")
	run(`INSERT INTO W VALUES (1)`, unique)
	// NULLS NOT DISTINCT over two columns, one of them NULL, or both.
	run(`INSERT INTO N VALUES (1, NULL), (NULL, 1), (NULL, NULL)`, "")
	run(`INSERT INTO N VALUES (1, NULL)`, unique)
	run(`INSERT INTO N VALUES (NULL, 1)`, unique)
	run(`INSERT INTO N VALUES (NULL, NULL)`, unique)
	run(`INSERT INTO N VALUES (1, 1), (0, 0)`, "")
	run(`INSERT INTO D VALUES (1, 1), (NULL, 1), (NULL, 2)`, "")
	run(`INSERT INTO D VALUES (NULL, 1)`, "") // NULLs are distinct in a unique index
	run(`INSERT INTO D VALUES (1, 1)`, unique)
}

// TestDropRefusedByForeignKey and the drop of what constraints depend on run the end of constraints.sql.
func TestDropConstraintDependents(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_con_p (a integer PRIMARY KEY, b text UNIQUE, c integer, d integer, UNIQUE (c, d))`)
	e.run(`CREATE TABLE ddl_con_f (x integer REFERENCES ddl_con_p, y text REFERENCES ddl_con_p (b) ON DELETE CASCADE ON UPDATE SET NULL, z integer, w integer,
		v bigint CONSTRAINT ddl_con_f_v REFERENCES ddl_con_p (a) ON DELETE RESTRICT, FOREIGN KEY (z, w) REFERENCES ddl_con_p (c, d) DEFERRABLE INITIALLY DEFERRED)`)
	e.run(`CREATE TABLE ddl_con_self (id integer PRIMARY KEY, parent integer REFERENCES ddl_con_self)`)
	p, f := e.ids(2200, "ddl_con_p"), e.ids(2200, "ddl_con_f")
	pkey := e.class("ddl_con_p_pkey").OID
	e.wantDrop(`DROP INDEX ddl_con_p_pkey`, "2BP01", `cannot drop index ddl_con_p_pkey because constraint ddl_con_p_pkey on table ddl_con_p requires it`, "",
		"You can drop constraint ddl_con_p_pkey on table ddl_con_p instead.")
	e.wantDrop(`DROP TABLE ddl_con_p`, "2BP01", `cannot drop table ddl_con_p because other objects depend on it`,
		"constraint ddl_con_f_x_fkey on table ddl_con_f depends on table ddl_con_p\nconstraint ddl_con_f_y_fkey on table ddl_con_f depends on table ddl_con_p\n"+
			"constraint ddl_con_f_v on table ddl_con_f depends on table ddl_con_p\nconstraint ddl_con_f_z_w_fkey on table ddl_con_f depends on table ddl_con_p", cascadeHint)
	// The constraint of a table that stays is dropped on its own: its index goes with it, and so does a foreign key that needs the index.
	tag, err := e.exec(`DROP TABLE ddl_con_p CASCADE`)
	if err != nil || tag != "DROP TABLE" {
		t.Fatalf("DROP TABLE CASCADE: %q, %v", tag, err)
	}
	e.wantNotices(`DROP TABLE ddl_con_p CASCADE`, "drop cascades to 4 other objects|drop cascades to constraint ddl_con_f_x_fkey on table ddl_con_f\n"+
		"drop cascades to constraint ddl_con_f_y_fkey on table ddl_con_f\ndrop cascades to constraint ddl_con_f_v on table ddl_con_f\n"+
		"drop cascades to constraint ddl_con_f_z_w_fkey on table ddl_con_f")
	e.wantCleanedUp("DROP TABLE CASCADE", p)
	if got := e.constraints(e.class("ddl_con_f").OID); len(got) != 0 {
		t.Errorf("constraints of ddl_con_f after the cascade: %v", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_con_p\_%' ESCAPE '\' OR relname = 'ddl_con_p'`); got != "0" {
		t.Errorf("%s relations of ddl_con_p remain", got)
	}
	if e.exists("pg_class", "oid", fmt.Sprint(pkey)) {
		t.Error("the index of the primary key remains")
	}
	e.run(`DROP TABLE ddl_con_self`)
	e.run(`DROP TABLE ddl_con_f`)
	e.wantCleanedUp("DROP TABLE", f)
}

func TestDropIndex(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_index_t (a integer, b text, c integer)`)
	for _, sql := range []string{
		`CREATE INDEX ddl_index_e ON ddl_index_t (lower(b))`,
		`CREATE INDEX ddl_index_p ON ddl_index_t (c) WHERE c > 0`,
		`CREATE UNIQUE INDEX ddl_index_nnd ON ddl_index_t (c) NULLS NOT DISTINCT`,
		`CREATE INDEX ddl_index_g ON ddl_index_t USING brin (c)`,
		`CREATE INDEX ddl_index_desc ON ddl_index_t (a DESC, b)`,
	} {
		e.run(sql)
	}
	gone := func(name string, oid uint32) {
		t.Helper()
		for _, q := range []string{
			`SELECT count(*) FROM pg_class WHERE oid = %[1]d`,
			`SELECT count(*) FROM pg_attribute WHERE attrelid = %[1]d`,
			`SELECT count(*) FROM pg_index WHERE indexrelid = %[1]d`,
			`SELECT count(*) FROM pg_depend WHERE objid = %[1]d OR refobjid = %[1]d`,
			`SELECT count(*) FROM sqlite_schema WHERE name GLOB 'i%[1]d*'`,
		} {
			if n := e.scalar(fmt.Sprintf(q, oid)); n != "0" {
				t.Errorf("%s: %s = %s, want 0", name, fmt.Sprintf(q, oid), n)
			}
		}
	}
	for _, name := range []string{"ddl_index_e", "ddl_index_nnd", "ddl_index_g"} {
		oid := e.class(name).OID
		if name == "ddl_index_nnd" && e.scalar(`SELECT count(*) FROM sqlite_schema WHERE name GLOB ?`, fmt.Sprintf("i%d*", oid)) != "2" {
			t.Fatal("a NULLS NOT DISTINCT index has no second SQLite index")
		}
		tag, err := e.exec(`DROP INDEX ` + name)
		if err != nil || tag != "DROP INDEX" || len(e.notices) != 0 {
			t.Fatalf("DROP INDEX %s: %q, %v, notices %v", name, tag, err, e.notices)
		}
		gone(name, oid)
		e.checkPhys()
	}
	// The table keeps relhasindex: PostgreSQL leaves it to VACUUM.
	if !e.class("ddl_index_t").HasIndex {
		t.Error("relhasindex is false after DROP INDEX")
	}
	e.wantDrop(`DROP INDEX ddl_index_nosuch, ddl_index_p`, "42704", `index "ddl_index_nosuch" does not exist`, "", "")
	if !e.exists("pg_class", "relname", "ddl_index_p") {
		t.Error("an index was dropped by a DROP INDEX that failed")
	}
	if _, err := e.exec(`DROP INDEX IF EXISTS ddl_index_nosuch, ddl_index_p`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices(`DROP INDEX IF EXISTS`, `index "ddl_index_nosuch" does not exist, skipping`)
	if e.exists("pg_class", "relname", "ddl_index_p") {
		t.Error("DROP INDEX IF EXISTS did not drop the index that exists")
	}
	e.wantDrop(`DROP TABLE ddl_index_desc`, "42809", `"ddl_index_desc" is not a table`, "", "Use DROP INDEX to remove an index.")
	e.wantDrop(`DROP INDEX ddl_index_t`, "42809", `"ddl_index_t" is not an index`, "", "Use DROP TABLE to remove a table.")
	e.wantDrop(`DROP INDEX pg_class_oid_index`, "42501", `permission denied: "pg_class_oid_index" is a system catalog`, "", "")
	if got := e.scalar(`SELECT group_concat(c.relname) FROM (SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = ? ORDER BY c.relname) c`,
		int64(e.class("ddl_index_t").OID)); got != "ddl_index_desc" {
		t.Errorf("indexes left: %s, want ddl_index_desc", got)
	}

	// A table takes its indexes with it, and so does a schema.
	t1 := e.ids(2200, "ddl_index_t")
	idx := e.class("ddl_index_desc").OID
	e.run(`DROP TABLE ddl_index_t`)
	gone("ddl_index_desc", idx)
	e.wantCleanedUp("DROP TABLE", t1)
	e.run(`CREATE SCHEMA ddl_index_s CREATE TABLE t (a integer) CREATE INDEX ON t (a)`)
	if _, err := e.exec(`DROP SCHEMA ddl_index_s CASCADE`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices(`DROP SCHEMA CASCADE`, `drop cascades to table ddl_index_s.t`)
	if got := e.scalar(`SELECT count(*) FROM pg_index i LEFT JOIN pg_class c ON c.oid = i.indrelid WHERE c.oid IS NULL`); got != "0" {
		t.Errorf("%s pg_index rows of a missing table", got)
	}
	e.checkPhys()
}

// TestDropConstraintTakesItsIndex: a constraint that is dropped while its table stays takes its index
// with it, and the table that stays has no trace of either.
func TestDropConstraintTakesItsIndex(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ci (a integer PRIMARY KEY, b integer UNIQUE NULLS NOT DISTINCT, c integer)`)
	cons := e.constraints(e.class("ddl_ci").OID)
	for _, name := range []string{"ddl_ci_b_key", "ddl_ci_pkey"} {
		ix := e.class(name).OID
		if err := performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{con(cons[name].OID)}, nodes.DROP_RESTRICT); err != nil {
			t.Fatal(err)
		}
		e.checkPhys()
		if e.exists("pg_class", "oid", fmt.Sprint(ix)) || e.exists("pg_index", "indexrelid", fmt.Sprint(ix)) || e.exists("pg_constraint", "conname", name) ||
			e.scalar(`SELECT count(*) FROM pg_depend WHERE objid = ? OR refobjid = ?`, int64(ix), int64(ix)) != "0" {
			t.Errorf("%s: the index or the constraint remains", name)
		}
	}
	if got := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND tbl_name GLOB 't[0-9]*' AND name GLOB 'i[0-9]*'`); got != "0" {
		t.Errorf("%s SQLite indexes remain", got)
	}
	// The not-null constraint stays: dropping the primary key does not drop it (it is its own object).
	if n := e.constraints(e.class("ddl_ci").OID)["ddl_ci_a_not_null"]; n == nil {
		t.Error("the not-null constraint of the primary key went with it")
	}
	e.run(`DROP TABLE ddl_ci`)
}

// TestDropParentOfRows is V3: SQLite's DROP TABLE deletes the rows first, which fires the foreign key
// actions and checks of the tables that refer to it. A parent is therefore dropped after the foreign
// keys of the children that stay are removed from their SQLite tables, whatever the order in which a
// statement names the tables, and the rows of a child that stays are not touched.
func TestDropParentOfRows(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_v3p (a integer PRIMARY KEY, b integer UNIQUE)`)
	e.run(`CREATE TABLE ddl_v3c (x integer REFERENCES ddl_v3p ON DELETE CASCADE, y integer REFERENCES ddl_v3p (b) ON DELETE SET NULL ON UPDATE CASCADE)`)
	e.run(`CREATE TABLE ddl_v3s (id integer PRIMARY KEY, parent integer REFERENCES ddl_v3s ON DELETE CASCADE)`)
	p, c, s := fmt.Sprintf("t%d", e.class("ddl_v3p").OID), fmt.Sprintf("t%d", e.class("ddl_v3c").OID), fmt.Sprintf("t%d", e.class("ddl_v3s").OID)
	e.end("COMMIT")
	for _, sql := range []string{
		`INSERT INTO ` + p + ` VALUES (1, 10), (2, 20)`,
		`INSERT INTO ` + c + ` VALUES (1, 10), (2, 20), (NULL, NULL)`,
		`INSERT INTO ` + s + ` VALUES (1, NULL), (2, 1), (3, 2)`,
	} {
		if _, err := e.x.Conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, w := range []struct {
		drop      string
		childRows string // the rows of the child that stay, "" if the child goes
	}{
		{`DROP TABLE ddl_v3p CASCADE`, "1,10;2,20;null,null"},
		{`DROP TABLE ddl_v3p, ddl_v3c`, ""},
		{`DROP TABLE ddl_v3c, ddl_v3p`, ""},
		{`DROP TABLE ddl_v3c`, ""},
		{`DROP TABLE ddl_v3s`, ""},
		{`DROP TABLE ddl_v3s, ddl_v3p CASCADE`, "1,10;2,20;null,null"},
	} {
		e.begin()
		if _, err := e.exec(w.drop); err != nil {
			t.Fatalf("%s: %v", w.drop, err)
		}
		e.notices = nil
		e.checkPhys()
		if w.childRows != "" {
			var got []string
			for _, r := range e.rows(`SELECT ifnull(c1, 'null'), ifnull(c2, 'null') FROM ` + c + ` ORDER BY 1`) {
				got = append(got, r[0]+","+r[1])
			}
			if strings.Join(got, ";") != w.childRows {
				t.Errorf("%s: rows of the child %s, want %s", w.drop, strings.Join(got, ";"), w.childRows)
			}
		}
		e.end("ROLLBACK")
	}
	e.begin()
	e.checkPhys()
}

// TestForeignKeyBetweenCompareKinds: a char(n) column and a column of another type are compared in
// SQLite by different rules (RTRIM, BINARY) from PostgreSQL's cast, so a foreign key between them is 0A000 in
// either direction; two char(n) columns are fine.
func TestForeignKeyBetweenCompareKinds(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_fk_t (a text PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_fk_c (a char(3) PRIMARY KEY)`)
	e.settle()
	e.wantFail(`CREATE TABLE ddl_fk_x (a char(3) REFERENCES ddl_fk_t)`, "0A000", `foreign keys between columns of types character and text are not supported in pqlite yet`, "")
	e.wantFail(`CREATE TABLE ddl_fk_x (a text REFERENCES ddl_fk_c ON UPDATE CASCADE)`, "0A000", `foreign keys between columns of types text and character are not supported in pqlite yet`, "")
	e.run(`CREATE TABLE ddl_fk_y (a char(5) REFERENCES ddl_fk_c)`)
	e.run(`CREATE TABLE ddl_fk_z (a varchar(3) REFERENCES ddl_fk_t)`)
}

// TestNotEnforcedForeignKey runs the ddl_con_ne case of constraints.sql: a NOT ENFORCED foreign key is
// in pg_constraint with conenforced and convalidated false and the dependencies of an enforced one, and
// SQLite does not have it.
func TestNotEnforcedForeignKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_ne_p (a integer PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_ne (a integer REFERENCES ddl_ne_p NOT ENFORCED, b integer, CONSTRAINT ddl_ne_b FOREIGN KEY (b) REFERENCES ddl_ne_p ENFORCED)`)
	ne := e.class("ddl_ne")
	cons := e.constraints(ne.OID)
	for name, w := range map[string][2]bool{"ddl_ne_a_fkey": {false, false}, "ddl_ne_b": {true, true}} {
		c := cons[name]
		if c == nil || c.Enforced != w[0] || c.Validated != w[1] || c.Type != 'f' {
			t.Errorf("%s: %+v, want conenforced %v and convalidated %v", name, c, w[0], w[1])
		}
	}
	for name, col := range map[string]string{"ddl_ne_a_fkey": "1", "ddl_ne_b": "2"} {
		want := []string{"a:ddl_ne." + col, "n:ddl_ne_p.1", "n:ddl_ne_p_pkey.0"}
		if got := e.depList(con(cons[name].OID)); !slices.Equal(got, want) {
			t.Errorf("%s: dependencies %v, want %v", name, got, want)
		}
	}
	got, err := PhysDDL(ctx, e.x.Tx.Snapshot, ne.OID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, fmt.Sprintf("k%d", cons["ddl_ne_a_fkey"].OID)) || !strings.Contains(got, fmt.Sprintf("k%d FOREIGN KEY (c2)", cons["ddl_ne_b"].OID)) {
		t.Errorf("PhysDDL %s: want the enforced foreign key only", got)
	}
	// Dropping the parent takes both, and the child is installed again without them.
	e.run(`DROP TABLE ddl_ne_p CASCADE`)
	if got := e.constraints(ne.OID); len(got) != 0 {
		t.Errorf("constraints of ddl_ne after the cascade: %v", got)
	}
}

// TestCreateTableCheckNotValid: CREATE TABLE marks its CHECK constraints valid unless NOT ENFORCED,
// whatever NOT VALID says (transformCheckConstraints, parse_utilcmd.c:2970-2986).
func TestCreateTableCheckNotValid(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_cnv (a integer, CONSTRAINT ddl_cnv_a CHECK (a > 0) NOT VALID, CONSTRAINT ddl_cnv_b CHECK (a < 9) NOT ENFORCED)`)
	cons := e.constraints(e.class("ddl_cnv").OID)
	for name, w := range map[string][2]bool{"ddl_cnv_a": {true, true}, "ddl_cnv_b": {false, false}} {
		c := cons[name]
		if c == nil || c.Enforced != w[0] || c.Validated != w[1] {
			t.Errorf("%s: %+v, want conenforced %v and convalidated %v", name, c, w[0], w[1])
		}
	}
}
