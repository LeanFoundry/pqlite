package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"unsafe"
)

// Trigger tgtype bitmask constants, matching PostgreSQL's pg_trigger_d.h.
const (
	TriggerTypeRow      int16 = 1 << 0 // 1: FOR EACH ROW (0 = FOR EACH STATEMENT)
	TriggerTypeBefore   int16 = 1 << 1 // 2: BEFORE (0 = AFTER)
	TriggerTypeInsert   int16 = 1 << 2 // 4: INSERT
	TriggerTypeDelete   int16 = 1 << 3 // 8: DELETE
	TriggerTypeUpdate   int16 = 1 << 4 // 16: UPDATE
	TriggerTypeTruncate int16 = 1 << 5 // 32: TRUNCATE
	TriggerTypeInstead  int16 = 1 << 6 // 64: INSTEAD OF
)

// Trigger tgenabled firing-state values, matching PostgreSQL's pg_trigger.h.
const (
	TriggerFiresOrigin  byte = 'O'
	TriggerDisabled     byte = 'D'
	TriggerFiresReplica byte = 'R'
	TriggerFiresAlways  byte = 'A'
)

// Trigger is a pg_trigger row.
type Trigger struct {
	OID          uint32
	RelID        uint32
	ParentID     uint32
	Name         string
	Foid         uint32
	Type         int16
	Enabled      byte
	IsInternal   bool
	ConstrRelID  uint32
	ConstrIndID  uint32
	Constraint   uint32
	Deferrable   bool
	InitDeferred bool
	NArgs        int16
	Attr         []int16 // tgattr int2vector (UPDATE OF column attnums)
	Args         []byte  // tgargs bytea (NUL-terminated argument strings)
	Qual         string  // tgqual pg_node_tree: the WHEN condition as a stored expression, "" for none
}

// Fires says that the trigger fires for a statement of kind op, one of TriggerTypeInsert, TriggerTypeUpdate, TriggerTypeDelete
// and TriggerTypeTruncate, in a session whose session_replication_role is origin: an enabled trigger of the event
// that is not internal (TriggerEnabled, trigger.c:3482; a replica-only trigger does not fire).
func (tr *Trigger) Fires(op int16) bool {
	return tr.Type&op != 0 && !tr.IsInternal && (tr.Enabled == TriggerFiresOrigin || tr.Enabled == TriggerFiresAlways || tr.Enabled == 0)
}

// MovesRow says that the trigger is a BEFORE ROW trigger for UPDATE, whose code may give the row the key of another partition.
func (tr *Trigger) MovesRow() bool {
	return tr.Type&(TriggerTypeRow|TriggerTypeBefore) == TriggerTypeRow|TriggerTypeBefore && tr.Fires(TriggerTypeUpdate)
}

// Clone returns a copy that shares no slice with tr.
func (tr *Trigger) Clone() *Trigger {
	c := *tr
	c.Attr = slices.Clone(tr.Attr)
	c.Args = slices.Clone(tr.Args)
	return &c
}

const triggerCols = "p.oid, p.tgrelid, p.tgparentid, p.tgname, p.tgfoid, p.tgtype, p.tgenabled, p.tgisinternal, p.tgconstrrelid, p.tgconstrindid, p.tgconstraint, p.tgdeferrable, p.tginitdeferred, p.tgnargs, p.tgattr, p.tgargs, p.tgqual"

var triggerSpec = spec[Trigger]{"pg_trigger", triggerCols, scanTrigger, sizeTrigger}

func scanTrigger(r []driver.Value) (*Trigger, error) {
	tr := &Trigger{
		OID:          u32(r[0]),
		RelID:        u32(r[1]),
		ParentID:     u32(r[2]),
		Name:         text(r[3]),
		Foid:         u32(r[4]),
		Type:         int16(i64(r[5])),
		Enabled:      char(r[6]),
		IsInternal:   flag(r[7]),
		ConstrRelID:  u32(r[8]),
		ConstrIndID:  u32(r[9]),
		Constraint:   u32(r[10]),
		Deferrable:   flag(r[11]),
		InitDeferred: flag(r[12]),
		NArgs:        int16(i64(r[13])),
		Qual:         text(r[16]),
	}
	var err error
	if tr.Attr, err = int2Array(r[14]); err != nil {
		return nil, fmt.Errorf("catalog: pg_trigger %d tgattr: %w", tr.OID, err)
	}
	if b, ok := r[15].([]byte); ok && len(b) > 0 {
		tr.Args = slices.Clone(b)
	}
	return tr, nil
}

func sizeTrigger(tr *Trigger) int {
	if tr == nil {
		return 0
	}
	return int(unsafe.Sizeof(*tr)) + len(tr.Name) + 2*len(tr.Attr) + len(tr.Args) + len(tr.Qual)
}

func triggerArgs(tr *Trigger) ([]driver.Value, error) {
	var a arrays
	attr := a.int2vector(tr.Attr)
	if a.err != nil {
		return nil, a.err
	}
	enabled := tr.Enabled
	if enabled == 0 {
		enabled = TriggerFiresOrigin
	}
	tgargs := tr.Args
	if tgargs == nil {
		tgargs = []byte{}
	}
	return []driver.Value{
		id(tr.OID),
		id(tr.RelID),
		id(tr.ParentID),
		tr.Name,
		id(tr.Foid),
		int64(tr.Type),
		chr(enabled),
		bit(tr.IsInternal),
		id(tr.ConstrRelID),
		id(tr.ConstrIndID),
		id(tr.Constraint),
		bit(tr.Deferrable),
		bit(tr.InitDeferred),
		int64(tr.NArgs),
		attr,
		tgargs,
		nonEmpty(tr.Qual),
	}, nil
}

// TriggerByOID returns the pg_trigger row of oid, or nil when there is none.
func (s *Snapshot) TriggerByOID(ctx context.Context, oid uint32) (*Trigger, error) {
	return loadOne(ctx, s, key{kind: kTrigger, a: oid}, triggerSpec, "p.oid = ?", int64(oid))
}

// TriggerByName returns the pg_trigger row of relation relID with name, or nil when there is none.
func (s *Snapshot) TriggerByName(ctx context.Context, relID uint32, name string) (*Trigger, error) {
	return loadByName(ctx, s, key{kind: kTriggerName, a: relID, name: name}, kTrigger, triggerSpec,
		func(tr *Trigger) uint32 { return tr.OID },
		func(tr *Trigger) bool { return tr.RelID == relID && tr.Name == name },
		s.TriggerByOID, "p.tgrelid = ? AND p.tgname = ?", int64(relID), name)
}

// TriggersOf returns the pg_trigger rows of relation relID ordered by tgname.
// The returned slice is a fresh copy; callers must not mutate the elements (use Clone).
func (s *Snapshot) TriggersOf(ctx context.Context, relID uint32) ([]*Trigger, error) {
	return loadRows(ctx, s, key{kind: kTriggersOf, a: relID}, triggerSpec, "p.tgrelid = ?", " ORDER BY p.tgname", int64(relID))
}

// InsertTrigger adds a pg_trigger row.
func (t *Tx) InsertTrigger(ctx context.Context, tr *Trigger) error {
	args, err := triggerArgs(tr)
	if err != nil {
		return err
	}
	return t.insertRow(ctx, "pg_trigger", triggerCols, fill{}, args)
}

// UpdateTrigger rewrites the pg_trigger row of tr.OID. Pass a Clone, never a row returned by a snapshot.
func (t *Tx) UpdateTrigger(ctx context.Context, tr *Trigger) error {
	args, err := triggerArgs(tr)
	if err != nil {
		return err
	}
	return t.updateRow(ctx, "pg_trigger", triggerCols, "oid = ?", args, id(tr.OID))
}

// DeleteTrigger removes the pg_trigger row with oid.
func (t *Tx) DeleteTrigger(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_trigger", "oid = ?", id(oid))
	return err
}

// SetTriggerEnabled updates tgenabled for the pg_trigger row with oid.
func (t *Tx) SetTriggerEnabled(ctx context.Context, oid uint32, enabled byte) error {
	_, err := t.Exec(ctx, `UPDATE "pg_trigger" SET tgenabled = ? WHERE oid = ?`, chr(enabled), id(oid))
	return err
}

// SetRelHasTriggers updates pg_class.relhastriggers for relID.
func (t *Tx) SetRelHasTriggers(ctx context.Context, relID uint32, has bool) error {
	_, err := t.Exec(ctx, `UPDATE "pg_class" SET relhastriggers = ? WHERE oid = ?`, bit(has), id(relID))
	return err
}
