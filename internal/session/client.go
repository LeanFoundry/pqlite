package session

import (
	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The catalog functions that clients call: the descriptions, pg_get_serial_sequence and the reg* names. Like
// the sequence functions they read the catalog of the statement that runs.

// pgClassRelationID is the OID of pg_class, the classoid of the descriptions of relations and columns.
const pgClassRelationID = 1259

// inQuery fails if no statement runs, as seqStatement does for the sequence functions.
func (s *Session) inQuery(what string) error {
	if s.analyzer == nil || s.stmtCtx == nil {
		return pgerr.New(pgerr.InternalError, "%s ran outside a query", what)
	}
	return nil
}

// CatalogClass implements pgfunc.SessionInfo with the subselect of obj_description(oid, name) and
// shobj_description (system_functions.sql:298): the OID of the relation called name in pg_catalog, 0 if there
// is none.
func (s *Session) CatalogClass(name string) (uint32, error) {
	if err := s.inQuery("a description function"); err != nil {
		return 0, err
	}
	c, err := s.analyzer.Cat.ClassByName(s.stmtCtx, name, pgoid.PG_CATALOG_NAMESPACE)
	if err != nil || c == nil {
		return 0, err
	}
	return c.OID, nil
}

// Description implements pgfunc.SessionInfo: the pg_description row of the object, a classoid of 0 meaning any
// catalog.
func (s *Session) Description(objoid, classoid uint32, subid int32) (string, bool, error) {
	if err := s.inQuery("a description function"); err != nil {
		return "", false, err
	}
	return s.analyzer.Cat.Description(s.stmtCtx, objoid, classoid, subid)
}

// SharedDescription implements pgfunc.SessionInfo: the pg_shdescription row of the object.
func (s *Session) SharedDescription(objoid, classoid uint32) (string, bool, error) {
	if err := s.inQuery("shobj_description"); err != nil {
		return "", false, err
	}
	return s.analyzer.Cat.SharedDescription(s.stmtCtx, objoid, classoid)
}

// SerialSequence implements pgfunc.SessionInfo with pg_get_serial_sequence (ruleutils.c:2858): the sequence that an
// auto or internal dependency ties to the column, qualified with its schema (generate_qualified_relation_name),
// and false if there is none. The table is a name as textToQualifiedNameList reads it, and the column is the
// name as it is, not folded or unquoted.
func (s *Session) SerialSequence(table, column string) (string, bool, error) {
	if err := s.inQuery("pg_get_serial_sequence"); err != nil {
		return "", false, err
	}
	a, err := s.liveAnalyzer()
	if err != nil {
		return "", false, err
	}
	relid, err := a.TextRegclass(s.stmtCtx, table)
	if err != nil {
		return "", false, err
	}
	cat := s.analyzer.Cat
	attrs, err := cat.Attributes(s.stmtCtx, relid)
	if err != nil {
		return "", false, err
	}
	var attnum int32
	for _, at := range attrs {
		if at.Name == column && !at.IsDropped {
			attnum = int32(at.Num)
			break
		}
	}
	if attnum == 0 {
		names, _ := analyze.SplitIdentifierString(table, '.')
		return "", false, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, column, names[len(names)-1])
	}
	deps, err := cat.Dependents(s.stmtCtx, catalog.ObjectAddress{ClassID: pgClassRelationID, ObjectID: relid, SubID: attnum})
	if err != nil {
		return "", false, err
	}
	for _, d := range deps {
		if d.Obj.ClassID != pgClassRelationID || d.Obj.SubID != 0 || d.Type != catalog.DepAuto && d.Type != catalog.DepInternal {
			continue
		}
		seq, err := cat.Class(s.stmtCtx, d.Obj.ObjectID)
		if err != nil {
			return "", false, err
		}
		if seq == nil || seq.Kind != 'S' {
			continue
		}
		ns, err := cat.Namespace(s.stmtCtx, seq.Namespace)
		if err != nil || ns == nil {
			return "", false, err
		}
		nsp := ns.Name
		if temp, err := s.tempNamespace(s.stmtCtx, cat); err != nil {
			return "", false, err
		} else if temp == ns.OID {
			nsp = "pg_temp" // get_namespace_name_or_temp, lsyscache.c:3550
		}
		return quoteIdentifier(nsp) + "." + quoteIdentifier(seq.Name), true, nil
	}
	return "", false, nil
}

// RegIn implements pgfunc.SessionInfo with the input function of a reg* type for a name, on the catalog and the
// search path that the setting has now: regclassin, regtypein, regprocin, regprocedurein, regnamespacein and
// regrolein (regproc.c). The errors that PostgreSQL reports softly give ok false if soft is set.
func (s *Session) RegIn(typ uint32, text string, soft bool) (uint32, bool, error) {
	if err := s.inQuery("a reg* input function"); err != nil {
		return 0, false, err
	}
	a, err := s.liveAnalyzer()
	if err != nil {
		return 0, false, err
	}
	return a.RegIn(s.stmtCtx, typ, text, soft)
}

// RegOut implements pgfunc.SessionInfo: the name that the output function of the reg* type prints for oid, and
// false where the number is printed (RegName).
func (s *Session) RegOut(typ, oid uint32) (string, bool, error) {
	if err := s.inQuery("a reg* output function"); err != nil {
		return "", false, err
	}
	return s.RegName(s.stmtCtx, typ, oid)
}

// RoleName implements pgfunc.SessionInfo: the rolname of the pg_authid row of oid.
func (s *Session) RoleName(oid uint32) (string, bool, error) {
	if err := s.inQuery("pg_get_userbyid"); err != nil {
		return "", false, err
	}
	return s.analyzer.Cat.RoleName(s.stmtCtx, oid)
}

// ObjectVisible implements pgfunc.SessionInfo with the IsVisible functions of namespace.c, which read the search
// path the setting has now (recomputeNamespacePath).
func (s *Session) ObjectVisible(table string, oid uint32) (bool, bool, error) {
	if err := s.inQuery("a pg_*_is_visible function"); err != nil {
		return false, false, err
	}
	_, path, err := s.livePath(s.stmtCtx, s.analyzer.Cat)
	if err != nil {
		return false, false, err
	}
	return s.analyzer.Cat.IsVisible(s.stmtCtx, path, table, oid)
}
