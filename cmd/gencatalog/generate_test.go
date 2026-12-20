package main

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const catalogDir = "../../third_party/postgres/src/include/catalog"

var (
	genOnce sync.Once
	genRes  *result
	genErr  error
)

func generated(t *testing.T) *result {
	t.Helper()
	genOnce.Do(func() { genRes, genErr = generate(catalogDir) })
	if genErr != nil {
		t.Fatal(genErr)
	}
	return genRes
}

// rowByOID returns the row of tbl whose oid column is oid.
func rowByOID(t *testing.T, tbl *table, oid string) []val {
	t.Helper()
	i := tbl.colIndex("oid")
	for _, row := range tbl.rows {
		if row[i].S == oid {
			return row
		}
	}
	t.Fatalf("%s has no row with oid %s", tbl.name, oid)
	return nil
}

func TestRowCounts(t *testing.T) {
	r := generated(t)
	want := map[string]int{
		"pg_proc":      3398,
		"pg_operator":  799,
		"pg_cast":      235,
		"pg_aggregate": 161,
		"pg_opclass":   177,
		"pg_opfamily":  146,
		"pg_amop":      945,
		"pg_amproc":    714,
		// 112 rows of pg_type.dat plus one array row for each of the 81 entries with array_type_oid,
		// plus the row types and array types of the 60 catalogs that pg_type.dat has no row for:
		// 115 with an OID from the counter, and 5 row types with a BKI_ROWTYPE_OID that no .dat file
		// lists (pg_database 1248, pg_authid 2842, pg_auth_members 2843, pg_shseclabel 4066 and
		// pg_subscription 6101).
		"pg_type": 112 + 81 + 115 + 5,
	}
	for name, n := range want {
		tbl := r.table(name)
		if tbl == nil {
			t.Errorf("%s: no such catalog", name)
			continue
		}
		if len(tbl.rows) != n {
			t.Errorf("%s: %d rows, want %d", name, len(tbl.rows), n)
		}
	}
}

func TestEveryCatalogDeclarationHasATable(t *testing.T) {
	r := generated(t)
	if len(r.tables) != 64 {
		t.Errorf("%d catalogs, want 64 (the CATALOG() declarations in pg_*.h)", len(r.tables))
	}
	// pg_attrdef has a header and no .dat file.
	tbl := r.table("pg_attrdef")
	if tbl == nil {
		t.Fatal("pg_attrdef missing")
	}
	if len(tbl.rows) != 0 || len(tbl.cols) == 0 {
		t.Errorf("pg_attrdef: %d rows, %d columns", len(tbl.rows), len(tbl.cols))
	}
	for _, c := range tbl.cols {
		if c.Name == "adbin" && c.Type != "pg_node_tree" {
			t.Errorf("pg_attrdef.adbin type %q, want pg_node_tree", c.Type)
		}
	}
}

func TestCatalogMetadataAndColumns(t *testing.T) {
	r := generated(t)
	proc := r.table("pg_proc")
	if proc.oid != 1255 || proc.rowTypeOID != 81 || !proc.bootstrap || proc.shared {
		t.Errorf("pg_proc: oid %d rowtype %d bootstrap %v shared %v", proc.oid, proc.rowTypeOID, proc.bootstrap, proc.shared)
	}
	if a := r.table("pg_authid"); !a.shared || a.bootstrap {
		t.Errorf("pg_authid: shared %v bootstrap %v", a.shared, a.bootstrap)
	}
	col := func(c string) col { return proc.cols[proc.colIndex(c)] }

	// BKI_LOOKUP with a default, resolved: pg_catalog is 11.
	if d := col("pronamespace").Default; d == nil || *d != (val{S: "11"}) {
		t.Errorf("pronamespace default %v, want 11", d)
	}
	// BKI_DEFAULT(_null_) is a NULL default; no BKI_DEFAULT is no default.
	if d := col("proallargtypes").Default; d == nil || !d.Null {
		t.Errorf("proallargtypes default %v, want NULL", d)
	}
	if d := col("proname").Default; d != nil {
		t.Errorf("proname default %v, want none", d)
	}
	// Array columns: C name proallargtypes[1] of type Oid is _oid; Oid is renamed oid; NameData is name.
	if c := col("proallargtypes"); c.Type != "_oid" {
		t.Errorf("proallargtypes type %q", c.Type)
	}
	if c := col("oid"); c.Type != "oid" {
		t.Errorf("oid type %q", c.Type)
	}
	if c := col("proname"); c.Type != "name" {
		t.Errorf("proname type %q", c.Type)
	}
	// Nullability follows bootstrap.c DefineAttr: fixed width after fixed width not null, forced flags.
	notNull := map[string]bool{
		"oid": true, "proname": true, "pronargs": true, "prorettype": true,
		"proargtypes":    true, // BKI_FORCE_NOT_NULL, although oidvector is variable width
		"proallargtypes": false, "prosrc": true, "probin": false, "proacl": false,
	}
	for name, want := range notNull {
		if got := col(name).NotNull; got != want {
			t.Errorf("pg_proc.%s NotNull %v, want %v", name, got, want)
		}
	}
	// A fixed-width column that follows a variable-width one is nullable.
	typ := r.table("pg_type")
	if typ.cols[typ.colIndex("typlen")].NotNull != true {
		t.Error("pg_type.typlen should be NOT NULL")
	}
	attr := r.table("pg_attribute")
	if attr.cols[attr.colIndex("attoptions")].NotNull {
		t.Error("pg_attribute.attoptions should be nullable")
	}
}

func TestConstants(t *testing.T) {
	r := generated(t)
	fn := map[string]uint32{}
	for _, s := range r.funcSyms {
		fn[s.Name] = s.OID
	}
	for name, oid := range map[string]uint32{"F_TEXTCAT": 1258, "F_INT4PL": 177, "F_NUMERIC_MUL": 1726} {
		if fn[name] != oid {
			t.Errorf("%s = %d, want %d", name, fn[name], oid)
		}
	}
	// Overloaded names get their argument types appended (Gen_fmgrtab.pl).
	if _, ok := fn["F_POW_FLOAT8_FLOAT8"]; !ok {
		t.Error("F_POW_FLOAT8_FLOAT8 missing")
	}
	if _, ok := fn["F_POW"]; ok {
		t.Error("F_POW must not exist: pow is overloaded")
	}
	if len(fn) != 3398 {
		t.Errorf("%d F_ constants, want one per pg_proc row (3398)", len(fn))
	}

	sym := map[string]uint32{}
	for _, s := range r.oidSyms {
		sym[s.Name] = s.OID
	}
	for name, oid := range map[string]uint32{
		"INT4OID": 23, "TEXTOID": 25, "INT4ARRAYOID": 1007, "BOOLOID": 16,
		"BTREE_AM_OID": 403, "Int4EqualOperator": 96, "INTEGER_BTREE_FAM_OID": 1976,
		"PG_CATALOG_NAMESPACE": 11, "BOOTSTRAP_SUPERUSERID": 10, "Template1DbOid": 1,
	} {
		if got, ok := sym[name]; !ok || got != oid {
			t.Errorf("%s = %d (present %v), want %d", name, got, ok, oid)
		}
	}
	// pg_type rows that are rowtypes of bootstrap catalogs have no generated symbol.
	for _, name := range []string{"PG_TYPEOID", "PG_PROCOID", "PG_ATTRIBUTEOID", "PG_CLASSOID"} {
		if _, ok := sym[name]; ok {
			t.Errorf("%s must not be generated", name)
		}
	}
	for name := range sym {
		if _, dup := fn[name]; dup {
			t.Errorf("%s is both an OID symbol and a function constant", name)
		}
	}
}

func TestArrayTypeRows(t *testing.T) {
	r := generated(t)
	typ := r.table("pg_type")
	row := rowByOID(t, typ, "1007")
	want := map[string]string{
		"typname": "_int4", "typnamespace": "11", "typowner": "10", "typlen": "-1",
		"typbyval": "f", "typtype": "b", "typcategory": "A", "typispreferred": "f",
		"typisdefined": "t", "typdelim": ",", "typrelid": "0",
		"typsubscript": "6179", // array_subscript_handler
		"typelem":      "23", "typarray": "0",
		"typinput": "750", "typoutput": "751", "typreceive": "2400", "typsend": "2401", // array_in, _out, _recv, _send
		"typmodin": "0", "typmodout": "0",
		"typanalyze": "3816", // array_typanalyze
		"typalign":   "i", "typstorage": "x", "typnotnull": "f", "typbasetype": "0",
		"typtypmod": "-1", "typndims": "0", "typcollation": "0",
	}
	for name, v := range want {
		if got := row[typ.colIndex(name)]; got != (val{S: v}) {
			t.Errorf("_int4.%s = %+v, want %q", name, got, v)
		}
	}
	for _, name := range []string{"typdefaultbin", "typdefault", "typacl"} {
		if got := row[typ.colIndex(name)]; !got.Null {
			t.Errorf("_int4.%s = %+v, want NULL", name, got)
		}
	}
	// The element type points at its array type.
	if got := rowByOID(t, typ, "23")[typ.colIndex("typarray")]; got.S != "1007" {
		t.Errorf("int4.typarray = %+v, want 1007", got)
	}
	// Arrays of double-aligned element types are double aligned; the delimiter is copied (box uses ';').
	if got := rowByOID(t, typ, "1022")[typ.colIndex("typalign")]; got.S != "d" { // _float8
		t.Errorf("_float8.typalign = %q, want d", got.S)
	}
	if got := rowByOID(t, typ, "1020")[typ.colIndex("typdelim")]; got.S != ";" { // _box
		t.Errorf("_box.typdelim = %q, want ;", got.S)
	}
	// Generated rows follow the .dat rows: first the array types of pg_type.dat, then the row types
	// and arrays of the other catalogs, ending with the row type of the last header.
	if got := typ.rows[len(typ.rows)-1][typ.colIndex("typname")].S; got != "pg_subscription_rel" {
		t.Errorf("last pg_type row is %q, want the row type pg_subscription_rel", got)
	}
}

// The row type of every catalog that pg_type.dat lacks, and its array type, come from a counter that
// starts at FirstGenbkiObjectId and walks the catalogs in the order of meson.build's catalog_headers,
// array type first. The OIDs are those of the reference server.
func TestCatalogRowTypes(t *testing.T) {
	r := generated(t)
	typ := r.table("pg_type")
	name := func(oid string) string { return rowByOID(t, typ, oid)[typ.colIndex("typname")].S }
	for oid, want := range map[string]string{
		"10000": "_pg_attrdef", "10001": "pg_attrdef", "10002": "_pg_constraint", "10003": "pg_constraint",
		"10052": "_pg_database", "10053": "_pg_db_role_setting", "10054": "pg_db_role_setting",
		"10057": "_pg_authid", "10058": "_pg_auth_members", "10059": "_pg_shdepend", "10060": "pg_shdepend",
		"10113": "_pg_subscription_rel", "10114": "pg_subscription_rel",
		// BKI_ROWTYPE_OID: the row type keeps its OID, the array type takes the next counter value.
		"1248": "pg_database", "2842": "pg_authid", "2843": "pg_auth_members", "6101": "pg_subscription",
	} {
		if got := name(oid); got != want {
			t.Errorf("pg_type %s is %q, want %q", oid, got, want)
		}
	}
	n := 0
	i := typ.colIndex("oid")
	for _, row := range typ.rows {
		if oid, _ := strconv.Atoi(row[i].S); oid >= 10000 && oid < 12000 {
			n++
		}
	}
	if n != 115 {
		t.Errorf("%d pg_type rows with an oid in 10000..11999, want 115", n)
	}

	// pg_attrdef: a composite type, variable width, with an array type that points back.
	row := rowByOID(t, typ, "10001")
	for col, want := range map[string]string{
		"typnamespace": "11", "typowner": "10", "typlen": "-1", "typbyval": "f", "typtype": "c",
		"typcategory": "C", "typispreferred": "f", "typisdefined": "t", "typdelim": ",",
		"typrelid": "2604", "typsubscript": "0", "typelem": "0", "typarray": "10000",
		"typinput": "2290", "typoutput": "2291", "typreceive": "2402", "typsend": "2403", // record_in, _out, _recv, _send
		"typmodin": "0", "typmodout": "0", "typanalyze": "0", "typalign": "d", "typstorage": "x",
		"typnotnull": "f", "typbasetype": "0", "typtypmod": "-1", "typndims": "0", "typcollation": "0",
	} {
		if got := row[typ.colIndex(col)]; got != (val{S: want}) {
			t.Errorf("pg_attrdef.%s = %+v, want %q", col, got, want)
		}
	}
	arr := rowByOID(t, typ, "10000")
	for col, want := range map[string]string{"typelem": "10001", "typrelid": "0", "typtype": "b", "typcategory": "A", "typalign": "d", "typlen": "-1"} {
		if got := arr[typ.colIndex(col)]; got != (val{S: want}) {
			t.Errorf("_pg_attrdef.%s = %+v, want %q", col, got, want)
		}
	}
	// The generated rows add no OID symbols: internal/pgoid stays as it is.
	for _, s := range r.oidSyms {
		if s.Catalog == "pg_type" && s.OID >= 10000 {
			t.Errorf("symbol %s for generated type %d", s.Name, s.OID)
		}
	}
}

func TestIndexDeclarations(t *testing.T) {
	r := generated(t)
	cls := r.table("pg_class")
	if len(cls.indexes) != 3 {
		t.Fatalf("pg_class has %d indexes, want 3", len(cls.indexes))
	}
	want := []indexDef{
		{name: "pg_class_oid_index", oid: 2662, unique: true, primary: true, method: "btree", keys: []indexKey{{"oid", "oid_ops"}}},
		{name: "pg_class_relname_nsp_index", oid: 2663, unique: true, method: "btree", keys: []indexKey{{"relname", "name_ops"}, {"relnamespace", "oid_ops"}}},
		{name: "pg_class_tblspc_relfilenode_index", oid: 3455, method: "btree", keys: []indexKey{{"reltablespace", "oid_ops"}, {"relfilenode", "oid_ops"}}},
	}
	if !slices.EqualFunc(cls.indexes, want, func(a, b indexDef) bool {
		return a.name == b.name && a.oid == b.oid && a.unique == b.unique && a.primary == b.primary &&
			a.method == b.method && slices.Equal(a.keys, b.keys)
	}) {
		t.Errorf("pg_class indexes %+v, want %+v", cls.indexes, want)
	}
	proc := r.table("pg_proc")
	var found bool
	for _, ix := range proc.indexes {
		if ix.oid == 2691 {
			found = true
			if !slices.Equal(ix.keys, []indexKey{{"proname", "name_ops"}, {"proargtypes", "oidvector_ops"}, {"pronamespace", "oid_ops"}}) || !ix.unique || ix.primary {
				t.Errorf("index 2691: %+v", ix)
			}
		}
	}
	if !found {
		t.Error("pg_proc has no index 2691")
	}
	n := 0
	for _, tbl := range r.tables {
		n += len(tbl.indexes)
	}
	if n != 124 {
		t.Errorf("%d indexes, want 124 (the reference's catalog indexes)", n)
	}
}

func TestResolvedLookups(t *testing.T) {
	r := generated(t)

	proc := r.table("pg_proc")
	row := rowByOID(t, proc, "1258") // textcat
	for name, want := range map[string]string{
		"proname": "textcat", "prorettype": "25", "proargtypes": "25 25", "pronargs": "2",
		"pronamespace": "11", "proowner": "10", "prolang": "12", "prosupport": "0",
		"provariadic": "0", "prokind": "f", "proisstrict": "t", "prosrc": "textcat",
	} {
		if got := row[proc.colIndex(name)]; got != (val{S: want}) {
			t.Errorf("textcat.%s = %+v, want %q", name, got, want)
		}
	}
	if got := row[proc.colIndex("proallargtypes")]; !got.Null {
		t.Errorf("textcat.proallargtypes = %+v, want NULL", got)
	}
	// An empty argument list stays an empty string, not NULL, and gives pronargs 0.
	for _, row := range proc.rows {
		if row[proc.colIndex("proname")].S == "now" {
			if row[proc.colIndex("pronargs")].S != "0" || row[proc.colIndex("proargtypes")] != (val{S: ""}) {
				t.Errorf("now: pronargs %+v proargtypes %+v", row[proc.colIndex("pronargs")], row[proc.colIndex("proargtypes")])
			}
		}
	}
	// A _oid lookup column: pg_proc rows with proallargtypes carry resolved OIDs in braces.
	found := false
	for _, row := range proc.rows {
		if v := row[proc.colIndex("proallargtypes")]; !v.Null {
			found = true
			if strings.ContainsFunc(v.S, func(r rune) bool { return r >= 'a' && r <= 'z' }) {
				t.Errorf("proallargtypes %q has an unresolved name", v.S)
			}
		}
	}
	if !found {
		t.Error("no pg_proc row has proallargtypes")
	}

	amop := r.table("pg_amop")
	first := amop.rows[0]
	for name, want := range map[string]string{
		"oid":         "10000", // first generated OID (FirstGenbkiObjectId)
		"amopfamily":  "1976",  // btree/integer_ops
		"amopopr":     "95",    // <(int2,int2)
		"amopmethod":  "403",   // btree
		"amoppurpose": "s", "amopsortfamily": "0", "amoplefttype": "21", "amoprighttype": "21",
	} {
		if got := first[amop.colIndex(name)]; got != (val{S: want}) {
			t.Errorf("first pg_amop row .%s = %+v, want %q", name, got, want)
		}
	}
	if got := amop.rows[1][amop.colIndex("oid")].S; got != "10001" {
		t.Errorf("second pg_amop oid %q, want 10001", got)
	}

	op := r.table("pg_operator")
	row = rowByOID(t, op, "551") // int4 +
	for name, want := range map[string]string{
		"oprname": "+", "oprleft": "23", "oprright": "23", "oprresult": "23",
		"oprcom": "551", "oprcode": "177", "oprnegate": "0", "oprrest": "0",
	} {
		if got := row[op.colIndex(name)]; got != (val{S: want}) {
			t.Errorf("operator 551 .%s = %+v, want %q", name, got, want)
		}
	}
	if got := rowByOID(t, op, "96")[op.colIndex("oprnegate")].S; got != "518" { // <>(int4,int4)
		t.Errorf("int4eq oprnegate = %q, want 518", got)
	}

	// The 4 bootstrap catalogs are the only pg_class rows; relnatts is filled in from the headers.
	cls := r.table("pg_class")
	if len(cls.rows) != 4 {
		t.Fatalf("pg_class: %d rows, want 4", len(cls.rows))
	}
	row = rowByOID(t, cls, "1255")
	if row[cls.colIndex("relnatts")].S != strconv.Itoa(len(proc.cols)) || row[cls.colIndex("reltype")].S != "81" {
		t.Errorf("pg_class pg_proc row: relnatts %q reltype %q", row[cls.colIndex("relnatts")].S, row[cls.colIndex("reltype")].S)
	}
}

func TestDescriptionRows(t *testing.T) {
	r := generated(t)
	d := r.table("pg_description")
	i := d.colIndex("objoid")
	var found []val
	for _, row := range d.rows {
		if row[i].S == "1299" && row[d.colIndex("classoid")].S == "1255" {
			found = row
		}
	}
	if found == nil {
		t.Fatal("no pg_description row for now()")
	}
	if got := found[d.colIndex("objsubid")].S; got != "0" {
		t.Errorf("objsubid %q", got)
	}
	if got := found[d.colIndex("description")].S; got != "current transaction time" {
		t.Errorf("description %q", got)
	}
	// Shared catalogs describe into pg_shdescription, which has no objsubid.
	sd := r.table("pg_shdescription")
	if sd.colIndex("objsubid") >= 0 || len(sd.rows) == 0 {
		t.Errorf("pg_shdescription: %d rows, objsubid %d", len(sd.rows), sd.colIndex("objsubid"))
	}
}

func TestBuiltinsTSV(t *testing.T) {
	r := generated(t)
	lines := strings.Split(strings.TrimSuffix(string(r.builtinsTSV()), "\n"), "\n")
	if len(lines) != 3398+1 {
		t.Fatalf("%d lines, want header plus 3398", len(lines))
	}
	if want := "oid\tname\targs\tresult\tstrict\tvolatility\tkind\tlanguage\timplemented"; lines[0] != want {
		t.Errorf("header %q, want %q", lines[0], want)
	}
	if want := "1258\ttextcat\ttext,text\ttext\tt\ti\tf\tinternal\tno"; !slices.Contains(lines, want) {
		t.Errorf("row %q missing", want)
	}
	prev := -1
	for _, l := range lines[1:] {
		f := strings.Split(l, "\t")
		if len(f) != 9 || f[8] != "no" {
			t.Fatalf("bad row %q", l)
		}
		oid, err := strconv.Atoi(f[0])
		if err != nil || oid <= prev {
			t.Fatalf("oid not increasing at %q", l)
		}
		prev = oid
	}
}
