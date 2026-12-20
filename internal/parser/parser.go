// Package parser adapts the forked omni PostgreSQL parser (third_party/omni) to one tree type for analyze.
package parser

import (
	"errors"
	"fmt"
	"unicode/utf8"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

// Stmt is one parsed statement and its place in the input.
type Stmt struct {
	Node   nodes.Node // the statement tree
	Offset int        // byte offset of the statement's first token in the input
	Length int        // byte length from the first token to the end of the statement's last token; for COPY ... FROM STDIN in a psql script it includes the inline data up to the "\." line
}

// Error is a parse error as PostgreSQL reports it.
type Error struct {
	Code    string // SQLSTATE, "42601" (syntax_error) unless the parser gave another; "XX000" for a recovered parser panic
	Message string // for example `syntax error at or near "FROM"`
	Pos     int    // 1-based character position in the input, 0 if unknown
}

func (e *Error) Error() string { return e.Message }

// Parse parses one or more statements separated by ";" as the server does:
// a backslash is a syntax error and COPY ... FROM stdin ends at its ";".
func Parse(sql string) ([]Stmt, error) { return parseSQL(sql, false) }

// parseSQL is Parse, or with script set it reads a psql script: meta-commands
// are skipped and COPY ... FROM stdin takes its inline data up to the "\." line.
func parseSQL(sql string, script bool) (stmts []Stmt, err error) {
	defer func() {
		if r := recover(); r != nil {
			stmts, err = nil, &Error{Code: "XX000", Message: fmt.Sprint(r)}
		}
	}()
	parse := omni.ParseServer
	if script {
		parse = omni.Parse
	}
	list, err := parse(sql)
	if err != nil {
		return nil, parseError(sql, err)
	}
	stmts = make([]Stmt, 0, len(list.Items))
	for _, item := range list.Items {
		raw := item.(*nodes.RawStmt)
		stmts = append(stmts, Stmt{Node: raw.Stmt, Offset: raw.Loc.Start, Length: raw.Loc.End - raw.Loc.Start})
	}
	return stmts, nil
}

// parseError is the Error of an error of the omni parser on sql.
func parseError(sql string, err error) *Error {
	var pe *omni.ParseError
	if !errors.As(err, &pe) {
		return &Error{Code: "42601", Message: err.Error()}
	}
	e := &Error{Code: pe.Code, Message: pe.Message}
	if e.Code == "" {
		e.Code = "42601"
	}
	if pe.Position >= 0 {
		e.Pos = utf8.RuneCountInString(sql[:min(pe.Position, len(sql))]) + 1
	}
	return e
}

// ParseTypeName parses sql as one type name, as raw_parser does in mode RAW_PARSE_TYPE_NAME. The
// Pos of its Error is a position in sql.
func ParseTypeName(sql string) (tn *nodes.TypeName, err error) {
	defer func() {
		if r := recover(); r != nil {
			tn, err = nil, &Error{Code: "XX000", Message: fmt.Sprint(r)}
		}
	}()
	tn, err = omni.ParseTypeName(sql)
	if err != nil {
		return nil, parseError(sql, err)
	}
	return tn, nil
}
