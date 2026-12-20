package plexec

import (
	"context"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// dynQuery evaluates the query string of an EXECUTE and its USING values (exec_dynquery_with_params,
// exec_eval_using_params): the values are typed by their expressions.
func (fr *frame) dynQuery(ctx context.Context, sc *scope, query *plpgsql.Expr, params []plpgsql.Expr) (sql string, args []Datum, types []uint32, err error) {
	q, col, err := fr.eval(ctx, sc, query)
	if err != nil {
		return "", nil, nil, err
	}
	if q == nil {
		return "", nil, nil, pgerr.New(pgerr.NullValueNotAllowed, "query string argument of EXECUTE is null")
	}
	sql, err = fr.h.Output(ctx, q, col.Type)
	if err != nil {
		return "", nil, nil, err
	}
	args = make([]Datum, len(params))
	types = make([]uint32, len(params))
	for i := range params {
		v, c, err := fr.eval(ctx, sc, &params[i])
		if err != nil {
			return "", nil, nil, err
		}
		args[i], types[i] = v, c.Type
		if c.Type == pgoid.UNKNOWNOID { // an untyped value is text (exec_eval_using_params, pl_exec.c:9000)
			types[i] = pgoid.TEXTOID
		}
		if c.Type == pgoid.RECORDOID { // NEW and OLD have the row type of the table, so that ($1).col finds the column
			if v := sc.lookupVar(strings.ToLower(unparen(params[i].Raw))); v != nil && v.Rec != 0 {
				if r := fr.recs[v.Rec-1]; r != nil && r.Type != 0 {
					types[i] = r.Type
				}
			}
		}
	}
	return sql, args, types, nil
}

// execDynamic is exec_stmt_dynexecute (pl_exec.c:4456): the query string is evaluated, the USING values become $1, $2 and so
// on typed by their expressions, and the statement is planned afresh for each run, with no variable of the function in
// scope. The result is thrown away unless INTO takes its first row; FOUND stays as it is.
func (fr *frame) execDynamic(ctx context.Context, sc *scope, s *plpgsql.DynExecStmt) error {
	sql, args, types, err := fr.dynQuery(ctx, sc, &s.Query, s.Params)
	if err != nil {
		return err
	}
	sql = strings.TrimRight(sql, " \t\r\n")
	if w := firstWord(sql); (!isQuery(w) && w != "table") || fr.h.Count(sql) > 1 {
		req := PrepareReq{SQL: sql, ParamTypes: types, Resolve: func([]string, int) (*Ref, error) { return nil, nil }}
		// The commands run before INTO finds that the last returns nothing, so a string that is no command is a syntax error.
		res, err := fr.h.Utility(ctx, req, args)
		if err != nil {
			return fr.sqlError(atQuery(err, sql, 0), sql)
		}
		if !s.Into {
			return nil
		}
		if !res.Returns {
			return pgerr.New(pgerr.SyntaxError, "INTO used with a command that cannot return data")
		}
		return fr.intoRow(ctx, sc, s, res.Cols, res.Rows, int(res.N), args, types)
	}
	p, err := fr.h.Prepare(ctx, PrepareReq{SQL: sql, ParamTypes: types, Resolve: func([]string, int) (*Ref, error) { return nil, nil }})
	if err != nil {
		return fr.sqlError(atQuery(err, sql, 0), sql)
	}
	// SPI runs the query to the end (tcount 0) and INTO takes the first row of the result; the count is of all its rows.
	p.Whole = true
	res, err := fr.h.Run(ctx, p, args, 1)
	if err != nil {
		return fr.sqlContext(err, sql)
	}
	if !s.Into {
		return nil
	}
	if !p.Returns {
		return pgerr.New(pgerr.SyntaxError, "INTO used with a command that cannot return data")
	}
	return fr.intoRow(ctx, sc, s, p.Cols, res.Rows, int(res.N), args, types)
}

// intoRow gives INTO of EXECUTE the first of the n rows of a result, none if there are none.
func (fr *frame) intoRow(ctx context.Context, sc *scope, s *plpgsql.DynExecStmt, cols []Col, rows [][]Datum, n int, args []Datum, types []uint32) error {
	switch {
	case n == 0 && s.Strict:
		return fr.strictError(pgerr.New(pgerr.NoDataFound, "query returned no rows"), fr.usingParams(ctx, args, types))
	case n > 1 && s.Strict:
		return fr.strictError(pgerr.New(pgerr.TooManyRows, "query returned more than one row"), fr.usingParams(ctx, args, types))
	}
	var row []Datum
	if n > 0 {
		row = rows[0]
	}
	return fr.assignRow(ctx, sc, s.Targets, cols, row)
}

// usingParams is format_preparedparamsdata (pl_exec.c:9178): the values of USING as $1, $2 and so on, none if there are none.
func (fr *frame) usingParams(ctx context.Context, args []Datum, types []uint32) string {
	if !fr.f.strict {
		return ""
	}
	var b strings.Builder
	for i, a := range args {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("$" + strconv.Itoa(i+1) + " = ")
		fr.quoted(ctx, &b, a, types[i])
	}
	return b.String()
}

// sqlError gives an error that has no query of its own the CONTEXT line of the statement that failed: one with a position
// has the statement as its QUERY instead.
func (fr *frame) sqlError(err error, sql string) error {
	if pe, ok := asPG(err); ok && pe.InternalQuery == "" {
		return fr.sqlContext(err, sql)
	}
	return err
}

// firstWord is the first keyword of a statement, in lower case, after the space and comments before it; a statement that
// starts with a parenthesis is a query.
func firstWord(sql string) string {
	for i := 0; i < len(sql); {
		switch c := sql[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case strings.HasPrefix(sql[i:], "--"):
			j := strings.IndexByte(sql[i:], '\n')
			if j < 0 {
				return ""
			}
			i += j + 1
		case strings.HasPrefix(sql[i:], "/*"):
			j := strings.Index(sql[i+2:], "*/")
			if j < 0 {
				return ""
			}
			i += j + 4
		case c == '(':
			return "select"
		default:
			j := i
			for j < len(sql) && (sql[j] >= 'a' && sql[j] <= 'z' || sql[j] >= 'A' && sql[j] <= 'Z') {
				j++
			}
			return strings.ToLower(sql[i:j])
		}
	}
	return ""
}

// unparen is the text of an expression without the blanks around it and the parentheses that enclose all of it.
func unparen(raw string) string {
	raw = strings.TrimSpace(raw)
	for strings.HasPrefix(raw, "(") && strings.HasSuffix(raw, ")") {
		depth := 0
		for i := 0; i < len(raw); i++ {
			switch raw[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 && i < len(raw)-1 {
				return raw
			}
		}
		raw = strings.TrimSpace(raw[1 : len(raw)-1])
	}
	return raw
}
