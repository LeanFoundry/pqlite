package exec

import (
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// windowEmp is the table of tests/golden/window/window_basic.sql, without the dates and names.
const windowEmp = `(VALUES (1, 'eng', 120.00, 10), (2, 'eng', 100.00, NULL), (3, 'eng', 100.00, 5), (4, 'ops', 80.50, 3),
	(5, 'ops', 95.25, NULL), (6, 'hr', 70.00, 1), (7, 'eng', 130.00, 7)) emp(id, dept, salary, bonus)`

// TestWindowEndToEnd runs window functions through the whole read path: a window function runs before DISTINCT,
// DISTINCT ON, ORDER BY and LIMIT, in both arms of a set operation, and in a WITH item that is read twice.
func TestWindowEndToEnd(t *testing.T) {
	p := newPipeline(t, pgtypes.DefaultEnv())
	const emp = windowEmp
	p.want(t, `SELECT id, row_number() OVER (PARTITION BY dept ORDER BY salary DESC, id), rank() OVER (PARTITION BY dept ORDER BY salary DESC)
		FROM `+emp+` ORDER BY dept, 2`, "7|1|1;1|2|2;2|3|3;3|4|3;6|1|1;5|1|1;4|2|2", "SELECT 7")
	p.want(t, `SELECT DISTINCT dept, count(*) OVER (PARTITION BY dept) FROM `+emp+` ORDER BY dept`, "eng|4;hr|1;ops|2", "SELECT 3")
	p.want(t, `SELECT DISTINCT ON (dept) dept, id, row_number() OVER (ORDER BY id) FROM `+emp+` ORDER BY dept, id`, "eng|1|1;hr|6|6;ops|4|4", "SELECT 3")
	p.want(t, `SELECT id, row_number() OVER (ORDER BY id DESC) FROM `+emp+` ORDER BY id LIMIT 2 OFFSET 1`, "2|6;3|5", "SELECT 2")
	p.want(t, `SELECT id, row_number() OVER (ORDER BY id DESC) FROM `+emp+` ORDER BY row_number() OVER (ORDER BY id DESC) LIMIT 2`, "7|1;6|2", "SELECT 2")
	p.want(t, `SELECT id, row_number() OVER (ORDER BY id) FROM `+emp+` WHERE id < 3 UNION ALL
		SELECT id, row_number() OVER (ORDER BY id DESC) FROM `+emp+` WHERE id < 3 ORDER BY 1, 2`, "1|1;1|2;2|1;2|2", "SELECT 4")
	p.want(t, `WITH w AS (SELECT id, sum(id) OVER (ORDER BY id) AS s FROM `+emp+`) SELECT a.id, b.s FROM w a JOIN w b ON b.id = a.id + 1 ORDER BY 1`,
		"1|3;2|6;3|10;4|15;5|21;6|28", "SELECT 6")
	p.want(t, `SELECT * FROM (SELECT id, dept, row_number() OVER (PARTITION BY dept ORDER BY salary DESC, id) AS rn FROM `+emp+`) s WHERE rn = 1 ORDER BY dept`,
		"7|eng|1;6|hr|1;5|ops|1", "SELECT 3")

	// A window function in a DISTINCT ON key or in the ORDER BY key of WITH TIES.
	p.want(t, `SELECT DISTINCT ON (dept) dept, id FROM `+emp+` ORDER BY dept, row_number() OVER (ORDER BY id DESC)`, "eng|7;hr|6;ops|5", "SELECT 3")
	p.want(t, `SELECT DISTINCT ON (row_number() OVER (ORDER BY id)) id FROM `+emp+` ORDER BY row_number() OVER (ORDER BY id)`, "1;2;3;4;5;6;7", "SELECT 7")
	p.want(t, `SELECT DISTINCT ON (row_number() OVER (ORDER BY id) / 2) id FROM `+emp+` ORDER BY row_number() OVER (ORDER BY id) / 2, id DESC`, "1;3;5;7", "SELECT 4")
	p.want(t, `SELECT id FROM (SELECT id FROM `+emp+` ORDER BY rank() OVER (ORDER BY dept) FETCH FIRST 2 ROWS WITH TIES) s ORDER BY id`, "1;2;3;7", "SELECT 4")
	p.want(t, `SELECT id FROM `+emp+` ORDER BY rank() OVER (ORDER BY dept), id DESC OFFSET 1 ROWS FETCH FIRST 2 ROWS WITH TIES`, "3;2", "SELECT 2")

	// Over groups, with a numeric key whose values are equal at different scales.
	p.want(t, `SELECT salary, count(*), rank() OVER (ORDER BY salary DESC) FROM `+emp+` GROUP BY salary ORDER BY 3`,
		"130.00|1|1;120.00|1|2;100.00|2|3;95.25|1|4;80.50|1|5;70.00|1|6", "SELECT 6")
	p.want(t, `SELECT x, count(*) OVER (PARTITION BY x) FROM (VALUES (1.0), (1.00), (2.0)) v(x) GROUP BY x ORDER BY x`, "1.0|1;2.0|1", "SELECT 2")
	p.want(t, `SELECT x, y, count(*) OVER (PARTITION BY x) FROM (VALUES (1.0, 1), (1.00, 2), (2.0, 3)) v(x, y) ORDER BY y`, "1.0|1|2;1.00|2|2;2.0|3|1", "SELECT 3")

	// An integer constant in OVER is a value, not the number of a column.
	p.want(t, `SELECT max(rn), max(c) FROM (SELECT row_number() OVER (PARTITION BY 1 ORDER BY 2) AS rn, count(*) OVER (ORDER BY 1 DESC) AS c FROM `+emp+`) s`, "7|7", "SELECT 1")
	p.want(t, `SELECT id, sum(id) OVER (ORDER BY 1 GROUPS BETWEEN CURRENT ROW AND CURRENT ROW) FROM `+emp+` WHERE id < 3 ORDER BY id`, "1|3;2|3", "SELECT 2")

	// An aggregate without an inverse over a frame whose start moves starts again from the rows of the frame.
	p.want(t, `SELECT string_agg(dept, ',') OVER (ORDER BY id ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) FROM `+emp+` ORDER BY id`,
		"eng;eng,eng;eng,eng;eng,ops;ops,ops;ops,hr;hr,eng", "SELECT 7")
	p.want(t, `SELECT sum(salary) OVER (ORDER BY id ROWS BETWEEN 1 PRECEDING AND 1 FOLLOWING) FROM `+emp+` ORDER BY id`,
		"220.00;320.00;280.50;275.75;245.75;295.25;200.00", "SELECT 7")
	p.want(t, `SELECT id, sum(bonus) OVER (ORDER BY id ROWS BETWEEN 2 PRECEDING AND 1 PRECEDING) FROM `+emp+` ORDER BY id`,
		"1|<NULL>;2|10;3|10;4|5;5|8;6|3;7|1", "SELECT 7")

	// NULL arguments give NULL here, and the checks of ntile and nth_value run for a row only.
	p.want(t, `SELECT lag(id, NULL, 99) OVER (ORDER BY id), ntile(NULL) OVER (ORDER BY id), nth_value(id, NULL) OVER (ORDER BY id) FROM `+emp+` WHERE id < 3 ORDER BY id`,
		"<NULL>|<NULL>|<NULL>;<NULL>|<NULL>|<NULL>", "SELECT 2")
	p.want(t, `SELECT lag(id, bonus, 99) OVER (ORDER BY id) FROM `+emp+` ORDER BY id`, "99;<NULL>;99;1;<NULL>;5;99", "SELECT 7")
	// SQLite's lag does the offset -1 of lead only; lag with another negative offset is lead.
	p.want(t, `SELECT lag(id, -2) OVER (ORDER BY id), lag(id, -2, 99) OVER (ORDER BY id), lead(id, -2) OVER (ORDER BY id) FROM `+emp+` ORDER BY id`,
		"3|3|<NULL>;4|4|<NULL>;5|5|1;6|6|2;7|7|3;<NULL>|99|4;<NULL>|99|5", "SELECT 7")
	p.want(t, `SELECT lag(id, -id) OVER (ORDER BY id), lag(id, -id, 99) OVER (ORDER BY id) FROM `+emp+` ORDER BY id`,
		"2|2;4|4;6|6;<NULL>|99;<NULL>|99;<NULL>|99;<NULL>|99", "SELECT 7")
	p.want(t, `SELECT ntile(0) OVER (ORDER BY id), nth_value(id, 0) OVER (ORDER BY id) FROM `+emp+` WHERE false`, "", "SELECT 0")
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT ntile(0) OVER (ORDER BY id) FROM ` + emp, pgerr.InvalidArgumentForNtile, "argument of ntile must be greater than zero"},
		{`SELECT nth_value(id, 0) OVER (ORDER BY id) FROM ` + emp, pgerr.InvalidArgumentForNthValue, "argument of nth_value must be greater than zero"},
		{`SELECT ntile(bonus - 4) OVER (ORDER BY id) FROM ` + emp + ` WHERE bonus = 3`, pgerr.FeatureNotSupported, "window function ntile with an argument that is not a constant or a parameter is not supported in pqlite yet"},
	} {
		_, _, err := p.run(t, c.sql)
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("%s: got %v, want %s %s", c.sql, err, c.code, c.msg)
		}
	}
}
