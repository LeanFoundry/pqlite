package catalog

import (
	"context"
	"database/sql/driver"
	"io"
)

// pg_attribute.attstattarget and attoptions are not fields of Attribute: nothing reads them but the
// catalog views, so ALTER TABLE ... ALTER COLUMN writes them here, as a row of its own.

// SetAttStatTarget sets attstattarget of the column num of relation relid; nil is NULL, the default
// target (ATExecSetStatistics, tablecmds.c:9505).
func (t *Tx) SetAttStatTarget(ctx context.Context, relid uint32, num int16, target *int32) error {
	var v driver.Value
	if target != nil {
		v = int64(*target)
	}
	_, err := t.Exec(ctx, `UPDATE pg_attribute SET attstattarget = ? WHERE attrelid = ? AND attnum = ?`, v, id(relid), int64(num))
	return err
}

// AttOptions returns attoptions of the column num of relation relid, each "name=value"; nil is NULL.
func (t *Tx) AttOptions(ctx context.Context, relid uint32, num int16) ([]string, error) {
	r, err := t.conn.Query(ctx, `SELECT attoptions FROM pg_attribute WHERE attrelid = ? AND attnum = ?`, id(relid), int64(num))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil {
		if err == io.EOF {
			return nil, nil
		}
		return nil, err
	}
	a, err := decodeArray(dest[0])
	if err != nil || a == nil {
		return nil, err
	}
	out := make([]string, len(a.Elems))
	for i, e := range a.Elems {
		out[i] = text(e)
	}
	return out, nil
}

// SetAttOptions sets attoptions of the column num of relation relid; none is NULL.
func (t *Tx) SetAttOptions(ctx context.Context, relid uint32, num int16, opts []string) error {
	v, err := textArray(opts)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `UPDATE pg_attribute SET attoptions = ? WHERE attrelid = ? AND attnum = ?`, v, id(relid), int64(num))
	return err
}
