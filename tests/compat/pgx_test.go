package compat

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

var execModes = []string{"cache_statement", "cache_describe", "describe_exec", "exec", "simple_protocol"}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// connect opens a pgx connection to srv; params are extra DSN settings such
// as "default_query_exec_mode=exec".
func connect(t *testing.T, srv *harness.Server, params ...string) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(strings.Join(append([]string{srv.DSN()}, params...), " "))
	if err != nil {
		t.Fatal(err)
	}
	return connectConfig(t, cfg)
}

func connectConfig(t *testing.T, cfg *pgx.ConnConfig) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// code returns the SQLSTATE of err, or "" if it is not a server error.
func code(err error) string { return harness.SQLState(err) }

func pgErr(t *testing.T, err error) *pgconn.PgError {
	t.Helper()
	var e *pgconn.PgError
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want a *pgconn.PgError", err)
	}
	return e
}

// column is one column of the CRUD table with two Go values to write and what
// reading them back gives.
type column struct {
	name, typ string
	val       [2]any
	noEq      bool   // no = operator yet (array_eq is not supported)
	text      [2]any // val for the modes that send text with no parameter types
	want      [2]any
	ptr       func() any // a pointer to a nullable Go value to scan into
	get       func(any) any
}

func col[T any](name, typ string, v1, v2 T) column {
	return column{
		name: name, typ: typ,
		val: [2]any{v1, v2}, want: [2]any{v1, v2},
		ptr: func() any { return new(*T) },
		get: func(p any) any {
			if v := *p.(**T); v != nil {
				return *v
			}
			return nil
		},
	}
}

func (c column) wantAs(w1, w2 any) column {
	c.want = [2]any{w1, w2}
	return c
}

// textAs sets the values for the exec and simple_protocol modes, where pgx
// sends no parameter types and encodes a Go value by its own default type.
func (c column) textAs(t1, t2 any) column {
	c.text = [2]any{t1, t2}
	return c
}

func (c column) noOp() column {
	c.noEq = true
	return c
}

func (c column) arg(mode string, i int) any {
	if (mode == "exec" || mode == "simple_protocol") && c.text[i] != nil {
		return c.text[i]
	}
	return c.val[i]
}

func crudColumns() []column {
	return []column{
		col("b", "bool", true, false),
		col("i2", "int2", int16(7), int16(-300)),
		col("i4", "int4", int32(70000), int32(-5)),
		col("i8", "int8", int64(1)<<40, int64(-1)),
		col("f4", "float4", float32(1.5), float32(-2.25)),
		col("f8", "float8", 2.5e10, 0.125),
		col("tx", "text", "héllo wörld", ""),
		col("vc", "varchar(10)", "abc", "xyz"),
		col("ch", "char(5)", "ab", "abcde").wantAs("ab   ", "abcde"),
		col("nm", "name", "name1", "n2"),
		col("qc", `"char"`, byte('x'), byte('y')).textAs("x", "y"),
		col("by", "bytea", []byte{0, 1, 2, 255}, []byte{}),
		col("o", "oid", uint32(1234567), uint32(4294967295)),
		col("ta", "text[]", []string{"a", "b c", ""}, []string{"x"}).noOp(),
		col("i2a", "int2[]", []int16{1, -2, 3}, []int16{}).noOp(),
		col("f4a", "float4[]", []float32{1.5, -2}, []float32{0.25}).noOp(),
		col("oa", "oid[]", []uint32{1, 2, 4294967295}, []uint32{7}).noOp(),
		col("na", "name[]", []string{"n1", "n2"}, []string{"n3"}).noOp(),
		col("qca", `"char"[]`, []rune{'a', 'b'}, []rune{'z'}).textAs("{a,b}", "{z}").noOp(),
	}
}

func selectList(cols []column) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}

func placeholders(from, n int) string {
	p := make([]string, n)
	for i := range p {
		p[i] = fmt.Sprintf("$%d", from+i)
	}
	return strings.Join(p, ", ")
}

// readRow reads the row with the given id and checks every column against
// want(c). A nil want means NULL.
func readRow(t *testing.T, ctx context.Context, conn *pgx.Conn, tbl string, cols []column, id int32, want func(column) any) {
	t.Helper()
	ptrs := make([]any, len(cols))
	for i, c := range cols {
		ptrs[i] = c.ptr()
	}
	err := conn.QueryRow(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE id = $1", selectList(cols), tbl), id).Scan(ptrs...)
	if err != nil {
		t.Fatalf("select row %d: %v", id, err)
	}
	for i, c := range cols {
		if got, w := c.get(ptrs[i]), want(c); !reflect.DeepEqual(got, w) {
			t.Errorf("row %d column %s %s: got %#v, want %#v", id, c.name, c.typ, got, w)
		}
	}
}

func TestPgxCRUD(t *testing.T) {
	srv := harness.Start(t)
	for _, mode := range execModes {
		t.Run(mode, func(t *testing.T) {
			testCRUD(t, srv, mode)
		})
	}
}

func testCRUD(t *testing.T, srv *harness.Server, mode string) {
	ctx := testContext(t)
	conn := connect(t, srv, "default_query_exec_mode="+mode)
	cols := crudColumns()
	tbl := "crud_" + mode
	defs := make([]string, len(cols))
	for i, c := range cols {
		defs[i] = c.name + " " + c.typ
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE TABLE %s (id int4 PRIMARY KEY, %s)", tbl, strings.Join(defs, ", "))); err != nil {
		t.Fatal(err)
	}
	insert := fmt.Sprintf("INSERT INTO %s (id, %s) VALUES (%s)", tbl, selectList(cols), placeholders(1, len(cols)+1))
	args := func(id int32, i int) []any {
		a := []any{id}
		for _, c := range cols {
			if i < 0 {
				a = append(a, nil)
			} else {
				a = append(a, c.arg(mode, i))
			}
		}
		return a
	}
	wantVal := func(i int) func(column) any { return func(c column) any { return c.want[i] } }
	wantNull := func(column) any { return nil }

	// INSERT with Go values, then read back every column.
	tag, err := conn.Exec(ctx, insert, args(1, 0)...)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if tag.RowsAffected() != 1 || tag.String() != "INSERT 0 1" {
		t.Errorf("insert tag %q", tag)
	}
	readRow(t, ctx, conn, tbl, cols, 1, wantVal(0))

	// SELECT ... WHERE col = $1 per column: the value finds the row, the
	// other value does not.
	for _, c := range cols {
		if c.noEq {
			continue
		}
		q := fmt.Sprintf("SELECT id FROM %s WHERE %s = $1", tbl, c.name)
		var id int32
		if err := conn.QueryRow(ctx, q, c.arg(mode, 0)).Scan(&id); err != nil || id != 1 {
			t.Errorf("%s = value 0: id %d, err %v", c.name, id, err)
		}
		if err := conn.QueryRow(ctx, q, c.arg(mode, 1)).Scan(&id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s = value 1: id %d, err %v, want no rows", c.name, id, err)
		}
	}

	// UPDATE one column at a time.
	for _, c := range cols {
		tag, err := conn.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s = $1 WHERE id = $2", tbl, c.name), c.arg(mode, 1), int32(1))
		if err != nil || tag.RowsAffected() != 1 || tag.String() != "UPDATE 1" {
			t.Fatalf("update %s: tag %q, err %v", c.name, tag, err)
		}
	}
	readRow(t, ctx, conn, tbl, cols, 1, wantVal(1))

	// NULL in every column, by insert and by update.
	if _, err := conn.Exec(ctx, insert, args(2, -1)...); err != nil {
		t.Fatalf("insert NULLs: %v", err)
	}
	readRow(t, ctx, conn, tbl, cols, 2, wantNull)
	if _, err := conn.Exec(ctx, insert, args(3, 0)...); err != nil {
		t.Fatal(err)
	}
	set := make([]string, len(cols))
	for i, c := range cols {
		set[i] = fmt.Sprintf("%s = $%d", c.name, i+1)
	}
	tag, err = conn.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s WHERE id = $%d", tbl, strings.Join(set, ", "), len(cols)+1), append(args(3, -1)[1:], int32(3))...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("update to NULLs: %q, %v", tag, err)
	}
	readRow(t, ctx, conn, tbl, cols, 3, wantNull)

	// RETURNING on INSERT, UPDATE and DELETE.
	var rid int32
	var rtx *string
	var ri8 *int64
	err = conn.QueryRow(ctx, fmt.Sprintf("INSERT INTO %s (id, tx, i8) VALUES ($1, $2, $3) RETURNING id, tx, i8", tbl),
		int32(4), "four", int64(44)).Scan(&rid, &rtx, &ri8)
	if err != nil || rid != 4 || rtx == nil || *rtx != "four" || ri8 == nil || *ri8 != 44 {
		t.Errorf("insert returning: %d %v %v, %v", rid, rtx, ri8, err)
	}
	err = conn.QueryRow(ctx, fmt.Sprintf("UPDATE %s SET tx = $1, i8 = NULL WHERE id = $2 RETURNING id, tx, i8", tbl),
		"FOUR", int32(4)).Scan(&rid, &rtx, &ri8)
	if err != nil || rid != 4 || rtx == nil || *rtx != "FOUR" || ri8 != nil {
		t.Errorf("update returning: %d %v %v, %v", rid, rtx, ri8, err)
	}
	err = conn.QueryRow(ctx, fmt.Sprintf("DELETE FROM %s WHERE id = $1 RETURNING id, tx", tbl), int32(4)).Scan(&rid, &rtx)
	if err != nil || rid != 4 || rtx == nil || *rtx != "FOUR" {
		t.Errorf("delete returning: %d %v, %v", rid, rtx, err)
	}

	// LIMIT $1 OFFSET $2, a NULL limit, and CollectRows.
	for id := int32(10); id < 20; id++ {
		if _, err := conn.Exec(ctx, fmt.Sprintf("INSERT INTO %s (id, tx, i8) VALUES ($1, $2, $3)", tbl), id, fmt.Sprint("row", id), int64(id)*10); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := conn.Query(ctx, fmt.Sprintf("SELECT id FROM %s WHERE id >= $1 ORDER BY id LIMIT $2 OFFSET $3", tbl), int32(10), int64(3), int64(4))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil || !reflect.DeepEqual(ids, []int32{14, 15, 16}) {
		t.Errorf("limit 3 offset 4: %v, %v", ids, err)
	}
	rows, err = conn.Query(ctx, fmt.Sprintf("SELECT id FROM %s WHERE id >= $1 ORDER BY id LIMIT $2 OFFSET $3", tbl), int32(10), nil, int64(8))
	if err != nil {
		t.Fatal(err)
	}
	ids, err = pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil || !reflect.DeepEqual(ids, []int32{18, 19}) {
		t.Errorf("limit NULL offset 8: %v, %v", ids, err)
	}
	type rec struct {
		ID int32
		Tx *string
		I8 *int64
	}
	rows, err = conn.Query(ctx, fmt.Sprintf("SELECT id, tx, i8 FROM %s WHERE id >= $1 ORDER BY id DESC LIMIT $2", tbl), int32(10), int64(2))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := pgx.CollectRows(rows, pgx.RowToStructByName[rec])
	if err != nil || len(recs) != 2 || recs[0].ID != 19 || *recs[0].Tx != "row19" || *recs[1].I8 != 180 {
		t.Errorf("RowToStructByName: %+v, %v", recs, err)
	}
	rows, err = conn.Query(ctx, fmt.Sprintf("SELECT id, tx, i8 FROM %s WHERE id = $1", tbl), int32(15))
	if err != nil {
		t.Fatal(err)
	}
	one, err := pgx.CollectOneRow(rows, pgx.RowToStructByPos[rec])
	if err != nil || one.ID != 15 || *one.I8 != 150 {
		t.Errorf("RowToStructByPos: %+v, %v", one, err)
	}

	// DELETE and RowsAffected.
	tag, err = conn.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE id >= $1", tbl), int32(10))
	if err != nil || tag.RowsAffected() != 10 || tag.String() != "DELETE 10" {
		t.Errorf("delete: %q, %v", tag, err)
	}
	tag, err = conn.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE id = $1", tbl), int32(99))
	if err != nil || tag.RowsAffected() != 0 {
		t.Errorf("delete of nothing: %q, %v", tag, err)
	}
	var n int64
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n); err != nil || n != 3 {
		t.Errorf("count after deletes: %d, %v", n, err)
	}
}

func TestPgxTransactions(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	conn := connect(t, srv)
	if _, err := conn.Exec(ctx, "CREATE TABLE tx_t (a int4 PRIMARY KEY, b text)"); err != nil {
		t.Fatal(err)
	}
	count := func() int64 {
		t.Helper()
		var n int64
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM tx_t").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(1), "one"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("after commit: %d rows, want 1", n)
	}

	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(2), "two"); err != nil {
		t.Fatal(err)
	}
	var b string
	if err := tx.QueryRow(ctx, "SELECT b FROM tx_t WHERE a = $1", int32(2)).Scan(&b); err != nil || b != "two" {
		t.Fatalf("read own write: %q, %v", b, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("after rollback: %d rows, want 1", n)
	}

	// An error inside a transaction aborts it: the next statement gives
	// 25P02, Commit reports ErrTxCommitRollback, and nothing is stored.
	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(3), "three"); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(1), "dup")
	if e := pgErr(t, err); e.Code != "23505" {
		t.Fatalf("duplicate: %v", err)
	}
	_, err = tx.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(4), "four")
	if e := pgErr(t, err); e.Code != "25P02" {
		t.Fatalf("in aborted transaction: %v", err)
	}
	if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("commit of aborted transaction: %v", err)
	}
	if n := count(); n != 1 {
		t.Fatalf("after error and commit: %d rows, want 1", n)
	}

	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(1), "dup"); code(err) != "23505" {
		t.Fatalf("duplicate: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO tx_t VALUES ($1, $2)", int32(5), "five"); err != nil {
		t.Fatalf("connection after rollback: %v", err)
	}
}

func TestPgxBatch(t *testing.T) {
	srv := harness.Start(t)
	for _, mode := range []string{"cache_statement", "exec"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testContext(t)
			conn := connect(t, srv, "default_query_exec_mode="+mode)
			tbl := "batch_" + mode
			if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE TABLE %s (a int4 PRIMARY KEY, b text)", tbl)); err != nil {
				t.Fatal(err)
			}
			ins := fmt.Sprintf("INSERT INTO %s VALUES ($1, $2)", tbl)
			count := func() int64 {
				t.Helper()
				var n int64
				if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			b := &pgx.Batch{}
			b.Queue(ins, int32(1), "one")
			b.Queue(ins, int32(2), "two")
			b.Queue(fmt.Sprintf("SELECT b FROM %s WHERE a = $1", tbl), int32(2))
			br := conn.SendBatch(ctx, b)
			for i := 0; i < 2; i++ {
				if tag, err := br.Exec(); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("batch insert %d: %q, %v", i, tag, err)
				}
			}
			var s string
			if err := br.QueryRow().Scan(&s); err != nil || s != "two" {
				t.Fatalf("batch select: %q, %v", s, err)
			}
			if err := br.Close(); err != nil {
				t.Fatal(err)
			}

			// A failing statement fails the batch: one Sync, one implicit
			// transaction, so the earlier inserts are not kept either.
			b = &pgx.Batch{}
			b.Queue(ins, int32(3), "three")
			b.Queue(ins, int32(1), "dup")
			b.Queue(ins, int32(4), "four")
			br = conn.SendBatch(ctx, b)
			if _, err := br.Exec(); err != nil {
				t.Fatalf("first statement of the failing batch: %v", err)
			}
			if _, err := br.Exec(); code(err) != "23505" {
				t.Fatalf("second statement: %v, want 23505", err)
			}
			if _, err := br.Exec(); err == nil {
				t.Fatal("third statement of the failing batch succeeded")
			}
			if err := br.Close(); code(err) != "23505" {
				t.Fatalf("batch close: %v, want 23505", err)
			}
			if n := count(); n != 2 {
				t.Fatalf("after the failing batch: %d rows, want 2", n)
			}

			// An explicit transaction in a batch commits as a whole.
			b = &pgx.Batch{}
			b.BeginTx(pgx.TxOptions{})
			b.Queue(ins, int32(5), "five")
			b.Queue(ins, int32(6), "six")
			b.Queue("COMMIT")
			if err := conn.SendBatch(ctx, b).Close(); err != nil {
				t.Fatal(err)
			}
			if n := count(); n != 4 {
				t.Fatalf("after the transaction batch: %d rows, want 4", n)
			}
		})
	}
}

func TestPgxPipeline(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	conn := connect(t, srv)
	if _, err := conn.Exec(ctx, "CREATE TABLE pipe_t (a int4 PRIMARY KEY, b text)"); err != nil {
		t.Fatal(err)
	}
	pg := conn.PgConn()
	text := int16(pgx.TextFormatCode)

	// Two Syncs: the first group commits, the second fails and is rolled back.
	p := pg.StartPipeline(ctx)
	p.SendPrepare("pipe_ins", "INSERT INTO pipe_t VALUES ($1, $2)", nil)
	p.SendQueryPrepared("pipe_ins", [][]byte{[]byte("1"), []byte("one")}, []int16{text}, nil)
	p.SendQueryParams("SELECT b FROM pipe_t WHERE a = $1", [][]byte{[]byte("1")}, nil, []int16{text}, []int16{text})
	p.SendPipelineSync()
	p.SendQueryPrepared("pipe_ins", [][]byte{[]byte("2"), []byte("two")}, []int16{text}, nil)
	p.SendQueryPrepared("pipe_ins", [][]byte{[]byte("1"), []byte("dup")}, []int16{text}, nil)
	p.SendQueryPrepared("pipe_ins", [][]byte{[]byte("3"), []byte("three")}, []int16{text}, nil)
	p.SendPipelineSync()
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}

	var got []string
	var errs []string
	for {
		res, err := p.GetResults()
		if err != nil {
			errs = append(errs, code(err))
			if code(err) == "" {
				t.Fatalf("pipeline error that is not a server error: %v", err)
			}
			continue
		}
		if res == nil {
			break
		}
		switch r := res.(type) {
		case *pgconn.StatementDescription:
			got = append(got, fmt.Sprintf("prepare %d params", len(r.ParamOIDs)))
		case *pgconn.ResultReader:
			mr, err := r.Close()
			if err != nil {
				errs = append(errs, code(err))
				continue
			}
			rows := ""
			if len(r.FieldDescriptions()) > 0 {
				rows = " rows"
			}
			got = append(got, mr.String()+rows)
		case *pgconn.PipelineSync:
			got = append(got, "sync")
		default:
			t.Fatalf("unexpected result %T", res)
		}
	}
	if err := p.Close(); err != nil {
		t.Fatalf("pipeline close: %v", err)
	}
	if want := "prepare 2 params,INSERT 0 1,SELECT 1 rows,sync,INSERT 0 1,sync"; strings.Join(got, ",") != want {
		t.Errorf("results %q, want %q", strings.Join(got, ","), want)
	}
	if strings.Join(errs, ",") != "23505" {
		t.Errorf("errors %v, want one 23505", errs)
	}
	var n int64
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pipe_t").Scan(&n); err != nil || n != 1 {
		t.Errorf("rows after the pipeline: %d, %v; want 1 (the second group rolled back)", n, err)
	}
}

func TestPgxPrepareDescribe(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	conn := connect(t, srv)
	if _, err := conn.Exec(ctx, "CREATE TABLE desc_t (id int4 PRIMARY KEY, tx text, vc varchar(10), ch char(5), nm name, o oid, ta text[], by bytea)"); err != nil {
		t.Fatal(err)
	}
	sd, err := conn.Prepare(ctx, "d1", "SELECT id, tx, vc, ch, nm, o, ta, by, id + 1 AS next FROM desc_t WHERE id = $1 AND tx = $2 AND ta = $3")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint32{23, 25, 1009}; !reflect.DeepEqual(sd.ParamOIDs, want) {
		t.Errorf("parameter OIDs %v, want %v", sd.ParamOIDs, want)
	}
	type field struct {
		name string
		oid  uint32
		mod  int32
	}
	want := []field{{"id", 23, -1}, {"tx", 25, -1}, {"vc", 1043, 14}, {"ch", 1042, 9}, {"nm", 19, -1}, {"o", 26, -1}, {"ta", 1009, -1}, {"by", 17, -1}, {"next", 23, -1}}
	var got []field
	for _, f := range sd.Fields {
		got = append(got, field{f.Name, f.DataTypeOID, f.TypeModifier})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields %v, want %v", got, want)
	}

	sd, err = conn.Prepare(ctx, "d2", "INSERT INTO desc_t (id, vc, o) VALUES ($1, $2, $3)")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint32{23, 1043, 26}; !reflect.DeepEqual(sd.ParamOIDs, want) || len(sd.Fields) != 0 {
		t.Errorf("insert: parameter OIDs %v, %d fields; want %v, none", sd.ParamOIDs, len(sd.Fields), want)
	}
	sd, err = conn.Prepare(ctx, "d3", "UPDATE desc_t SET tx = $1 WHERE id = $2 RETURNING id")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint32{25, 23}; !reflect.DeepEqual(sd.ParamOIDs, want) || len(sd.Fields) != 1 || sd.Fields[0].Name != "id" {
		t.Errorf("update returning: parameter OIDs %v, fields %v", sd.ParamOIDs, sd.Fields)
	}

	// A prepared statement runs by name, with Go values encoded for its types.
	if _, err := conn.Exec(ctx, "d2", int32(1), "abc", uint32(42)); err != nil {
		t.Fatal(err)
	}
	var o uint32
	if err := conn.QueryRow(ctx, "SELECT o FROM desc_t WHERE id = $1", int32(1)).Scan(&o); err != nil || o != 42 {
		t.Errorf("o = %d, %v", o, err)
	}
	if _, err := conn.Prepare(ctx, "bad", "SELECT nosuch FROM desc_t"); code(err) != "42703" {
		t.Errorf("prepare of a bad column: %v, want 42703", err)
	}
	if err := conn.Deallocate(ctx, "d1"); err != nil {
		t.Errorf("deallocate: %v", err)
	}
}

func TestPgxConstraintError(t *testing.T) {
	srv := harness.Start(t)
	for _, mode := range []string{"cache_statement", "exec"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testContext(t)
			conn := connect(t, srv, "default_query_exec_mode="+mode)
			p, c := "ce_p_"+mode, "ce_c_"+mode
			for _, q := range []string{
				fmt.Sprintf("CREATE TABLE %s (id int4 PRIMARY KEY, u text UNIQUE)", p),
				fmt.Sprintf("CREATE TABLE %s (id int4 PRIMARY KEY, n text NOT NULL, v int4 CHECK (v > 0), p int4 REFERENCES %s)", c, p),
				fmt.Sprintf("INSERT INTO %s VALUES (1, 'u1')", p),
			} {
				if _, err := conn.Exec(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			cases := []struct {
				name, sql              string
				args                   []any
				code, msg, detail, con string
				table, column          string
			}{
				{"primary key", fmt.Sprintf("INSERT INTO %s VALUES ($1, $2)", p), []any{int32(1), "x"},
					"23505", fmt.Sprintf(`duplicate key value violates unique constraint "%s_pkey"`, p), "Key (id)=(1) already exists.", p + "_pkey", p, ""},
				{"unique", fmt.Sprintf("INSERT INTO %s VALUES ($1, $2)", p), []any{int32(2), "u1"},
					"23505", fmt.Sprintf(`duplicate key value violates unique constraint "%s_u_key"`, p), "Key (u)=(u1) already exists.", p + "_u_key", p, ""},
				{"not null", fmt.Sprintf("INSERT INTO %s (id, n) VALUES ($1, $2)", c), []any{int32(1), nil},
					"23502", fmt.Sprintf(`null value in column "n" of relation "%s" violates not-null constraint`, c), "Failing row contains (1, null, null, null).", "", c, "n"},
				{"check", fmt.Sprintf("INSERT INTO %s (id, n, v) VALUES ($1, $2, $3)", c), []any{int32(1), "n", int32(0)},
					"23514", fmt.Sprintf(`new row for relation "%s" violates check constraint "%s_v_check"`, c, c), "Failing row contains (1, n, 0, null).", c + "_v_check", c, ""},
				{"foreign key", fmt.Sprintf("INSERT INTO %s (id, n, p) VALUES ($1, $2, $3)", c), []any{int32(1), "n", int32(9)},
					"23503", fmt.Sprintf(`insert or update on table "%s" violates foreign key constraint "%s_p_fkey"`, c, c), fmt.Sprintf(`Key (p)=(9) is not present in table "%s".`, p), c + "_p_fkey", c, ""},
			}
			for _, tc := range cases {
				_, err := conn.Exec(ctx, tc.sql, tc.args...)
				e := pgErr(t, err)
				if e.Code != tc.code || e.Message != tc.msg || e.Detail != tc.detail || e.ConstraintName != tc.con || e.Severity != "ERROR" ||
					e.SchemaName != "public" || e.TableName != tc.table || e.ColumnName != tc.column {
					t.Errorf("%s: got %s %q detail %q constraint %q severity %s schema %q table %q column %q; want %s %q detail %q constraint %q schema public table %q column %q",
						tc.name, e.Code, e.Message, e.Detail, e.ConstraintName, e.Severity, e.SchemaName, e.TableName, e.ColumnName,
						tc.code, tc.msg, tc.detail, tc.con, tc.table, tc.column)
				}
			}
			// The connection is usable after each of them.
			var n int64
			if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+p).Scan(&n); err != nil || n != 1 {
				t.Errorf("count: %d, %v", n, err)
			}
		})
	}
}

// frame is one message the client sent.
type frame struct {
	typ  byte
	body []byte
}

// recorder keeps the frames that pgx writes to the server.
type recorder struct {
	mu  sync.Mutex
	buf []byte
}

func (r *recorder) write(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
}

func (r *recorder) frames() []frame {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.buf
	if len(b) >= 4 { // skip the startup message, which has no type byte
		b = b[binary.BigEndian.Uint32(b):]
	}
	var out []frame
	for len(b) >= 5 {
		n := int(binary.BigEndian.Uint32(b[1:]))
		if len(b) < 1+n {
			break
		}
		out = append(out, frame{b[0], b[5 : 1+n]})
		b = b[1+n:]
	}
	return out
}

type recConn struct {
	net.Conn
	r *recorder
}

func (c recConn) Write(p []byte) (int, error) {
	c.r.write(p)
	return c.Conn.Write(p)
}

// events lists, in the order sent, the Parse messages as "P name query" and
// the Close messages of statements as "C name".
func (r *recorder) events() []string {
	var out []string
	for _, f := range r.frames() {
		switch f.typ {
		case 'P':
			name, rest, _ := bytes.Cut(f.body, []byte{0})
			query, _, _ := bytes.Cut(rest, []byte{0})
			out = append(out, fmt.Sprintf("P %s %s", name, query))
		case 'C':
			if f.body[0] == 'S' {
				out = append(out, fmt.Sprintf("C %s", f.body[1:len(f.body)-1]))
			}
		}
	}
	return out
}

func recordingConfig(t *testing.T, srv *harness.Server, params ...string) (*pgx.ConnConfig, *recorder) {
	t.Helper()
	cfg, err := pgx.ParseConfig(strings.Join(append([]string{srv.DSN()}, params...), " "))
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return recConn{c, rec}, nil
	}
	return cfg, rec
}

// TestPgxStatementLimit: pqlite keeps at most 256 named statements per
// session (pqlite.max_prepared_statements), pgx's cache holds 512 by default.
// pgx closes an evicted statement before its next query, so a capacity of 255
// never has more than 256 on the server.
func TestPgxStatementLimit(t *testing.T) {
	srv := harness.Start(t)
	query := func(ctx context.Context, conn *pgx.Conn, i int) error {
		var n int64
		err := conn.QueryRow(ctx, fmt.Sprintf("SELECT $1::int8 + %d", i), int64(1)).Scan(&n)
		if err == nil && n != int64(i)+1 {
			return fmt.Errorf("query %d returned %d", i, n)
		}
		return err
	}
	t.Run("default capacity", func(t *testing.T) {
		ctx := testContext(t)
		conn := connect(t, srv)
		for i := 1; i <= 256; i++ {
			if err := query(ctx, conn, i); err != nil {
				t.Fatalf("query %d: %v", i, err)
			}
		}
		err := query(ctx, conn, 257)
		if e := pgErr(t, err); e.Code != "53400" || e.Message != "too many prepared statements" || e.Hint != `Close one or increase "pqlite.max_prepared_statements".` {
			t.Fatalf("query 257: %v hint %q, want 53400 too many prepared statements with the hint to close one or raise pqlite.max_prepared_statements", err, e.Hint)
		}
		// The failed Parse leaves the session usable, and a cached query still runs.
		if err := query(ctx, conn, 1); err != nil {
			t.Fatalf("cached query after the limit: %v", err)
		}
	})
	t.Run("statement_cache_capacity=255", func(t *testing.T) {
		ctx := testContext(t)
		conn := connect(t, srv, "statement_cache_capacity=255")
		for i := 1; i <= 300; i++ {
			if err := query(ctx, conn, i); err != nil {
				t.Fatalf("query %d: %v", i, err)
			}
		}
	})
}

// TestPgxReprepareAfterDDL: a statement cached by pgx whose result columns
// change gets 0A000 once (D14); pgx drops it from the cache, closes it on the
// server before the next query, and prepares it again.
func TestPgxReprepareAfterDDL(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	cfg, rec := recordingConfig(t, srv)
	conn := connectConfig(t, cfg)
	for _, q := range []string{
		"CREATE TABLE re_t (a int4 PRIMARY KEY, b int4)",
		"INSERT INTO re_t VALUES (1, 10)",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	const sel = "SELECT * FROM re_t WHERE a = $1"
	var a int32
	var b int32
	if err := conn.QueryRow(ctx, sel, int32(1)).Scan(&a, &b); err != nil || b != 10 {
		t.Fatalf("before the DDL: %d %d, %v", a, b, err)
	}
	if _, err := conn.Exec(ctx, "ALTER TABLE re_t ALTER COLUMN b TYPE text"); err != nil {
		t.Fatal(err)
	}
	var bs string
	err := conn.QueryRow(ctx, sel, int32(1)).Scan(&a, &bs)
	if e := pgErr(t, err); e.Code != "0A000" || e.Message != "cached plan must not change result type" {
		t.Fatalf("first call after the DDL: %v, want 0A000 cached plan must not change result type", err)
	}
	if err := conn.QueryRow(ctx, sel, int32(1)).Scan(&a, &bs); err != nil || bs != "10" {
		t.Fatalf("second call after the DDL: %q, %v", bs, err)
	}

	// pgx names the statement by a hash of its text, so the old and the new
	// statement have one name: Parse, Close, Parse.
	var name string
	for _, ev := range rec.events() {
		if rest, ok := strings.CutSuffix(ev, " "+sel); ok && strings.HasPrefix(rest, "P ") {
			name = strings.TrimPrefix(rest, "P ")
			break
		}
	}
	if name == "" {
		t.Fatalf("the server saw no Parse of %q: %q", sel, rec.events())
	}
	want := []string{"P " + name + " " + sel, "C " + name, "P " + name + " " + sel}
	var got []string
	for _, ev := range rec.events() {
		if ev == want[0] || ev == want[1] {
			got = append(got, ev)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse and Close messages of the statement %v, want %v", got, want)
	}
}

// information_schema.tables and columns, as an ORM reads them, with the base types of the domains of
// PostgreSQL's views as column types.
func TestPgxInformationSchema(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	conn := connect(t, srv)
	if _, err := conn.Exec(ctx, "CREATE TABLE is_t (id int4 PRIMARY KEY, price numeric(8,2) NOT NULL, label varchar(40) DEFAULT 'x', at timestamp(3))"); err != nil {
		t.Fatal(err)
	}
	const sel = `SELECT column_name, ordinal_position, data_type, is_nullable, column_default, character_maximum_length, numeric_precision, numeric_scale, datetime_precision, udt_name
		FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 ORDER BY ordinal_position`
	sd, err := conn.Prepare(ctx, "is1", sel)
	if err != nil {
		t.Fatal(err)
	}
	wantOIDs := []uint32{19, 23, 1043, 1043, 1043, 23, 23, 23, 23, 19}
	for i, f := range sd.Fields {
		if f.DataTypeOID != wantOIDs[i] {
			t.Errorf("column %s has type OID %d, want %d", f.Name, f.DataTypeOID, wantOIDs[i])
		}
	}
	rows, err := conn.Query(ctx, "is1", "is_t")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprint(v))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"[id 1 integer NO <nil> <nil> 32 0 <nil> int4]",
		"[price 2 numeric NO <nil> <nil> 8 2 <nil> numeric]",
		"[label 3 character varying YES 'x'::character varying 40 <nil> <nil> <nil> varchar]",
		"[at 4 timestamp without time zone YES <nil> <nil> <nil> <nil> 3 timestamp]",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("columns:\n got  %q\n want %q", got, want)
	}
	var typ string
	if err := conn.QueryRow(ctx, "SELECT table_type FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'is_t'").Scan(&typ); err != nil || typ != "BASE TABLE" {
		t.Errorf("table_type = %q, %v; want BASE TABLE", typ, err)
	}
	// INSERT, UPDATE and DELETE on a view are refused, so no view is updatable or insertable into.
	if _, err := conn.Exec(ctx, "CREATE VIEW is_v AS SELECT id FROM is_t"); err != nil {
		t.Fatal(err)
	}
	var upd, ins, tupd, tdel, tins string
	if err := conn.QueryRow(ctx, `SELECT is_updatable, is_insertable_into, is_trigger_updatable, is_trigger_deletable, is_trigger_insertable_into
		FROM information_schema.views WHERE table_schema = 'public' AND table_name = 'is_v'`).Scan(&upd, &ins, &tupd, &tdel, &tins); err != nil {
		t.Fatal(err)
	}
	if got := upd + ins + tupd + tdel + tins; got != "NONONONONO" {
		t.Errorf("views flags = %q, want all NO", got)
	}
	// tables and columns say the same: YES for a table, NO for a view.
	rows, err = conn.Query(ctx, `SELECT t.table_name, t.is_insertable_into, c.is_updatable
		FROM information_schema.tables t JOIN information_schema.columns c USING (table_schema, table_name)
		WHERE t.table_schema = 'public' AND t.table_name IN ('is_t', 'is_v') AND c.column_name = 'id' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprint(v))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"[is_t YES YES]", "[is_v NO NO]"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tables.is_insertable_into and columns.is_updatable of a table and a view: got %q, want %q", got, want)
	}
}

// TestPgxListenNotify: a connection that waits in WaitForNotification gets what another connection notifies at its
// COMMIT, with the sender's PID, and gets nothing from a transaction that rolls back.
func TestPgxListenNotify(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	listener, sender := connect(t, srv), connect(t, srv)
	if _, err := listener.Exec(ctx, "LISTEN jobs"); err != nil {
		t.Fatal(err)
	}
	tx, err := sender.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"NOTIFY jobs, 'rolled back'", "SELECT pg_notify('jobs', 'dup')", "NOTIFY jobs, 'dup'"} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wait := func() *pgconn.Notification {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		n, err := listener.WaitForNotification(wctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, payload := range []string{"first", "second"} {
		if _, err := sender.Exec(ctx, "SELECT pg_notify('jobs', '"+payload+"')"); err != nil {
			t.Fatal(err)
		}
		if n := wait(); n.Channel != "jobs" || n.Payload != payload || n.PID != sender.PgConn().PID() {
			t.Errorf("got %+v, want jobs %s from PID %d", n, payload, sender.PgConn().PID())
		}
	}
	wctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if n, err := listener.WaitForNotification(wctx); err == nil {
		t.Errorf("got %+v after the last notification, want none", n)
	}
	if _, err := listener.Exec(ctx, "SELECT 1"); err != nil {
		t.Errorf("the listener does not work after the wait: %v", err)
	}
}

// TestPgxBusyListener: a listener that runs queries while another connection notifies it all the time keeps its
// connection and gets every notification.
func TestPgxBusyListener(t *testing.T) {
	const total = 20000
	srv := harness.Start(t)
	ctx := testContext(t)
	listener, sender := connect(t, srv), connect(t, srv)
	if _, err := listener.Exec(ctx, "LISTEN c"); err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		for i := range total {
			if _, err := sender.Exec(ctx, "NOTIFY c, '"+strconv.Itoa(i)+"'"); err != nil {
				errc <- err
				return
			}
		}
		errc <- nil
	}()
	for i := 0; i < total; i++ {
		if _, err := listener.Exec(ctx, "SELECT "+strconv.Itoa(i)); err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	// pgx queues the notifications that arrived during the queries, and WaitForNotification returns those first.
	for got := 0; got < total; got++ {
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := listener.WaitForNotification(wctx)
		cancel()
		if err != nil {
			t.Fatalf("%d of %d notifications: %v", got, total, err)
		}
	}
}

// change is the Go side of ledger.change (golden case plpgsql/ledger_append), a composite that pgx reads and writes
// through a CompositeCodec.
type change struct {
	tenant, streamKind, streamID, kind string
	version                            int16
	body                               []byte
	author                             string
	holder                             *string
	forceHolder                        bool
}

func (c change) IsNull() bool { return false }

func (c change) Index(i int) any {
	switch i {
	case 0:
		return c.tenant
	case 1:
		return c.streamKind
	case 2:
		return c.streamID
	case 3:
		return c.kind
	case 4:
		return c.version
	case 5:
		return c.body
	case 6:
		return c.author
	case 7:
		return c.holder
	}
	return c.forceHolder
}

func (c *change) ScanNull() error { return errors.New("a NULL change") }

func (c *change) ScanIndex(i int) any {
	switch i {
	case 0:
		return &c.tenant
	case 1:
		return &c.streamKind
	case 2:
		return &c.streamID
	case 3:
		return &c.kind
	case 4:
		return &c.version
	case 5:
		return &c.body
	case 6:
		return &c.author
	case 7:
		return &c.holder
	}
	return &c.forceHolder
}

// changeBadVersion sends version as text, which a codec that declares the field as text encodes.
type changeBadVersion struct{ change }

func (c changeBadVersion) Index(i int) any {
	if i == 4 {
		return "1"
	}
	return c.change.Index(i)
}

func (c change) String() string {
	owner := "<nil>"
	if c.holder != nil {
		owner = *c.holder
	}
	return fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s|%s|%t", c.tenant, c.streamKind, c.streamID, c.kind, c.version, c.body, c.author, owner, c.forceHolder)
}

// registerChangeTypes registers ledger.change and its array: the OIDs come from pg_type, the fields are those of the
// codec; with versionAsText the codec declares version as text.
func registerChangeTypes(t *testing.T, ctx context.Context, conn *pgx.Conn, versionAsText bool) {
	t.Helper()
	var typOID, arrOID uint32
	err := conn.QueryRow(ctx, "select oid, typarray from pg_type where typname = $1 and typnamespace = (select oid from pg_namespace where nspname = $2)",
		"change", "ledger").Scan(&typOID, &arrOID)
	if err != nil {
		t.Fatal(err)
	}
	m := conn.TypeMap()
	ft := func(name string, oid uint32, c pgtype.Codec) *pgtype.Type {
		return &pgtype.Type{Name: name, OID: oid, Codec: c}
	}
	text := ft("text", pgtype.TextOID, pgtype.TextCodec{})
	version := ft("int2", pgtype.Int2OID, pgtype.Int2Codec{})
	if versionAsText {
		version = text
	}
	cmd := &pgtype.Type{Name: "ledger.change", OID: typOID, Codec: &pgtype.CompositeCodec{Fields: []pgtype.CompositeCodecField{
		{Name: "tenant", Type: text}, {Name: "stream_kind", Type: text}, {Name: "stream_id", Type: text}, {Name: "kind", Type: text},
		{Name: "version", Type: version},
		{Name: "body", Type: ft("jsonb", pgtype.JSONBOID, &pgtype.JSONBCodec{Marshal: json.Marshal, Unmarshal: json.Unmarshal})},
		{Name: "author", Type: text}, {Name: "holder", Type: text},
		{Name: "force_holder", Type: ft("bool", pgtype.BoolOID, pgtype.BoolCodec{})},
	}}}
	m.RegisterType(cmd)
	m.RegisterType(&pgtype.Type{Name: "ledger._change", OID: arrOID, Codec: &pgtype.ArrayCodec{ElementType: cmd}})
}

// A composite array parameter: a []change that unnest reads with ordinality, the same array sent back in binary, a
// composite read as text, and the functions of the golden case plpgsql/ledger_append called with it.
func TestPgxCompositeArray(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	conn := connect(t, srv)
	for _, q := range []string{
		"CREATE SCHEMA ledger",
		"CREATE TYPE ledger.change AS (tenant TEXT, stream_kind TEXT, stream_id TEXT, kind TEXT, version INT2, body JSONB, author TEXT, holder TEXT, force_holder BOOLEAN)",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	registerChangeTypes(t, ctx, conn, false)

	owner := "ownér"
	cmds := []change{
		{"inst1", "user", "id1", "user.added", 1, []byte(`{"a": {"b": [1, 2]}}`), "creator1", &owner, true},
		{"inst2", "ägg-ü", "id2", "t2", 2, nil, "creator2", nil, false},
	}
	rows, err := conn.Query(ctx, `SELECT c.tenant, c.version, c.body, c.holder, c.force_holder, c.ordinality
		FROM unnest($1::ledger.change[]) WITH ORDINALITY AS c`, cmds)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var (
			id      string
			rev     int16
			payload []byte
			own     *string
			enforce bool
			ord     int64
		)
		if err := rows.Scan(&id, &rev, &payload, &own, &enforce, &ord); err != nil {
			t.Fatal(err)
		}
		o := "<nil>"
		if own != nil {
			o = *own
		}
		got = append(got, fmt.Sprintf("%s %d %s %s %t %d", id, rev, payload, o, enforce, ord))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"inst1 1 {\"a\": {\"b\": [1, 2]}} ownér true 1", "inst2 2  <nil> false 2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unnest:\n got  %q\n want %q", got, want)
	}

	var back []change
	if err := conn.QueryRow(ctx, "SELECT $1::ledger.change[]", cmds).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if len(back) != len(cmds) {
		t.Fatalf("array of %d commands came back as %d", len(cmds), len(back))
	}
	for i := range cmds {
		if a, b := cmds[i].String(), back[i].String(); a != b {
			t.Errorf("command %d came back as %s, want %s", i, b, a)
		}
	}
	if string(back[0].body) != `{"a": {"b": [1, 2]}}` || back[1].body != nil {
		t.Errorf("payloads came back as %q and %q", back[0].body, back[1].body)
	}

	var text string
	if err := conn.QueryRow(ctx, "SELECT ROW('i','a','id','t',1::int2,'{}'::jsonb,'c',NULL,true)::ledger.change", pgx.QueryResultFormats{pgx.TextFormatCode}).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "(i,a,id,t,1,{},c,,t)" {
		t.Errorf("composite as text is %q", text)
	}

	// The functions of the golden case, the schema and the type of which exist already.
	ddl, err := os.ReadFile("../golden/plpgsql/ledger_append.sql")
	if err != nil {
		t.Fatal(err)
	}
	setup, _, _ := strings.Cut(strings.TrimPrefix(string(ddl), "CREATE SCHEMA ledger;\n"), "SELECT holder,")
	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	owner2 := "o2"
	push := func(cmds []change) []string {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT holder, recorded_at IS NOT NULL, seq, pos > 0, batch_order FROM ledger.append($1::ledger.change[])`, cmds)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var (
				own       string
				created   bool
				seq       int64
				pos       bool
				inTxOrder int32
			)
			if err := rows.Scan(&own, &created, &seq, &pos, &inTxOrder); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%s %t %d %t %d", own, created, seq, pos, inTxOrder))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got = push([]change{
		{"inst1", "user", "id1", "user.added", 1, []byte(`{"a": 1}`), "creator1", &owner, true},
		{"inst1", "user", "id1", "user.changed", 1, nil, "creator1", nil, false},
		{"inst2", "ägg-ü", "id2", "t2", 2, nil, "creator2", &owner2, false},
	})
	want = []string{"ownér true 1 true 1", "ownér true 2 true 2", "o2 true 1 true 3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("push:\n got  %q\n want %q", got, want)
	}
	got = push([]change{{"inst1", "user", "id1", "user.changed", 1, nil, "creator1", nil, false}})
	if want = []string{"ownér true 3 true 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("second push:\n got  %q\n want %q", got, want)
	}

	// A codec that declares version as text sends a field of the wrong type.
	bad := connect(t, srv)
	registerChangeTypes(t, ctx, bad, true)
	_, err = bad.Exec(ctx, "SELECT $1::ledger.change[]", []changeBadVersion{{cmds[0]}})
	if code(err) != "42804" {
		t.Errorf("a field of the wrong type: %v, want 42804", err)
	}
}

// TestPgxUpdatedAtTrigger is the usual updated_at trigger: a BEFORE UPDATE row trigger sets the column, and RETURNING
// shows the value that the trigger wrote, in every execution mode of pgx.
func TestPgxUpdatedAtTrigger(t *testing.T) {
	srv := harness.Start(t)
	ctx := testContext(t)
	setup := connect(t, srv)
	for _, s := range []string{
		`CREATE TABLE upd_t (id int PRIMARY KEY, name text, updated_at timestamptz NOT NULL DEFAULT '2000-01-01 00:00:00+00')`,
		`CREATE FUNCTION upd_touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := '2024-05-06 07:08:09+00'; RETURN NEW; END $$`,
		`CREATE TRIGGER upd_touch BEFORE UPDATE ON upd_t FOR EACH ROW EXECUTE FUNCTION upd_touch()`,
		`INSERT INTO upd_t (id, name) VALUES (1, 'a'), (2, 'b')`,
	} {
		if _, err := setup.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, mode := range execModes {
		t.Run(mode, func(t *testing.T) {
			conn := connect(t, srv, "default_query_exec_mode="+mode)
			var name, at string
			if err := conn.QueryRow(ctx, `UPDATE upd_t SET name = $1 WHERE id = $2 RETURNING name, updated_at::text`, "x_"+mode, 1).Scan(&name, &at); err != nil {
				t.Fatal(err)
			}
			if name != "x_"+mode || at != "2024-05-06 07:08:09+00" {
				t.Errorf("got %q, %q; want %q, %q", name, at, "x_"+mode, "2024-05-06 07:08:09+00")
			}
		})
	}
	var n int
	if err := setup.QueryRow(ctx, `SELECT count(*) FROM upd_t WHERE updated_at = '2024-05-06 07:08:09+00'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows with the new updated_at: %d, %v; want 1", n, err)
	}
}
