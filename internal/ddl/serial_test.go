package ddl

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// defaultOf is the stored DEFAULT of column num of the table rel, which must be a call of nextval on a
// regclass constant, perhaps under the cast to the type of the column; it returns the OID of that constant.
func (e *env) defaultOf(rel uint32, num int16) uint32 {
	e.t.Helper()
	defs, err := e.x.Tx.AttrDefs(ctxb, rel)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, d := range defs {
		if d.Num != num {
			continue
		}
		n, err := analyze.UnmarshalNode(d.Bin)
		if err != nil {
			e.t.Fatal(err)
		}
		f, ok := n.(*analyze.FuncExpr)
		// nextval returns bigint: the default of an integer or smallint column wraps it in the cast.
		if ok && f.FuncID != pgoid.F_NEXTVAL && len(f.Args) == 1 {
			f, ok = f.Args[0].(*analyze.FuncExpr)
		}
		if !ok || f.FuncID != pgoid.F_NEXTVAL || len(f.Args) != 1 {
			e.t.Fatalf("default of column %d is %T %+v, want nextval(regclass)", num, n, n)
		}
		k, ok := f.Args[0].(*analyze.Const)
		if !ok || k.Type != pgoid.REGCLASSOID {
			e.t.Fatalf("argument of nextval is %T %+v, want a regclass constant", f.Args[0], f.Args[0])
		}
		return uint32(k.Val.(int64))
	}
	e.t.Fatalf("column %d has no pg_attrdef row", num)
	return 0
}

// TestSerialColumn: transformColumnDefinition (parse_utilcmd.c:591) and generateSerialExtraStmts
// (parse_utilcmd.c:390) give each serial column a sequence of the column's type that is created
// before the table, the default nextval('<schema>.<sequence>'::regclass), NOT NULL, the sequence's
// auto dependency on the column and the default's normal dependency on the sequence. The queries
// are those of tests/golden/ddl/serial.sql.
func TestSerialColumn(t *testing.T) {
	e := newEnv(t)
	tag, err := e.exec(`CREATE TABLE ddl_serial_t (a serial, b bigserial PRIMARY KEY, c smallserial, d integer)`)
	if err != nil || tag != "CREATE TABLE" {
		t.Fatalf("CREATE TABLE: %q, %v", tag, err)
	}
	e.checkPhys()
	tbl := e.class("ddl_serial_t")
	for _, c := range []struct{ sql, want string }{
		{`SELECT relname, relkind FROM pg_class WHERE relname LIKE 'ddl_serial_t%' ORDER BY 1`,
			"[[ddl_serial_t r] [ddl_serial_t_a_seq S] [ddl_serial_t_b_seq S] [ddl_serial_t_c_seq S] [ddl_serial_t_pkey i]]"},
		{`SELECT c.relname, s.seqtypid, s.seqstart, s.seqmax, s.seqmin FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid WHERE c.relname LIKE 'ddl_serial_t%' ORDER BY 1`,
			"[[ddl_serial_t_a_seq 23 1 2147483647 1] [ddl_serial_t_b_seq 20 1 9223372036854775807 1] [ddl_serial_t_c_seq 21 1 32767 1]]"},
		{fmt.Sprintf(`SELECT attname, atttypid, attnotnull, atthasdef FROM pg_attribute WHERE attrelid = %d AND attnum > 0 ORDER BY attnum`, tbl.OID),
			"[[a 23 1 1] [b 20 1 1] [c 21 1 1] [d 23 0 0]]"},
		{fmt.Sprintf(`SELECT d.deptype, a.attname, s.relname FROM pg_depend d JOIN pg_attrdef ad ON d.classid = 2604 AND d.objid = ad.oid JOIN pg_attribute a ON a.attrelid = ad.adrelid AND a.attnum = ad.adnum
			JOIN pg_class s ON d.refclassid = 1259 AND s.oid = d.refobjid AND s.relkind = 'S' WHERE ad.adrelid = %d ORDER BY a.attnum`, tbl.OID),
			"[[n a ddl_serial_t_a_seq] [n b ddl_serial_t_b_seq] [n c ddl_serial_t_c_seq]]"},
		{fmt.Sprintf(`SELECT conname, contype FROM pg_constraint WHERE conrelid = %d ORDER BY 1`, tbl.OID),
			"[[ddl_serial_t_a_not_null n] [ddl_serial_t_b_not_null n] [ddl_serial_t_c_not_null n] [ddl_serial_t_pkey p]]"},
	} {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
	// The default points at the sequence of its column; the sequence belongs to the column and is owned by
	// the table's owner in the table's schema.
	for i, col := range []string{"a", "b", "c"} {
		seq := e.class("ddl_serial_t_" + col + "_seq")
		if got := e.defaultOf(tbl.OID, int16(i+1)); got != seq.OID {
			t.Errorf("default of %s names relation %d, want %d", col, got, seq.OID)
		}
		if got, want := e.relDeps(relObj(seq.OID)), fmt.Sprintf("a%d", i+1); got != want {
			t.Errorf("dependencies of the sequence of %s: %q, want %q", col, got, want)
		}
		if seq.Namespace != tbl.Namespace || seq.Owner != tbl.Owner || seq.Persistence != 'p' {
			t.Errorf("sequence of %s: %+v", col, *seq)
		}
		// R38: a sequence is created before its table and the sequences in the order of their columns.
		if seq.OID >= tbl.OID || (i > 0 && seq.OID <= e.class("ddl_serial_t_"+[]string{"a", "b", "c"}[i-1]+"_seq").OID) {
			t.Errorf("sequence of %s has OID %d, table %d", col, seq.OID, tbl.OID)
		}
	}
	if got := e.seqRow("ddl_serial_t_c_seq"); got != "1 0 0" {
		t.Errorf("data of the sequence %s, want 1 0 0", got)
	}

	// The type name is the one the parser gives, whatever its case; other spellings and a modifier.
	e.run(`CREATE TABLE ddl_serial_n (a SERIAL, b serial4, c serial8, d serial2)`)
	if got := fmt.Sprint(e.rows(`SELECT s.seqtypid FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid WHERE c.relname LIKE 'ddl_serial_n%' ORDER BY c.relname`)); got != "[[23] [23] [20] [21]]" {
		t.Errorf("sequence types of serial, serial4, serial8, serial2: %s", got)
	}
	e.wantExec(`CREATE TABLE ddl_serial_e (a serial(3))`, "42601", `type modifier is not allowed for type "integer"`, "serial(3)")

	// Errors: serial[] first, in transformColumnDefinition; no sequence is left over by any of them.
	pe := e.wantExec(`CREATE TABLE ddl_serial_e (a serial[])`, "0A000", "array of serial is not implemented", "serial[]")
	if pe.Detail != "" {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	// The default that serial adds comes last, so it is the second one and has no position.
	e.wantExec(`CREATE TABLE ddl_serial_e (a serial DEFAULT 1)`, "42601", `multiple default values specified for column "a" of table "ddl_serial_e"`, "")
	e.wantExec(`CREATE TABLE ddl_serial_e (a serial NULL)`, "42601", `conflicting NULL/NOT NULL declarations for column "a" of table "ddl_serial_e"`, "NULL")
	e.wantExec(`CREATE TABLE ddl_serial_e (a serial NOT NULL NO INHERIT)`, "42601", `conflicting NO INHERIT declarations for not-null constraints on column "a"`, "")
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial_e%'`); n != "0" {
		t.Errorf("%s relations left by the failed statements", n)
	}

	// NOT NULL, as written or implied, and a NOT NULL of the table, give one constraint.
	e.run(`CREATE TABLE ddl_serial_k (a serial NOT NULL, b serial CONSTRAINT bnn NOT NULL, c serial, NOT NULL c)`)
	if got := fmt.Sprint(e.rows(fmt.Sprintf(`SELECT conname FROM pg_constraint WHERE conrelid = %d ORDER BY 1`, e.class("ddl_serial_k").OID))); got != "[[bnn] [ddl_serial_k_a_not_null] [ddl_serial_k_c_not_null]]" {
		t.Errorf("constraints %s", got)
	}

	// A sequence that is used by the default cannot be dropped, and with CASCADE the default goes.
	pe = e.wantExec(`DROP SEQUENCE ddl_serial_t_a_seq`, "2BP01", "cannot drop sequence ddl_serial_t_a_seq because other objects depend on it", "")
	if pe.Detail != "default value for column a of table ddl_serial_t depends on sequence ddl_serial_t_a_seq" || pe.Hint != cascadeHint {
		t.Errorf("DETAIL %q HINT %q", pe.Detail, pe.Hint)
	}
	if _, err := e.exec(`DROP SEQUENCE ddl_serial_t_a_seq CASCADE`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices("DROP SEQUENCE CASCADE", "drop cascades to default value for column a of table ddl_serial_t")
	if got := fmt.Sprint(e.rows(fmt.Sprintf(`SELECT attname, atthasdef FROM pg_attribute WHERE attrelid = %d AND attnum > 0 ORDER BY attnum`, tbl.OID))); got != "[[a 0] [b 1] [c 1] [d 0]]" {
		t.Errorf("atthasdef after the cascade: %s", got)
	}
	e.checkPhys()

	// An error after the sequences are made (the session rolls the statement back): the sequences, which
	// are made before the table, go with it.
	e.end("COMMIT")
	e.begin()
	for _, c := range []struct{ sql, code, msg, at string }{
		{`CREATE TABLE ddl_serial_e (a serial, b int, a int)`, "42701", `column "a" specified more than once`, ""},
		{`CREATE TABLE ddl_serial_e (a SETOF serial)`, "42P16", `column "a" cannot be declared SETOF`, ""},
		{`CREATE TABLE ddl_serial_e (a serial, b SETOF bigserial)`, "42P16", `column "b" cannot be declared SETOF`, ""},
		{`CREATE TABLE ddl_serial_e (a serial, b serial) ON COMMIT DROP`, "42P16", "ON COMMIT can only be used on temporary tables", ""},
		{`CREATE TABLE pg_catalog.ddl_serial_e (a serial)`, "42501", `permission denied to create "pg_catalog.ddl_serial_e_a_seq"`, ""},
		{`CREATE TABLE ddl_serial_e (a serial, b int, CHECK (zz > 0))`, "42703", `column "zz" does not exist`, "zz"},
		{`CREATE TABLE ddl_serial_e (a serial, b int PRIMARY KEY, FOREIGN KEY (b, yy) REFERENCES ddl_serial_t (b, b))`, "42703", `column "yy" referenced in foreign key constraint does not exist`, ""},
	} {
		e.wantExec(c.sql, c.code, c.msg, c.at)
		e.end("ROLLBACK")
		e.begin()
		if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial_e%'`); n != "0" {
			t.Errorf("%s: %s relations left after the rollback", c.sql, n)
		}
		if n := e.scalar(`SELECT count(*) FROM pg_sequence s LEFT JOIN pg_class c ON c.oid = s.seqrelid WHERE c.oid IS NULL`); n != "0" {
			t.Errorf("%s: %s pg_sequence rows without a sequence", c.sql, n)
		}
		e.checkPhys()
	}
}

// TestSerialSequenceNameTaken: ChooseRelationName (indexcmds.c:2627) takes the next free number when the
// name of the sequence is that of a relation of the schema, and the schema is the table's.
func TestSerialSequenceNameTaken(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SEQUENCE ddl_serial_u_a_seq`)
	e.run(`CREATE TABLE ddl_serial_u (a serial)`)
	if got := fmt.Sprint(e.rows(`SELECT relname FROM pg_class WHERE relname LIKE 'ddl_serial_u%' ORDER BY 1`)); got != "[[ddl_serial_u] [ddl_serial_u_a_seq] [ddl_serial_u_a_seq1]]" {
		t.Errorf("relations %s", got)
	}
	if got := e.defaultOf(e.class("ddl_serial_u").OID, 1); got != e.class("ddl_serial_u_a_seq1").OID {
		t.Errorf("default names relation %d, want that of ddl_serial_u_a_seq1", got)
	}
	// A long name is cut so that the whole name has 63 bytes.
	long := strings.Repeat("l", 60)
	e.run(`CREATE TABLE ` + long + ` (a serial)`)
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relkind = 'S' AND length(relname) = 63`); n != "1" {
		t.Errorf("%s sequences with names of 63 bytes", n)
	}

	// In another schema, from CREATE SCHEMA ... CREATE TABLE.
	e.run(`CREATE SCHEMA ddl_serial_s CREATE TABLE t (id serial)`)
	if got := fmt.Sprint(e.rows(`SELECT c.relname, n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_serial_s' ORDER BY 1`)); got != "[[t ddl_serial_s] [t_id_seq ddl_serial_s]]" {
		t.Errorf("relations of the schema %s", got)
	}
	// A schema that needs quotes in the name of the default's constant.
	e.run(`CREATE SCHEMA "Ddl Serial" CREATE TABLE "T 1" ("Id" serial)`)
	if got := fmt.Sprint(e.rows(`SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'Ddl Serial' ORDER BY 1`)); got != "[[T 1] [T 1_Id_seq]]" {
		t.Errorf("relations of the quoted schema %s", got)
	}
	// Created without a schema: in the schema of the table.
	e.run(`CREATE TABLE ddl_serial_s.t2 (id serial)`)
	if got := e.classIn(e.namespace("ddl_serial_s").OID, "t2_id_seq"); got.Kind != 'S' {
		t.Errorf("t2_id_seq is %+v", *got)
	}

	// Two columns whose sequence names come out the same once cut to 63 bytes: the second sequence fails,
	// as in PostgreSQL, because both names are chosen before either sequence exists.
	e.end("COMMIT")
	e.begin()
	same := strings.Repeat("m", 29) + "_" + strings.Repeat("n", 29) + "_seq"
	e.wantExec(`CREATE TABLE `+strings.Repeat("m", 40)+` (`+strings.Repeat("n", 30)+` serial, `+strings.Repeat("n", 30)+`1 serial)`,
		"42P07", `relation "`+same+`" already exists`, "")
	e.end("ROLLBACK")
	e.begin()
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'mmmm%'`); n != "0" {
		t.Errorf("%s relations left after the rollback", n)
	}
}

// TestDropTableDropsOwnedSequence: the sequence of a serial column depends on the column by an auto
// dependency, so the table takes it along, silently; dropping the schema reports the table only.
func TestDropTableDropsOwnedSequence(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_serial_d (a serial, b bigserial, c int)`)
	tbl, a, b := e.class("ddl_serial_d").OID, e.class("ddl_serial_d_a_seq").OID, e.class("ddl_serial_d_b_seq").OID
	tag, err := e.exec(`DROP TABLE ddl_serial_d`)
	if err != nil || tag != "DROP TABLE" {
		t.Fatalf("DROP TABLE: %q, %v", tag, err)
	}
	e.wantNotices("DROP TABLE")
	for _, oid := range []uint32{a, b} {
		e.wantCleanedUp("owned sequence", ids{rel: oid})
		if n := e.scalar(fmt.Sprintf(`SELECT count(*) FROM pg_sequence WHERE seqrelid = %d`, oid)); n != "0" {
			t.Errorf("pg_sequence row of %d is still there", oid)
		}
	}
	e.wantCleanedUp("table", ids{rel: tbl})
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial_d%'`); n != "0" {
		t.Errorf("%s relations are left", n)
	}

	e.run(`CREATE SCHEMA ddl_serial_s CREATE TABLE t (id serial)`)
	if _, err := e.exec(`DROP SCHEMA ddl_serial_s CASCADE`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices("DROP SCHEMA CASCADE", "drop cascades to table ddl_serial_s.t")
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 't%' AND oid >= 16384`); n != "0" {
		t.Errorf("%s relations are left", n)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_sequence s LEFT JOIN pg_class c ON c.oid = s.seqrelid WHERE c.oid IS NULL`); n != "0" {
		t.Errorf("%s pg_sequence rows without a sequence", n)
	}
}

// TestRegclassConstDependency: a regclass constant in an expression is a reference to the relation
// (find_expr_references_walker, dependency.c:1976), so a DEFAULT that names a sequence blocks DROP
// SEQUENCE, and a CHECK that names one does too.
func TestRegclassConstDependency(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SEQUENCE ddl_rc_s`)
	e.run(`CREATE TABLE ddl_rc_t (a bigint DEFAULT nextval('ddl_rc_s'), b int CHECK ('ddl_rc_s'::regclass IS NOT NULL))`)
	tbl, seq := e.class("ddl_rc_t"), e.class("ddl_rc_s")
	if got := fmt.Sprint(e.rows(fmt.Sprintf(`SELECT d.classid, d.deptype FROM pg_depend d WHERE d.refclassid = 1259 AND d.refobjid = %d AND d.refobjsubid = 0 ORDER BY d.classid`, seq.OID))); got != "[[2604 n] [2606 n]]" {
		t.Errorf("dependents of the sequence %s, want the default and the check", got)
	}
	pe := e.wantExec(`DROP SEQUENCE ddl_rc_s`, "2BP01", "cannot drop sequence ddl_rc_s because other objects depend on it", "")
	if want := "default value for column a of table ddl_rc_t depends on sequence ddl_rc_s\nconstraint ddl_rc_t_check on table ddl_rc_t depends on sequence ddl_rc_s"; pe.Detail != want || pe.Hint != cascadeHint {
		t.Errorf("DETAIL %q\nwant %q\nHINT %q", pe.Detail, want, pe.Hint)
	}
	e.checkPhys()
	if _, err := e.exec(`DROP SEQUENCE ddl_rc_s CASCADE`); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(e.rows(fmt.Sprintf(`SELECT attname, atthasdef FROM pg_attribute WHERE attrelid = %d AND attnum > 0 ORDER BY attnum`, tbl.OID))); got != "[[a 0] [b 0]]" {
		t.Errorf("atthasdef %s", got)
	}
	e.checkPhys()
}
