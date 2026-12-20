package session

import (
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

var stdConformingStrings = index("standard_conforming_strings")

// deparser is the printer of the definitions on the catalog of the running statement, the live search path and
// the settings of the session.
func (s *Session) deparser() (*ddl.Deparser, error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return nil, pgerr.New(pgerr.InternalError, "a definition was deparsed outside a query")
	}
	_, path, err := s.livePath(s.stmtCtx, s.analyzer.Cat)
	if err != nil {
		return nil, err
	}
	env, _ := s.env()
	return &ddl.Deparser{Cat: s.analyzer.Cat, Path: path, Env: env, Escape: s.vars[stdConformingStrings].val == "off", RegName: s.RegName}, nil
}

// ConstraintDef implements pgfunc.DeparseInfo for pg_get_constraintdef.
func (s *Session) ConstraintDef(oid uint32, pretty bool) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.ConstraintDef(s.stmtCtx, oid, ddl.PrettyFlags(pretty))
}

// IndexDef implements pgfunc.DeparseInfo for pg_get_indexdef.
func (s *Session) IndexDef(oid uint32, colno int, pretty bool) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.IndexDef(s.stmtCtx, oid, colno, ddl.PrettyFlags(pretty))
}

// GetExpr implements pgfunc.DeparseInfo for pg_get_expr.
func (s *Session) GetExpr(text string, relid uint32, pretty bool) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.GetExpr(s.stmtCtx, text, relid, ddl.PrettyFlags(pretty))
}

// PartKeyDef implements pgfunc.DeparseInfo for pg_get_partkeydef.
func (s *Session) PartKeyDef(oid uint32) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.PartKeyDef(s.stmtCtx, oid)
}

// PartitionConstraintDef implements pgfunc.DeparseInfo for pg_get_partition_constraintdef.
func (s *Session) PartitionConstraintDef(oid uint32) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.PartitionConstraintDef(s.stmtCtx, oid)
}

// TriggerDef implements pgfunc.DeparseInfo for pg_get_triggerdef.
func (s *Session) TriggerDef(oid uint32, pretty bool) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.TriggerDef(s.stmtCtx, oid, ddl.PrettyFlags(pretty))
}

// ViewDef implements pgfunc.DeparseInfo for pg_get_viewdef by oid.
func (s *Session) ViewDef(oid uint32, pretty bool, wrapColumn int) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.ViewDef(s.stmtCtx, oid, ddl.PrettyFlags(pretty), wrapColumn)
}

// ViewDefOrNull implements pgfunc.DeparseInfo for pqlite_get_viewdef.
func (s *Session) ViewDefOrNull(oid uint32) (string, bool, error) {
	def, found, err := s.ViewDef(oid, false, 0)
	if ddl.IsViewDefRefused(err) {
		return "", false, nil
	}
	return def, found, err
}

// ViewDefByName implements pgfunc.DeparseInfo for pg_get_viewdef by name.
func (s *Session) ViewDefByName(name string, pretty bool) (string, bool, error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return "", false, pgerr.New(pgerr.InternalError, "a definition was deparsed outside a query")
	}
	oid, err := s.analyzer.TextRegclass(s.stmtCtx, name)
	if err != nil {
		return "", false, err
	}
	return s.ViewDef(oid, pretty, 0)
}

// RuleDef implements pgfunc.DeparseInfo for pg_get_ruledef.
func (s *Session) RuleDef(oid uint32, pretty bool) (string, bool, error) {
	d, err := s.deparser()
	if err != nil {
		return "", false, err
	}
	return d.RuleDef(s.stmtCtx, oid, ddl.PrettyFlags(pretty))
}
