package pgfunc

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// UpsertState is what INSERT ... ON CONFLICT DO UPDATE knows of the rows it has changed (WP2.6, D5). A row that the
// statement inserted has a rowid above Mark, the greatest rowid of the table when the statement began; Seen holds the
// rowids of the rows that it updated, 24 bytes of the statement's memory each (upsertRowBytes). Hit is the arguments
// of the last call of -45, the rowid and then the values that the replay of a failed statement asks to keep (the old
// key of the row), and nil if the replay has cleared it since.
type UpsertState struct {
	Mark int64
	Seen map[int64]struct{}
	Hit  []pgtypes.Datum
	// Probe is the rowid that the last call of -49 found, 0 if the clause found no existing row since it was cleared.
	Probe int64
}

// upsertRowBytes is what a row of UpsertState.Seen reserves: the key, and the share of the map's bucket.
const upsertRowBytes = 24

// StartUpsert gives the statement a new UpsertState with the mark mark, and gives back the memory of the old one.
func (c *Ctx) StartUpsert(mark int64) {
	if c.Upsert != nil {
		c.Mem.Release(upsertRowBytes * int64(len(c.Upsert.Seen)))
	}
	c.Upsert = &UpsertState{Mark: mark, Seen: map[int64]struct{}{}}
}

// upsertRow is the rowid that the first argument of -44 and -45 is.
func upsertRow(c *Ctx, id int64, args []pgtypes.Datum) (int64, error) {
	if len(args) == 0 {
		return 0, badArgs(id, "a rowid")
	}
	rowid, ok := args[0].(int64)
	if !ok || c.Upsert == nil {
		return 0, pgerr.New(pgerr.InternalError, "helper %d: no upsert in progress or %T is not a rowid", id, args[0])
	}
	return rowid, nil
}

// upsertCheck is HelperUpsertCheck: 0 for the row of an ON CONFLICT DO UPDATE that the statement has not changed, and
// otherwise the error that ExecOnConflictUpdate raises (nodeModifyTable.c:2740, 2787-2817) before it looks at the
// WHERE of the clause.
func upsertCheck(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	rowid, err := upsertRow(c, HelperUpsertCheck, args)
	if err != nil {
		return nil, err
	}
	if len(args) != 1 {
		return nil, badArgs(HelperUpsertCheck, "one argument")
	}
	return int64(0), c.UpsertCheck(rowid)
}

// UpsertCheck is the error of an ON CONFLICT DO UPDATE of the row rowid when the statement has changed it, nil if not.
func (c *Ctx) UpsertCheck(rowid int64) error {
	if _, seen := c.Upsert.Seen[rowid]; seen || rowid > c.Upsert.Mark {
		e := pgerr.New(pgerr.CardinalityViolation, "ON CONFLICT DO UPDATE command cannot affect row a second time")
		e.Hint = "Ensure that no rows proposed for insertion within the same command have duplicate constrained values."
		return e
	}
	return nil
}

// upsertMark is HelperUpsertMark: it records that the statement updates the row, with its arguments as Hit, and returns 1
// so that the update goes on. A statement that updates more rows than its memory holds is 53200.
func upsertMark(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	rowid, err := upsertRow(c, HelperUpsertMark, args)
	if err != nil {
		return nil, err
	}
	if err := c.UpsertSee(rowid); err != nil {
		return nil, err
	}
	c.Upsert.Hit = slices.Clone(args)
	return int64(1), nil
}

// UpsertSee records that the statement updates the row rowid.
func (c *Ctx) UpsertSee(rowid int64) error {
	if err := c.Mem.Reserve(upsertRowBytes); err != nil {
		return err
	}
	c.Upsert.Seen[rowid] = struct{}{}
	return nil
}

// upsertProbe is HelperUpsertProbe: the check of -44, then the rowid is kept for the caller and 0 is given, which keeps
// SQLite from updating the row.
func upsertProbe(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	rowid, err := upsertRow(c, HelperUpsertProbe, args)
	if err != nil {
		return nil, err
	}
	if len(args) != 1 {
		return nil, badArgs(HelperUpsertProbe, "one argument")
	}
	if err := c.UpsertCheck(rowid); err != nil {
		return nil, err
	}
	c.Upsert.Probe = rowid
	return int64(0), nil
}

// upsertMoved is HelperUpsertMoved: the error of ExecCrossPartitionUpdate (nodeModifyTable.c:1971) for an ON CONFLICT DO
// UPDATE that would take the row out of its partition.
func upsertMoved() error {
	e := pgerr.New(pgerr.FeatureNotSupported, "invalid ON UPDATE specification")
	e.Detail = "The result tuple would appear in a different partition than the original tuple."
	return e
}
