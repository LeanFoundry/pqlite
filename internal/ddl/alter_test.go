package ddl

import (
	"context"
	"database/sql/driver"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// fails runs sql, which must fail with the code and message, and then rolls the transaction back, as the
// session does for a statement that fails after it has written. What the test did before is committed.
func (e *env) fails(sql, code, msg string) *pgerr.Error {
	e.t.Helper()
	e.settle()
	_, err := e.exec(sql)
	pe := wantErr(e.t, err, code, msg)
	e.end("ROLLBACK")
	e.begin()
	e.checkPhys()
	return pe
}

// seqSession gives the nextval of the sequence defaults that a new column backfills: 1, 2, 3 ... for each
// sequence. The real sequences are the session's, and data_alter.sql runs them.
type seqSession struct {
	testdb.NoSequences
	next map[uint32]int64
}

func (s *seqSession) NextVal(oid uint32) (int64, error) {
	s.next[oid]++
	return s.next[oid], nil
}
func (*seqSession) CurrentSetting(string, bool) (string, bool, error) { return "", false, nil }
func (*seqSession) SetConfig(string, *string, bool) (string, error)   { return "", nil }
func (*seqSession) User() string                                      { return "postgres" }
func (*seqSession) Database() string                                  { return "postgres" }
func (*seqSession) CurrentSchema() (string, bool, error)              { return "public", true, nil }

// phys is the SQLite table of the table name in public.
func (e *env) phys(name string) string {
	e.t.Helper()
	return catalog.PhysTable(e.class(name))
}

// live is the names of the columns of a table that are not dropped, in order.
func (e *env) live(name string) []string {
	e.t.Helper()
	var out []string
	for _, r := range e.rows(`SELECT attname FROM pg_attribute WHERE attrelid = ? AND attnum > 0 AND NOT attisdropped ORDER BY attnum`, int64(e.class(name).OID)) {
		out = append(out, r[0])
	}
	return out
}

// lastNotice is the message of the last notice, and clears them.
func (e *env) lastNotice() string {
	e.t.Helper()
	if len(e.notices) == 0 {
		return ""
	}
	n := e.notices[len(e.notices)-1]
	e.notices = nil
	return n.Severity + ": " + n.Message
}

func TestAlterRename(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_rn (a int PRIMARY KEY, b text, c int UNIQUE, d int CHECK (d > 0))`)
	e.run(`CREATE TABLE ddl_rn2 (x int)`)
	oid := e.class("ddl_rn").OID

	// A table: its row type and array type follow.
	if tag, err := e.exec(`ALTER TABLE ddl_rn RENAME TO ddl_rnt`); err != nil || tag != "ALTER TABLE" {
		t.Fatalf("RENAME: %q, %v", tag, err)
	}
	e.checkPhys()
	cl := e.class("ddl_rnt")
	if cl.OID != oid {
		t.Errorf("the OID changed: %d, want %d", cl.OID, oid)
	}
	if got := e.scalar(`SELECT typname FROM pg_type WHERE oid = ?`, int64(cl.Type)); got != "ddl_rnt" {
		t.Errorf("row type %q", got)
	}
	if got := e.scalar(`SELECT a.typname FROM pg_type t JOIN pg_type a ON a.oid = t.typarray WHERE t.oid = ?`, int64(cl.Type)); got != "_ddl_rnt" {
		t.Errorf("array type %q", got)
	}
	e.fails(`ALTER TABLE ddl_rnt RENAME TO ddl_rn2`, "42P07", `relation "ddl_rn2" already exists`)
	e.fails(`ALTER VIEW ddl_rnt RENAME TO ddl_rnx`, "42809", `"ddl_rnt" is not a view`)
	e.fails(`ALTER SEQUENCE ddl_rnt RENAME TO ddl_rnx`, "42809", `"ddl_rnt" is not a sequence`)
	e.fails(`ALTER TABLE pg_class RENAME TO ddl_rnx`, "42501", `permission denied: "pg_class" is a system catalog`)
	e.fails(`ALTER TABLE pg_class RENAME COLUMN relname TO ddl_rnx`, "42501", `permission denied: "pg_class" is a system catalog`)

	// The array type of another table gives way to the new name; another type does not.
	e.run(`ALTER TABLE ddl_rn2 RENAME TO ddl_rn3`)
	e.run(`CREATE TABLE ddl_rn2 (x int)`)
	e.run(`ALTER TABLE ddl_rn3 RENAME TO _ddl_rn2`)
	if got := e.scalar(`SELECT a.typname FROM pg_type t JOIN pg_type a ON a.oid = t.typarray WHERE t.oid = ?`, int64(e.class("ddl_rn2").Type)); got != "__ddl_rn2" {
		t.Errorf("array type of ddl_rn2 after the move %q", got)
	}
	e.fails(`ALTER TABLE ddl_rn2 RENAME TO _ddl_rn2`, "42P07", `relation "_ddl_rn2" already exists`)
	e.run(`DROP TABLE _ddl_rn2`)
	e.run(`DROP TABLE ddl_rn2`)

	// A constraint that an index implements goes with the index, and the other way round.
	e.run(`ALTER INDEX ddl_rn_pkey RENAME TO ddl_rn_pk`)
	cons := e.constraints(oid)
	if c := cons["ddl_rn_pk"]; c == nil || e.class("ddl_rn_pk").OID != c.IndID {
		t.Errorf("constraints %v after renaming the index", slices.Collect(maps.Keys(cons)))
	}
	e.run(`ALTER TABLE ddl_rnt RENAME CONSTRAINT ddl_rn_c_key TO ddl_rn_u`)
	cons = e.constraints(oid)
	if c := cons["ddl_rn_u"]; c == nil || e.class("ddl_rn_u").OID != c.IndID {
		t.Errorf("constraints %v after renaming the constraint", slices.Collect(maps.Keys(cons)))
	}
	e.run(`ALTER TABLE ddl_rnt RENAME CONSTRAINT ddl_rn_d_check TO ddl_rn_dc`)
	if e.constraints(oid)["ddl_rn_dc"] == nil {
		t.Errorf("the CHECK was not renamed")
	}
	e.fails(`ALTER TABLE ddl_rnt RENAME CONSTRAINT ddl_rn_dc TO ddl_rn_pk`, "42710", `constraint "ddl_rn_pk" for relation "ddl_rnt" already exists`)
	e.fails(`ALTER TABLE ddl_rnt RENAME CONSTRAINT nosuch TO x`, "42704", `constraint "nosuch" for table "ddl_rnt" does not exist`)
	e.fails(`ALTER TABLE ddl_rnt RENAME CONSTRAINT ddl_rn_pk TO ddl_rn_u`, "42P07", `relation "ddl_rn_u" already exists`)

	// A column.
	e.run(`ALTER TABLE ddl_rnt RENAME COLUMN b TO bb`)
	if got := e.live("ddl_rnt"); !slices.Equal(got, []string{"a", "bb", "c", "d"}) {
		t.Errorf("columns %v", got)
	}
	e.fails(`ALTER TABLE ddl_rnt RENAME COLUMN nosuch TO x`, "42703", `column "nosuch" does not exist`)
	e.fails(`ALTER TABLE ddl_rnt RENAME COLUMN ctid TO x`, "0A000", `cannot rename system column "ctid"`)
	e.fails(`ALTER TABLE ddl_rnt RENAME COLUMN a TO c`, "42701", `column "c" of relation "ddl_rnt" already exists`)
	e.fails(`ALTER TABLE ddl_rnt RENAME COLUMN a TO xmin`, "42701", `column name "xmin" conflicts with a system column name`)

	// A sequence has no columns to rename.
	e.run(`CREATE SEQUENCE ddl_rn_s`)
	e.run(`ALTER SEQUENCE ddl_rn_s RENAME TO ddl_rn_s2`)
	e.fails(`ALTER TABLE ddl_rn_s2 RENAME COLUMN last_value TO x`, "42809", `cannot rename columns of relation "ddl_rn_s2"`)

	// IF EXISTS.
	for _, sql := range []string{`ALTER TABLE IF EXISTS ddl_nosuch RENAME TO x`, `ALTER TABLE IF EXISTS ddl_nosuch RENAME COLUMN a TO b`,
		`ALTER TABLE IF EXISTS ddl_nosuch RENAME CONSTRAINT a TO b`, `ALTER INDEX IF EXISTS ddl_nosuch RENAME TO x`,
		`ALTER SEQUENCE IF EXISTS ddl_nosuch RENAME TO x`, `ALTER VIEW IF EXISTS ddl_nosuch RENAME TO x`} {
		e.run(sql)
		if got := e.lastNotice(); got != `NOTICE: relation "ddl_nosuch" does not exist, skipping` {
			t.Errorf("%s: notice %q", sql, got)
		}
	}
	e.fails(`ALTER TABLE ddl_nosuch RENAME TO x`, "42P01", `relation "ddl_nosuch" does not exist`)

	// A view renames as a table does.
	e.run(`CREATE VIEW ddl_rn_v AS SELECT a FROM ddl_rnt`)
	e.run(`ALTER VIEW ddl_rn_v RENAME TO ddl_rn_v2`)
	e.run(`ALTER TABLE ddl_rn_v2 RENAME COLUMN a TO aa`)
	if got := e.live("ddl_rn_v2"); !slices.Equal(got, []string{"aa"}) {
		t.Errorf("view columns %v", got)
	}
}

// TestViewSurvivesColumnRename: the stored query of a view names the columns of its table by number,
// so a rename of the table or of a column leaves the view's rule as it is and the view reads the
// renamed column.
func TestViewSurvivesColumnRename(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_vr (a int, b text)`)
	e.run(`CREATE VIEW ddl_vr_v AS SELECT a, b FROM ddl_vr WHERE a < 5`)
	before := e.ruleOf("ddl_vr_v").Action
	e.run(`ALTER TABLE ddl_vr RENAME COLUMN b TO bb`)
	e.run(`ALTER TABLE ddl_vr RENAME TO ddl_vr2`)
	if after := e.ruleOf("ddl_vr_v").Action; after != before {
		t.Errorf("the rule of the view changed")
	}
	q := e.selectStar("ddl_vr_v")
	var names []string
	for _, te := range q.TargetList {
		names = append(names, te.ResName)
	}
	if !slices.Equal(names, []string{"a", "b"}) {
		t.Errorf("columns of the view %v", names)
	}
	// The view still depends on the table's columns, by number.
	e.wantViewDeps("ddl_vr_v", "i:ddl_vr_v.0", "n:ddl_vr2.1", "n:ddl_vr2.2")
	e.fails(`DROP TABLE ddl_vr2`, "2BP01", `cannot drop table ddl_vr2 because other objects depend on it`)
}

func TestAlterSetSchema(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SCHEMA ddl_ss`)
	e.run(`CREATE TABLE ddl_sst (a serial PRIMARY KEY, b int CHECK (b > 0))`)
	e.run(`CREATE SEQUENCE ddl_ss_free`)
	e.run(`CREATE VIEW ddl_ss_v AS SELECT a FROM ddl_sst`)
	ss := e.namespace("ddl_ss").OID
	cl := e.class("ddl_sst")
	seq := e.class("ddl_sst_a_seq")
	idx := e.class("ddl_sst_pkey")

	if tag, err := e.exec(`ALTER TABLE ddl_sst SET SCHEMA ddl_ss`); err != nil || tag != "ALTER TABLE" {
		t.Fatalf("SET SCHEMA: %q, %v", tag, err)
	}
	e.checkPhys()
	// The table, its two types, its index, its owned sequence and its constraints are in the schema.
	nsp := func(sql string, args ...driver.Value) string { return e.scalar(sql, args...) }
	want := fmt.Sprint(ss)
	for name, got := range map[string]string{
		"table": nsp(`SELECT relnamespace FROM pg_class WHERE oid = ?`, int64(cl.OID)),
		"index": nsp(`SELECT relnamespace FROM pg_class WHERE oid = ?`, int64(idx.OID)),
		"seq":   nsp(`SELECT relnamespace FROM pg_class WHERE oid = ?`, int64(seq.OID)),
		"row":   nsp(`SELECT typnamespace FROM pg_type WHERE oid = ?`, int64(cl.Type)),
		"array": nsp(`SELECT a.typnamespace FROM pg_type t JOIN pg_type a ON a.oid = t.typarray WHERE t.oid = ?`, int64(cl.Type)),
		"check": nsp(`SELECT connamespace FROM pg_constraint WHERE conname = 'ddl_sst_b_check'`),
		"pk":    nsp(`SELECT connamespace FROM pg_constraint WHERE conname = 'ddl_sst_pkey'`),
		"dep":   nsp(`SELECT refobjid FROM pg_depend WHERE classid = 1259 AND objid = ? AND refclassid = 2615`, int64(cl.OID)),
		"sdep":  nsp(`SELECT refobjid FROM pg_depend WHERE classid = 1259 AND objid = ? AND refclassid = 2615`, int64(seq.OID)),
	} {
		if got != want {
			t.Errorf("%s: schema %s, want %s", name, got, want)
		}
	}
	// The view, a relation of the old schema, did not move.
	if got := nsp(`SELECT relnamespace FROM pg_class WHERE relname = 'ddl_ss_v'`); got != "2200" {
		t.Errorf("view schema %s", got)
	}

	// The same schema again is no change.
	e.run(`ALTER TABLE ddl_ss.ddl_sst SET SCHEMA ddl_ss`)

	e.fails(`ALTER TABLE ddl_ss.ddl_sst SET SCHEMA nosuch`, "3F000", `schema "nosuch" does not exist`)
	e.fails(`ALTER SEQUENCE ddl_ss.ddl_sst_a_seq SET SCHEMA public`, "0A000", `cannot move an owned sequence into another schema`).Detail = ""
	e.fails(`ALTER SEQUENCE ddl_ss.ddl_sst SET SCHEMA public`, "42809", `"ddl_sst" is not a sequence`)
	e.fails(`ALTER VIEW ddl_ss.ddl_sst SET SCHEMA public`, "42809", `"ddl_sst" is not a view`)
	e.fails(`ALTER TABLE pg_class SET SCHEMA ddl_ss`, "42501", `permission denied: "pg_class" is a system catalog`)
	e.fails(`ALTER TABLE ddl_ss.ddl_sst SET SCHEMA pg_toast`, "0A000", `cannot move objects into or out of TOAST schema`)
	if pe := e.fails(`ALTER TABLE ddl_ss.ddl_sst_pkey SET SCHEMA public`, "42809", `cannot change schema of index "ddl_sst_pkey"`); pe.Hint != "Change the schema of the table instead." {
		t.Errorf("hint %q", pe.Hint)
	}
	e.run(`ALTER TABLE IF EXISTS ddl_nosuch SET SCHEMA ddl_ss`)
	if got := e.lastNotice(); got != `NOTICE: relation "ddl_nosuch" does not exist, skipping` {
		t.Errorf("notice %q", got)
	}

	// A name that the new schema has is refused, for a relation and for a type.
	e.run(`CREATE TABLE ddl_sst (x int)`)
	e.fails(`ALTER TABLE ddl_ss.ddl_sst SET SCHEMA public`, "42P07", `relation "ddl_sst" already exists in schema "public"`)
	e.run(`DROP TABLE public.ddl_sst`)
	e.run(`CREATE TABLE ddl_ss_t (x int)`)
	e.run(`CREATE TABLE ddl_ss._ddl_ss_t (x int)`)
	e.fails(`ALTER TABLE ddl_ss_t SET SCHEMA ddl_ss`, "42710", `type "_ddl_ss_t" already exists in schema "ddl_ss"`)

	// Back again, with a sequence and a view.
	e.run(`ALTER TABLE ddl_ss.ddl_sst SET SCHEMA public`)
	e.run(`ALTER SEQUENCE ddl_ss_free SET SCHEMA ddl_ss`)
	e.run(`ALTER VIEW ddl_ss_v SET SCHEMA ddl_ss`)
	e.run(`ALTER TABLE ddl_sst SET SCHEMA ddl_ss`)
}

func TestAlterOwner(t *testing.T) {
	e := newEnv(t)
	role := e.scalar(`SELECT oid FROM pg_authid WHERE rolname = 'pg_monitor'`)
	e.run(`CREATE TABLE ddl_ow (a serial PRIMARY KEY, b int UNIQUE)`)
	e.run(`CREATE VIEW ddl_ow_v AS SELECT a FROM ddl_ow`)
	cl := e.class("ddl_ow")

	if tag, err := e.exec(`ALTER TABLE ddl_ow OWNER TO pg_monitor`); err != nil || tag != "ALTER TABLE" {
		t.Fatalf("OWNER TO: %q, %v", tag, err)
	}
	e.checkPhys()
	for name, got := range map[string]string{
		"table": e.scalar(`SELECT relowner FROM pg_class WHERE oid = ?`, int64(cl.OID)),
		"row":   e.scalar(`SELECT typowner FROM pg_type WHERE oid = ?`, int64(cl.Type)),
		"array": e.scalar(`SELECT a.typowner FROM pg_type t JOIN pg_type a ON a.oid = t.typarray WHERE t.oid = ?`, int64(cl.Type)),
		"pk":    e.scalar(`SELECT relowner FROM pg_class WHERE relname = 'ddl_ow_pkey'`),
		"key":   e.scalar(`SELECT relowner FROM pg_class WHERE relname = 'ddl_ow_b_key'`),
		"seq":   e.scalar(`SELECT relowner FROM pg_class WHERE relname = 'ddl_ow_a_seq'`),
	} {
		if got != role {
			t.Errorf("%s: owner %s, want %s", name, got, role)
		}
	}
	if got := e.scalar(`SELECT relowner FROM pg_class WHERE relname = 'ddl_ow_v'`); got != "10" {
		t.Errorf("the view's owner is %s", got)
	}
	e.run(`ALTER TABLE ddl_ow OWNER TO CURRENT_USER`)
	if got := e.scalar(`SELECT relowner FROM pg_class WHERE oid = ?`, int64(cl.OID)); got != "10" {
		t.Errorf("owner after CURRENT_USER %s", got)
	}
	e.run(`ALTER VIEW ddl_ow_v OWNER TO pg_monitor`)

	e.fails(`ALTER TABLE ddl_ow OWNER TO ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`)
	e.fails(`ALTER TABLE ddl_ow OWNER TO ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`)

	// An index is changed with its table; asking for it alone is a warning.
	e.notices = nil
	e.run(`ALTER INDEX ddl_ow_pkey OWNER TO pg_monitor`)
	if len(e.notices) != 1 || e.notices[0].Severity != "WARNING" || e.notices[0].Message != `cannot change owner of index "ddl_ow_pkey"` ||
		e.notices[0].Hint != "Change the ownership of the index's table instead." || e.notices[0].Code != "42809" {
		t.Errorf("notices %+v", e.notices)
	}
	if got := e.scalar(`SELECT relowner FROM pg_class WHERE relname = 'ddl_ow_pkey'`); got != "10" {
		t.Errorf("index owner %s", got)
	}
	// An owned sequence stays with its table.
	pe := e.fails(`ALTER SEQUENCE ddl_ow_a_seq OWNER TO pg_monitor`, "0A000", `cannot change owner of sequence "ddl_ow_a_seq"`)
	if pe.Detail != `Sequence "ddl_ow_a_seq" is linked to table "ddl_ow".` {
		t.Errorf("detail %q", pe.Detail)
	}
	e.run(`CREATE SEQUENCE ddl_ow_free`)
	e.run(`ALTER SEQUENCE ddl_ow_free OWNER TO pg_monitor`)
	e.run(`ALTER TABLE IF EXISTS ddl_nosuch OWNER TO pg_monitor`)
	if got := e.lastNotice(); got != `NOTICE: relation "ddl_nosuch" does not exist, skipping` {
		t.Errorf("notice %q", got)
	}
}

func TestAlterDefault(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_df (a int DEFAULT 1, b int, c text)`)
	e.run(`CREATE VIEW ddl_df_v AS SELECT a, b FROM ddl_df`)
	e.run(`CREATE SEQUENCE ddl_df_s`)
	cl := e.class("ddl_df")
	hasDef := func(table, col string) string {
		return e.scalar(`SELECT atthasdef FROM pg_attribute WHERE attrelid = ? AND attname = ?`, int64(e.class(table).OID), col)
	}
	defs := func(table string) string {
		return e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adrelid = ?`, int64(e.class(table).OID))
	}

	e.run(`ALTER TABLE ddl_df ALTER COLUMN b SET DEFAULT 5, ALTER COLUMN c SET DEFAULT 'x'`)
	if hasDef("ddl_df", "b") != "1" || hasDef("ddl_df", "c") != "1" || defs("ddl_df") != "3" {
		t.Errorf("defaults after SET")
	}
	// A new default replaces the old one, and the old one's rows and dependencies go.
	old := e.scalar(`SELECT oid FROM pg_attrdef WHERE adrelid = ? AND adnum = 1`, int64(cl.OID))
	e.run(`ALTER TABLE ddl_df ALTER a SET DEFAULT 2`)
	if now := e.scalar(`SELECT oid FROM pg_attrdef WHERE adrelid = ? AND adnum = 1`, int64(cl.OID)); now == old || defs("ddl_df") != "3" {
		t.Errorf("default after replace: %s, was %s", now, old)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 2604 AND objid = ?`, old); n != "0" {
		t.Errorf("%s pg_depend rows of the old default", n)
	}
	e.run(`ALTER TABLE ddl_df ALTER COLUMN a DROP DEFAULT`)
	e.run(`ALTER TABLE ddl_df ALTER COLUMN a DROP DEFAULT`) // none: no change
	if hasDef("ddl_df", "a") != "0" || defs("ddl_df") != "2" {
		t.Errorf("defaults after DROP")
	}
	// DEFAULT NULL stores nothing.
	e.run(`ALTER TABLE ddl_df ALTER COLUMN b SET DEFAULT NULL`)
	if hasDef("ddl_df", "b") != "0" || defs("ddl_df") != "1" {
		t.Errorf("defaults after DEFAULT NULL")
	}

	// nextval records its sequence.
	e.run(`ALTER TABLE ddl_df ADD COLUMN n bigint`)
	e.run(`ALTER TABLE ddl_df ALTER COLUMN n SET DEFAULT nextval('ddl_df_s')`)
	def := e.scalar(`SELECT oid FROM pg_attrdef WHERE adrelid = ? AND adnum = 4`, int64(cl.OID))
	if n := e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 2604 AND objid = ? AND refclassid = 1259 AND refobjid = ?`, def, int64(e.class("ddl_df_s").OID)); n != "1" {
		t.Errorf("%s dependencies of the default on the sequence", n)
	}
	e.fails(`DROP SEQUENCE ddl_df_s`, "2BP01", `cannot drop sequence ddl_df_s because other objects depend on it`)

	// A view has defaults as well.
	e.run(`ALTER VIEW ddl_df_v ALTER COLUMN b SET DEFAULT 6`)
	if hasDef("ddl_df_v", "b") != "1" {
		t.Errorf("the view has no default")
	}
	e.run(`ALTER TABLE ddl_df_v ALTER COLUMN b DROP DEFAULT`)
	if hasDef("ddl_df_v", "b") != "0" {
		t.Errorf("the view still has a default")
	}

	e.fails(`ALTER TABLE ddl_df ALTER COLUMN a SET DEFAULT 'abc'`, "22P02", `invalid input syntax for type integer: "abc"`)
	e.fails(`ALTER TABLE ddl_df ALTER COLUMN a SET DEFAULT a + 1`, "0A000", `cannot use column reference in DEFAULT expression`)
	e.fails(`ALTER TABLE ddl_df ALTER COLUMN nosuch SET DEFAULT 1`, "42703", `column "nosuch" of relation "ddl_df" does not exist`)
	e.fails(`ALTER TABLE ddl_df ALTER COLUMN ctid SET DEFAULT 1`, "0A000", `cannot alter system column "ctid"`)
	e.fails(`ALTER TABLE ddl_df_s ALTER COLUMN a SET DEFAULT 1`, "42809", `ALTER action ALTER COLUMN ... SET DEFAULT cannot be performed on relation "ddl_df_s"`)
	e.fails(`ALTER TABLE ddl_df ALTER COLUMN a SET DEFAULT 1, ALTER COLUMN nosuch DROP DEFAULT`, "42703", `column "nosuch" of relation "ddl_df" does not exist`)
}

// attOptions is the attoptions of column num of a table in public.
func (e *env) attOptions(table string, num int16) []string {
	e.t.Helper()
	o, err := e.x.Tx.AttOptions(context.Background(), e.class(table).OID, num)
	if err != nil {
		e.t.Fatal(err)
	}
	return o
}

func TestAlterColumnAttributes(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_at (a int, b text, c bytea)`)
	oid := int64(e.class("ddl_at").OID)
	attr := func(col, field string) string {
		return e.scalar(`SELECT `+field+` FROM pg_attribute WHERE attrelid = ? AND attname = ?`, oid, col)
	}

	// SET STATISTICS.
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a SET STATISTICS 100`)
	if got := attr("a", "attstattarget"); got != "100" {
		t.Errorf("attstattarget %s", got)
	}
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a SET STATISTICS -1`)
	if got := attr("a", "attstattarget"); got != "<nil>" {
		t.Errorf("attstattarget after -1 %s", got)
	}
	e.notices = nil
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a SET STATISTICS 20000`)
	if got := attr("a", "attstattarget"); got != "10000" {
		t.Errorf("attstattarget after 20000 %s", got)
	}
	if len(e.notices) != 1 || e.notices[0].Severity != "WARNING" || e.notices[0].Message != "lowering statistics target to 10000" || e.notices[0].Code != "22023" {
		t.Errorf("notices %+v", e.notices)
	}
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN a SET STATISTICS -5`, "22023", `statistics target -5 is too low`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN nosuch SET STATISTICS 1`, "42703", `column "nosuch" of relation "ddl_at" does not exist`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN ctid SET STATISTICS 1`, "0A000", `cannot alter system column "ctid"`)
	e.fails(`ALTER TABLE ddl_at ALTER 1 SET STATISTICS 1`, "0A000", `cannot refer to non-index column by number`)

	// SET STORAGE.
	for mode, want := range map[string]string{"plain": "p", "external": "e", "main": "m", "extended": "x"} {
		e.run(`ALTER TABLE ddl_at ALTER COLUMN b SET STORAGE ` + mode)
		if got := attr("b", "attstorage"); got != want {
			t.Errorf("SET STORAGE %s: %s, want %s", mode, got, want)
		}
	}
	e.run(`ALTER TABLE ddl_at ALTER COLUMN b SET STORAGE plain`)
	e.run(`ALTER TABLE ddl_at ALTER COLUMN b SET STORAGE default`)
	if got := attr("b", "attstorage"); got != "x" {
		t.Errorf("SET STORAGE DEFAULT: %s", got)
	}
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN b SET STORAGE bogus`, "22023", `invalid storage type "bogus"`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN a SET STORAGE external`, "0A000", `column data type integer can only have storage PLAIN`)
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a SET STORAGE plain`)

	// Column options.
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a SET (n_distinct = 5, n_distinct_inherited = 6)`)
	if got := e.attOptions("ddl_at", 1); !slices.Equal(got, []string{"n_distinct=5", "n_distinct_inherited=6"}) {
		t.Errorf("attoptions: %s", got)
	}
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a RESET (n_distinct)`)
	if got := e.attOptions("ddl_at", 1); !slices.Equal(got, []string{"n_distinct_inherited=6"}) {
		t.Errorf("attoptions after RESET: %s", got)
	}
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a RESET (n_distinct_inherited)`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN a SET (nosuch = 1)`, "22023", `unrecognized parameter "nosuch"`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN a RESET (n_distinct = 1)`, "42601", `RESET must not include values for parameters`)

	// Relation options.
	e.run(`ALTER TABLE ddl_at SET (fillfactor = 70, autovacuum_enabled = false)`)
	if got := e.class("ddl_at").Options; !slices.Equal(got, []string{"fillfactor=70", "autovacuum_enabled=false"}) {
		t.Errorf("reloptions %s", got)
	}
	e.run(`ALTER TABLE ddl_at RESET (fillfactor)`)
	if got := e.class("ddl_at").Options; !slices.Equal(got, []string{"autovacuum_enabled=false"}) {
		t.Errorf("reloptions after RESET %s", got)
	}
	e.fails(`ALTER TABLE ddl_at SET (nosuch = 1)`, "22023", `unrecognized parameter "nosuch"`)
	e.run(`CREATE INDEX ddl_at_i ON ddl_at (a)`)
	e.run(`ALTER INDEX ddl_at_i SET (fillfactor = 50)`)
	if got := e.class("ddl_at_i").Options; !slices.Equal(got, []string{"fillfactor=50"}) {
		t.Errorf("index reloptions %s", got)
	}
	e.run(`ALTER INDEX ddl_at_i RESET (fillfactor)`)
	if got := e.class("ddl_at_i").Options; len(got) != 0 {
		t.Errorf("index reloptions after RESET %s", got)
	}
	e.fails(`ALTER INDEX ddl_at_i SET (nosuch = 1)`, "22023", `unrecognized parameter "nosuch"`)

	// RESET does not look at namespaces (transformRelOptions, reloptions.c:1230): a name in any of them is
	// no error, and it removes nothing, while a value is still refused.
	e.run(`ALTER TABLE ddl_at SET (fillfactor = 70)`)
	e.run(`ALTER TABLE ddl_at RESET (toast.fillfactor, nosuch.fillfactor, nosuch.other)`)
	if got := e.class("ddl_at").Options; !slices.Equal(got, []string{"autovacuum_enabled=false", "fillfactor=70"}) {
		t.Errorf("reloptions after RESET of other namespaces %s", got)
	}
	e.fails(`ALTER TABLE ddl_at RESET (toast.autovacuum_enabled = false)`, "42601", `RESET must not include values for parameters`)
	e.fails(`ALTER TABLE ddl_at RESET (nosuch.a = 1)`, "42601", `RESET must not include values for parameters`)
	e.fails(`ALTER TABLE ddl_at SET (nosuch.a = 1)`, "22023", `unrecognized parameter namespace "nosuch"`)
	e.run(`ALTER TABLE ddl_at RESET (fillfactor)`)
	e.run(`ALTER INDEX ddl_at_i SET (fillfactor = 50)`)
	e.run(`ALTER INDEX ddl_at_i RESET (toast.fillfactor, nosuch.fillfactor)`)
	if got := e.class("ddl_at_i").Options; !slices.Equal(got, []string{"fillfactor=50"}) {
		t.Errorf("index reloptions after RESET of other namespaces %s", got)
	}
	e.fails(`ALTER INDEX ddl_at_i RESET (toast.fillfactor = 1)`, "42601", `RESET must not include values for parameters`)
	e.run(`ALTER INDEX ddl_at_i RESET (fillfactor)`)
	e.run(`ALTER TABLE ddl_at ALTER COLUMN a RESET (toast.n_distinct)`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN a RESET (toast.n_distinct = 1)`, "42601", `RESET must not include values for parameters`)
	e.run(`CREATE VIEW ddl_at_v AS SELECT a FROM ddl_at`)
	e.fails(`ALTER VIEW ddl_at_v SET (security_barrier = true)`, "0A000", `view options are not supported in pqlite yet`)
	e.fails(`ALTER TABLE ddl_at_v ALTER COLUMN a SET STORAGE plain`, "42809", `ALTER action ALTER COLUMN ... SET STORAGE cannot be performed on relation "ddl_at_v"`)
}

// TestAlterAtomic: a statement with several subcommands that fails leaves the transaction to roll
// back; PostgreSQL's statement is atomic by the error's abort of the transaction, and so is pqlite's.
func TestAlterAtomic(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ao (a int DEFAULT 1, b int DEFAULT 2)`)
	e.settle()
	rows := func() string { return fmt.Sprint(e.rows(`SELECT adnum, adbin FROM pg_attrdef ORDER BY adnum`)) }
	before := rows()
	_, err := e.exec(`ALTER TABLE ddl_ao ALTER b DROP DEFAULT, ALTER nosuch SET STATISTICS 5`)
	wantErr(t, err, "42703", `column "nosuch" of relation "ddl_ao" does not exist`)
	if rows() == before {
		t.Errorf("the first subcommand left no trace before the ROLLBACK")
	}
	e.end("ROLLBACK")
	e.begin()
	if got := rows(); got != before {
		t.Errorf("pg_attrdef after the rollback %v, want %v", got, before)
	}
}

// TestAlterPasses: the subcommands run pass by pass (ATController, tablecmds.c:4720): a DROP before an
// ADD of the same name, a column before the SET DEFAULT that names it, and the checks of a new column
// after it; the checks of the permissions of all subcommands come before any of them runs.
func TestAlterPasses(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ps (a int, b int)`)
	e.run(`ALTER TABLE ddl_ps ADD COLUMN b2 int, DROP COLUMN b, ADD COLUMN b int DEFAULT 3`)
	if got := e.live("ddl_ps"); !slices.Equal(got, []string{"a", "b2", "b"}) {
		t.Errorf("columns %v", got)
	}
	e.run(`ALTER TABLE ddl_ps ALTER COLUMN c SET DEFAULT 1, ADD COLUMN c int`)
	// The permission check of the view comes before anything is done.
	e.run(`CREATE VIEW ddl_ps_v AS SELECT a FROM ddl_ps`)
	e.fails(`ALTER TABLE ddl_ps_v ALTER COLUMN a SET DEFAULT 1, ADD COLUMN z int`, "42809", `ALTER action ADD COLUMN cannot be performed on relation "ddl_ps_v"`)
	pe := e.fails(`ALTER TABLE ddl_ps_v ADD COLUMN z int`, "42809", `ALTER action ADD COLUMN cannot be performed on relation "ddl_ps_v"`)
	if pe.Detail != "This operation is not supported for views." {
		t.Errorf("detail %q", pe.Detail)
	}
}

// TestAlterUnsupported: the subcommands that a later part adds are 0A000 after their checks of the
// relation's kind.
func TestAlterUnsupported(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_un (a int, b text)`)
	e.run(`CREATE VIEW ddl_un_v AS SELECT a FROM ddl_un`)
	for _, sql := range []string{
		`ALTER TABLE ddl_un ADD CONSTRAINT k EXCLUDE (a WITH =)`,
		`ALTER TABLE ddl_un ADD CONSTRAINT k UNIQUE USING INDEX ddl_un_i`,
		`ALTER TABLE ddl_un ADD CONSTRAINT k FOREIGN KEY (a) REFERENCES ddl_un (a) NOT VALID`,
		`ALTER TABLE ddl_un ENABLE ROW LEVEL SECURITY`,
	} {
		e.fails(sql, "0A000", "this form of the statement is not supported in pqlite yet")
	}
	e.fails(`ALTER TABLE ddl_un_v ADD CONSTRAINT k UNIQUE (a)`, "42809", `ALTER action ADD CONSTRAINT cannot be performed on relation "ddl_un_v"`)
	if got := e.live("ddl_un"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("columns %v", got)
	}
}

func TestAlterAddColumn(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ac (a int PRIMARY KEY, b text)`)
	if tag, err := e.exec(`ALTER TABLE ddl_ac ADD COLUMN c integer`); err != nil || tag != "ALTER TABLE" {
		t.Fatalf("ADD COLUMN: %q, %v", tag, err)
	}
	e.checkPhys()
	e.run(`ALTER TABLE ddl_ac ADD d text DEFAULT 'x' NOT NULL`)
	e.run(`ALTER TABLE ddl_ac ADD COLUMN e bigint CONSTRAINT ddl_ac_e_check CHECK (e > 0), ADD COLUMN f serial`)
	cl := e.class("ddl_ac")
	if cl.NAtts != 6 || cl.Checks != 1 {
		t.Errorf("relnatts %d relchecks %d", cl.NAtts, cl.Checks)
	}
	got := e.rows(`SELECT attnum, attname, attnotnull, atthasdef FROM pg_attribute WHERE attrelid = ? AND attnum > 0 ORDER BY attnum`, int64(cl.OID))
	want := [][]string{{"1", "a", "1", "0"}, {"2", "b", "0", "0"}, {"3", "c", "0", "0"}, {"4", "d", "1", "1"}, {"5", "e", "0", "0"}, {"6", "f", "1", "1"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pg_attribute\n got  %v\n want %v", got, want)
	}
	var names []string
	for k, c := range e.constraints(cl.OID) {
		names = append(names, k+"/"+string(c.Type))
	}
	slices.Sort(names)
	if want := []string{"ddl_ac_a_not_null/n", "ddl_ac_d_not_null/n", "ddl_ac_e_check/c", "ddl_ac_f_not_null/n", "ddl_ac_pkey/p"}; !slices.Equal(names, want) {
		t.Errorf("constraints %v, want %v", names, want)
	}
	if got := e.scalar(`SELECT relkind FROM pg_class WHERE relname = 'ddl_ac_f_seq'`); got != "S" {
		t.Errorf("serial sequence: %q", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 1259 AND objid = (SELECT oid FROM pg_class WHERE relname = 'ddl_ac_f_seq') AND refobjid = ? AND refobjsubid = 6 AND deptype = 'a'`, int64(cl.OID)); got != "1" {
		t.Errorf("the sequence is not owned by the column")
	}

	// IF NOT EXISTS.
	e.run(`ALTER TABLE ddl_ac ADD COLUMN IF NOT EXISTS c integer`)
	if got := e.lastNotice(); got != `NOTICE: column "c" of relation "ddl_ac" already exists, skipping` {
		t.Errorf("notice %q", got)
	}
	e.run(`ALTER TABLE ddl_ac ADD COLUMN IF NOT EXISTS g text, ADD COLUMN IF NOT EXISTS b integer`)
	if got := e.live("ddl_ac"); !slices.Equal(got, []string{"a", "b", "c", "d", "e", "f", "g"}) {
		t.Errorf("columns %v", got)
	}
	e.run(`ALTER TABLE IF EXISTS ddl_nosuch ADD COLUMN x integer`)
	if got := e.lastNotice(); got != `NOTICE: relation "ddl_nosuch" does not exist, skipping` {
		t.Errorf("notice %q", got)
	}

	// Errors.
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN c integer`, "42701", `column "c" of relation "ddl_ac" already exists`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN xmin integer`, "42701", `column name "xmin" conflicts with a system column name`)
	pe := e.fails(`ALTER TABLE ddl_ac ADD COLUMN h ddl_ac_nosuch_type`, "42704", `type "ddl_ac_nosuch_type" does not exist`)
	if pe.Position != 33 {
		t.Errorf("position %d, want 33", pe.Position)
	}
	if pe := e.fails(`ALTER TABLE ddl_ac ADD COLUMN h integer DEFAULT a`, "0A000", `cannot use column reference in DEFAULT expression`); pe.Position != 0 {
		t.Errorf("position %d of a default cooked without a query string", pe.Position)
	}
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h integer DEFAULT 'abc'`, "22P02", `invalid input syntax for type integer: "abc"`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h integer CHECK (h > nosuch)`, "42703", `column "nosuch" does not exist`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h integer, ADD COLUMN h text`, "42701", `column "h" of relation "ddl_ac" already exists`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h integer DEFAULT 1 DEFAULT 2`, "42601", `multiple default values specified for column "h" of table "ddl_ac"`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h integer NULL NOT NULL`, "42601", `conflicting NULL/NOT NULL declarations for column "h" of table "ddl_ac"`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h ddl_ac_pseudo`, "42704", `type "ddl_ac_pseudo" does not exist`)
	e.fails(`ALTER TABLE ddl_ac ADD COLUMN h record`, "42P16", `column "h" has pseudo-type record`)
	e.fails(`ALTER TABLE ddl_nosuch ADD COLUMN x integer`, "42P01", `relation "ddl_nosuch" does not exist`)
	if got := e.live("ddl_ac"); len(got) != 7 {
		t.Errorf("columns %v after the errors", got)
	}
	e.checkPhys()
}

// insertRows writes rows into a table through SQLite, as WP2.6's INSERT will: the columns are named
// by number.
func (e *env) insertRows(table string, cols string, rows ...string) {
	e.t.Helper()
	sql := "INSERT INTO " + e.phys(table) + " (" + cols + ") VALUES " + strings.Join(rows, ", ")
	if _, err := e.x.Conn.Exec(context.Background(), sql); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// TestAlterAddColumnRows is data_alter.sql up to the first DROP COLUMN: the default of a new column is
// in the rows that are there, a constant or volatile one, and NOT NULL and CHECK see them.
func TestAlterAddColumnRows(t *testing.T) {
	e := newEnv(t)
	e.x.Fn.Session = &seqSession{next: map[uint32]int64{}}
	e.run(`CREATE TABLE ddl_dal_t (a integer, b text)`)
	e.insertRows("ddl_dal_t", "c1, c2", "(1, 'one')", "(2, NULL)", "(3, 'three')")
	e.run(`CREATE SEQUENCE ddl_dal_s`)
	e.settle()
	phys := e.phys("ddl_dal_t")
	before := e.rows(`SELECT * FROM ` + phys + ` ORDER BY c1`)

	// NOT NULL with no default fails on a table that has rows; with a default it does not. A CHECK that
	// a row's default breaks fails as well.
	e.fails(`ALTER TABLE ddl_dal_t ADD COLUMN g integer NOT NULL`, "23502", `column "g" of relation "ddl_dal_t" contains null values`)
	e.fails(`ALTER TABLE ddl_dal_t ADD COLUMN h integer DEFAULT 0 CHECK (h > 0)`, "23514", `check constraint "ddl_dal_t_h_check" of relation "ddl_dal_t" is violated by some row`)

	e.run(`ALTER TABLE ddl_dal_t ADD COLUMN c integer DEFAULT 7`)
	e.run(`ALTER TABLE ddl_dal_t ADD COLUMN d bigint DEFAULT nextval('ddl_dal_s')`)
	e.run(`ALTER TABLE ddl_dal_t ADD COLUMN e serial`)
	e.run(`ALTER TABLE ddl_dal_t ADD COLUMN f text`)
	e.run(`ALTER TABLE ddl_dal_t ADD COLUMN g integer NOT NULL DEFAULT 0`)
	e.run(`ALTER TABLE ddl_dal_t ADD COLUMN h integer CHECK (h > 0)`)
	got := e.rows(`SELECT c1, c2, c3, c4, c5, c6, c7, c8 FROM ` + phys + ` ORDER BY c1`)
	want := [][]string{{"1", "one", "7", "1", "1", "<nil>", "0", "<nil>"}, {"2", "<nil>", "7", "2", "2", "<nil>", "0", "<nil>"}, {"3", "three", "7", "3", "3", "<nil>", "0", "<nil>"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rows\n got  %v\n want %v", got, want)
	}

	// A rolled back transaction has none of the columns, the rows are as they were, and so is the sequence of e.
	e.end("ROLLBACK")
	e.begin()
	if got := e.live("ddl_dal_t"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("columns after the ROLLBACK %v", got)
	}
	if got := e.rows(`SELECT * FROM ` + phys + ` ORDER BY c1`); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Errorf("rows after the ROLLBACK %v, want %v", got, before)
	}
	cl := e.class("ddl_dal_t")
	if cl.NAtts != 2 || cl.Checks != 0 || e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_dal_t_e_seq'`) != "0" {
		t.Errorf("relnatts %d relchecks %d after the ROLLBACK", cl.NAtts, cl.Checks)
	}
	e.checkPhys()
}

// TestAlterRowsRollback: after a failed ADD COLUMN and ROLLBACK the table, its rows and its sequence
// are as they were.
func TestAlterRowsRollback(t *testing.T) {
	e := newEnv(t)
	e.x.Fn.Session = &seqSession{next: map[uint32]int64{}}
	e.run(`CREATE TABLE ddl_rr (a integer, b text)`)
	e.insertRows("ddl_rr", "c1, c2", "(1, 'one')", "(2, NULL)")
	e.run(`CREATE SEQUENCE ddl_rr_s`)
	e.end("COMMIT")
	e.begin()
	phys := e.phys("ddl_rr")
	before := e.rows(`SELECT * FROM ` + phys + ` ORDER BY c1`)
	schema := e.rows(`SELECT sql FROM sqlite_schema WHERE name = ?`, phys)
	for _, sql := range []string{
		`ALTER TABLE ddl_rr ADD COLUMN c integer DEFAULT nextval('ddl_rr_s')`,
		`ALTER TABLE ddl_rr ADD COLUMN c integer DEFAULT 5 NOT NULL`,
		`ALTER TABLE ddl_rr DROP COLUMN b`,
		`ALTER TABLE ddl_rr ALTER COLUMN b SET NOT NULL`,
		`ALTER TABLE ddl_rr RENAME TO ddl_rr2`,
	} {
		if _, err := e.exec(sql); err != nil && !strings.Contains(sql, "SET NOT NULL") {
			t.Fatalf("%s: %v", sql, err)
		}
		e.end("ROLLBACK")
		e.begin()
		if got := e.rows(`SELECT * FROM ` + phys + ` ORDER BY c1`); fmt.Sprint(got) != fmt.Sprint(before) {
			t.Errorf("after %s and ROLLBACK, rows %v, want %v", sql, got, before)
		}
		if got := e.rows(`SELECT sql FROM sqlite_schema WHERE name = ?`, phys); fmt.Sprint(got) != fmt.Sprint(schema) {
			t.Errorf("after %s and ROLLBACK, schema %v, want %v", sql, got, schema)
		}
		e.checkPhys()
	}
}

func TestAlterNotNull(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_nn (a int PRIMARY KEY, b text, c int, d text NOT NULL)`)
	cl := e.class("ddl_nn")
	notNull := func() string {
		var out []string
		for _, r := range e.rows(`SELECT attname FROM pg_attribute WHERE attrelid = ? AND attnum > 0 AND attnotnull ORDER BY attnum`, int64(cl.OID)) {
			out = append(out, r[0])
		}
		return strings.Join(out, ",")
	}
	e.run(`ALTER TABLE ddl_nn ALTER COLUMN b SET NOT NULL`)
	e.run(`ALTER TABLE ddl_nn ALTER COLUMN b SET NOT NULL`) // already: no change
	e.run(`ALTER TABLE ddl_nn ALTER c SET NOT NULL, ALTER d DROP NOT NULL`)
	if got := notNull(); got != "a,b,c" {
		t.Errorf("NOT NULL columns %s", got)
	}
	if c := e.constraints(cl.OID); c["ddl_nn_b_not_null"] == nil || c["ddl_nn_c_not_null"] == nil || c["ddl_nn_d_not_null"] != nil {
		t.Errorf("constraints %v", slices.Collect(maps.Keys(c)))
	}
	e.run(`ALTER TABLE ddl_nn ALTER COLUMN c DROP NOT NULL`)
	e.run(`ALTER TABLE ddl_nn ALTER COLUMN c DROP NOT NULL`) // already: no change

	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN a DROP NOT NULL`, "42P16", `column "a" is in a primary key`)
	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN nosuch SET NOT NULL`, "42703", `column "nosuch" of relation "ddl_nn" does not exist`)
	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN nosuch DROP NOT NULL`, "42703", `column "nosuch" of relation "ddl_nn" does not exist`)
	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN ctid DROP NOT NULL`, "0A000", `cannot alter system column "ctid"`)
	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN ctid SET NOT NULL`, "0A000", `cannot alter system column "ctid"`)
	e.run(`CREATE VIEW ddl_nn_v AS SELECT a FROM ddl_nn`)
	e.fails(`ALTER TABLE ddl_nn_v ALTER COLUMN a SET NOT NULL`, "42809", `ALTER action ALTER COLUMN ... SET NOT NULL cannot be performed on relation "ddl_nn_v"`)
	e.fails(`ALTER TABLE ddl_nn_v ALTER COLUMN a DROP NOT NULL`, "42809", `ALTER action ALTER COLUMN ... DROP NOT NULL cannot be performed on relation "ddl_nn_v"`)

	// The rows are validated first.
	e.run(`ALTER TABLE ddl_nn ALTER COLUMN b DROP NOT NULL`)
	e.insertRows("ddl_nn", "c1, c2, c3", "(1, 'one', 1)", "(2, NULL, 2)")
	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN b SET NOT NULL`, "23502", `column "b" of relation "ddl_nn" contains null values`)
	e.fails(`ALTER TABLE ddl_nn ALTER COLUMN d SET NOT NULL`, "23502", `column "d" of relation "ddl_nn" contains null values`)
	e.run(`ALTER TABLE ddl_nn ALTER COLUMN c SET NOT NULL`)
	// SQLite enforces it afterwards.
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_nn")+` (c1) VALUES (9)`); err == nil {
		t.Errorf("a row without c was written")
	}
}

func TestAlterDropColumn(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dc (a int PRIMARY KEY, b text, c int, d int CHECK (d > 0), e serial, f int DEFAULT 3)`)
	e.run(`CREATE INDEX ddl_dc_bc ON ddl_dc (b, c)`)
	cl := e.class("ddl_dc")

	// A column that has an index, a CHECK, a NOT NULL constraint, a default and an owned sequence takes them along.
	e.run(`ALTER TABLE ddl_dc DROP COLUMN b`)
	if e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_dc_bc'`) != "0" {
		t.Errorf("the index of the column is still there")
	}
	e.run(`ALTER TABLE ddl_dc DROP COLUMN d, DROP COLUMN e, DROP COLUMN f`)
	if got := e.live("ddl_dc"); !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("columns %v", got)
	}
	var names []string
	for k := range e.constraints(cl.OID) {
		names = append(names, k)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"ddl_dc_a_not_null", "ddl_dc_pkey"}) {
		t.Errorf("constraints %v", names)
	}
	if got := e.scalar(`SELECT relchecks FROM pg_class WHERE oid = ?`, int64(cl.OID)); got != "0" {
		t.Errorf("relchecks %s", got)
	}
	if e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_dc_e_seq'`) != "0" ||
		e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adrelid = ?`, int64(cl.OID)) != "0" {
		t.Errorf("the sequence or the default is still there")
	}
	// The dropped columns stay as numbers.
	got := e.rows(`SELECT attnum, attname, attisdropped, atttypid = 0, attnotnull, atthasdef FROM pg_attribute WHERE attrelid = ? AND attnum IN (2, 5) ORDER BY attnum`, int64(cl.OID))
	want := [][]string{{"2", "........pg.dropped.2........", "1", "1", "0", "0"}, {"5", "........pg.dropped.5........", "1", "1", "0", "0"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("dropped columns\n got  %v\n want %v", got, want)
	}
	// A column added afterwards is numbered after them, and the name of a dropped one is free.
	e.run(`ALTER TABLE ddl_dc ADD COLUMN b integer`)
	if got := e.scalar(`SELECT attnum FROM pg_attribute WHERE attrelid = ? AND attname = 'b'`, int64(cl.OID)); got != "7" {
		t.Errorf("attnum of the new column %s", got)
	}
	if got := e.scalar(`SELECT relnatts FROM pg_class WHERE oid = ?`, int64(cl.OID)); got != "7" {
		t.Errorf("relnatts %s", got)
	}

	// Errors.
	e.fails(`ALTER TABLE ddl_dc DROP COLUMN nosuch`, "42703", `column "nosuch" of relation "ddl_dc" does not exist`)
	e.run(`ALTER TABLE ddl_dc DROP COLUMN IF EXISTS nosuch`)
	if got := e.lastNotice(); got != `NOTICE: column "nosuch" of relation "ddl_dc" does not exist, skipping` {
		t.Errorf("notice %q", got)
	}
	e.fails(`ALTER TABLE ddl_dc DROP COLUMN ctid`, "0A000", `cannot drop system column "ctid"`)
	e.fails(`ALTER TABLE ddl_dc DROP COLUMN b, DROP COLUMN b`, "42703", `column "b" of relation "ddl_dc" does not exist`)
	e.fails(`ALTER TABLE ddl_dc DROP COLUMN a, DROP COLUMN c, DROP COLUMN b`, "0A000", `tables without columns are not supported in pqlite yet`)
	// Dropping a column leaves the rows of the others.
	e.run(`ALTER TABLE ddl_dc DROP COLUMN b`)
	e.insertRows("ddl_dc", "c1, c3", "(1, 10)", "(2, 20)")
	e.run(`ALTER TABLE ddl_dc ADD COLUMN d text DEFAULT 'x'`)
	e.run(`ALTER TABLE ddl_dc DROP COLUMN c`)
	if got := e.rows(`SELECT c1, c8 FROM ` + e.phys("ddl_dc") + ` ORDER BY c1`); fmt.Sprint(got) != "[[1 x] [2 x]]" {
		t.Errorf("rows %v", got)
	}
}

// TestAlterDropColumnDependents: a view or a foreign key on a column refuses the drop and CASCADE takes
// it; a column of the row type of a dropped table goes with the type, in any order of a DROP.
func TestAlterDropColumnDependents(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dd_p (id integer PRIMARY KEY, x text, y text, w text)`)
	e.run(`CREATE TABLE ddl_dd_f (pid integer REFERENCES ddl_dd_p, z text)`)
	e.run(`CREATE VIEW ddl_dd_v AS SELECT id, x FROM ddl_dd_p`)

	pe := e.fails(`ALTER TABLE ddl_dd_p DROP COLUMN x`, "2BP01", `cannot drop column x of table ddl_dd_p because other objects depend on it`)
	if pe.Detail != "view ddl_dd_v depends on column x of table ddl_dd_p" || pe.Hint != "Use DROP ... CASCADE to drop the dependent objects too." {
		t.Errorf("detail %q hint %q", pe.Detail, pe.Hint)
	}
	e.fails(`ALTER TABLE ddl_dd_p DROP COLUMN id`, "2BP01", `cannot drop column id of table ddl_dd_p because other objects depend on it`)
	e.run(`ALTER TABLE ddl_dd_p DROP COLUMN y`)
	e.fails(`ALTER VIEW ddl_dd_v DROP COLUMN id`, "42809", `ALTER action DROP COLUMN cannot be performed on relation "ddl_dd_v"`)

	e.notices = nil
	e.run(`ALTER TABLE ddl_dd_p DROP COLUMN x CASCADE`)
	if got := e.lastNotice(); got != `NOTICE: drop cascades to view ddl_dd_v` {
		t.Errorf("notice %q", got)
	}
	if e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_dd_v'`) != "0" {
		t.Errorf("the view is still there")
	}
	e.run(`ALTER TABLE ddl_dd_p DROP COLUMN id CASCADE`)
	if got := e.rows(`SELECT conname FROM pg_constraint WHERE conrelid IN (?, ?) ORDER BY 1`, int64(e.class("ddl_dd_p").OID), int64(e.class("ddl_dd_f").OID)); len(got) != 0 {
		t.Errorf("constraints %v", got)
	}
	if got := e.live("ddl_dd_f"); !slices.Equal(got, []string{"pid", "z"}) {
		t.Errorf("columns of the child %v", got)
	}

	// A column of the row type of another table.
	e.run(`CREATE TABLE ddl_dd_r (n integer)`)
	e.run(`CREATE TABLE ddl_dd_u (r ddl_dd_r, k integer)`)
	e.run(`CREATE TABLE ddl_dd_w (r ddl_dd_r, k integer)`)
	e.fails(`DROP TABLE ddl_dd_r`, "2BP01", `cannot drop table ddl_dd_r because other objects depend on it`)
	e.run(`DROP TABLE ddl_dd_r CASCADE`)
	if got := e.rows(`SELECT attname, attisdropped FROM pg_attribute WHERE attrelid = ? AND attnum > 0 ORDER BY attnum`, int64(e.class("ddl_dd_u").OID)); fmt.Sprint(got) != "[[........pg.dropped.1........ 1] [k 0]]" {
		t.Errorf("columns %v", got)
	}
	e.run(`CREATE TABLE ddl_dd_r (n integer)`)
	e.run(`ALTER TABLE ddl_dd_u ADD COLUMN r2 ddl_dd_r`)
	e.run(`DROP TABLE ddl_dd_r, ddl_dd_u`)
	e.run(`CREATE TABLE ddl_dd_r (n integer)`)
	e.run(`CREATE TABLE ddl_dd_u (r ddl_dd_r, k integer)`)
	e.run(`DROP TABLE ddl_dd_u, ddl_dd_r`)
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname IN ('ddl_dd_r', 'ddl_dd_u')`); got != "0" {
		t.Errorf("%s tables left", got)
	}
	// The last live column of a table that stays.
	e.run(`CREATE TABLE ddl_dd_r (n integer)`)
	e.run(`CREATE TABLE ddl_dd_x (r ddl_dd_r)`)
	e.fails(`DROP TABLE ddl_dd_r CASCADE`, "0A000", `tables without columns are not supported in pqlite yet`)
}

// TestAlterHandles: the statements of this part are run by Exec, with the tag of PostgreSQL.
func TestAlterHandles(t *testing.T) {
	for sql, tag := range map[string]string{
		`ALTER TABLE t ADD COLUMN c int`:         "ALTER TABLE",
		`ALTER INDEX i RENAME TO j`:              "ALTER INDEX",
		`ALTER SEQUENCE s RENAME TO r`:           "ALTER SEQUENCE",
		`ALTER VIEW v RENAME TO w`:               "ALTER VIEW",
		`ALTER TABLE t RENAME COLUMN a TO b`:     "ALTER TABLE",
		`ALTER TABLE t RENAME CONSTRAINT a TO b`: "ALTER TABLE",
		`ALTER TABLE t SET SCHEMA s`:             "ALTER TABLE",
		`ALTER VIEW t SET SCHEMA s`:              "ALTER VIEW",
		`ALTER SEQUENCE t SET SCHEMA s`:          "ALTER SEQUENCE",
		`ALTER TABLE t OWNER TO r`:               "ALTER TABLE",
		`COMMENT ON TABLE t IS 'x'`:              "COMMENT",
	} {
		n := parseOne(t, sql)
		if !Handles(n) {
			t.Errorf("%s is not handled", sql)
		}
		if got := CommandTag(n); got != tag {
			t.Errorf("%s: tag %q, want %q", sql, got, tag)
		}
	}
	for _, sql := range []string{`ALTER COLLATION t RENAME TO u`, `ALTER FUNCTION f RENAME TO g`, `ALTER TABLE t SET TABLESPACE x`} {
		if sql != `ALTER TABLE t SET TABLESPACE x` && Handles(parseOne(t, sql)) {
			t.Errorf("%s is handled", sql)
		}
	}
}

// TestAlterAddColumnEmptyTable: a default that is not volatile is evaluated once, as ATExecAddColumn does
// (tablecmds.c:8131), so its errors come with no rows in the table as well as with some; a volatile one is
// evaluated for each row, so with no rows it is never evaluated.
func TestAlterAddColumnEmptyTable(t *testing.T) {
	e := newEnv(t)
	e.x.Fn.Session = &seqSession{next: map[uint32]int64{}}
	e.run(`CREATE TABLE ddl_ae (a int)`)
	e.run(`CREATE SEQUENCE ddl_ae_s`)
	e.fails(`ALTER TABLE ddl_ae ADD COLUMN c int DEFAULT 1/0`, "22012", "division by zero")
	e.fails(`ALTER TABLE ddl_ae ADD COLUMN c int DEFAULT 2147483647 + 1`, "22003", "integer out of range")
	e.insertRows("ddl_ae", "c1", "(1)", "(2)")
	e.fails(`ALTER TABLE ddl_ae ADD COLUMN c int DEFAULT 1/0`, "22012", "division by zero")
	e.run(`ALTER TABLE ddl_ae ADD COLUMN c int DEFAULT 1 + 1, ADD COLUMN d text DEFAULT upper('x')`)
	if got := e.rows(`SELECT c1, c2, c3 FROM ` + e.phys("ddl_ae") + ` ORDER BY c1`); fmt.Sprint(got) != "[[1 2 X] [2 2 X]]" {
		t.Errorf("rows %v", got)
	}
	e.run(`CREATE TABLE ddl_ae2 (a int)`)
	e.run(`ALTER TABLE ddl_ae2 ADD COLUMN d bigint DEFAULT nextval('ddl_ae_s')`)
	if n := e.x.Fn.Session.(*seqSession).next; len(n) != 0 {
		t.Errorf("nextval ran on an empty table: %v", n)
	}
}

// TestAlterAddColumnTransformTiming: the column definition is transformed when its subcommand runs, so a
// serial column that exists is not made again, a column that an earlier subcommand drops gives its sequence
// name back, and a relation that cannot take the subcommand is refused before its type is looked up.
func TestAlterAddColumnTransformTiming(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ts (a int, e serial)`)
	e.run(`CREATE VIEW ddl_ts_v AS SELECT a FROM ddl_ts`)
	seqs := func() string {
		return fmt.Sprint(e.rows(`SELECT relname FROM pg_class WHERE relkind = 'S' AND relname LIKE 'ddl_ts%' ORDER BY relname`))
	}
	deps := func() string { return e.scalar(`SELECT count(*) FROM pg_depend`) }
	beforeSeqs, beforeDeps := seqs(), deps()
	e.notices = nil
	e.run(`ALTER TABLE ddl_ts ADD COLUMN IF NOT EXISTS e serial`)
	if got := e.lastNotice(); got != `NOTICE: column "e" of relation "ddl_ts" already exists, skipping` {
		t.Errorf("notice %q", got)
	}
	if seqs() != beforeSeqs || deps() != beforeDeps {
		t.Errorf("sequences %s, %s pg_depend rows; want %s, %s", seqs(), deps(), beforeSeqs, beforeDeps)
	}

	e.run(`ALTER TABLE ddl_ts DROP COLUMN e, ADD COLUMN e serial`)
	if got := seqs(); got != "[[ddl_ts_e_seq]]" {
		t.Errorf("sequences %s, want ddl_ts_e_seq", got)
	}

	e.fails(`ALTER TABLE ddl_ts_v ADD COLUMN z nosuchtype`, "42809", `ALTER action ADD COLUMN cannot be performed on relation "ddl_ts_v"`)
}

// TestAlterCompositeSelfMember: CheckAttributeType (heap.c:545) refuses a column whose composite type has the
// table's own row type in it, directly or through another table's.
func TestAlterCompositeSelfMember(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ta (x int)`)
	e.run(`CREATE TABLE ddl_tb (b ddl_ta, y int)`)
	e.run(`CREATE TABLE ddl_tc (c ddl_tb)`)
	e.fails(`ALTER TABLE ddl_ta ADD COLUMN self ddl_ta`, "42P16", `composite type ddl_ta cannot be made a member of itself`)
	e.fails(`ALTER TABLE ddl_ta ADD COLUMN y ddl_tb`, "42P16", `composite type ddl_ta cannot be made a member of itself`)
	e.fails(`ALTER TABLE ddl_ta ADD COLUMN z ddl_tc`, "42P16", `composite type ddl_ta cannot be made a member of itself`)
	e.run(`ALTER TABLE ddl_tb ADD COLUMN c2 ddl_ta`)
	e.run(`ALTER TABLE ddl_tc ADD COLUMN c2 ddl_ta, ADD COLUMN c3 ddl_tb`)
}

// TestRenameIndexOfForeignKey: the constraint that an index implements is a PRIMARY KEY, UNIQUE or EXCLUDE
// one (get_index_constraint, pg_depend.c:1113); the foreign key of the same table that points at the index
// is not renamed with it.
func TestRenameIndexOfForeignKey(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_sr (a int PRIMARY KEY, b int REFERENCES ddl_sr (a))`)
	e.run(`ALTER INDEX ddl_sr_pkey RENAME TO ddl_sr_pk`)
	var names []string
	for k, c := range e.constraints(e.class("ddl_sr").OID) {
		names = append(names, k+"/"+string(c.Type))
	}
	slices.Sort(names)
	if want := []string{"ddl_sr_a_not_null/n", "ddl_sr_b_fkey/f", "ddl_sr_pk/p"}; !slices.Equal(names, want) {
		t.Errorf("constraints %v, want %v", names, want)
	}
}

// TestAlterInconsistentCatalog: a table whose row type is gone is XX000, not a panic.
func TestAlterInconsistentCatalog(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ic (a int)`)
	e.run(`CREATE SCHEMA ddl_ic_s`)
	cl := e.class("ddl_ic")
	if _, err := e.x.Tx.Exec(context.Background(), `DELETE FROM pg_type WHERE oid = ?`, int64(cl.Type)); err != nil {
		t.Fatal(err)
	}
	msg := fmt.Sprintf("cache lookup failed for type %d", cl.Type)
	e.fails(`ALTER TABLE ddl_ic OWNER TO pg_monitor`, "XX000", msg)
	e.fails(`ALTER TABLE ddl_ic SET SCHEMA ddl_ic_s`, "XX000", msg)
}

// TestAlterRenameCompositeColumn: ALTER TABLE on a composite type renames a column (renameatt_check accepts the kind),
// and has no constraint to rename.
func TestAlterRenameCompositeColumn(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_rc AS (a int, b text)`)
	e.run(`ALTER TABLE ddl_rc RENAME COLUMN a TO aa`)
	if got := e.live("ddl_rc"); !slices.Equal(got, []string{"aa", "b"}) {
		t.Errorf("columns %v, want [aa b]", got)
	}
	e.fails(`ALTER TABLE ddl_rc RENAME CONSTRAINT x TO y`, "42704", `constraint "x" for table "ddl_rc" does not exist`)
}

// TestAlterForeignTableMatView: ALTER FOREIGN TABLE and ALTER MATERIALIZED VIEW have their own command tags and
// refuse a relation of another kind (RangeVarCallbackForAlterRelation, tablecmds.c:20336).
func TestAlterForeignTableMatView(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_aft (a int)`)
	for _, c := range []struct{ sql, tag, msg string }{
		{`ALTER FOREIGN TABLE ddl_aft ADD COLUMN b int`, "ALTER FOREIGN TABLE", `"ddl_aft" is not a foreign table`},
		{`ALTER MATERIALIZED VIEW ddl_aft ALTER COLUMN a SET STATISTICS 10`, "ALTER MATERIALIZED VIEW", `"ddl_aft" is not a materialized view`},
	} {
		if got := CommandTag(parseOne(t, c.sql)); got != c.tag {
			t.Errorf("%s: tag %q, want %q", c.sql, got, c.tag)
		}
		e.fails(c.sql, "42809", c.msg)
	}
}

// TestAlterForeignTableMatViewRename: the RENAME TO and SET SCHEMA forms of ALTER FOREIGN TABLE and ALTER
// MATERIALIZED VIEW refuse a relation of another kind as well, a missing one is 42P01 or skipped with
// IF EXISTS, and RENAME COLUMN accepts any relation that has columns (RangeVarCallbackForRenameAttribute).
func TestAlterForeignTableMatViewRename(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_aftr (a int)`)
	for _, c := range []struct{ sql, tag, code, msg string }{
		{`ALTER FOREIGN TABLE ddl_aftr RENAME TO ddl_aftr2`, "ALTER FOREIGN TABLE", "42809", `"ddl_aftr" is not a foreign table`},
		{`ALTER FOREIGN TABLE ddl_aftr SET SCHEMA public`, "ALTER FOREIGN TABLE", "42809", `"ddl_aftr" is not a foreign table`},
		{`ALTER MATERIALIZED VIEW ddl_aftr RENAME TO ddl_aftr2`, "ALTER MATERIALIZED VIEW", "42809", `"ddl_aftr" is not a materialized view`},
		{`ALTER MATERIALIZED VIEW ddl_aftr SET SCHEMA public`, "ALTER MATERIALIZED VIEW", "42809", `"ddl_aftr" is not a materialized view`},
		{`ALTER FOREIGN TABLE ddl_nosuch RENAME TO ddl_aftr2`, "ALTER FOREIGN TABLE", "42P01", `relation "ddl_nosuch" does not exist`},
		{`ALTER MATERIALIZED VIEW ddl_nosuch SET SCHEMA public`, "ALTER MATERIALIZED VIEW", "42P01", `relation "ddl_nosuch" does not exist`},
	} {
		n := parseOne(t, c.sql)
		if !Handles(n) {
			t.Errorf("%s: not handled", c.sql)
		}
		if got := CommandTag(n); got != c.tag {
			t.Errorf("%s: tag %q, want %q", c.sql, got, c.tag)
		}
		e.fails(c.sql, c.code, c.msg)
	}
	for _, sql := range []string{`ALTER FOREIGN TABLE IF EXISTS ddl_nosuch RENAME TO x`, `ALTER MATERIALIZED VIEW IF EXISTS ddl_nosuch SET SCHEMA public`} {
		e.run(sql)
		if got := e.lastNotice(); got != `NOTICE: relation "ddl_nosuch" does not exist, skipping` {
			t.Errorf("%s: notice %q", sql, got)
		}
	}
	e.run(`ALTER FOREIGN TABLE ddl_aftr RENAME COLUMN a TO b`)
	e.run(`ALTER MATERIALIZED VIEW ddl_aftr RENAME COLUMN b TO a`)
}
