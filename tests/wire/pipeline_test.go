package wire

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/tests/harness"
	"github.com/jackc/pgx/v5/pgproto3"
)

// exchange sends one Query and returns every message up to and including
// ReadyForQuery, one string each.
func (c *client) exchange(sql string) []string {
	c.t.Helper()
	c.send(&pgproto3.Query{String: sql})
	var out []string
	for {
		switch m := c.recv().(type) {
		case *pgproto3.RowDescription:
			var cols []string
			for _, f := range m.Fields {
				cols = append(cols, fmt.Sprintf("%s:%d", f.Name, f.DataTypeOID))
			}
			out = append(out, "RowDescription "+strings.Join(cols, ","))
		case *pgproto3.DataRow:
			var vals []string
			for _, v := range m.Values {
				if v == nil {
					v = []byte("<null>")
				}
				vals = append(vals, string(v))
			}
			out = append(out, "DataRow "+strings.Join(vals, "|"))
		case *pgproto3.CommandComplete:
			out = append(out, "CommandComplete "+string(m.CommandTag))
		case *pgproto3.EmptyQueryResponse:
			out = append(out, "EmptyQueryResponse")
		case *pgproto3.NoticeResponse:
			out = append(out, fmt.Sprintf("Notice %s %s %s", m.Severity, m.Code, m.Message))
		case *pgproto3.ErrorResponse:
			out = append(out, fmt.Sprintf("Error %s %s %s", m.Severity, m.Code, m.Message))
		case *pgproto3.ParameterStatus:
			out = append(out, "ParameterStatus "+m.Name+"="+m.Value)
		case *pgproto3.ReadyForQuery:
			return append(out, "Ready "+string(m.TxStatus))
		default:
			c.t.Fatalf("unexpected %T", m)
		}
	}
}

// TestPipeline sends each sequence of query strings on one session and
// compares everything the server answers.
func TestPipeline(t *testing.T) {
	srv := harness.Start(t)
	const aborted = "Error ERROR 25P02 current transaction is aborted, commands ignored until end of transaction block"
	for _, c := range []struct {
		name  string
		steps []string
		want  [][]string
	}{
		{"select 1", []string{"SELECT 1"}, [][]string{
			{"RowDescription ?column?:23", "DataRow 1", "CommandComplete SELECT 1", "Ready I"}}},
		{"select a string", []string{"SELECT 'a'"}, [][]string{
			{"RowDescription ?column?:25", "DataRow a", "CommandComplete SELECT 1", "Ready I"}}},
		{"several statements", []string{"SELECT 1; SELECT 'a' AS x"}, [][]string{{
			"RowDescription ?column?:23", "DataRow 1", "CommandComplete SELECT 1",
			"RowDescription x:25", "DataRow a", "CommandComplete SELECT 1", "Ready I"}}},
		{"an error stops the string", []string{"SELECT 1; SELECT 1/0; SELECT 2", "SELECT 3"}, [][]string{
			{"RowDescription ?column?:23", "DataRow 1", "CommandComplete SELECT 1", "Error ERROR 22012 division by zero", "Ready I"},
			{"RowDescription ?column?:23", "DataRow 3", "CommandComplete SELECT 1", "Ready I"}}},
		{"empty query", []string{"", " ", "-- nothing"}, [][]string{
			{"EmptyQueryResponse", "Ready I"}, {"EmptyQueryResponse", "Ready I"}, {"EmptyQueryResponse", "Ready I"}}},
		{"commit", []string{"BEGIN", "SELECT 1", "COMMIT"}, [][]string{
			{"CommandComplete BEGIN", "Ready T"},
			{"RowDescription ?column?:23", "DataRow 1", "CommandComplete SELECT 1", "Ready T"},
			{"CommandComplete COMMIT", "Ready I"}}},
		{"rollback", []string{"START TRANSACTION", "ROLLBACK"}, [][]string{
			{"CommandComplete START TRANSACTION", "Ready T"}, {"CommandComplete ROLLBACK", "Ready I"}}},
		{"error in a transaction", []string{"BEGIN", "SELECT 1/0", "SELECT 1", "COMMIT", "SELECT 1"}, [][]string{
			{"CommandComplete BEGIN", "Ready T"},
			{"Error ERROR 22012 division by zero", "Ready E"},
			{aborted, "Ready E"},
			{"CommandComplete ROLLBACK", "Ready I"},
			{"RowDescription ?column?:23", "DataRow 1", "CommandComplete SELECT 1", "Ready I"}}},
		{"error in a transaction, then rollback", []string{"BEGIN", "SELECT 1/0", "ROLLBACK"}, [][]string{
			{"CommandComplete BEGIN", "Ready T"}, {"Error ERROR 22012 division by zero", "Ready E"}, {"CommandComplete ROLLBACK", "Ready I"}}},
		{"begin in a transaction", []string{"BEGIN", "BEGIN", "COMMIT"}, [][]string{
			{"CommandComplete BEGIN", "Ready T"},
			{"Notice WARNING 25001 there is already a transaction in progress", "CommandComplete BEGIN", "Ready T"},
			{"CommandComplete COMMIT", "Ready I"}}},
		{"commit outside a transaction", []string{"COMMIT", "ROLLBACK"}, [][]string{
			{"Notice WARNING 25P01 there is no transaction in progress", "CommandComplete COMMIT", "Ready I"},
			{"Notice WARNING 25P01 there is no transaction in progress", "CommandComplete ROLLBACK", "Ready I"}}},
		{"set local outside a transaction", []string{"SET LOCAL application_name = 'x'", "BEGIN", "SET LOCAL application_name = 'x'", "COMMIT"}, [][]string{
			{"Notice WARNING 25P01 SET LOCAL can only be used in transaction blocks", "CommandComplete SET", "Ready I"},
			{"CommandComplete BEGIN", "Ready T"}, {"CommandComplete SET", "ParameterStatus application_name=x", "Ready T"},
			{"CommandComplete COMMIT", "ParameterStatus application_name=", "Ready I"}}},
		{"unsupported", []string{"ALTER COLLATION t RENAME TO u", "SELECT 1 FROM t"}, [][]string{
			{"Error ERROR 0A000 ALTER COLLATION ... RENAME is not supported in pqlite yet", "Ready I"}, {"Error ERROR 42P01 relation \"t\" does not exist", "Ready I"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := dial(t, "tcp", srv.Addr())
			trustStartup(cl)
			for i, sql := range c.steps {
				got := cl.exchange(sql)
				if strings.Join(got, "\n") != strings.Join(c.want[i], "\n") {
					t.Errorf("%q:\n got  %q\n want %q", sql, got, c.want[i])
				}
			}
		})
	}
}
