package plexec

import (
	"context"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// execRaise is exec_stmt_raise (pl_exec.c:3706). A level below EXCEPTION sends a notice; EXCEPTION returns the error.
func (fr *frame) execRaise(ctx context.Context, sc *scope, s *plpgsql.RaiseStmt) error {
	if s.Reraise {
		if fr.curErr == nil {
			return pgerr.New(pgerr.StackedDiagnosticsAccessedWithoutActiveHandler, "RAISE without parameters cannot be used outside an exception handler")
		}
		again := *fr.curErr
		fr.rethrown = true
		return &again
	}
	e := &pgerr.Error{Severity: "ERROR"}
	if s.Level != plpgsql.RaiseException {
		e.Severity = s.Level.String()
	}
	if s.CondName != "" {
		e.Code = s.CondName
		if !s.IsSQLState {
			e.Code, _ = pgerr.ConditionCode(s.CondName)
		}
	}
	if s.HasMessage {
		msg, err := fr.raiseMessage(ctx, sc, s)
		if err != nil {
			return err
		}
		e.Message = msg
	}
	var set [len(raiseOptions)]bool
	var condText string // the text of the ERRCODE option, which is the message when there is none
	set[raiseOptionIndex(plpgsql.RaiseOptMessage)] = s.HasMessage
	set[raiseOptionIndex(plpgsql.RaiseOptErrcode)] = s.CondName != ""
	for i := range s.Options {
		o := &s.Options[i]
		v, col, err := fr.eval(ctx, sc, &o.Expr)
		if err != nil {
			return err
		}
		if v == nil {
			return pgerr.New(pgerr.NullValueNotAllowed, "RAISE statement option cannot be null")
		}
		text, err := fr.h.Output(ctx, v, col.Type)
		if err != nil {
			return err
		}
		k := raiseOptionIndex(o.Kind)
		if set[k] {
			return pgerr.New(pgerr.SyntaxError, "RAISE option already specified: %s", strings.ToUpper(string(o.Kind)))
		}
		set[k] = true
		switch o.Kind {
		case plpgsql.RaiseOptMessage:
			e.Message = text
		case plpgsql.RaiseOptErrcode:
			if e.Code, err = errcode(text); err != nil {
				return err
			}
			condText = text
		case plpgsql.RaiseOptDetail:
			e.Detail = text
		case plpgsql.RaiseOptHint:
			e.Hint = text
		case plpgsql.RaiseOptColumn:
			e.Column = text
		case plpgsql.RaiseOptConstraint:
			e.Constraint = text
		case plpgsql.RaiseOptDatatype:
			e.DataType = text
		case plpgsql.RaiseOptTable:
			e.Table = text
		case plpgsql.RaiseOptSchema:
			e.Schema = text
		}
	}
	if e.Code == "" {
		switch {
		case s.Level == plpgsql.RaiseException:
			e.Code = pgerr.RaiseException
		case s.Level == plpgsql.RaiseWarning:
			e.Code = pgerr.Warning
		default:
			e.Code = pgerr.SuccessfulCompletion
		}
	}
	if !set[raiseOptionIndex(plpgsql.RaiseOptMessage)] {
		e.Message = s.CondName
		if condText != "" {
			e.Message = condText
		}
		if e.Message == "" {
			e.Message = e.Code
		}
	}
	if s.Level == plpgsql.RaiseException {
		return e
	}
	fr.h.Notice(e)
	return nil
}

// raiseOptions are the options that RAISE takes, each at most once.
var raiseOptions = [...]plpgsql.RaiseOptionKind{
	plpgsql.RaiseOptMessage, plpgsql.RaiseOptErrcode, plpgsql.RaiseOptDetail, plpgsql.RaiseOptHint, plpgsql.RaiseOptColumn,
	plpgsql.RaiseOptConstraint, plpgsql.RaiseOptDatatype, plpgsql.RaiseOptTable, plpgsql.RaiseOptSchema,
}

func raiseOptionIndex(k plpgsql.RaiseOptionKind) int {
	for i, o := range raiseOptions {
		if o == k {
			return i
		}
	}
	return -1
}

// raiseMessage is the format string of s with each % replaced by the text of the next parameter, NULL as <NULL>,
// and %% by %.
func (fr *frame) raiseMessage(ctx context.Context, sc *scope, s *plpgsql.RaiseStmt) (string, error) {
	var b strings.Builder
	next := 0
	for i := 0; i < len(s.Message); i++ {
		c := s.Message[i]
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		if i+1 < len(s.Message) && s.Message[i+1] == '%' {
			b.WriteByte('%')
			i++
			continue
		}
		v, col, err := fr.eval(ctx, sc, &s.Params[next])
		if err != nil {
			return "", err
		}
		next++
		if v == nil {
			b.WriteString("<NULL>")
			continue
		}
		text, err := fr.h.Output(ctx, v, col.Type)
		if err != nil {
			return "", err
		}
		b.WriteString(text)
	}
	return b.String(), nil
}

// errcode is plpgsql_recognize_err_condition (pl_comp.c:2113) for the value of USING ERRCODE: a SQLSTATE of five
// digits and capital letters, or a condition name.
func errcode(v string) (string, error) {
	if len(v) == 5 && strings.Trim(v, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		return v, nil
	}
	if code, ok := pgerr.ConditionCode(v); ok {
		return code, nil
	}
	return "", pgerr.New(pgerr.UndefinedObject, "unrecognized exception condition \"%s\"", v)
}
