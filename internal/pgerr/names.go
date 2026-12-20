package pgerr

// ConditionCode is the SQLSTATE of the PL/pgSQL condition name name (plpgsql_recognize_err_condition, pl_comp.c:2204).
// A name that two codes share gives the first of them, as PostgreSQL's table does. OTHERS is not a code.
func ConditionCode(name string) (code string, ok bool) {
	for _, c := range conditionNames {
		if c.name == name {
			return c.code, true
		}
	}
	return "", false
}

// ConditionCodes are the SQLSTATEs of the condition name name in an exception handler (plpgsql_parse_err_condition,
// pl_comp.c:2128): every code that has the name, where RAISE takes the first. OTHERS is not a code.
func ConditionCodes(name string) []string {
	var codes []string
	for _, c := range conditionNames {
		if c.name == name {
			codes = append(codes, c.code)
		}
	}
	return codes
}

// StackDepthHint is the HINT of the error that check_stack_depth raises (stack_depth.c:100).
const StackDepthHint = "Increase the configuration parameter \"max_stack_depth\" (currently 2048kB), after ensuring the platform's stack depth limit is adequate."
