package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"unsafe"
)

// PartitionedTable is a pg_partitioned_table row. pqlite writes LIST partitioning by one column and RANGE by plain columns, so
// partexprs is always NULL.
type PartitionedTable struct {
	RelID     uint32
	Strat     byte   // partstrat: 'l' for list, 'r' for range
	NAtts     int16  // partnatts
	DefID     uint32 // partdefid: the default partition, or 0
	Attrs     []int16
	Class     []uint32 // partclass: the opclass of each key column
	Collation []uint32 // partcollation
}

// Clone returns a copy that shares no slice with p.
func (p *PartitionedTable) Clone() *PartitionedTable {
	c := *p
	c.Attrs = slices.Clone(p.Attrs)
	c.Class = slices.Clone(p.Class)
	c.Collation = slices.Clone(p.Collation)
	return &c
}

const (
	partitionedCols = "p.partrelid, p.partstrat, p.partnatts, p.partdefid, p.partattrs, p.partclass, p.partcollation"
	inheritsCols    = "p.inhrelid, p.inhparent, p.inhseqno"
)

var partitionedSpec = spec[PartitionedTable]{"pg_partitioned_table", partitionedCols, scanPartitioned, sizePartitioned}

func scanPartitioned(r []driver.Value) (*PartitionedTable, error) {
	p := &PartitionedTable{RelID: u32(r[0]), Strat: char(r[1]), NAtts: int16(i64(r[2])), DefID: u32(r[3])}
	var err error
	if p.Attrs, err = int2Array(r[4]); err != nil {
		return nil, fmt.Errorf("catalog: pg_partitioned_table %d partattrs: %w", p.RelID, err)
	}
	for i, dst := range []*[]uint32{&p.Class, &p.Collation} {
		if *dst, err = oidArray(r[5+i]); err != nil {
			return nil, fmt.Errorf("catalog: pg_partitioned_table %d: %w", p.RelID, err)
		}
	}
	return p, nil
}

func sizePartitioned(p *PartitionedTable) int {
	if p == nil {
		return 0
	}
	return int(unsafe.Sizeof(*p)) + 2*len(p.Attrs) + 4*len(p.Class) + 4*len(p.Collation)
}

func partitionedArgs(p *PartitionedTable) ([]driver.Value, error) {
	var a arrays
	attrs, class, coll := a.int2vector(p.Attrs), a.oidvector(p.Class), a.oidvector(p.Collation)
	if a.err != nil {
		return nil, a.err
	}
	return []driver.Value{id(p.RelID), chr(p.Strat), int64(p.NAtts), id(p.DefID), attrs, class, coll}, nil
}

// PartitionedTable returns the pg_partitioned_table row of relid, or nil when the relation is not
// partitioned.
func (s *Snapshot) PartitionedTable(ctx context.Context, relid uint32) (*PartitionedTable, error) {
	return loadOne(ctx, s, key{kind: kPartitioned, a: relid}, partitionedSpec, "p.partrelid = ?", int64(relid))
}

// PartitionsOf returns the partitions of the partitioned table relid, ordered by OID.
func (s *Snapshot) PartitionsOf(ctx context.Context, relid uint32) ([]*Class, error) {
	return loadList(ctx, s, key{kind: kPartitionsOf, a: relid}, kClass, classSpec, func(c *Class) uint32 { return c.OID },
		func(c *Class) bool { return c.IsPartition && c.Parent == relid }, s.Class,
		"p.oid IN (SELECT i.inhrelid FROM pg_inherits i WHERE i.inhparent = ?)", int64(relid))
}

// DescendantsOf returns the partitions below the partitioned table relid at any depth, a partitioned one before its own
// partitions.
func (s *Snapshot) DescendantsOf(ctx context.Context, relid uint32) ([]*Class, error) {
	parts, err := s.PartitionsOf(ctx, relid)
	if err != nil {
		return nil, err
	}
	var all []*Class
	for _, p := range parts {
		all = append(all, p)
		if p.Kind == 'p' {
			sub, err := s.DescendantsOf(ctx, p.OID)
			if err != nil {
				return nil, err
			}
			all = append(all, sub...)
		}
	}
	return all, nil
}

// LeavesOf returns the partitions below relid that are not partitioned: the tables that hold the rows.
func (s *Snapshot) LeavesOf(ctx context.Context, relid uint32) ([]*Class, error) {
	all, err := s.DescendantsOf(ctx, relid)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(c *Class) bool { return c.Kind == 'p' }), nil
}

// KeyAttrsBelow returns the attribute numbers of the partition keys of the table relid and of the partitioned tables
// below it: an UPDATE that assigns one of them may move a row to another partition.
func (s *Snapshot) KeyAttrsBelow(ctx context.Context, relid uint32) ([]int16, error) {
	pt, err := s.PartitionedTable(ctx, relid)
	if err != nil || pt == nil {
		return nil, err
	}
	attrs := slices.Clone(pt.Attrs)
	all, err := s.DescendantsOf(ctx, relid)
	if err != nil {
		return nil, err
	}
	for _, c := range all {
		if c.Kind != 'p' {
			continue
		}
		sub, err := s.PartitionedTable(ctx, c.OID)
		if err != nil {
			return nil, err
		}
		if sub != nil {
			attrs = append(attrs, sub.Attrs...)
		}
	}
	return attrs, nil
}

// KeyAttrsAbove returns the attribute numbers of the partition keys of the partitioned tables above the partition cl,
// and of cl itself if it is partitioned: those that decide whether a row belongs to cl.
func (s *Snapshot) KeyAttrsAbove(ctx context.Context, cl *Class) ([]int16, error) {
	var attrs []int16
	for c := cl; c != nil; {
		if c.Kind == 'p' {
			pt, err := s.PartitionedTable(ctx, c.OID)
			if err != nil {
				return nil, err
			}
			if pt != nil {
				attrs = append(attrs, pt.Attrs...)
			}
		}
		if !c.IsPartition {
			break
		}
		var err error
		if c, err = s.Class(ctx, c.Parent); err != nil {
			return nil, err
		}
	}
	return attrs, nil
}

// InsertPartitionedTable adds a pg_partitioned_table row, as StorePartitionKey does (heap.c:3777).
func (t *Tx) InsertPartitionedTable(ctx context.Context, p *PartitionedTable) error {
	args, err := partitionedArgs(p)
	if err != nil {
		return err
	}
	return t.insertRow(ctx, "pg_partitioned_table", partitionedCols, fill{}, args)
}

// UpdatePartDefault sets partdefid of the partitioned table relid: 0 when it has no default partition.
func (t *Tx) UpdatePartDefault(ctx context.Context, relid, defid uint32) error {
	_, err := t.Exec(ctx, `UPDATE "pg_partitioned_table" SET partdefid = ? WHERE partrelid = ?`, id(defid), id(relid))
	return err
}

// DeletePartitionedTable removes the pg_partitioned_table row of relid.
func (t *Tx) DeletePartitionedTable(ctx context.Context, relid uint32) error {
	_, err := t.deleteRows(ctx, "pg_partitioned_table", "partrelid = ?", id(relid))
	return err
}

// InsertInherits adds a pg_inherits row, as StoreCatalogInheritance1 does (tablecmds.c:3560). Write it
// before the pg_class row of relid: the Class that a snapshot returns takes its Parent from it.
func (t *Tx) InsertInherits(ctx context.Context, relid, parent uint32, seqno int32) error {
	return t.insertRow(ctx, "pg_inherits", inheritsCols, fill{", inhdetachpending", ", 0"},
		[]driver.Value{id(relid), id(parent), int64(seqno)})
}

// DeleteInherits removes the pg_inherits row of the child relid.
func (t *Tx) DeleteInherits(ctx context.Context, relid uint32) error {
	_, err := t.deleteRows(ctx, "pg_inherits", "inhrelid = ?", id(relid))
	return err
}
