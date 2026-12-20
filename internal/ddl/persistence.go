package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// prepChangePersistence is ATPrepChangePersistence (tablecmds.c:19571) for SET LOGGED (toLogged) or SET UNLOGGED of the
// relation rel: a temporary one cannot change, and no foreign key may make a permanent table reference an unlogged one.
// It returns the relpersistence that the relation gets, or 0 if it has it already.
func prepChangePersistence(ctx context.Context, x *Ctx, rel *catalog.Class, toLogged bool) (byte, error) {
	switch {
	case rel.Persistence == 't':
		return 0, pgerr.New(pgerr.InvalidTableDefinition, `cannot change logged status of table "%s" because it is temporary`, rel.Name)
	case rel.Persistence == 'p' && toLogged, rel.Persistence == 'u' && !toLogged:
		return 0, nil
	}
	// The foreign keys of the table to the tables that must be permanent too, or the tables that reference it, which
	// must not be permanent; a key of the table to itself is ignored.
	var cons []*catalog.Constraint
	var err error
	if toLogged {
		cons, err = x.Tx.ConstraintsOf(ctx, rel.OID)
	} else {
		cons, err = x.Tx.AllReferencingFKs(ctx, rel.OID)
	}
	if err != nil {
		return 0, err
	}
	for _, con := range cons {
		if con.Type != 'f' {
			continue
		}
		other := con.RelID
		if toLogged {
			other = con.FRelID
		}
		if other == rel.OID {
			continue
		}
		o, err := x.Tx.Class(ctx, other)
		if err != nil {
			return 0, err
		}
		if o == nil {
			return 0, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", other)
		}
		if toLogged && o.Persistence != 'p' {
			return 0, pgerr.New(pgerr.InvalidTableDefinition, `could not change table "%s" to logged because it references unlogged table "%s"`, rel.Name, o.Name)
		}
		if !toLogged && o.Persistence == 'p' {
			return 0, pgerr.New(pgerr.InvalidTableDefinition, `could not change table "%s" to unlogged because it references logged table "%s"`, rel.Name, o.Name)
		}
	}
	if toLogged {
		return 'p', nil
	}
	return 'u', nil
}

// setPersistence is the change that ATRewriteTables (tablecmds.c:6080) makes of SET LOGGED and SET UNLOGGED: the
// relpersistence of the relation, of its indexes and of the sequences that its columns own. SQLite has no such
// property, so nothing else changes.
func setPersistence(ctx context.Context, x *Ctx, rel *catalog.Class, persistence byte) error {
	ids := []uint32{rel.OID}
	if rel.Kind != 'S' {
		idxs, err := x.Tx.IndexesOf(ctx, rel.OID)
		if err != nil {
			return err
		}
		for _, ix := range idxs {
			ids = append(ids, ix.IndexRelID)
		}
		seqs, err := ownedSequences(ctx, x, rel.OID)
		if err != nil {
			return err
		}
		ids = append(ids, seqs...)
	}
	for _, id := range ids {
		cl, err := x.Tx.Class(ctx, id)
		if err != nil {
			return err
		}
		if cl == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", id)
		}
		upd := *cl
		upd.Persistence = persistence
		if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
			return err
		}
	}
	return nil
}
