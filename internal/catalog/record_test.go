//go:build pgrecord

package catalog

// The recorder writes testdata/*.tsv from the reference PostgreSQL 18.7 server:
//
//	go test -tags pgrecord -run TestRecord -count=1 ./internal/catalog
//
// It talks to 127.0.0.1:55432 (PQLITE_REFPG_PORT overrides the port) as user postgres and never
// starts or stops the server. The select list of each table comes from the reference pg_attribute:
// every column in the text form of its output function (the text protocol), except a reg* column
// as col::oid, and without aclitem[] columns.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type recorder struct {
	t    *testing.T
	ctx  context.Context
	conn *pgconn.PgConn
	hdr  string
}

func TestRecord(t *testing.T) {
	ctx := context.Background()
	port := os.Getenv("PQLITE_REFPG_PORT")
	if port == "" {
		port = "55432"
	}
	conn, err := pgconn.Connect(ctx, "host=127.0.0.1 port="+port+" user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	r := &recorder{t: t, ctx: ctx, conn: conn}
	ver := string(r.query("SELECT version()")[0][0])
	if !strings.HasPrefix(ver, "PostgreSQL 18.7 ") {
		t.Fatalf("server is %q, want PostgreSQL 18.7", ver)
	}
	r.hdr = fmt.Sprintf("# Recorded from %s\n# by `go test -tags pgrecord -run TestRecord ./internal/catalog` (record_test.go) on %s. Do not edit.\n",
		ver, time.Now().UTC().Format("2006-01-02"))

	const sys = "oid < 12000"
	r.table("pg_type", "", sys, "oid")
	r.table("pg_operator", "", sys, "oid")
	r.table("pg_cast", "", sys, "oid")
	r.table("pg_namespace", "", sys, "oid")
	// system_functions.sql changes 36 internal rows, such as 1180, 2030, 3960 and 4350: leave out
	// those with default arguments and sample every tenth row.
	r.table("pg_proc", "", sys+" AND (oid::int8 % 10 = 0 OR oid IN (177, 1258, 1726)) AND proargdefaults IS NULL", "oid")
	const catalogRels = "(SELECT oid FROM pg_class WHERE relnamespace = 11 AND relkind IN ('r', 'i'))"
	r.table("pg_attribute", "", "attrelid IN "+catalogRels, "attrelid, attnum")
	r.table("pg_class", "oid, relname, relnamespace, reltype, reloftype, relowner, relam, reltablespace, relhasindex, relisshared, relpersistence, relkind, relnatts, relchecks, relhasrules, relhastriggers, relhassubclass, relrowsecurity, relforcerowsecurity, relispopulated, relreplident, relispartition",
		"relnamespace = 11 AND relkind IN ('r', 'i')", "oid")
	r.table("pg_index", "", "indrelid IN (SELECT oid FROM pg_class WHERE relnamespace = 11 AND relkind = 'r')", "indexrelid")
	r.table("pg_database", "oid, datname, encoding, datistemplate, datallowconn, datconnlimit", "oid < 16384", "oid")
	// system_constraints.sql: the constraints of the catalogs' unique indexes and the NOT NULL
	// constraints that ADD PRIMARY KEY USING INDEX adds.
	r.table("pg_constraint", "", "connamespace = 11", "oid")
	r.counts()
}

// query runs one statement in the text format and returns its rows; a NULL is nil.
func (r *recorder) query(sql string) [][][]byte {
	res := r.conn.ExecParams(r.ctx, sql, nil, nil, nil, nil).Read()
	if res.Err != nil {
		r.t.Fatalf("%s: %v", sql, res.Err)
	}
	return res.Rows
}

// selectList is the default column list of a catalog: every column but aclitem[], in attnum order.
func (r *recorder) selectList(table string) (names, exprs []string) {
	rows := r.query(`SELECT a.attname, t.typname FROM pg_attribute a JOIN pg_type t ON t.oid = a.atttypid
		WHERE a.attrelid = 'pg_catalog.` + table + `'::regclass AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`)
	for _, row := range rows {
		name, typ := string(row[0]), string(row[1])
		switch {
		case typ == "_aclitem":
			continue
		case strings.HasPrefix(typ, "reg"):
			exprs = append(exprs, name+"::oid")
		default:
			exprs = append(exprs, name)
		}
		names = append(names, name)
	}
	return names, exprs
}

func quoteField(v []byte) string {
	if v == nil {
		return `\N`
	}
	return strconv.Quote(string(v))
}

// table writes testdata/<table>.tsv. cols is a list of column names, or "" for the default list.
func (r *recorder) table(table, cols, where, order string) {
	var names, exprs []string
	if cols == "" {
		names, exprs = r.selectList(table)
	} else {
		for _, c := range strings.Split(cols, ",") {
			c = strings.TrimSpace(c)
			names = append(names, c)
			exprs = append(exprs, c)
		}
	}
	var b strings.Builder
	b.WriteString(r.hdr)
	b.WriteString("# where " + where + "\n")
	b.WriteString("#cols\t" + strings.Join(names, "\t") + "\n")
	rows := r.query("SELECT " + strings.Join(exprs, ", ") + " FROM pg_catalog." + table + " WHERE " + where + " ORDER BY " + order)
	for _, row := range rows {
		for i, v := range row {
			if i > 0 {
				b.WriteByte('\t')
			}
			b.WriteString(quoteField(v))
		}
		b.WriteByte('\n')
	}
	r.write(table+".tsv", b.String())
}

// counts writes testdata/counts.tsv: table, filter (empty for none), count.
func (r *recorder) counts() {
	var b strings.Builder
	b.WriteString(r.hdr)
	b.WriteString("# table\tfilter\tcount\n")
	for _, c := range []struct{ table, filter string }{
		{"pg_proc", "oid < 12000"}, {"pg_operator", "oid < 12000"}, {"pg_cast", "oid < 12000"},
		{"pg_namespace", "oid < 12000"}, {"pg_am", "oid < 12000"}, {"pg_amop", "oid < 12000"},
		{"pg_amproc", "oid < 12000"}, {"pg_opclass", "oid < 12000"}, {"pg_opfamily", "oid < 12000"},
		{"pg_language", "oid < 12000"}, {"pg_conversion", "oid < 12000"}, {"pg_type", "oid < 12000"},
		{"pg_aggregate", ""}, {"pg_range", ""}, {"pg_description", "objoid < 10000"},
	} {
		sql := "SELECT count(*) FROM pg_catalog." + c.table
		if c.filter != "" {
			sql += " WHERE " + c.filter
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\n", c.table, c.filter, r.query(sql)[0][0])
	}
	r.write("counts.tsv", b.String())
}

func (r *recorder) write(name, s string) {
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile("testdata/"+name, []byte(s), 0o644); err != nil {
		r.t.Fatal(err)
	}
}
