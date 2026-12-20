package catalog

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestAccessors(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	s, _ := reader(t, db, c)

	ty, err := s.Type(ctx, 23)
	if err != nil || ty == nil || ty.Name != "int4" {
		t.Fatalf("Type(23) = %+v, %v", ty, err)
	}
	if ty, err = s.TypeByName(ctx, "int4", 11); err != nil || ty == nil || ty.OID != 23 {
		t.Fatalf("TypeByName(int4, 11) = %+v, %v", ty, err)
	}
	p, err := s.Proc(ctx, 1258)
	if err != nil || p == nil {
		t.Fatalf("Proc(1258) = %v, %v", p, err)
	}
	if fmt.Sprint(p.ArgTypes) != "[25 25]" || p.RetType != 25 {
		t.Errorf("Proc(1258) has ArgTypes %v and RetType %d, want [25 25] and 25", p.ArgTypes, p.RetType)
	}
	ps, err := s.ProcsByName(ctx, "textcat")
	if err != nil || len(ps) != 1 || ps[0].OID != 1258 {
		t.Errorf("ProcsByName(textcat) = %v, %v", ps, err)
	}
	op, err := s.Operator(ctx, 551)
	if err != nil || op == nil || op.Name != "+" || op.Left != 23 || op.Right != 23 || op.Result != 23 {
		t.Errorf("Operator(551) = %+v, %v", op, err)
	}
	ops, err := s.OperatorsByName(ctx, "+")
	if err != nil || len(ops) < 10 {
		t.Fatalf("OperatorsByName(+) = %d operators, %v", len(ops), err)
	}
	for i := 1; i < len(ops); i++ {
		if ops[i-1].OID >= ops[i].OID {
			t.Errorf("OperatorsByName(+) is not ordered by oid: %d before %d", ops[i-1].OID, ops[i].OID)
		}
	}
	if cs, err := s.Cast(ctx, 23, 20); err != nil || cs == nil || cs.Source != 23 || cs.Target != 20 {
		t.Errorf("Cast(23, 20) = %+v, %v", cs, err)
	}
	if cs, err := s.Cast(ctx, 23, 99999); err != nil || cs != nil {
		t.Errorf("Cast(23, 99999) = %+v, %v, want nil", cs, err)
	}
	if n, err := s.NamespaceByName(ctx, "public"); err != nil || n == nil || n.OID != 2200 {
		t.Errorf("NamespaceByName(public) = %+v, %v", n, err)
	}
	if n, err := s.Namespace(ctx, 11); err != nil || n == nil || n.Name != "pg_catalog" {
		t.Errorf("Namespace(11) = %+v, %v", n, err)
	}
	cl, err := s.ClassByName(ctx, "pg_class", 11)
	if err != nil || cl == nil || cl.OID != 1259 || cl.Kind != 'r' {
		t.Fatalf("ClassByName(pg_class, 11) = %+v, %v", cl, err)
	}
	if cl2, err := s.Class(ctx, 1259); err != nil || cl2 != cl {
		t.Errorf("Class(1259) = %p, %v, want the pointer of ClassByName %p", cl2, err, cl)
	}
	attrs, err := s.Attributes(ctx, 1259)
	if err != nil || len(attrs) != int(cl.NAtts) {
		t.Fatalf("Attributes(1259) has %d entries, %v; pg_class has %d", len(attrs), err, cl.NAtts)
	}
	if attrs[0].Name != "oid" || attrs[0].Num != 1 || attrs[0].TypeID != 26 || !attrs[0].NotNull {
		t.Errorf("first attribute of pg_class is %+v", attrs[0])
	}

	// A missing row is cached too: the second lookup runs no query.
	for _, miss := range []func() (bool, error){
		func() (bool, error) { v, err := s.Type(ctx, 99999); return v == nil, err },
		func() (bool, error) { v, err := s.Proc(ctx, 99999); return v == nil, err },
		func() (bool, error) { v, err := s.NamespaceByName(ctx, "nosuch"); return v == nil, err },
		func() (bool, error) { v, err := s.ClassByName(ctx, "nosuch", 11); return v == nil, err },
		func() (bool, error) { v, err := s.ProcsByName(ctx, "nosuch"); return len(v) == 0, err },
	} {
		for i := 0; i < 2; i++ {
			before := c.queries.Load()
			nilResult, err := miss()
			if err != nil || !nilResult {
				t.Fatalf("a missing row gave nil: %v, %v", nilResult, err)
			}
			if got := c.queries.Load() - before; (i == 0) != (got > 0) {
				t.Errorf("lookup %d of a missing row ran %d queries", i+1, got)
			}
		}
	}
}

// TestRefAccessors compares the typed rows with the recorded reference catalogs.
func TestRefAccessors(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s, _ := reader(t, db, NewCache(2<<20))
	oid := func(x *tsv, row []*string) uint32 {
		n, err := strconv.ParseUint(*row[x.col("oid")], 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		return uint32(n)
	}
	b := func(v bool) string {
		if v {
			return "t"
		}
		return "f"
	}
	ch := func(c byte) string {
		if c == 0 {
			return ""
		}
		return string(c)
	}
	check := func(table string, o uint32, got map[string]string, x *tsv, row []*string) {
		for col, g := range got {
			if w := *row[x.col(col)]; g != w {
				t.Errorf("%s %d %s = %q, want %q", table, o, col, g, w)
			}
		}
	}
	x := readTSV(t, "pg_type")
	for _, row := range x.rows {
		o := oid(x, row)
		v, err := s.Type(ctx, o)
		if err != nil || v == nil {
			t.Fatalf("Type(%d) = %v, %v", o, v, err)
		}
		check("pg_type", o, map[string]string{
			"typname": v.Name, "typnamespace": fmt.Sprint(v.Namespace), "typowner": fmt.Sprint(v.Owner),
			"typlen": fmt.Sprint(v.Len), "typbyval": b(v.ByVal), "typtype": ch(v.Typtype), "typcategory": ch(v.Category),
			"typispreferred": b(v.IsPreferred), "typisdefined": b(v.IsDefined), "typdelim": ch(v.Delim),
			"typrelid": fmt.Sprint(v.Relid), "typsubscript": fmt.Sprint(v.Subscript), "typelem": fmt.Sprint(v.Elem),
			"typarray": fmt.Sprint(v.Array), "typinput": fmt.Sprint(v.Input), "typoutput": fmt.Sprint(v.Output),
			"typreceive": fmt.Sprint(v.Receive), "typsend": fmt.Sprint(v.Send), "typmodin": fmt.Sprint(v.ModIn),
			"typmodout": fmt.Sprint(v.ModOut), "typalign": ch(v.Align), "typstorage": ch(v.Storage),
			"typnotnull": b(v.NotNull), "typbasetype": fmt.Sprint(v.BaseType), "typtypmod": fmt.Sprint(v.TypMod),
			"typndims": fmt.Sprint(v.NDims), "typcollation": fmt.Sprint(v.Collation),
		}, x, row)
	}
	x = readTSV(t, "pg_operator")
	for _, row := range x.rows {
		o := oid(x, row)
		v, err := s.Operator(ctx, o)
		if err != nil || v == nil {
			t.Fatalf("Operator(%d) = %v, %v", o, v, err)
		}
		check("pg_operator", o, map[string]string{
			"oprname": v.Name, "oprnamespace": fmt.Sprint(v.Namespace), "oprkind": ch(v.Kind),
			"oprcanmerge": b(v.CanMerge), "oprcanhash": b(v.CanHash), "oprleft": fmt.Sprint(v.Left),
			"oprright": fmt.Sprint(v.Right), "oprresult": fmt.Sprint(v.Result), "oprcom": fmt.Sprint(v.Com),
			"oprnegate": fmt.Sprint(v.Negate), "oprcode": fmt.Sprint(v.Code), "oprrest": fmt.Sprint(v.Rest),
			"oprjoin": fmt.Sprint(v.Join),
		}, x, row)
	}
	x = readTSV(t, "pg_cast")
	for _, row := range x.rows {
		o := oid(x, row)
		src, _ := strconv.Atoi(*row[x.col("castsource")])
		tgt, _ := strconv.Atoi(*row[x.col("casttarget")])
		v, err := s.Cast(ctx, uint32(src), uint32(tgt))
		if err != nil || v == nil {
			t.Fatalf("Cast(%d, %d) = %v, %v", src, tgt, v, err)
		}
		check("pg_cast", o, map[string]string{
			"oid": fmt.Sprint(v.OID), "castfunc": fmt.Sprint(v.Func), "castcontext": ch(v.Context), "castmethod": ch(v.Method),
		}, x, row)
	}
	list := func(a []uint32, open, sep, close string) string {
		var parts []string
		for _, e := range a {
			parts = append(parts, fmt.Sprint(e))
		}
		return open + strings.Join(parts, sep) + close
	}
	x = readTSV(t, "pg_proc")
	for _, row := range x.rows {
		o := oid(x, row)
		v, err := s.Proc(ctx, o)
		if err != nil || v == nil {
			t.Fatalf("Proc(%d) = %v, %v", o, v, err)
		}
		got := map[string]string{
			"proname": v.Name, "pronamespace": fmt.Sprint(v.Namespace), "proowner": fmt.Sprint(v.Owner),
			"prolang": fmt.Sprint(v.Lang), "provariadic": fmt.Sprint(v.Variadic), "prosupport": fmt.Sprint(v.Support),
			"prokind": ch(v.Kind), "prosecdef": b(v.SecDef), "proleakproof": b(v.LeakProof), "proisstrict": b(v.Strict),
			"proretset": b(v.RetSet), "provolatile": ch(v.Volatile), "proparallel": ch(v.Parallel),
			"pronargs": fmt.Sprint(v.NArgs), "pronargdefaults": fmt.Sprint(v.NArgDefaults),
			"prorettype": fmt.Sprint(v.RetType), "proargtypes": list(v.ArgTypes, "", " ", ""), "prosrc": v.Src,
		}
		if *row[x.col("prolang")] == "14" {
			// system_functions.sql turns some internal functions into SQL ones: compare what it leaves alone.
			for _, col := range []string{"prosrc", "proowner", "prolang", "provariadic", "prosupport", "prokind", "prosecdef",
				"proleakproof", "proisstrict", "proretset", "provolatile", "proparallel", "pronargdefaults"} {
				delete(got, col)
			}
			check("pg_proc", o, got, x, row)
			continue
		}
		check("pg_proc", o, got, x, row)
		if w := row[x.col("proallargtypes")]; (w == nil) != (v.AllArgTypes == nil) || w != nil && *w != list(v.AllArgTypes, "{", ",", "}") {
			t.Errorf("pg_proc %d proallargtypes = %v, want %s", o, v.AllArgTypes, str(w))
		}
		if w := row[x.col("proargmodes")]; (w == nil) != (v.ArgModes == nil) || w != nil && *w != "{"+strings.Join(strings.Split(string(v.ArgModes), ""), ",")+"}" {
			t.Errorf("pg_proc %d proargmodes = %q, want %s", o, v.ArgModes, str(w))
		}
		if w := row[x.col("proargnames")]; (w == nil) != (v.ArgNames == nil) {
			t.Errorf("pg_proc %d proargnames = %q, want %s", o, v.ArgNames, str(w))
		} else if w != nil {
			names := make([]string, len(v.ArgNames))
			for i, n := range v.ArgNames {
				names[i] = n
				if n == "" {
					names[i] = `""`
				}
			}
			if g := "{" + strings.Join(names, ",") + "}"; g != *w {
				t.Errorf("pg_proc %d proargnames = %s, want %s", o, g, *w)
			}
		}
	}
	x = readTSV(t, "pg_namespace")
	for _, row := range x.rows {
		o := oid(x, row)
		v, err := s.Namespace(ctx, o)
		if err != nil || v == nil {
			t.Fatalf("Namespace(%d) = %v, %v", o, v, err)
		}
		check("pg_namespace", o, map[string]string{"nspname": v.Name, "nspowner": fmt.Sprint(v.Owner)}, x, row)
	}
	x = readTSV(t, "pg_class")
	for _, row := range x.rows {
		o := oid(x, row)
		v, err := s.Class(ctx, o)
		if err != nil || v == nil {
			t.Fatalf("Class(%d) = %v, %v", o, v, err)
		}
		check("pg_class", o, map[string]string{
			"relname": v.Name, "relnamespace": fmt.Sprint(v.Namespace), "reltype": fmt.Sprint(v.Type),
			"reloftype": fmt.Sprint(v.OfType), "relowner": fmt.Sprint(v.Owner), "relam": fmt.Sprint(v.AM),
			"relkind": ch(v.Kind), "relpersistence": ch(v.Persistence), "relnatts": fmt.Sprint(v.NAtts),
			"relisshared": b(v.IsShared), "relhasindex": b(v.HasIndex),
		}, x, row)
	}
	x = readTSV(t, "pg_attribute")
	byRel := map[uint32][]*Attribute{}
	for _, row := range x.rows {
		n, _ := strconv.ParseUint(*row[x.col("attrelid")], 10, 32)
		rel := uint32(n)
		if _, ok := byRel[rel]; !ok {
			attrs, err := s.Attributes(ctx, rel)
			if err != nil {
				t.Fatal(err)
			}
			byRel[rel] = attrs
		}
		num, _ := strconv.Atoi(*row[x.col("attnum")])
		if num <= 0 {
			continue
		}
		if num > len(byRel[rel]) {
			t.Fatalf("relation %d has %d attributes, want attnum %d", rel, len(byRel[rel]), num)
		}
		a := byRel[rel][num-1]
		check("pg_attribute", rel, map[string]string{
			"attname": a.Name, "atttypid": fmt.Sprint(a.TypeID), "attlen": fmt.Sprint(a.Len), "attnum": fmt.Sprint(a.Num),
			"atttypmod": fmt.Sprint(a.TypMod), "attndims": fmt.Sprint(a.NDims), "attbyval": b(a.ByVal),
			"attalign": ch(a.Align), "attstorage": ch(a.Storage), "attnotnull": b(a.NotNull),
			"atthasdef": b(a.HasDef), "atthasmissing": b(a.HasMissing), "attidentity": ch(a.Identity),
			"attgenerated": ch(a.Generated), "attisdropped": b(a.IsDropped), "attislocal": b(a.IsLocal),
			"attinhcount": fmt.Sprint(a.InhCount), "attcollation": fmt.Sprint(a.Collation), "attrelid": fmt.Sprint(a.RelID),
		}, x, row)
	}
}

func TestOldSnapshot(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	r1, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close()
	exec(t, r1, "BEGIN")
	s1, err := c.Begin(ctx, r1)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	v := s1.Version()

	tx := begin(t, c, w)
	insertNS(t, tx, "newns")
	end(t, tx, w, "COMMIT")

	s2, _ := reader(t, db, c)
	if s2.Version() != v+1 || c.Version() != v+1 {
		t.Fatalf("versions: snapshot %d, cache %d, want %d", s2.Version(), c.Version(), v+1)
	}
	// s1 was current when it began and is now superseded; s3 begins on the same old connection
	// after the cache moved on, so it has a private generation.
	s3, err := c.Begin(ctx, r1)
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if s3.Version() != v {
		t.Fatalf("s3 version %d, want %d", s3.Version(), v)
	}
	for name, s := range map[string]*Snapshot{"s1": s1, "s3": s3} {
		if n, err := s.NamespaceByName(ctx, "newns"); err != nil || n != nil {
			t.Errorf("%s sees newns: %+v, %v", name, n, err)
		}
	}
	if n, err := s2.NamespaceByName(ctx, "newns"); err != nil || n == nil || n.OID != 16384 {
		t.Errorf("s2 = %+v, %v, want newns 16384: an old snapshot's negative entry reached the current generation", n, err)
	}
	for name, s := range map[string]*Snapshot{"s1": s1, "s3": s3} {
		if p, err := s.Proc(ctx, 1258); err != nil || p == nil {
			t.Errorf("%s no longer answers: %v, %v", name, p, err)
		}
	}
	if c.Version() != v+1 {
		t.Errorf("Cache.Version() = %d, want %d", c.Version(), v+1)
	}
}

// A snapshot in autocommit reads the rows committed after it began. It must not cache them in the
// generation it shares with a reader whose transaction began before the commit.
func TestNewerRowsNotCached(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	s, _ := reader(t, db, c)
	r, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	exec(t, r, "BEGIN")
	scalar(t, r, `SELECT count(*) FROM pg_namespace`)

	tx := begin(t, c, w)
	insertNS(t, tx, "newns")
	end(t, tx, w, "COMMIT")
	if got := nsIn(t, s, "newns"); got == 0 {
		t.Fatal("the autocommit snapshot does not see newns")
	}
	old, err := c.Begin(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if old.gen != s.gen {
		t.Fatalf("the two snapshots have versions %d and %d, want one shared generation", old.Version(), s.Version())
	}
	if got := nsIn(t, old, "newns"); got != 0 {
		t.Errorf("a reader that began before the commit sees newns: %d", got)
	}
}

// A name entry holds an OID and the row is loaded by it. When the row was renamed since, an
// autocommit snapshot that reads the newer row must answer what a lookup by name finds.
func TestRenamedRowByName(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	s, _ := reader(t, db, c)
	// The by-OID entries are gone, as after an eviction.
	s.put(key{kind: kNamespaceName, name: "old"}, uint32(16384), 0)
	s.put(key{kind: kProcName, name: "textcat"}, []uint32{1258}, 28)

	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, `INSERT INTO pg_namespace (oid, nspname, nspowner) VALUES (16384, 'renamed', 10)`)
	exec(t, w, `UPDATE pg_proc SET proname = 'renamed' WHERE oid = 1258`)
	exec(t, w, `UPDATE pqlite_meta SET value = value + 1 WHERE key = 'catalog_version'`)
	exec(t, w, "COMMIT")

	if n, err := s.NamespaceByName(ctx, "old"); err != nil || n != nil {
		t.Errorf("NamespaceByName(old) = %+v, %v, want nil", n, err)
	}
	if ps, err := s.ProcsByName(ctx, "textcat"); err != nil || len(ps) != 0 {
		t.Errorf("ProcsByName(textcat) = %d procs, %v, want none", len(ps), err)
	}
	if n, err := s.NamespaceByName(ctx, "renamed"); err != nil || n == nil || n.OID != 16384 {
		t.Errorf("NamespaceByName(renamed) = %+v, %v, want 16384", n, err)
	}
	if _, ok := s.gen.m[key{kind: kNamespace, a: 16384}]; ok {
		t.Error("the row of a newer version was cached")
	}
}
