package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// serialTypes are the serial pseudo-types and the OIDs of the integer types that they stand for
// (parse_utilcmd.c:611-640).
var serialTypes = map[string]uint32{
	"smallserial": pgoid.INT2OID, "serial2": pgoid.INT2OID,
	"serial": pgoid.INT4OID, "serial4": pgoid.INT4OID,
	"bigserial": pgoid.INT8OID, "serial8": pgoid.INT8OID,
}

// serialSeq is the implicit sequence of a serial or identity column, as generateSerialExtraStmts
// (parse_utilcmd.c:390) plans it: its schema and name, and its type, which is the type of the column. The
// sequence of an identity column has the options that the column gives, and may have a persistence of its own.
type serialSeq struct {
	nsp, name   string
	typ         uint32      // the OID of the type
	identity    bool        // for an identity column
	options     *nodes.List // the options of the identity column, without SEQUENCE NAME and LOGGED
	persistence byte        // that of the sequence if it is not that of the table, else 0
}

// serialType is the OID of the integer type that the type name tn stands for if it is a serial
// pseudo-type (parse_utilcmd.c:600), or 0.
func serialType(tn *nodes.TypeName) uint32 {
	if tn.Names == nil || len(tn.Names.Items) != 1 || tn.PctType {
		return 0
	}
	s, ok := tn.Names.Items[0].(*nodes.String)
	if !ok {
		return 0
	}
	return serialTypes[s.Str]
}

// pgCatalogName is the name pg_catalog.<name> that SystemTypeName and SystemFuncName (makefuncs.c) make.
func pgCatalogName(name string) *nodes.List {
	return &nodes.List{Items: []nodes.Node{&nodes.String{Str: "pg_catalog"}, &nodes.String{Str: name}}}
}

// chooseSerialName is the part of generateSerialExtraStmts (parse_utilcmd.c:430) that names the sequence of column
// col of the table relname, which is created in the schema nsp: ChooseRelationName chooses it now although the
// sequence does not exist yet.
func chooseSerialName(ctx context.Context, x *Ctx, relname, col string, nsp uint32) (*serialSeq, error) {
	n, err := x.Tx.Namespace(ctx, nsp)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", nsp)
	}
	name, err := chooseRelationName(ctx, x, relname, col, "seq", nsp, false)
	if err != nil {
		return nil, err
	}
	return &serialSeq{nsp: n.Name, name: name}, nil
}

// transformSerial is the serial part of transformColumnDefinition (parse_utilcmd.c:626-690) for column
// col of the table relname, which is created in the schema nsp, with the type typ: the name of its
// sequence, and the DEFAULT nextval('<schema>.<sequence>'::regclass) that is added after the column's own
// constraints so that a default of the user's is found to be a second one. Its location is unknown
// (-1), so an error that it causes has no position.
func transformSerial(ctx context.Context, x *Ctx, relname, col string, nsp, typ uint32) (*serialSeq, *nodes.Constraint, error) {
	seq, err := chooseSerialName(ctx, x, relname, col, nsp)
	if err != nil {
		return nil, nil, err
	}
	seq.typ = typ
	qualified := analyze.QuoteIdentifier(seq.nsp) + "." + analyze.QuoteIdentifier(seq.name) // quote_qualified_identifier
	cast := &nodes.TypeCast{Arg: &nodes.A_Const{Val: &nodes.String{Str: qualified}, Loc: nodes.NoLoc()},
		TypeName: &nodes.TypeName{Names: pgCatalogName("regclass"), Typemod: -1, Loc: nodes.NoLoc()}, Loc: nodes.NoLoc(), OpLoc: -1}
	call := &nodes.FuncCall{Funcname: pgCatalogName("nextval"), Args: &nodes.List{Items: []nodes.Node{cast}}, Loc: nodes.NoLoc()}
	return seq, &nodes.Constraint{Contype: nodes.CONSTR_DEFAULT, Loc: nodes.NoLoc(), RawExpr: call}, nil
}

// transformIdentity is the identity part of generateSerialExtraStmts (parse_utilcmd.c:390) for column col of the
// table relname, whose type is typ, in the schema nsp, which is that of the table: the options that are not
// the sequence's (SEQUENCE NAME and LOGGED or UNLOGGED) are taken out, and decide its name and persistence,
// which is that of the table, tablePersistence, unless they say otherwise.
func transformIdentity(ctx context.Context, x *Ctx, relname, col string, nsp, typ uint32, options *nodes.List, tablePersistence byte) (*serialSeq, error) {
	var nameEl, loggedEl *nodes.DefElem
	rest := &nodes.List{}
	if options != nil {
		for _, o := range options.Items {
			def := o.(*nodes.DefElem)
			switch def.Defname {
			case "sequence_name":
				if nameEl != nil {
					return nil, x.conflictingDefElem(def)
				}
				nameEl = def
			case "logged", "unlogged":
				if loggedEl != nil {
					return nil, x.conflictingDefElem(def)
				}
				loggedEl = def
			default:
				rest.Items = append(rest.Items, o)
			}
		}
	}
	var seq *serialSeq
	if nameEl != nil {
		names, err := defGetQualifiedName(nameEl)
		if err != nil {
			return nil, err
		}
		rv, err := rangeVarFromNameList(names)
		if err != nil {
			return nil, err
		}
		seq = &serialSeq{nsp: rv.Schemaname, name: rv.Relname}
		if seq.nsp == "" {
			n, err := x.Tx.Namespace(ctx, nsp)
			if err != nil {
				return nil, err
			}
			if n == nil {
				return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", nsp)
			}
			seq.nsp = n.Name
		}
	} else {
		var err error
		if seq, err = chooseSerialName(ctx, x, relname, col, nsp); err != nil {
			return nil, err
		}
	}
	seq.typ, seq.identity, seq.options = typ, true, rest
	if loggedEl != nil {
		if tablePersistence == 't' {
			pe := pgerr.New(pgerr.InvalidTableDefinition, "cannot set logged status of a temporary sequence")
			pe.Position = x.position(loggedEl.Loc.Start)
			return nil, pe
		}
		seq.persistence = 'u'
		if loggedEl.Defname == "logged" {
			seq.persistence = 'p'
		}
	}
	return seq, nil
}

// createSerialSequences runs the CREATE SEQUENCE that generateSerialExtraStmts (parse_utilcmd.c:508)
// adds to the statements that come before the CREATE TABLE, for each serial column in the order of the
// columns: AS the type of the column, with the persistence of the table.
func createSerialSequences(ctx context.Context, x *Ctx, rv *nodes.RangeVar, cols []*column) error {
	for _, c := range cols {
		if c.serial == nil {
			continue
		}
		persistence := rv.Relpersistence
		if c.serial.persistence != 0 {
			persistence = c.serial.persistence
		}
		// The type comes first, so that a repeated AS of the user's is the one that the error names.
		as := &nodes.DefElem{Defname: "as", Arg: &nodes.TypeName{TypeOid: nodes.Oid(c.serial.typ), Typemod: -1, Loc: nodes.NoLoc()}, Loc: nodes.NoLoc()}
		options := &nodes.List{Items: []nodes.Node{as}}
		if c.serial.options != nil {
			options.Items = append(options.Items, c.serial.options.Items...)
		}
		err := createSequence(ctx, x, &nodes.CreateSeqStmt{
			Sequence:    &nodes.RangeVar{Schemaname: c.serial.nsp, Relname: c.serial.name, Relpersistence: persistence, Loc: nodes.NoLoc()},
			Options:     options,
			ForIdentity: c.serial.identity,
			Loc:         nodes.NoLoc(),
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// ownSerialSequences runs the ALTER SEQUENCE ... OWNED BY that generateSerialExtraStmts (parse_utilcmd.c:571)
// adds to the statements that come after the CREATE TABLE, one for each serial column.
func ownSerialSequences(ctx context.Context, x *Ctx, rv *nodes.RangeVar, cols []*column) error {
	for _, c := range cols {
		if c.serial == nil {
			continue
		}
		owner := &nodes.List{Items: []nodes.Node{&nodes.String{Str: c.serial.nsp}, &nodes.String{Str: rv.Relname}, &nodes.String{Str: c.name}}}
		err := alterSequence(ctx, x, &nodes.AlterSeqStmt{
			Sequence:    &nodes.RangeVar{Schemaname: c.serial.nsp, Relname: c.serial.name, Loc: nodes.NoLoc()},
			Options:     &nodes.List{Items: []nodes.Node{&nodes.DefElem{Defname: "owned_by", Arg: owner, Loc: nodes.NoLoc()}}},
			ForIdentity: c.serial.identity,
			Loc:         nodes.NoLoc(),
		})
		if err != nil {
			return err
		}
	}
	return nil
}
