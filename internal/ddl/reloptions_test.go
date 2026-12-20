package ddl

import (
	"fmt"
	"testing"
)

// TestRelOptionReal: a floating point storage parameter is parsed as parse_real does, with strtod: NaN, a
// literal that underflows to zero and digits with underscores are not numbers.
func TestRelOptionReal(t *testing.T) {
	e := newEnv(t)
	for _, v := range []string{`'NaN'`, `'nan'`, `'1e-400'`, `'1_0'`, `'1e400'`, `'x'`} {
		e.fails(`CREATE TABLE ddl_ro (a int) WITH (autovacuum_vacuum_cost_delay = `+v+`)`, "22023",
			`invalid value for floating point option "autovacuum_vacuum_cost_delay": `+v[1:len(v)-1])
	}
	e.run(`CREATE TABLE ddl_ro (a int) WITH (autovacuum_vacuum_cost_delay = '0x1p-2', autovacuum_vacuum_scale_factor = 0e-400)`)
	if got := fmt.Sprint(e.class("ddl_ro").Options); got != `[autovacuum_vacuum_cost_delay=0x1p-2 autovacuum_vacuum_scale_factor=0e-400]` {
		t.Errorf("reloptions %s", got)
	}
}

// TestRelOptionOids: oids is read by defGetBoolean, which takes true, false, on, off, 0 and 1.
func TestRelOptionOids(t *testing.T) {
	e := newEnv(t)
	for _, v := range []string{`'f'`, `no`, `'t'`, `'yes'`, `2`} {
		e.fails(`CREATE TABLE ddl_ro (a int) WITH (oids = `+v+`)`, "42601", "oids requires a Boolean value")
	}
	for _, v := range []string{`false`, `'off'`, `'FALSE'`, `0`} {
		e.run(`CREATE TABLE ddl_ro (a int) WITH (oids = ` + v + `)`)
		e.run(`DROP TABLE ddl_ro`)
	}
	e.fails(`CREATE TABLE ddl_ro (a int) WITH (oids = on)`, "0A000", "tables declared WITH OIDS are not supported")
}
