package analyze

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// rowAnalyzer is an Analyzer over a catalog with the composite type public.rcv (a int4, b text, c bool) and its array
// type, as CREATE TYPE makes them.
func rowAnalyzer(t testing.TB) (*Analyzer, uint32) {
	var rcv uint32
	a := testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		ctx := context.Background()
		var ids [3]uint32
		for i := range ids {
			var err error
			if ids[i], err = tx.NewOID(ctx); err != nil {
				t.Fatal(err)
			}
		}
		rel, arr, row := ids[0], ids[1], ids[2]
		rcv = row
		must := func(err error) {
			if err != nil {
				t.Fatal(err)
			}
		}
		must(tx.InsertType(ctx, &catalog.Type{OID: row, Name: "rcv", Namespace: 2200, Owner: 10, Len: -1, Typtype: 'c', Category: 'C', IsDefined: true,
			Delim: ',', Relid: rel, Array: arr, Input: pgoid.F_RECORD_IN, Output: pgoid.F_RECORD_OUT, Receive: pgoid.F_RECORD_RECV,
			Send: pgoid.F_RECORD_SEND, Align: 'd', Storage: 'x', TypMod: -1}))
		must(tx.InsertType(ctx, &catalog.Type{OID: arr, Name: "_rcv", Namespace: 2200, Owner: 10, Len: -1, Typtype: 'b', Category: 'A', IsDefined: true,
			Delim: ',', Subscript: pgoid.F_ARRAY_SUBSCRIPT_HANDLER, Elem: row, Input: pgoid.F_ARRAY_IN, Output: pgoid.F_ARRAY_OUT,
			Receive: pgoid.F_ARRAY_RECV, Send: pgoid.F_ARRAY_SEND, Analyze: pgoid.F_ARRAY_TYPANALYZE, Align: 'd', Storage: 'x', TypMod: -1}))
		must(tx.InsertClass(ctx, &catalog.Class{OID: rel, Name: "rcv", Namespace: 2200, Type: row, Owner: 10, Kind: 'c', Persistence: 'p', NAtts: 3, ReplIdent: 'n'}))
		for i, c := range []struct {
			name         string
			typ          uint32
			len          int16
			byval        bool
			align, store byte
			coll         uint32
		}{
			{"a", pgoid.INT4OID, 4, true, 'i', 'p', 0},
			{"b", pgoid.TEXTOID, -1, false, 'i', 'x', 950},
			{"c", pgoid.BOOLOID, 1, true, 'c', 'p', 0},
		} {
			must(tx.InsertAttribute(ctx, &catalog.Attribute{RelID: rel, Name: c.name, TypeID: c.typ, Len: c.len, Num: int16(i + 1), TypMod: -1,
				ByVal: c.byval, Align: c.align, Storage: c.store, IsLocal: true, Collation: c.coll}))
		}
	})
	return a, rcv
}

// rowExpr analyzes the expression sql and fails the test on an error.
func rowExpr(t *testing.T, a *Analyzer, sql string) Expr {
	t.Helper()
	e, _, err := refExpr(a, "SELECT "+sql+" AS x")
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return e
}

// rowErr analyzes the statement sql, which must fail, and gives the code, message, detail and hint.
func rowErr(t *testing.T, a *Analyzer, sql string) string {
	t.Helper()
	_, err := qrefStatement(a, sql)
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Fatalf("%s: error %v, want a pgerr.Error", sql, err)
	}
	s := pe.Code + " " + pe.Message
	if pe.Detail != "" {
		s += " / " + pe.Detail
	}
	return s
}

func TestRowExpr(t *testing.T) {
	a, rcv := rowAnalyzer(t)

	row, ok := rowExpr(t, a, `ROW(1, 'a')`).(*RowExpr)
	if !ok || row.RowTypeID != pgoid.RECORDOID || row.Format != CoerceExplicitCall || !slices.Equal(row.ColNames, []string{"f1", "f2"}) || len(row.Args) != 2 {
		t.Errorf("ROW(1, 'a') is %+v", row)
	}
	if row, ok := rowExpr(t, a, `(1, 'a')`).(*RowExpr); !ok || row.Format != CoerceImplicitCast {
		t.Errorf("(1, 'a') is %+v", row)
	}

	// A cast gives the row the type, the field names and the types of the fields.
	row, ok = rowExpr(t, a, `ROW(1, 'a', true)::rcv`).(*RowExpr)
	if !ok || row.RowTypeID != rcv || !slices.Equal(row.ColNames, []string{"a", "b", "c"}) {
		t.Fatalf("ROW(1, 'a', true)::rcv is %+v", row)
	}
	var types []uint32
	for _, arg := range row.Args {
		types = append(types, ExprType(arg))
	}
	if !slices.Equal(types, []uint32{pgoid.INT4OID, pgoid.TEXTOID, pgoid.BOOLOID}) {
		t.Errorf("the fields of the cast are of types %v", types)
	}

	// A field of a composite value is a FieldSelect of the attnum; of a ROW of unknown type, of its position.
	fs, ok := rowExpr(t, a, `(ROW(1, 'a', true)::rcv).b`).(*FieldSelect)
	if !ok || fs.FieldNum != 2 || fs.ResultType != pgoid.TEXTOID || fs.Coll != 950 || fs.TypMod != -1 {
		t.Errorf("(ROW(1, 'a', true)::rcv).b is %+v", fs)
	}
	if fs, ok := rowExpr(t, a, `(ROW(1, 'a'::text)).f2`).(*FieldSelect); !ok || fs.FieldNum != 2 || fs.ResultType != pgoid.TEXTOID || fs.Coll != 100 {
		t.Errorf("(ROW(1, 'a'::text)).f2 is %+v", fs)
	}
	e, _, err := refExpr(a, `SELECT (pg_am).amname AS x FROM pg_am`)
	if v, ok := e.(*Var); err != nil || !ok || v.Att != 2 || v.Type != pgoid.NAMEOID {
		t.Errorf("(pg_am).amname is %+v, %v", e, err)
	}
}

func TestRowComparison(t *testing.T) {
	a := testAnalyzer(t)
	and, ok := rowExpr(t, a, `ROW(1, 2) = ROW(1, 3)`).(*BoolExpr)
	if !ok || and.Op != AndExpr || len(and.Args) != 2 {
		t.Errorf("ROW(1, 2) = ROW(1, 3) is %+v", and)
	}
	or, ok := rowExpr(t, a, `(1, 2, 3) <> (1, 2, 4)`).(*BoolExpr)
	if !ok || or.Op != OrExpr || len(or.Args) != 3 {
		t.Errorf("(1, 2, 3) <> (1, 2, 4) is %+v", or)
	}
	if op, ok := rowExpr(t, a, `ROW(1) < ROW(2)`).(*OpExpr); !ok || ExprType(op) != pgoid.BOOLOID {
		t.Errorf("ROW(1) < ROW(2) is %+v", op)
	}
	for sql, want := range map[string]string{
		`SELECT ROW(1, 2) = ROW(1)`: "42601 unequal number of entries in row expressions",
		`SELECT ROW() = ROW()`:      "0A000 cannot compare rows of zero length",
	} {
		if got := rowErr(t, a, sql); got != want {
			t.Errorf("%s: %s, want %s", sql, got, want)
		}
	}
}

func TestRowErrors(t *testing.T) {
	a, _ := rowAnalyzer(t)
	for sql, want := range map[string]string{
		`SELECT ROW(1)::rcv`:                             "42846 cannot cast type record to rcv / Input has too few columns.",
		`SELECT ROW(1, 'a', true, 4)::rcv`:               "42846 cannot cast type record to rcv / Input has too many columns.",
		`SELECT ROW('2020-01-01'::date, 'a', true)::rcv`: "42846 cannot cast type record to rcv / Cannot cast type date to integer in column 1.",
		`SELECT (ROW(1, 'a', true)::rcv).zz`:             `42703 column "zz" not found in data type rcv`,
		`SELECT (ROW(1, 2)).zz`:                          `42703 could not identify column "zz" in record data type`,
		`SELECT (1).x`:                                   "42809 column notation .x applied to type integer, which is not a composite type",
		`SELECT (pg_am).zz FROM pg_am`:                   "42703 column pg_am.zz does not exist",
	} {
		if got := rowErr(t, a, sql); got != want {
			t.Errorf("%s: %s, want %s", sql, got, want)
		}
	}
}

func TestRowStar(t *testing.T) {
	a, _ := rowAnalyzer(t)
	names := func(sql string) string {
		t.Helper()
		q, err := qrefStatement(a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		var l []string
		for _, te := range q.TargetList {
			l = append(l, te.ResName)
		}
		return strings.Join(l, ",")
	}
	if got := names(`SELECT (ROW(1, 'a', true)::rcv).*`); got != "a,b,c" {
		t.Errorf("(ROW(...)::rcv).* has the columns %s", got)
	}
	if got := names(`SELECT (ROW(1, 'a')).*`); got != "f1,f2" {
		t.Errorf("(ROW(1, 'a')).* has the columns %s", got)
	}
	if got := names(`SELECT (pg_am).* FROM pg_am`); !strings.HasPrefix(got, "oid,amname,") {
		t.Errorf("(pg_am).* has the columns %s", got)
	}
	// FROM unnest(composite[]) has a column for each field and the ordinality.
	if got := names(`SELECT * FROM unnest('{}'::rcv[]) WITH ORDINALITY`); got != "a,b,c,ordinality" {
		t.Errorf("unnest(rcv[]) has the columns %s", got)
	}
	if got := names(`SELECT * FROM unnest('{}'::rcv[]) AS u(x, y)`); got != "x,y,c" {
		t.Errorf("unnest(rcv[]) AS u(x, y) has the columns %s", got)
	}
}

// TestRowNotStored: a ROW expression and a field selection are in no stored expression.
func TestRowNotStored(t *testing.T) {
	a, _ := rowAnalyzer(t)
	for _, sql := range []string{`ROW(1, 2)`, `(ROW(1, 'a', true)::rcv).a`} {
		_, err := MarshalNode(rowExpr(t, a, sql))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || !strings.Contains(pe.Message, "ROW expressions and field selection") {
			t.Errorf("%s: MarshalNode error %v, want 0A000", sql, err)
		}
	}
}

// TestRowCollation: a ROW expression has no collation, and ExprCollation does not panic on one.
func TestRowCollation(t *testing.T) {
	if c := ExprCollation(&RowExpr{RowTypeID: pgoid.RECORDOID}); c != 0 {
		t.Errorf("ExprCollation of a ROW expression is %d, want 0", c)
	}
}

// TestRowDump pins the dump of the three nodes, in the form of PostgreSQL's node text.
func TestRowDump(t *testing.T) {
	a, _ := rowAnalyzer(t)
	for _, tc := range []struct{ sql, want string }{
		{`SELECT ROW(1,'a') AS x`, `ROW row_typeid=2249 row_format=0 colnames=["f1" "f2"] | loc=7
  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=11
  Const consttype=705 consttypmod=-1 constcollid=0 constisnull=false | val="a" loc=13
`},
		{`SELECT (ROW(1,'a',true)::rcv).b AS x`, `FIELDSELECT fieldnum=2 resulttype=25 resulttypmod=-1 resultcollid=950
  ROW row_typeid=16386 row_format=1 colnames=["a" "b" "c"] | loc=23
    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=12
    Const consttype=25 consttypmod=-1 constcollid=100 constisnull=false | val="a" loc=14
    Const consttype=16 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=18
`},
		{`SELECT ROW(1,2) = ROW(1,2) AS x`, `BoolExpr boolop=and | loc=16
  OpExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0 | vol=i loc=16
    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=11
    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=22
  OpExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0 | vol=i loc=16
    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=2 loc=13
    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=2 loc=24
`},
	} {
		got := strings.TrimPrefix(renderDump(t, a, tc.sql, false, false), "-- "+tc.sql+"\n")
		if strings.TrimRight(got, " \n") != strings.TrimRight(tc.want, "\n") {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", tc.sql, got, tc.want)
		}
	}
}
