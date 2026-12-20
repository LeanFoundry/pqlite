package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func TestSearchPath(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	resolve := func(setting []string, user string, tempNS uint32) *SearchPath {
		t.Helper()
		r, err := db.OpenReader()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		s, err := c.Begin(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		p, err := s.ResolveSearchPath(ctx, setting, user, tempNS)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name     string
		setting  []string
		tempNS   uint32
		schemas  string
		creation uint32
		temp     uint32
		missing  bool
	}{
		{"user and public", []string{"$user", "public"}, 0, "[11 2200]", 2200, 0, false},
		{"public first", []string{"public", "pg_catalog"}, 0, "[2200 11]", 2200, 0, false},
		{"unknown schema", []string{"nosuch"}, 0, "[11]", 0, 0, false},
		{"pg_temp without a temp schema", []string{"pg_temp"}, 0, "[11]", 0, 0, true},
		{"pg_temp listed later", []string{"public", "pg_temp"}, 0, "[11 2200]", 2200, 0, false},
		{"duplicates", []string{"public", "public"}, 0, "[11 2200]", 2200, 0, false},
		{"implicit temp schema", []string{"public"}, 16500, "[16500 11 2200]", 2200, 16500, false},
		{"explicit temp schema", []string{"public", "pg_temp"}, 16500, "[11 2200 16500]", 2200, 16500, false},
		{"temp schema first", []string{"pg_temp", "public"}, 16500, "[11 16500 2200]", 16500, 16500, false},
		{"pg_catalog first", []string{"pg_catalog", "public"}, 0, "[11 2200]", 11, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := resolve(tc.setting, "postgres", tc.tempNS)
			if got := fmt.Sprint(p.Schemas); got != tc.schemas || p.Creation != tc.creation || p.Temp != tc.temp || p.TempMissing != tc.missing {
				t.Errorf("Schemas %s, Creation %d, Temp %d, TempMissing %v; want %s, %d, %d, %v",
					got, p.Creation, p.Temp, p.TempMissing, tc.schemas, tc.creation, tc.temp, tc.missing)
			}
		})
	}
	p := resolve([]string{"public", "pg_catalog"}, "postgres", 0)
	if p.Pos(2200) != 0 || p.Pos(11) != 1 || p.Pos(99) != -1 {
		t.Errorf("Pos gave %d, %d, %d, want 0, 1, -1", p.Pos(2200), p.Pos(11), p.Pos(99))
	}

	// A schema named like the user makes $user resolve.
	tx := begin(t, c, w)
	nsp := insertNS(t, tx, "postgres")
	end(t, tx, w, "COMMIT")
	p = resolve([]string{"$user", "public"}, "postgres", 0)
	if got, want := fmt.Sprint(p.Schemas), fmt.Sprintf("[11 %d 2200]", nsp); got != want || p.Creation != nsp {
		t.Errorf("Schemas %s, Creation %d; want %s, %d", got, p.Creation, want, nsp)
	}
	if want := c.Version(); p.Version != want {
		t.Errorf("Version %d, want %d", p.Version, want)
	}
}

func TestLookups(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	s, _ := reader(t, db, c)
	p, err := s.ResolveSearchPath(ctx, []string{"$user", "public"}, "postgres", 0)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, schema, typ string
		want              uint32
	}{
		{"unqualified", "", "int4", 23},
		{"qualified", "pg_catalog", "int4", 23},
		{"wrong schema", "public", "int4", 0},
		{"absent", "", "nosuchtype", 0},
	} {
		if got, err := s.TypeID(ctx, p, tc.schema, tc.typ); err != nil || got != tc.want {
			t.Errorf("%s: TypeID(%q, %q) = %d, %v, want %d", tc.name, tc.schema, tc.typ, got, err, tc.want)
		}
	}
	_, err = s.TypeID(ctx, p, "nosuch", "int4")
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.UndefinedSchema || pe.Message != `schema "nosuch" does not exist` {
		t.Errorf("TypeID in a missing schema gave %v, want 3F000 schema \"nosuch\" does not exist", err)
	}
	if got, err := s.RelationID(ctx, p, "", "pg_class"); err != nil || got != 1259 {
		t.Errorf("RelationID(pg_class) = %d, %v, want 1259", got, err)
	}
	if got, err := s.RelationID(ctx, p, "public", "pg_class"); err != nil || got != 0 {
		t.Errorf("RelationID(public.pg_class) = %d, %v, want 0", got, err)
	}
	if n, err := s.LookupNamespace(ctx, "public"); err != nil || n != 2200 {
		t.Errorf("LookupNamespace(public) = %d, %v", n, err)
	}
	fs, err := s.FuncCandidates(ctx, p, "", "textcat")
	if err != nil || len(fs) != 1 || fs[0].OID != 1258 {
		t.Errorf("FuncCandidates(textcat) = %v, %v", fs, err)
	}
	if fs, err := s.FuncCandidates(ctx, p, "public", "textcat"); err != nil || len(fs) != 0 {
		t.Errorf("FuncCandidates(public.textcat) = %v, %v, want none", fs, err)
	}

	plus := 0
	x := readTSV(t, "pg_operator")
	for _, row := range x.rows {
		if *row[x.col("oprname")] == "+" {
			plus++
		}
	}
	if ops, err := s.OperCandidates(ctx, p, "", "+"); err != nil || len(ops) != plus {
		t.Errorf("OperCandidates(+) has %d operators, %v, want %d", len(ops), err, plus)
	}

	// Candidates follow the path, then the OID. An operator in public goes first or last with it.
	tx := begin(t, c, w)
	defer end(t, tx, w, "ROLLBACK")
	if _, err := tx.Exec(ctx, `INSERT INTO pg_operator (oid, oprname, oprnamespace, oprowner, oprkind, oprcanmerge, oprcanhash, oprleft, oprright, oprresult, oprcom, oprnegate, oprcode, oprrest, oprjoin)
		SELECT 16500, oprname, 2200, oprowner, oprkind, oprcanmerge, oprcanhash, oprleft, oprright, oprresult, oprcom, oprnegate, oprcode, oprrest, oprjoin FROM pg_operator WHERE oid = 551`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		setting []string
		first   bool
	}{{[]string{"public"}, false}, {[]string{"public", "pg_catalog"}, true}} {
		pp, err := tx.ResolveSearchPath(ctx, tc.setting, "postgres", 0)
		if err != nil {
			t.Fatal(err)
		}
		ops, err := tx.OperCandidates(ctx, pp, "", "+")
		if err != nil || len(ops) != plus+1 {
			t.Fatalf("OperCandidates(+) has %d operators, %v, want %d", len(ops), err, plus+1)
		}
		if got := ops[0].OID == 16500; got != tc.first {
			t.Errorf("path %v: the public operator is first: %v, want %v", tc.setting, got, tc.first)
		}
		if !slices.IsSortedFunc(ops, func(a, b *Operator) int { return pp.Pos(a.Namespace) - pp.Pos(b.Namespace) }) {
			t.Errorf("path %v: candidates are not in path order", tc.setting)
		}
	}
}

func TestIsTempSchemaName(t *testing.T) {
	for name, want := range map[string]bool{
		"pg_temp_0": true, "pg_temp_12": true, "pg_temp_": false, "pg_temp": false, "pg_temp_x": false,
		"pg_temp_01": false, "pg_temp_-1": false, "pg_toast_temp_1": false, "public": false, "xpg_temp_1": false,
	} {
		if got := IsTempSchemaName(name); got != want {
			t.Errorf("IsTempSchemaName(%q) = %v, want %v", name, got, want)
		}
	}
	if got := TempSchemaName(7); got != "pg_temp_7" {
		t.Errorf("TempSchemaName(7) = %q", got)
	}
}

// An explicit pg_temp is the temp schema of the search path at every lookup that takes a schema
// name (D7). A session without one fails like any missing schema (LookupExplicitNamespace, namespace.c:3388).
func TestResolveExplicitPgTemp(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	tx := begin(t, c, w)
	defer end(t, tx, w, "ROLLBACK")
	tmp := insertNS(t, tx, "pg_temp_3")
	cl := *must(tx.Class(ctx, 1259))
	cl.OID, cl.Name, cl.Namespace, cl.Persistence = 45000, "tmp_a", tmp, 't'
	if err := tx.InsertClass(ctx, &cl); err != nil {
		t.Fatal(err)
	}
	with, err := tx.ResolveSearchPath(ctx, []string{"public"}, "postgres", tmp)
	if err != nil {
		t.Fatal(err)
	}
	without, err := tx.ResolveSearchPath(ctx, []string{"public"}, "postgres", 0)
	if err != nil {
		t.Fatal(err)
	}

	if got, err := tx.LookupExplicitNamespace(ctx, with, "pg_temp"); err != nil || got != tmp {
		t.Errorf("LookupExplicitNamespace(pg_temp) = %d, %v, want %d", got, err, tmp)
	}
	if got, err := tx.LookupExplicitNamespace(ctx, with, "pg_temp_3"); err != nil || got != tmp {
		t.Errorf("LookupExplicitNamespace(pg_temp_3) = %d, %v, want %d", got, err, tmp)
	}
	if got, err := tx.ExplicitNamespaceID(ctx, with, "pg_temp"); err != nil || got != tmp {
		t.Errorf("ExplicitNamespaceID(pg_temp) = %d, %v, want %d", got, err, tmp)
	}
	if got, err := tx.RelationID(ctx, with, "pg_temp", "tmp_a"); err != nil || got != 45000 {
		t.Errorf("RelationID(pg_temp.tmp_a) = %d, %v, want 45000", got, err)
	}
	if got, err := tx.RelationID(ctx, with, "public", "tmp_a"); err != nil || got != 0 {
		t.Errorf("RelationID(public.tmp_a) = %d, %v, want 0", got, err)
	}
	if got, err := tx.RelationID(ctx, with, "", "tmp_a"); err != nil || got != 45000 {
		t.Errorf("RelationID(tmp_a) = %d, %v, want 45000 through the implicit temp schema", got, err)
	}
	if fs, err := tx.FuncCandidates(ctx, with, "pg_temp", "textcat"); err != nil || len(fs) != 0 {
		t.Errorf("FuncCandidates(pg_temp.textcat) = %v, %v, want none", fs, err)
	}
	if got, err := tx.TypeID(ctx, with, "pg_temp", "int4"); err != nil || got != 0 {
		t.Errorf("TypeID(pg_temp.int4) = %d, %v, want 0", got, err)
	}

	// No temp schema: not found, never created.
	var pe *pgerr.Error
	if _, err := tx.LookupExplicitNamespace(ctx, without, "pg_temp"); !errors.As(err, &pe) || pe.Code != pgerr.UndefinedSchema || pe.Message != `schema "pg_temp" does not exist` {
		t.Errorf("LookupExplicitNamespace(pg_temp) without a temp schema = %v, want 3F000", err)
	}
	if _, err := tx.RelationID(ctx, without, "pg_temp", "tmp_a"); !errors.As(err, &pe) || pe.Code != pgerr.UndefinedSchema {
		t.Errorf("RelationID(pg_temp.tmp_a) without a temp schema = %v, want 3F000", err)
	}
	if _, err := tx.FuncCandidates(ctx, without, "pg_temp", "textcat"); !errors.As(err, &pe) || pe.Code != pgerr.UndefinedSchema {
		t.Errorf("FuncCandidates(pg_temp.textcat) without a temp schema = %v, want 3F000", err)
	}
	if got, err := tx.ExplicitNamespaceID(ctx, without, "pg_temp"); err != nil || got != 0 {
		t.Errorf("ExplicitNamespaceID(pg_temp) without a temp schema = %d, %v, want 0", got, err)
	}
	if got, err := tx.ExplicitNamespaceID(ctx, without, "nosuch"); err != nil || got != 0 {
		t.Errorf("ExplicitNamespaceID(nosuch) = %d, %v, want 0", got, err)
	}
	if n := nsIn(t, tx.Snapshot, "pg_temp"); n != 0 {
		t.Errorf("a lookup created a schema pg_temp: %d", n)
	}
}
