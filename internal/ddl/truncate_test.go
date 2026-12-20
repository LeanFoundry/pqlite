package ddl

import (
	"fmt"
	"testing"
)

func TestTruncate(t *testing.T) {
	e := newEnv(t)
	var calls []string
	e.x.SeqAltered = func(oid uint32, rewrote bool) { calls = append(calls, fmt.Sprint(oid, rewrote)) }
	e.run(`CREATE TABLE ddl_tr_a (id serial PRIMARY KEY, v int)`)
	e.run(`CREATE TABLE ddl_tr_b (id int DEFAULT nextval('ddl_tr_a_id_seq'))`)
	e.insertRows("ddl_tr_a", "c1, c2", "(1, 1)", "(2, 2)")
	cl := e.class("ddl_tr_a_id_seq")
	calls = nil // the OWNED BY of serial
	if _, err := e.x.Conn.Exec(ctxb, fmt.Sprintf(`UPDATE t%d SET c1 = 2, c2 = 31, c3 = 1`, cl.OID)); err != nil {
		t.Fatal(err)
	}

	// Without RESTART IDENTITY the sequence is left as it is.
	tag, err := e.exec(`TRUNCATE ddl_tr_a`)
	if err != nil || tag != "TRUNCATE TABLE" {
		t.Fatalf("TRUNCATE = %q, %v", tag, err)
	}
	if n := e.scalar(fmt.Sprintf(`SELECT count(*) FROM t%d`, e.class("ddl_tr_a").OID)); n != "0" {
		t.Errorf("%s rows left", n)
	}
	if got := e.seqRow("ddl_tr_a_id_seq"); got != "2 31 1" || len(calls) != 0 {
		t.Errorf("sequence %s, hook calls %v", got, calls)
	}

	// The sequence that the table owns goes back to its start in a new file; one that only the default of
	// another table uses does not.
	e.run(`TRUNCATE ddl_tr_b RESTART IDENTITY`)
	if got := e.seqRow("ddl_tr_a_id_seq"); got != "2 31 1" || len(calls) != 0 {
		t.Errorf("sequence %s, hook calls %v", got, calls)
	}
	e.run(`TRUNCATE ddl_tr_a RESTART IDENTITY`)
	if got := e.seqRow("ddl_tr_a_id_seq"); got != "1 0 0" {
		t.Errorf("sequence %s, want 1 0 0", got)
	}
	if re := e.class("ddl_tr_a_id_seq"); re.FileNode == cl.FileNode {
		t.Errorf("relfilenode %d is the old one", re.FileNode)
	}
	if want := fmt.Sprint([]string{fmt.Sprint(cl.OID, " true")}); fmt.Sprint(calls) != want {
		t.Errorf("hook calls %v, want %s", calls, want)
	}

	// The tables in the notices are those that reference, in OID order.
	e.run(`CREATE TABLE ddl_tr_c (a int REFERENCES ddl_tr_a)`)
	e.run(`CREATE TABLE ddl_tr_d (a int REFERENCES ddl_tr_a)`)
	e.run(`CREATE TABLE ddl_tr_e (a int, b int, FOREIGN KEY (a) REFERENCES ddl_tr_a, FOREIGN KEY (b) REFERENCES ddl_tr_a)`)
	e.notices = nil
	e.run(`TRUNCATE ddl_tr_a CASCADE`)
	e.wantNotices(`TRUNCATE ddl_tr_a CASCADE`, `truncate cascades to table "ddl_tr_c"`, `truncate cascades to table "ddl_tr_d"`, `truncate cascades to table "ddl_tr_e"`)
	e.run(`TRUNCATE ddl_tr_a, ddl_tr_c, ddl_tr_d, ddl_tr_e, ddl_tr_a`)
	e.wantNotices(`TRUNCATE all`)

	// The checks of the lookup, which come before the key check.
	e.fails(`TRUNCATE ddl_tr_a, ddl_tr_nosuch`, "42P01", `relation "ddl_tr_nosuch" does not exist`)
	e.fails(`TRUNCATE nosuchschema.ddl_tr_a`, "3F000", `schema "nosuchschema" does not exist`)
	e.fails(`TRUNCATE ddl_tr_a_id_seq`, "42809", `"ddl_tr_a_id_seq" is not a table`)
	e.fails(`TRUNCATE ddl_tr_a_pkey`, "42809", `"ddl_tr_a_pkey" is not a table`)
	e.fails(`TRUNCATE pg_class`, "42501", `permission denied: "pg_class" is a system catalog`)
	e.fails(`TRUNCATE ddl_tr_a`, "0A000", "cannot truncate a table referenced in a foreign key constraint")
}

// A temp table of another session cannot be truncated.
func TestTruncateOtherTemp(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_tr_t (a int)`)
	temp := e.classIn(e.tempOID(), "ddl_tr_t")
	if _, err := e.x.Conn.Exec(ctxb, fmt.Sprintf(`INSERT INTO t%d (c1) VALUES (1)`, temp.OID)); err != nil {
		t.Fatal(err)
	}
	e.run(`TRUNCATE ddl_tr_t`)
	if n := e.scalar(fmt.Sprintf(`SELECT count(*) FROM t%d`, temp.OID)); n != "0" {
		t.Errorf("%s rows left", n)
	}
	e.settle()
	e.x.Path.Temp = 0 // the session that owns pg_temp_0 is another one
	_, err := e.exec(`TRUNCATE pg_temp_0.ddl_tr_t`)
	wantErr(t, err, "0A000", "cannot truncate temporary tables of other sessions")
}
