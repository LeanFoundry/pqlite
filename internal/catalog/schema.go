package catalog

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog/bootstrap"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// fallbackStorage is the declared storage of a column whose type has no codec in internal/pgtypes,
// by type name. A column of one of these types holds NULL until a later package gives its type a codec.
func fallbackStorage(typname string) (string, bool) {
	switch typname {
	case "pg_lsn":
		return "INTEGER", true
	case "_aclitem", "anyarray", "_pg_statistic", "pg_ndistinct", "pg_dependencies", "pg_mcv_list":
		return "BLOB", true
	}
	return "", false
}

// typeInfo is what initdb keeps of a pg_type row, in text form after token substitution.
type typeInfo struct {
	oid                                             uint32
	len, byval, align, storage, category, collation string
}

// blobInfo is the first pass over the bootstrap blob: every catalog, and the types by name and OID.
type blobInfo struct {
	cats  []*bootstrap.Catalog
	types map[string]typeInfo // by typname
	byOID map[uint32]typeInfo
}

// loadBlob reads the catalogs and the pg_type rows of the blob. It keeps no other row.
func loadBlob(superuser string) (*blobInfo, error) {
	b := &blobInfo{types: map[string]typeInfo{}, byOID: map[uint32]typeInfo{}}
	var cur *bootstrap.Catalog
	var idx map[string]int
	err := bootstrap.Each(func(c *bootstrap.Catalog) error {
		cur = c
		b.cats = append(b.cats, c)
		if c.Name == "pg_type" {
			idx = map[string]int{}
			for i, col := range c.Columns {
				idx[col.Name] = i
			}
		}
		return nil
	}, func(row []bootstrap.Value) error {
		if cur.Name != "pg_type" {
			return nil
		}
		text := func(name string) string {
			s, _ := substitute(row[idx[name]].Text, superuser)
			return s
		}
		oid, err := strconv.ParseUint(row[idx["oid"]].Text, 10, 32)
		if err != nil {
			return fmt.Errorf("pg_type oid: %w", err)
		}
		ti := typeInfo{oid: uint32(oid)}
		ti.len, ti.byval, ti.align, ti.storage = text("typlen"), text("typbyval"), text("typalign"), text("typstorage")
		ti.category, ti.collation = text("typcategory"), text("typcollation")
		b.types[text("typname")] = ti
		b.byOID[ti.oid] = ti
		return nil
	})
	return b, err
}

// substitute replaces a substitution token of initdb by its value; the second result is true for
// a token whose value is NULL. Only a whole value is a token.
func substitute(s, superuser string) (string, bool) {
	switch s {
	case "NAMEDATALEN":
		return "64", false
	case "SIZEOF_POINTER":
		return "8", false
	case "ALIGNOF_POINTER":
		return "d", false
	case "FLOAT8PASSBYVAL":
		return "true", false
	case "POSTGRES":
		return superuser, false
	case "ENCODING":
		return "6", false // UTF8
	case "LC_COLLATE", "LC_CTYPE":
		return "C", false
	case "LOCALE_PROVIDER":
		return "c", false
	case "DATLOCALE", "ICU_RULES":
		return "", true
	}
	return s, false
}

// column is a column of a catalog table: its codec, or nil for a type that has none.
type column struct {
	name string
	typ  pgtypes.Type
}

// quote makes a SQLite identifier of a catalog, column or index name, doubling a double quote in it.
func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// createTable returns the CREATE TABLE statement of a catalog and its columns.
func (b *blobInfo) createTable(c *bootstrap.Catalog) (string, []column, error) {
	var sb strings.Builder
	sb.WriteString("CREATE TABLE " + quote(c.Name) + " (")
	cols := make([]column, len(c.Columns))
	for i, col := range c.Columns {
		ti, ok := b.types[col.Type]
		if !ok {
			return "", nil, fmt.Errorf("%s.%s: no pg_type row for %s", c.Name, col.Name, col.Type)
		}
		storage := ""
		if typ, ok := pgtypes.Lookup(ti.oid); ok {
			cols[i] = column{col.Name, typ}
			storage = typ.Storage()
		} else if storage, ok = fallbackStorage(col.Type); !ok {
			return "", nil, fmt.Errorf("%s.%s: type %s has no codec and no fallback storage", c.Name, col.Name, col.Type)
		} else {
			cols[i] = column{name: col.Name}
		}
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(quote(col.Name))
		if storage != "" {
			sb.WriteString(" " + storage)
		}
		if col.NotNull {
			sb.WriteString(" NOT NULL")
		}
	}
	sb.WriteString(")")
	return sb.String(), cols, nil
}

// createIndex returns the CREATE INDEX statement of a declared index.
func createIndex(table string, ix *bootstrap.Index) string {
	keys := make([]string, len(ix.Keys))
	for i, k := range ix.Keys {
		keys[i] = quote(k.Column)
	}
	unique := ""
	if ix.Unique {
		unique = "UNIQUE "
	}
	return fmt.Sprintf("CREATE %sINDEX i%d ON %s (%s)", unique, ix.OID, quote(table), strings.Join(keys, ", "))
}
