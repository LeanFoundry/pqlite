package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A partition and its table are one table of SQLite, so the parts of a WITH statement that change the one and the other are
// compared by the table of the tree: a part that would find rows that an earlier one changed is 0A000 as it is for a plain table
// (PostgreSQL gives 21000 or the rows of its snapshot), and an INSERT of the table does not show to an UPDATE of a partition.
func TestMergePartitionedWith(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	const upd = "an UPDATE, DELETE or ON CONFLICT DO UPDATE of a table that an earlier part of a WITH statement changed is not supported in pqlite yet"
	const mrg = "a MERGE of a table that an earlier part of a WITH statement changed is not supported in pqlite yet"
	const merge1 = `MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = t.n + 1000 RETURNING t.id`
	for _, c := range []struct{ sql, msg string }{
		{`WITH u AS (UPDATE mp_l SET n = n + 1 RETURNING id), m AS (` + merge1 + `) SELECT * FROM m`, upd},
		{`WITH d AS (DELETE FROM mp_l1 WHERE id = 1 RETURNING id), m AS (MERGE INTO mp_l t USING mp_s s ON t.id = s.sid
			WHEN MATCHED THEN UPDATE SET n = 7 WHEN NOT MATCHED THEN INSERT VALUES (s.sid, 0, 'x') RETURNING t.id) SELECT * FROM m`, upd},
		{`WITH m AS (` + merge1 + `), u AS (UPDATE mp_l SET n = n + 1 RETURNING id) SELECT * FROM m`, upd},
		{`WITH m AS (` + merge1 + `), m2 AS (MERGE INTO mp_l t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = 5 RETURNING t.id) SELECT * FROM m`, mrg},
		{`WITH u AS (UPDATE mp_l SET n = n + 1 RETURNING id), u1 AS (UPDATE mp_l1 SET n = n + 1000 RETURNING id) SELECT * FROM u1`, upd},
		{`WITH d AS (DELETE FROM mp_l1 WHERE id = 1 RETURNING id), u AS (UPDATE mp_l SET n = n + 1 RETURNING id) SELECT * FROM u`, upd},
		{`WITH u1 AS (UPDATE mp_l1 SET n = n + 1000 RETURNING id), d AS (DELETE FROM mp_l RETURNING id) SELECT * FROM d`, upd},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, c.msg)
	}
	assertRows(t, rowsText(t, s, `SELECT id, n FROM mp_l ORDER BY id`), [][]string{{"1", "10"}, {"2", "20"}, {"3", "30"}, {"7", "70"}})
	// An INSERT of the table is not found by the UPDATE, DELETE or MERGE of a partition: they change the rows that were there.
	assertRows(t, rowsText(t, s, `WITH i AS (INSERT INTO mp_l VALUES (2, 21, 'n') RETURNING id), u AS (UPDATE mp_l1 SET n = n + 1000 RETURNING id, n) SELECT * FROM u ORDER BY id`),
		[][]string{{"1", "1010"}, {"2", "1020"}})
	assertRows(t, rowsText(t, s, `SELECT id, n FROM mp_l ORDER BY id, n`), [][]string{{"1", "1010"}, {"2", "21"}, {"2", "1020"}, {"3", "30"}, {"7", "70"}})
	assertRows(t, rowsText(t, s, `WITH i AS (INSERT INTO mp_l VALUES (1, 11, 'm') RETURNING id), m AS (`+merge1+`) SELECT count(*) FROM m`), [][]string{{"3"}})
}
