package session

import "testing"

// TestPLLiveSettings: statements of a function body see what the earlier ones changed: a temp table that the body made,
// the search_path, DateStyle.
func TestPLLiveSettings(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE SCHEMA pll_s; CREATE TABLE pll_s.pll_t (a int)`)
	mustRun(t, s, `DO $$ BEGIN CREATE TEMP TABLE pll_tmp (a int); INSERT INTO pll_tmp VALUES (1); END $$`)
	assertRows(t, rowsText(t, s, `SELECT a FROM pll_tmp`), [][]string{{"1"}})
	mustRun(t, s, `DO $$ BEGIN SET search_path = pll_s; INSERT INTO pll_t VALUES (2); END $$`)
	assertRows(t, rowsText(t, s, `SELECT a FROM pll_s.pll_t`), [][]string{{"2"}})
	c := mustRun(t, s, `DO $$ DECLARE d date := '2020-01-02'; BEGIN SET datestyle = 'German'; RAISE NOTICE '%', d::text; PERFORM set_config('datestyle', 'ISO', false); RAISE NOTICE '%', d::text; END $$`)
	if len(c.notices) != 2 || c.notices[0].Message != "02.01.2020" || c.notices[1].Message != "2020-01-02" {
		t.Errorf("notices %v", c.notices)
	}
}
