package parser

import (
	"errors"
	"strings"
	"testing"
)

// TestGrantTooManyDottedNames: GRANT and REVOKE read their tables as qualified_name_list, so a name of four parts is
// an improper qualified name, at its first part, as in a FROM clause.
func TestGrantTooManyDottedNames(t *testing.T) {
	for _, sql := range []string{
		`GRANT SELECT ON TABLE a.b.c.d TO PUBLIC`,
		`GRANT SELECT ON a.b.c.d TO PUBLIC`,
		`REVOKE SELECT ON TABLE t, a.b.c.d FROM PUBLIC`,
		`GRANT USAGE ON SEQUENCE a.b.c.d TO PUBLIC`,
	} {
		_, err := Parse(sql)
		var pe *ParseError
		if pos := strings.Index(sql, "a.b.c.d"); !errors.As(err, &pe) || pe.Message != "improper qualified name (too many dotted names): a.b.c.d" || pe.Position != pos {
			t.Errorf("Parse(%q) = %v, want the error of a.b.c.d at %d", sql, err, pos)
		}
	}
	if _, err := Parse(`GRANT SELECT ON TABLE a.b.c TO PUBLIC`); err != nil {
		t.Errorf("a name of three parts: %v", err)
	}
}

// TestTooManyDottedNamesAnyName: the statements that read a relation name as any_name give an improper qualified
// name for four parts, at the first, as makeRangeVarFromAnyName and makeRangeVarFromQualifiedName do; they gave an
// empty name.
func TestTooManyDottedNamesAnyName(t *testing.T) {
	for _, sql := range []string{
		`ALTER TYPE a.b.c.d RENAME ATTRIBUTE x TO y`,
		`CREATE TYPE a.b.c.d AS (x int)`,
		`ALTER TYPE a.b.c.d ADD ATTRIBUTE x int`,
		`ALTER TRIGGER tg ON a.b.c.d RENAME TO x`,
		`ALTER INDEX a.b.c.d RENAME TO x`,
		`ALTER TABLE t ATTACH PARTITION a.b.c.d FOR VALUES IN (1)`,
		`ALTER TABLE t INHERIT a.b.c.d`,
		`ALTER SEQUENCE a.b.c.d RENAME TO x`,
		`ALTER SEQUENCE a.b.c.d SET SCHEMA x`,
		`ALTER SEQUENCE a.b.c.d OWNER TO x`,
		`ALTER VIEW a.b.c.d RENAME TO x`,
		`ALTER MATERIALIZED VIEW a.b.c.d RENAME TO x`,
		`CREATE TABLE a.b.c.d AS SELECT 1`,
		`CREATE MATERIALIZED VIEW a.b.c.d AS SELECT 1`,
		`REFRESH MATERIALIZED VIEW a.b.c.d`,
		`CREATE TRIGGER tg AFTER INSERT ON a.b.c.d EXECUTE FUNCTION f()`,
		`CREATE CONSTRAINT TRIGGER tg AFTER INSERT ON t FROM a.b.c.d EXECUTE FUNCTION f()`,
		`CREATE RULE r AS ON INSERT TO a.b.c.d DO NOTHING`,
	} {
		_, err := Parse(sql)
		var pe *ParseError
		if pos := strings.Index(sql, "a.b.c.d"); !errors.As(err, &pe) || pe.Message != "improper qualified name (too many dotted names): a.b.c.d" || pe.Position != pos {
			t.Errorf("Parse(%q) = %v, want the error of a.b.c.d at %d", sql, err, pos)
		}
	}
}
