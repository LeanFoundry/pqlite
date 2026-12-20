package session

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// enumSource gives the codecs of enum types the labels from the catalog snapshot of the statement that runs: the
// analyzer's, else the transaction's own, which a deferred check at COMMIT reads.
type enumSource struct{ s *Session }

// snapshot is the catalog the labels are read from, and the context of the read.
func (e enumSource) snapshot() (context.Context, *catalog.Snapshot, error) {
	s := e.s
	ctx := s.stmtCtx
	if ctx == nil {
		ctx = context.Background()
	}
	switch {
	case s.analyzer != nil:
		return ctx, s.analyzer.Cat, nil
	case s.ctx != nil:
		return ctx, s.ctx.Snapshot, nil
	}
	return nil, nil, pgerr.New(pgerr.InternalError, "no catalog snapshot to read the labels of an enum type")
}

func (e enumSource) Enum(oid uint32) (*pgtypes.EnumSet, error) {
	ctx, snap, err := e.snapshot()
	if err != nil {
		return nil, err
	}
	return snap.Enum(ctx, oid)
}

func (e enumSource) Codec(oid uint32) (pgtypes.Type, bool, error) {
	ctx, snap, err := e.snapshot()
	if err != nil {
		return nil, false, err
	}
	return snap.ValueCodec(ctx, oid)
}

// TypeName is format_type_be.
func (e enumSource) TypeName(oid uint32) string {
	ctx, snap, err := e.snapshot()
	if err != nil {
		return ""
	}
	if a := e.s.analyzer; a != nil {
		if name, err := a.FormatType(ctx, oid); err == nil {
			return name
		}
	}
	if t, err := snap.Type(ctx, oid); err == nil && t != nil {
		return t.Name
	}
	return ""
}
