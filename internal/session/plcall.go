package session

import (
	"context"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plexec"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// isPL says that lang is the OID of the language plpgsql.
func (s *Session) isPL(ctx context.Context, snap *catalog.Snapshot, lang uint32) (bool, error) {
	if s.plLang == 0 {
		oid, found, err := snap.LanguageByName(ctx, "plpgsql")
		if err != nil || !found {
			return false, err
		}
		s.plLang = oid
	}
	return lang == s.plLang, nil
}

// plPrintStrict is plpgsql.print_strict_params (pl_handler.c:49): a function takes it when it is compiled.
func (s *Session) plPrintStrict() bool {
	v, ok := s.ph["plpgsql.print_strict_params"]
	if !ok {
		return false
	}
	b, _ := parseBool(v.val)
	return b
}

// plFunc is the compiled function proc. A session keeps what it compiled for the catalog version that it has seen, but not
// while its transaction has changed the catalog (the version stands for all of those changes).
func (s *Session) plFunc(ctx context.Context, h *plHost, proc *catalog.Proc) (*plexec.Func, error) {
	keep := s.ctx == nil || !s.ctx.Changed()
	if keep {
		if s.plVer != h.snap.Version() {
			s.plFuncs, s.plVer = nil, h.snap.Version()
		}
		if f, ok := s.plFuncs[proc.OID]; ok {
			return f, nil
		}
	}
	var schema string
	if visible, _, err := h.snap.IsVisible(ctx, h.path, "pg_proc", proc.OID); err != nil {
		return nil, err
	} else if !visible {
		ns, err := h.snap.Namespace(ctx, proc.Namespace)
		if err != nil {
			return nil, err
		}
		schema = analyze.QuoteIdentifier(ns.Name) + "."
	}
	f, err := plexec.Compile(ctx, h, plexec.FuncDef{
		OID: proc.OID, Name: proc.Name, Schema: schema, ArgNames: proc.ArgNames, ArgTypes: proc.ArgTypes, AllArgTypes: proc.AllArgTypes,
		ArgModes: proc.ArgModes, RetType: proc.RetType, RetSet: proc.RetSet, Src: proc.Src, Trigger: proc.RetType == pgoid.TRIGGEROID,
		PrintStrict: s.plPrintStrict(),
	})
	if err != nil {
		return nil, err
	}
	if keep {
		if s.plFuncs == nil {
			s.plFuncs = map[uint32]*plexec.Func{}
		}
		s.plFuncs[proc.OID] = f
	}
	return f, nil
}

// callPL runs the LANGUAGE plpgsql function proc on conn, as callUserFunc has set the call up.
func (s *Session) callPL(ctx context.Context, conn *sqlitex.Conn, snap *catalog.Snapshot, proc *catalog.Proc, args []pgtypes.Datum, emit func([]pgtypes.Datum) error) (pgtypes.Datum, error) {
	h, err := s.newPLHost(ctx, conn, snap, proc.Name)
	if err != nil {
		return nil, err
	}
	prevA, prevCtx, prevNotices := s.analyzer, s.stmtCtx, s.notices
	s.analyzer, s.stmtCtx, s.notices, s.schemaValid = h.a, ctx, nil, false
	defer func() {
		s.analyzer, s.stmtCtx, s.notices, s.schemaValid = prevA, prevCtx, prevNotices, false
	}()
	f, err := s.plFunc(ctx, h, proc)
	if err != nil {
		return nil, err
	}
	if emit != nil {
		return nil, f.CallSet(ctx, h, args, emit)
	}
	ret, err := f.Call(ctx, h, args, nil)
	if err != nil {
		return nil, err
	}
	if proc.RetType == pgoid.VOIDOID {
		return "", nil
	}
	return ret.Val, nil
}

// execDo is ExecuteDoStmt (functioncmds.c:2006): the block is compiled as a function without arguments that returns
// void, called inline_code_block, and runs once on the writer of the session.
func (s *Session) execDo(ctx context.Context, st stmt, n *nodes.DoStmt, w wire.Results) (string, error) {
	var body string
	var lit nodes.Loc
	lang := "plpgsql"
	var hasBody, hasLang bool
	for _, it := range n.Args.Items {
		d := it.(*nodes.DefElem)
		conflict := func() error {
			e := pgerr.New(pgerr.SyntaxError, "conflicting or redundant options")
			e.Position = utf8.RuneCountInString(st.sql[:min(d.Loc.Start, len(st.sql))]) + 1
			return e
		}
		switch d.Defname {
		case "as":
			if hasBody {
				return "", conflict()
			}
			body, lit, hasBody = d.Arg.(*nodes.String).Str, d.Loc, true
		case "language":
			if hasLang {
				return "", conflict()
			}
			lang, hasLang = d.Arg.(*nodes.String).Str, true
		}
	}
	if !hasBody {
		return "", pgerr.New(pgerr.SyntaxError, "no inline code specified")
	}
	if s.callDepth >= maxFuncCallDepth {
		e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
		e.Hint = pgerr.StackDepthHint
		return "", e
	}
	conn, err := s.writer(ctx)
	if err != nil {
		return "", err
	}
	s.snapshotSet = true
	h, err := s.newPLHost(ctx, conn, s.ctx.Snapshot, "inline_code_block")
	if err != nil {
		return "", err
	}
	if lang != "plpgsql" {
		_, found, err := h.snap.LanguageByName(ctx, lang)
		if err != nil {
			return "", err
		}
		if !found {
			return "", pgerr.New(pgerr.UndefinedObject, `language "%s" does not exist`, lang)
		}
		return "", pgerr.New(pgerr.FeatureNotSupported, `language "%s" does not support inline code execution`, lang)
	}
	prevA, prevCtx, prevConn, prevMem, prevW := s.analyzer, s.stmtCtx, s.stmtConn, s.stmtMem, s.runW
	s.analyzer, s.stmtCtx, s.stmtConn, s.stmtMem, s.runW, s.schemaValid = h.a, ctx, conn, h.fctx.Mem, w, false
	s.callDepth++
	defer func() {
		s.callDepth--
		s.analyzer, s.stmtCtx, s.stmtConn, s.stmtMem, s.runW, s.schemaValid = prevA, prevCtx, prevConn, prevMem, prevW, false
	}()
	f, err := plexec.Compile(ctx, h, plexec.FuncDef{Name: "inline_code_block", RetType: pgoid.VOIDOID, Src: body, Inline: true, PrintStrict: s.plPrintStrict()})
	if err != nil {
		if pe, ok := err.(*pgerr.Error); ok {
			ddl.AdjustBodyPos(pe, st.sql, body, lit)
		}
		return "", err
	}
	if _, err := f.Call(ctx, h, nil, nil); err != nil {
		return "", err
	}
	return "DO", nil
}
