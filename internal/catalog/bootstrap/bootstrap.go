// Package bootstrap holds the initial contents of the system catalogs, generated from PostgreSQL
// 18.7's pg_*.h and *.dat files by cmd/gencatalog. Only initdb reads it.
//
// The blob catalog.bin.gz is a gzip stream (no timestamp or name in its header) of this layout.
// Integers are unsigned varints (encoding/binary), a string is a varint length and that many bytes.
//
//	blob     = "PQBK" version(1 byte, 2) count catalog*
//	catalog  = name oid rowtypeoid flags(1 byte: 1 shared, 2 bootstrap) ncols column* nindexes index* nrows row*
//	column   = name type flags(1 byte: 1 not null, 2 has default, 4 default is NULL) [default]
//	index    = name oid flags(1 byte: 1 unique, 2 primary key) method nkeys (column opclass)*
//	row      = value{ncols}
//	value    = 0 for NULL, else len+1 followed by len bytes of text
//
// A column's default is present only when flags has 2 set and 4 clear. A catalog without a .dat
// file has nrows = 0. Catalogs are in name order, rows in .dat order with generated rows after
// them (array types after the pg_type.dat rows, then the row type and array type of every catalog
// that pg_type.dat has no row for, in the order of meson.build's catalog_headers).
//
// Values are in PostgreSQL text form, as genbki.pl would pass them to the bootstrap parser, with
// two differences: every BKI_LOOKUP reference is an OID in decimal (a '-' or 0 in a
// BKI_LOOKUP_OPT column is "0"), and a NULL (_null_) is distinct from the empty string. Column
// types are the SQL names (oid, int2, name, text, _oid for arrays, ...). Defaults are resolved the
// same way as values.
//
// initdb must still do what PostgreSQL's bootstrap and initdb do with these values:
//   - Build pg_attribute rows for every catalog from Catalog.Columns and the pg_type rows. The
//     blob has none: genbki.pl writes them only for pg_proc, pg_type, pg_attribute and pg_class.
//   - Replace the substitution tokens initdb replaces: NAMEDATALEN, FLOAT8PASSBYVAL,
//     SIZEOF_POINTER, ALIGNOF_POINTER, POSTGRES, ENCODING, LC_COLLATE, LC_CTYPE, DATLOCALE,
//     ICU_RULES and LOCALE_PROVIDER.
//   - Create toast tables: the DECLARE_TOAST lines are not in the blob.
//
// Each reads the blob in a stream: it holds one row and the 32 KB deflate window, never the
// decompressed catalogs.
package bootstrap

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

//go:generate go run pqlite/cmd/gencatalog -root ../../..

// Value is one column value.
type Value struct {
	Text string
	Null bool
}

// Column describes one column of a catalog, as declared in its pg_*.h file.
type Column struct {
	Name    string
	Type    string
	NotNull bool
	Default *Value // nil when the header gives no BKI_DEFAULT
}

// Catalog describes one catalog, as declared by its CATALOG() line.
type Catalog struct {
	Name       string
	OID        uint32
	RowTypeOID uint32 // 0 when the catalog has no BKI_ROWTYPE_OID
	Shared     bool   // BKI_SHARED_RELATION
	Bootstrap  bool   // BKI_BOOTSTRAP
	Columns    []Column
	Indexes    []Index
}

// Index is a DECLARE_INDEX, DECLARE_UNIQUE_INDEX or DECLARE_UNIQUE_INDEX_PKEY declaration.
type Index struct {
	Name    string
	OID     uint32
	Unique  bool
	Primary bool // DECLARE_UNIQUE_INDEX_PKEY
	Method  string
	Keys    []IndexKey
}

// IndexKey is one key of an index: a column and the name of its operator class.
type IndexKey struct {
	Column, OpClass string
}

// Each reads the embedded blob. It calls catalog once for every catalog, in blob order, and then
// row for every row of that catalog, in order. The row slice is reused between calls: copy it
// to keep it. An error from either function stops the walk and is returned.
func Each(catalog func(*Catalog) error, row func([]Value) error) error {
	return Read(bytes.NewReader(blob), catalog, row)
}

// Read is Each on any blob stream.
func Read(r io.Reader, catalog func(*Catalog) error, row func([]Value) error) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	d := decoder{r: bufio.NewReader(zr)}
	if err := d.walk(catalog, row); err != nil {
		return err
	}
	// Reading to the end makes gzip check the checksum.
	if _, err := d.r.ReadByte(); err == nil {
		return errors.New("bootstrap: trailing data")
	} else if err != io.EOF {
		return fmt.Errorf("bootstrap: %w", err)
	}
	return nil
}

const maxString = 1 << 20

type decoder struct {
	r   *bufio.Reader
	buf []byte
}

func (d *decoder) uvarint() (uint64, error) {
	n, err := binary.ReadUvarint(d.r)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return 0, fmt.Errorf("bootstrap: %w", err)
	}
	return n, nil
}

func (d *decoder) bytes(n uint64) (string, error) {
	if n > maxString {
		return "", fmt.Errorf("bootstrap: string of %d bytes", n)
	}
	if uint64(cap(d.buf)) < n {
		d.buf = make([]byte, n)
	}
	b := d.buf[:n]
	if _, err := io.ReadFull(d.r, b); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return "", fmt.Errorf("bootstrap: %w", err)
	}
	return string(b), nil
}

func (d *decoder) str() (string, error) {
	n, err := d.uvarint()
	if err != nil {
		return "", err
	}
	return d.bytes(n)
}

func (d *decoder) byte() (byte, error) {
	b, err := d.r.ReadByte()
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return 0, fmt.Errorf("bootstrap: %w", err)
	}
	return b, nil
}

func (d *decoder) walk(catalog func(*Catalog) error, row func([]Value) error) error {
	magic := make([]byte, 5)
	if _, err := io.ReadFull(d.r, magic); err != nil || string(magic) != "PQBK\x02" {
		return fmt.Errorf("bootstrap: not a catalog blob")
	}
	ncat, err := d.uvarint()
	if err != nil {
		return err
	}
	for ; ncat > 0; ncat-- {
		c, err := d.catalog()
		if err != nil {
			return err
		}
		if err := catalog(c); err != nil {
			return err
		}
		nrows, err := d.uvarint()
		if err != nil {
			return err
		}
		vals := make([]Value, len(c.Columns))
		for ; nrows > 0; nrows-- {
			for i := range vals {
				n, err := d.uvarint()
				if err != nil {
					return err
				}
				if n == 0 {
					vals[i] = Value{Null: true}
					continue
				}
				s, err := d.bytes(n - 1)
				if err != nil {
					return err
				}
				vals[i] = Value{Text: s}
			}
			if err := row(vals); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *decoder) catalog() (*Catalog, error) {
	var c Catalog
	var err error
	if c.Name, err = d.str(); err != nil {
		return nil, err
	}
	oid, err := d.uvarint()
	if err != nil {
		return nil, err
	}
	rowtype, err := d.uvarint()
	if err != nil {
		return nil, err
	}
	flags, err := d.byte()
	if err != nil {
		return nil, err
	}
	c.OID, c.RowTypeOID, c.Shared, c.Bootstrap = uint32(oid), uint32(rowtype), flags&1 != 0, flags&2 != 0
	ncols, err := d.uvarint()
	if err != nil {
		return nil, err
	}
	if ncols > 1000 {
		return nil, fmt.Errorf("bootstrap: %s has %d columns", c.Name, ncols)
	}
	c.Columns = make([]Column, ncols)
	for i := range c.Columns {
		col := &c.Columns[i]
		if col.Name, err = d.str(); err != nil {
			return nil, err
		}
		if col.Type, err = d.str(); err != nil {
			return nil, err
		}
		f, err := d.byte()
		if err != nil {
			return nil, err
		}
		col.NotNull = f&1 != 0
		switch {
		case f&4 != 0:
			col.Default = &Value{Null: true}
		case f&2 != 0:
			s, err := d.str()
			if err != nil {
				return nil, err
			}
			col.Default = &Value{Text: s}
		}
	}
	nidx, err := d.uvarint()
	if err != nil {
		return nil, err
	}
	if nidx > 1000 {
		return nil, fmt.Errorf("bootstrap: %s has %d indexes", c.Name, nidx)
	}
	c.Indexes = make([]Index, nidx)
	for i := range c.Indexes {
		if err := d.index(&c.Indexes[i]); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

func (d *decoder) index(ix *Index) error {
	var err error
	if ix.Name, err = d.str(); err != nil {
		return err
	}
	oid, err := d.uvarint()
	if err != nil {
		return err
	}
	f, err := d.byte()
	if err != nil {
		return err
	}
	ix.OID, ix.Unique, ix.Primary = uint32(oid), f&1 != 0, f&2 != 0
	if ix.Method, err = d.str(); err != nil {
		return err
	}
	nkeys, err := d.uvarint()
	if err != nil {
		return err
	}
	if nkeys > 32 {
		return fmt.Errorf("bootstrap: index %s has %d keys", ix.Name, nkeys)
	}
	ix.Keys = make([]IndexKey, nkeys)
	for i := range ix.Keys {
		if ix.Keys[i].Column, err = d.str(); err != nil {
			return err
		}
		if ix.Keys[i].OpClass, err = d.str(); err != nil {
			return err
		}
	}
	return nil
}
