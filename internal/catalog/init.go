package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog/bootstrap"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// InitOptions configures Init.
type InitOptions struct {
	Superuser string // the name of role 10; "" means "postgres"
}

// catState is a catalog being filled: its columns and the INSERT statement.
type catState struct {
	cat    *bootstrap.Catalog
	cols   []column
	insert string
	idx    map[string]int
}

// Init creates the catalog tables, pqlite_meta and the indexes, and fills the catalogs from the
// bootstrap blob, as initdb does. It runs in one transaction on the writer, which must be outside
// any other.
func Init(ctx context.Context, w *sqlitex.Conn, o InitOptions) (err error) {
	su := o.Superuser
	if su == "" {
		su = "postgres"
	}
	b, err := loadBlob(su)
	if err != nil {
		return err
	}
	if _, err := w.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			w.Exec(context.Background(), "ROLLBACK")
		}
	}()
	in := &initState{ctx: ctx, w: w, b: b, su: su, states: map[string]*catState{}}
	if err := in.createMeta(); err != nil {
		return err
	}
	if err := in.fill(); err != nil {
		return err
	}
	if err := in.generate(); err != nil {
		return err
	}
	if err := in.finish(); err != nil {
		return err
	}
	_, err = w.Exec(ctx, "COMMIT")
	return err
}

type initState struct {
	ctx    context.Context
	w      *sqlitex.Conn
	b      *blobInfo
	su     string
	states map[string]*catState
	// template1 is the pg_database row that template0 and postgres copy.
	template1 []bootstrap.Value
}

func (in *initState) createMeta() error {
	for _, q := range []string{
		`CREATE TABLE pqlite_meta (key TEXT PRIMARY KEY NOT NULL, value) WITHOUT ROWID`,
		`INSERT INTO pqlite_meta VALUES ('format_version', ` + strconv.Itoa(FormatVersion) + `)`,
		`INSERT INTO pqlite_meta VALUES ('next_oid', ` + strconv.Itoa(firstUnpinnedObjectID) + `)`,
		`INSERT INTO pqlite_meta VALUES ('catalog_version', 1)`,
	} {
		if _, err := in.w.Exec(in.ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// fill creates every catalog table and inserts the rows of the blob.
func (in *initState) fill() error {
	var cur *catState
	return bootstrap.Each(func(c *bootstrap.Catalog) error {
		ddl, cols, err := in.b.createTable(c)
		if err != nil {
			return err
		}
		if _, err := in.w.Exec(in.ctx, ddl); err != nil {
			return fmt.Errorf("%s: %w", ddl, err)
		}
		cur = &catState{cat: c, cols: cols, idx: map[string]int{}}
		for i, col := range c.Columns {
			cur.idx[col.Name] = i
		}
		cur.insert = `INSERT INTO ` + quote(c.Name) + ` VALUES (?` + strings.Repeat(",?", len(cols)-1) + `)`
		in.states[c.Name] = cur
		return nil
	}, func(row []bootstrap.Value) error {
		if cur.cat.Name == "pg_database" && row[cur.idx["datname"]].Text == "template1" {
			in.template1 = append([]bootstrap.Value(nil), row...)
		}
		return cur.insertRow(in, row)
	})
}

// insertRow converts a row of text values to their stored forms and inserts it.
func (s *catState) insertRow(in *initState, row []bootstrap.Value) error {
	args := make([]driver.Value, len(row))
	for i, v := range row {
		if v.Null {
			continue
		}
		text, null := substitute(v.Text, in.su)
		if null {
			continue
		}
		col := s.cols[i]
		if col.typ == nil {
			return fmt.Errorf("%s.%s: a value of a type with no stored form", s.cat.Name, col.name)
		}
		d, err := col.typ.In(text, -1, nil)
		if err != nil {
			return fmt.Errorf("%s.%s: %q: %w", s.cat.Name, col.name, text, err)
		}
		args[i] = d
	}
	if _, err := in.w.Exec(in.ctx, s.insert, args...); err != nil {
		return fmt.Errorf("%s: %w", s.cat.Name, err)
	}
	return nil
}

// build makes a row of a catalog from the values in set, NULL for the columns in null, and the
// column defaults for the others.
func (s *catState) build(set map[string]string, null ...string) ([]bootstrap.Value, error) {
	row := make([]bootstrap.Value, len(s.cat.Columns))
	for name := range set {
		if _, ok := s.idx[name]; !ok {
			return nil, fmt.Errorf("%s has no column %s", s.cat.Name, name)
		}
	}
	for i, col := range s.cat.Columns {
		switch text, ok := set[col.Name]; {
		case slices.Contains(null, col.Name):
			row[i] = bootstrap.Value{Null: true}
		case ok:
			row[i] = bootstrap.Value{Text: text}
		case col.Default != nil:
			row[i] = *col.Default
		default:
			return nil, fmt.Errorf("%s.%s: no value and no default", s.cat.Name, col.Name)
		}
	}
	return row, nil
}

// add inserts a generated row.
func (in *initState) add(catalog string, set map[string]string, null ...string) error {
	s := in.states[catalog]
	row, err := s.build(set, null...)
	if err != nil {
		return err
	}
	return s.insertRow(in, row)
}

func boolText(b bool) string {
	if b {
		return "t"
	}
	return "f"
}

// systemColumns are the system columns of every table, as SysAtt in heap.c: name, type and number.
var systemColumns = []struct {
	name, typ string
	num       int
}{
	{"ctid", "tid", -1}, {"xmin", "xid", -2}, {"cmin", "cid", -3},
	{"xmax", "xid", -4}, {"cmax", "cid", -5}, {"tableoid", "oid", -6},
}

// generate adds the rows that bootstrap and initdb make by other means than the .dat files: the
// pg_attribute rows of every catalog, the pg_class rows of the catalogs that have none, and the
// template0 and postgres databases.
func (in *initState) generate() error {
	for _, c := range in.b.cats {
		for i, col := range c.Columns {
			ti, ok := in.b.types[col.Type]
			if !ok {
				return fmt.Errorf("%s.%s: no pg_type row for %s", c.Name, col.Name, col.Type)
			}
			// morph_row_for_pgattr
			ndims, collation := "0", "0"
			if ti.category == "A" {
				ndims = "1"
			}
			if ti.collation != "0" {
				collation = "950" // C
			}
			if err := in.add("pg_attribute", map[string]string{
				"attrelid": strconv.Itoa(int(c.OID)), "attname": col.Name, "atttypid": strconv.Itoa(int(ti.oid)),
				"attlen": ti.len, "attnum": strconv.Itoa(i + 1), "attndims": ndims, "attbyval": ti.byval,
				"attalign": ti.align, "attstorage": ti.storage, "attnotnull": boolText(col.NotNull), "attcollation": collation,
			}); err != nil {
				return err
			}
		}
		for _, sc := range systemColumns {
			ti := in.b.types[sc.typ]
			if err := in.add("pg_attribute", map[string]string{
				"attrelid": strconv.Itoa(int(c.OID)), "attname": sc.name, "atttypid": strconv.Itoa(int(ti.oid)),
				"attlen": ti.len, "attnum": strconv.Itoa(sc.num), "attndims": "0", "attbyval": ti.byval,
				"attalign": ti.align, "attstorage": ti.storage, "attnotnull": "t", "attcollation": "0",
			}); err != nil {
				return err
			}
		}
	}
	if err := in.addClasses(); err != nil {
		return err
	}
	if err := in.addIndexes(); err != nil {
		return err
	}
	if err := in.addConstraints(); err != nil {
		return err
	}
	if err := in.addProcDefaults(); err != nil {
		return err
	}
	return in.addDatabases()
}

// makeIntervalDefaults is proargdefaults of make_interval (OID 3464): int4 0 six times and float8 0.0,
// in the stored text of internal/analyze (store.go).
var makeIntervalDefaults = "(" + strings.Repeat("{CONST :Type 23 :TypMod -1 :Val i0} ", 6) + "{CONST :Type 701 :TypMod -1 :Val f0000000000000000})"

// jsonStripNullsDefaults is proargdefaults of json_strip_nulls (OID 3261) and jsonb_strip_nulls (3262): bool false (a bool is stored as
// int64 0 or 1), in the stored text of internal/analyze.
const jsonStripNullsDefaults = "({CONST :Type 16 :TypMod -1 :Val i0})"

// jsonbSetDefaults and jsonbInsertDefaults are proargdefaults of jsonb_set (OID 3305), true, and of jsonb_insert
// (3579), false: a bool is stored as int64 0 or 1.
const (
	jsonbSetDefaults    = "({CONST :Type 16 :TypMod -1 :Val i1})"
	jsonbInsertDefaults = jsonStripNullsDefaults
)

// promoteDefaults is proargdefaults of pg_promote (OID 3436), wait true and wait_seconds 60: a bool is stored as
// int64 0 or 1.
const promoteDefaults = "({CONST :Type 16 :TypMod -1 :Val i1} {CONST :Type 23 :TypMod -1 :Val i60})"

// jsonpathFuncDefaults is proargdefaults of the jsonb_path_* functions, which take vars jsonb DEFAULT '{}' and silent
// boolean DEFAULT false, and jsonbSetLaxDefaults that of jsonb_set_lax (OID 5054), create_if_missing true and
// null_value_treatment text 'use_json_null', as system_functions.sql has them.
const (
	jsonpathFuncDefaults = `({CONST :Type 3802 :TypMod -1 :Val "{}"} {CONST :Type 16 :TypMod -1 :Val i0})`
	jsonbSetLaxDefaults  = `({CONST :Type 16 :TypMod -1 :Val i1} {CONST :Type 25 :TypMod -1 :Val "use_json_null"})`
)

// addProcDefaults sets the default arguments of the functions whose DEFAULT clauses are in
// system_functions.sql. The standalone backend creates them there, which pqlite cannot run yet
// (tests/initdb/skipped.txt), and pg_proc.dat has no way to say them. Only make_interval, json_strip_nulls,
// jsonb_strip_nulls, jsonb_set, jsonb_insert, jsonb_set_lax, pg_promote and the jsonb_path_* functions (with their argument names) are set.
func (in *initState) addProcDefaults() error {
	if _, err := in.w.Exec(in.ctx, `UPDATE pg_proc SET pronargdefaults = 7, proargdefaults = ? WHERE oid = 3464`, makeIntervalDefaults); err != nil {
		return err
	}
	names, err := textArray([]string{"target", "strip_in_arrays"}) // system_functions.sql names them
	if err != nil {
		return err
	}
	_, err = in.w.Exec(in.ctx, `UPDATE pg_proc SET pronargdefaults = 1, proargdefaults = ?, proargnames = ? WHERE oid IN (3261, 3262)`, jsonStripNullsDefaults, names)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		oid        int64
		last, defs string
	}{{3305, "create_if_missing", jsonbSetDefaults}, {3579, "insert_after", jsonbInsertDefaults}} {
		names, err := textArray([]string{"jsonb_in", "path", "replacement", f.last})
		if err != nil {
			return err
		}
		if _, err := in.w.Exec(in.ctx, `UPDATE pg_proc SET pronargdefaults = 1, proargdefaults = ?, proargnames = ? WHERE oid = ?`, f.defs, names, f.oid); err != nil {
			return err
		}
	}
	names, err = textArray([]string{"jsonb_in", "path", "replacement", "create_if_missing", "null_value_treatment"})
	if err != nil {
		return err
	}
	if _, err := in.w.Exec(in.ctx, `UPDATE pg_proc SET pronargdefaults = 2, proargdefaults = ?, proargnames = ? WHERE oid = ?`, jsonbSetLaxDefaults, names, int64(pgoid.F_JSONB_SET_LAX)); err != nil {
		return err
	}
	names, err = textArray([]string{"wait", "wait_seconds"})
	if err != nil {
		return err
	}
	if _, err := in.w.Exec(in.ctx, `UPDATE pg_proc SET pronargdefaults = 2, proargdefaults = ?, proargnames = ? WHERE oid = ?`, promoteDefaults, names, int64(pgoid.F_PG_PROMOTE)); err != nil {
		return err
	}
	names, err = textArray([]string{"target", "path", "vars", "silent"})
	if err != nil {
		return err
	}
	_, err = in.w.Exec(in.ctx, `UPDATE pg_proc SET pronargdefaults = 2, proargdefaults = ?, proargnames = ? WHERE oid IN (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, jsonpathFuncDefaults, names,
		int64(pgoid.F_JSONB_PATH_EXISTS), int64(pgoid.F_JSONB_PATH_QUERY), int64(pgoid.F_JSONB_PATH_QUERY_ARRAY), int64(pgoid.F_JSONB_PATH_QUERY_FIRST), int64(pgoid.F_JSONB_PATH_MATCH),
		int64(pgoid.F_JSONB_PATH_EXISTS_TZ), int64(pgoid.F_JSONB_PATH_QUERY_TZ), int64(pgoid.F_JSONB_PATH_QUERY_ARRAY_TZ), int64(pgoid.F_JSONB_PATH_QUERY_FIRST_TZ), int64(pgoid.F_JSONB_PATH_MATCH_TZ))
	return err
}

// addClasses adds the pg_class row of every catalog that the blob has no row for.
func (in *initState) addClasses() error {
	have := map[int64]bool{}
	r, err := in.w.Query(in.ctx, `SELECT oid FROM pg_class`)
	if err != nil {
		return err
	}
	dest := make([]driver.Value, 1)
	for r.Next(dest) == nil {
		have[dest[0].(int64)] = true
	}
	if err := r.Close(); err != nil {
		return err
	}
	for _, c := range in.b.cats {
		if have[int64(c.OID)] {
			continue
		}
		tablespace := "0"
		if c.Shared {
			tablespace = "1664" // pg_global
		}
		if err := in.add("pg_class", map[string]string{
			"oid": strconv.Itoa(int(c.OID)), "relname": c.Name, "relnamespace": "11",
			"reltype": strconv.Itoa(int(in.b.types[c.Name].oid)), "relnatts": strconv.Itoa(len(c.Columns)),
			"relisshared": boolText(c.Shared), "reltablespace": tablespace, "relhasindex": "f",
		}); err != nil {
			return err
		}
	}
	return nil
}

// one returns the only row of a query, which must have one.
func (in *initState) one(sql string, args ...driver.Value) ([]driver.Value, error) {
	r, err := in.w.Query(in.ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	dest := make([]driver.Value, len(r.Columns()))
	if err := r.Next(dest); err != nil {
		return nil, fmt.Errorf("%s %v: %w", sql, args, err)
	}
	return dest, nil
}

// addIndexes adds the pg_class, pg_index and pg_attribute rows of the declared indexes, as
// index_create, UpdateIndexRelation and ConstructTupleDescriptor do for an index of a catalog.
// Whether a key is collatable is a matter of the column, as in ComputeIndexAttrs; the type of the
// index column is the key type of the operator class (opckeytype) if it has one.
func (in *initState) addIndexes() error {
	for _, c := range in.b.cats {
		tablespace := "0"
		if c.Shared {
			tablespace = "1664" // pg_global
		}
		for _, ix := range c.Indexes {
			am, err := in.one(`SELECT oid FROM pg_am WHERE amname = ?`, ix.Method)
			if err != nil {
				return err
			}
			var indkey, indcollation, indclass, indoption []string
			for i, k := range ix.Keys {
				num := slices.IndexFunc(c.Columns, func(col bootstrap.Column) bool { return col.Name == k.Column })
				if num < 0 {
					return fmt.Errorf("index %s: %s has no column %s", ix.Name, c.Name, k.Column)
				}
				colType := in.b.types[c.Columns[num].Type]
				op, err := in.one(`SELECT oid, opckeytype FROM pg_opclass WHERE opcmethod = ? AND opcname = ?`, am[0], k.OpClass)
				if err != nil {
					return err
				}
				keyType := colType
				if op[1] != int64(0) {
					keyType = in.b.byOID[uint32(op[1].(int64))]
				}
				collation := "0"
				if colType.collation != "0" {
					collation = "950" // C
				}
				ndims := "0"
				if colType.category == "A" {
					ndims = "1"
				}
				if err := in.add("pg_attribute", map[string]string{
					"attrelid": strconv.Itoa(int(ix.OID)), "attname": k.Column, "atttypid": strconv.Itoa(int(keyType.oid)),
					"attlen": keyType.len, "attnum": strconv.Itoa(i + 1), "attndims": ndims, "attbyval": keyType.byval,
					"attalign": keyType.align, "attstorage": keyType.storage, "attnotnull": "f", "attcollation": collation,
				}); err != nil {
					return err
				}
				indkey = append(indkey, strconv.Itoa(num+1))
				indcollation = append(indcollation, collation)
				indclass = append(indclass, strconv.FormatInt(op[0].(int64), 10))
				indoption = append(indoption, "0")
			}
			n := strconv.Itoa(len(ix.Keys))
			if err := in.add("pg_class", map[string]string{
				"oid": strconv.Itoa(int(ix.OID)), "relname": ix.Name, "relnamespace": "11", "reltype": "0",
				"relam": strconv.FormatInt(am[0].(int64), 10), "relnatts": n, "relkind": "i", "relisshared": boolText(c.Shared),
				"reltablespace": tablespace, "relfrozenxid": "0", "relminmxid": "0",
			}); err != nil {
				return err
			}
			if err := in.add("pg_index", map[string]string{
				"indexrelid": strconv.Itoa(int(ix.OID)), "indrelid": strconv.Itoa(int(c.OID)), "indnatts": n, "indnkeyatts": n,
				"indisunique": boolText(ix.Unique), "indnullsnotdistinct": "f", "indisprimary": boolText(ix.Primary), "indisexclusion": "f",
				"indimmediate": "t", "indisclustered": "f", "indisvalid": "t", "indcheckxmin": "f", "indisready": "t",
				"indislive": "t", "indisreplident": "f", "indkey": strings.Join(indkey, " "),
				"indcollation": strings.Join(indcollation, " "), "indclass": strings.Join(indclass, " "),
				"indoption": strings.Join(indoption, " "),
			}, "indexprs", "indpred"); err != nil {
				return err
			}
		}
	}
	return nil
}

// catalogOrder is the order of catalog_headers in src/include/catalog/meson.build, which genbki.pl
// walks the catalogs in; the blob lists them alphabetically.
var catalogOrder = []string{
	"pg_proc", "pg_type", "pg_attribute", "pg_class", "pg_attrdef", "pg_constraint", "pg_inherits",
	"pg_index", "pg_operator", "pg_opfamily", "pg_opclass", "pg_am", "pg_amop", "pg_amproc",
	"pg_language", "pg_largeobject_metadata", "pg_largeobject", "pg_aggregate", "pg_statistic",
	"pg_statistic_ext", "pg_statistic_ext_data", "pg_rewrite", "pg_trigger", "pg_event_trigger",
	"pg_description", "pg_cast", "pg_enum", "pg_namespace", "pg_conversion", "pg_depend",
	"pg_database", "pg_db_role_setting", "pg_tablespace", "pg_authid", "pg_auth_members",
	"pg_shdepend", "pg_shdescription", "pg_ts_config", "pg_ts_config_map", "pg_ts_dict",
	"pg_ts_parser", "pg_ts_template", "pg_extension", "pg_foreign_data_wrapper", "pg_foreign_server",
	"pg_user_mapping", "pg_foreign_table", "pg_policy", "pg_replication_origin", "pg_default_acl",
	"pg_init_privs", "pg_seclabel", "pg_shseclabel", "pg_collation", "pg_parameter_acl",
	"pg_partitioned_table", "pg_range", "pg_transform", "pg_sequence", "pg_publication",
	"pg_publication_namespace", "pg_publication_rel", "pg_subscription", "pg_subscription_rel",
}

// addConstraints adds the pg_constraint rows of system_constraints.sql, which has an ALTER TABLE
// ... ADD PRIMARY KEY or UNIQUE USING INDEX for every unique index, in the order of genbki.pl
// (152-159). A primary key first gets one NOT NULL constraint per key column, in key order
// (parse_utilcmd.c:2572-2576); the constraint of a unique index takes the name of the index.
// PostgreSQL's OIDs are below 12000; these are the first from 12000 (R40), and next_oid follows
// the last. PostgreSQL records no pg_depend row for them: the relation they belong to is pinned, and
// so are they, as the index that depends on them.
func (in *initState) addConstraints() error {
	oid := firstUnpinnedObjectID
	add := func(c *bootstrap.Catalog, name, typ string, indid uint32, keys []int) error {
		attnums := make([]string, len(keys))
		for i, k := range keys {
			attnums[i] = strconv.Itoa(k)
		}
		inherit := "f" // connoinherit: set for the constraint of an index, not for a NOT NULL
		if typ != "n" {
			inherit = "t"
		}
		err := in.add("pg_constraint", map[string]string{
			"oid": strconv.Itoa(oid), "conname": name, "connamespace": "11", "contype": typ,
			"condeferrable": "f", "condeferred": "f", "conenforced": "t", "convalidated": "t",
			"conrelid": strconv.Itoa(int(c.OID)), "contypid": "0", "conindid": strconv.Itoa(int(indid)), "conparentid": "0",
			"confrelid": "0", "confupdtype": " ", "confdeltype": " ", "confmatchtype": " ", "conislocal": "t", "coninhcount": "0",
			"connoinherit": inherit, "conperiod": "f", "conkey": "{" + strings.Join(attnums, ",") + "}",
		}, "confkey", "conpfeqop", "conppeqop", "conffeqop", "confdelsetcols", "conexclop", "conbin")
		oid++
		return err
	}
	for _, name := range catalogOrder {
		i := slices.IndexFunc(in.b.cats, func(c *bootstrap.Catalog) bool { return c.Name == name })
		if i < 0 {
			return fmt.Errorf("catalogOrder has %s, which the blob has not", name)
		}
		c := in.b.cats[i]
		for _, ix := range c.Indexes {
			if !ix.Unique {
				continue
			}
			keys := make([]int, len(ix.Keys))
			for i, k := range ix.Keys {
				keys[i] = slices.IndexFunc(c.Columns, func(col bootstrap.Column) bool { return col.Name == k.Column }) + 1
				if keys[i] == 0 {
					return fmt.Errorf("index %s: %s has no column %s", ix.Name, c.Name, k.Column)
				}
			}
			typ := "u"
			if ix.Primary {
				typ = "p"
				for i, k := range ix.Keys {
					if err := add(c, c.Name+"_"+k.Column+"_not_null", "n", 0, keys[i:i+1]); err != nil {
						return err
					}
				}
			}
			if err := add(c, ix.Name, typ, ix.OID, keys); err != nil {
				return err
			}
		}
	}
	if len(catalogOrder) != len(in.b.cats) {
		return fmt.Errorf("catalogOrder has %d catalogs, the blob %d", len(catalogOrder), len(in.b.cats))
	}
	_, err := in.w.Exec(in.ctx, `UPDATE pqlite_meta SET value = ? WHERE key = 'next_oid'`, int64(oid))
	return err
}

// addDatabases adds template0 and postgres as initdb's make_template0 and make_postgres do: copies
// of template1.
func (in *initState) addDatabases() error {
	s := in.states["pg_database"]
	for _, d := range []struct {
		oid, name, isTemplate, allowConn string
	}{{"4", "template0", "t", "f"}, {"5", "postgres", "f", "t"}} {
		row := append([]bootstrap.Value(nil), in.template1...)
		row[s.idx["oid"]] = bootstrap.Value{Text: d.oid}
		row[s.idx["datname"]] = bootstrap.Value{Text: d.name}
		row[s.idx["datistemplate"]] = bootstrap.Value{Text: d.isTemplate}
		row[s.idx["datallowconn"]] = bootstrap.Value{Text: d.allowConn}
		if err := s.insertRow(in, row); err != nil {
			return err
		}
	}
	return nil
}

// setupDescription is setup_description of initdb.c: a description for each operator's function.
// PostgreSQL's LIKE is case sensitive, so the SQLite statement uses GLOB.
const setupDescription = `WITH funcdescs AS (
	SELECT p.oid AS p_oid, o.oid AS o_oid, oprname
	FROM pg_proc p JOIN pg_operator o ON oprcode = p.oid)
INSERT INTO pg_description
	SELECT p_oid, 1255, 0, 'implementation of ' || oprname || ' operator'
	FROM funcdescs
	WHERE NOT EXISTS (SELECT 1 FROM pg_description WHERE objoid = p_oid AND classoid = 1255)
	AND NOT EXISTS (SELECT 1 FROM pg_description
		WHERE objoid = o_oid AND classoid = 2617 AND description GLOB 'deprecated*')`

// finish creates the indexes, marks the catalogs that have one, and adds the operator descriptions.
func (in *initState) finish() error {
	for _, c := range in.b.cats {
		for i := range c.Indexes {
			q := createIndex(c.Name, &c.Indexes[i])
			if _, err := in.w.Exec(in.ctx, q); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		if len(c.Indexes) > 0 {
			if _, err := in.w.Exec(in.ctx, `UPDATE pg_class SET relhasindex = 1 WHERE oid = ?`, int64(c.OID)); err != nil {
				return err
			}
		}
	}
	_, err := in.w.Exec(in.ctx, setupDescription)
	return err
}
