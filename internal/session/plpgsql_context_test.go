package session

import "testing"

// TestContextNamesFunctionOutsidePath: the CONTEXT line names a function that the search path does not show with its
// schema (format_procedure of the signature, which plpgsql_compile keeps), and one that it shows without.
func TestContextNamesFunctionOutsidePath(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SCHEMA pcx_s;
		CREATE SCHEMA "Pcx Q";
		CREATE FUNCTION pcx_s.pcx_f(a int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1 / a; END $$;
		CREATE FUNCTION "Pcx Q".pcx_g() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1 / 0; END $$;
		CREATE FUNCTION public.pcx_h() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1 / 0; END $$;
	`)
	_, err := run(s, `SELECT pcx_s.pcx_f(0)`)
	pe := wantErr(t, err, "22012", "division by zero")
	if want := "PL/pgSQL function pcx_s.pcx_f(integer) line 1 at RETURN"; pe.Where != want {
		t.Errorf("context %q, want %q", pe.Where, want)
	}
	_, err = run(s, `SELECT "Pcx Q".pcx_g()`)
	pe = wantErr(t, err, "22012", "division by zero")
	if want := "PL/pgSQL expression \"1 / 0\"\nPL/pgSQL function \"Pcx Q\".pcx_g() line 1 at RETURN"; pe.Where != want {
		t.Errorf("context %q, want %q", pe.Where, want)
	}
	_, err = run(s, `SELECT pcx_h()`)
	pe = wantErr(t, err, "22012", "division by zero")
	if want := "PL/pgSQL expression \"1 / 0\"\nPL/pgSQL function pcx_h() line 1 at RETURN"; pe.Where != want {
		t.Errorf("context %q, want %q", pe.Where, want)
	}
}
