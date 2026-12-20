package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"slices"
	"strconv"
	"strings"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// maxName is NAMEDATALEN - 1: the longest name in bytes.
const maxName = 63

// clipName is pg_mbcliplen: s cut to at most n bytes, not inside a UTF-8 character.
func clipName(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// makeObjectName is makeObjectName (indexcmds.c:2539): name1, name2 and label joined by underscores,
// with the longer of the two names shortened first until the whole is at most 63 bytes. An empty name2
// is none, as is an empty label.
func makeObjectName(name1, name2, label string) string {
	overhead := 0
	if name2 != "" {
		overhead++
	}
	if label != "" {
		overhead += len(label) + 1
	}
	avail := maxName - overhead
	n1, n2 := len(name1), len(name2)
	for n1+n2 > avail {
		if n1 > n2 {
			n1--
		} else {
			n2--
		}
	}
	var b strings.Builder
	b.WriteString(clipName(name1, n1))
	if name2 != "" {
		b.WriteString("_" + clipName(name2, n2))
	}
	if label != "" {
		b.WriteString("_" + label)
	}
	return b.String()
}

// constraintNameUsed reports whether pg_constraint has a constraint of that name in namespace nsp.
func constraintNameUsed(ctx context.Context, x *Ctx, name string, nsp uint32) (bool, error) {
	r, err := x.Conn.Query(ctx, `SELECT 1 FROM pg_constraint WHERE conname = ? AND connamespace = ? LIMIT 1`, name, int64(nsp))
	if err != nil {
		return false, err
	}
	defer r.Close()
	if err := r.Next(make([]driver.Value, 1)); err != nil {
		if err == io.EOF {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// chooseConstraintName is ChooseConstraintName (pg_constraint.c:516): makeObjectName(name1, name2,
// label) if no constraint of the namespace nsp and no name of others has it, else the label followed
// by the first number, from 1, that makes the name free.
func chooseConstraintName(ctx context.Context, x *Ctx, name1, name2, label string, nsp uint32, others []string) (string, error) {
	modlabel := label
	for pass := 0; ; {
		name := makeObjectName(name1, name2, modlabel)
		if !slices.Contains(others, name) {
			used, err := constraintNameUsed(ctx, x, name, nsp)
			if err != nil {
				return "", err
			}
			if !used {
				return name, nil
			}
		}
		pass++
		modlabel = label + strconv.Itoa(pass)
	}
}

// makeArrayTypeName is makeArrayTypeName (pg_type.c:846): the name of the array type of the type
// typeName, an underscore in front of it, and a number after it, from 1, that makes the name free if
// it is taken in nsp.
func makeArrayTypeName(ctx context.Context, x *Ctx, typeName string, nsp uint32) (string, error) {
	label := ""
	for pass := 0; ; {
		name := makeObjectName("", typeName, label)
		t, err := x.Tx.TypeByName(ctx, name, nsp)
		if err != nil {
			return "", err
		}
		if t == nil {
			return name, nil
		}
		pass++
		label = strconv.Itoa(pass)
	}
}

// chooseRelationName is ChooseRelationName (indexcmds.c:2627): makeObjectName(name1, name2, label)
// if no relation of the namespace nsp has it, and, for a constraint, no constraint of it, else the
// label followed by the first number, from 1, that makes the name free.
func chooseRelationName(ctx context.Context, x *Ctx, name1, name2, label string, nsp uint32, isconstraint bool) (string, error) {
	modlabel := label
	for pass := 0; ; {
		name := makeObjectName(name1, name2, modlabel)
		c, err := x.Tx.ClassByName(ctx, name, nsp)
		if err != nil {
			return "", err
		}
		if c == nil {
			if !isconstraint {
				return name, nil
			}
			used, err := constraintNameUsed(ctx, x, name, nsp)
			if err != nil {
				return "", err
			}
			if !used {
				return name, nil
			}
		}
		pass++
		modlabel = label + strconv.Itoa(pass)
	}
}

// chooseIndexName is ChooseIndexName (indexcmds.c:2695) without exclusion constraints: the name of
// the index of table tabname, whose columns are named colnames.
func chooseIndexName(ctx context.Context, x *Ctx, tabname string, nsp uint32, colnames []string, primary, isconstraint bool) (string, error) {
	switch {
	case primary:
		return chooseRelationName(ctx, x, tabname, "", "pkey", nsp, true)
	case isconstraint:
		return chooseRelationName(ctx, x, tabname, chooseIndexNameAddition(colnames), "key", nsp, true)
	}
	return chooseRelationName(ctx, x, tabname, chooseIndexNameAddition(colnames), "idx", nsp, false)
}

// chooseIndexNameAddition is ChooseIndexNameAddition (indexcmds.c:2750): the column names joined by
// underscores, until the result has 64 bytes. ChooseForeignKeyConstraintNameAddition is the same.
func chooseIndexNameAddition(colnames []string) string {
	var b strings.Builder
	for _, name := range colnames {
		if b.Len() > 0 {
			b.WriteByte('_')
		}
		b.WriteString(clipName(name, maxName))
		if b.Len() >= maxName+1 {
			break
		}
	}
	return b.String()
}

// chooseIndexColumnNames is ChooseIndexColumnNames (indexcmds.c:2784): the names of the columns of an
// index, a number added to one that an earlier column has.
func chooseIndexColumnNames(elems []*nodes.IndexElem) []string {
	var result []string
	for _, el := range elems {
		orig := el.Indexcolname
		if orig == "" {
			orig = el.Name
		}
		if orig == "" {
			orig = "expr"
		}
		cur := orig
		for i := 1; slices.Contains(result, cur); i++ {
			n := strconv.Itoa(i)
			cur = clipName(orig, maxName-len(n)) + n
		}
		result = append(result, cur)
	}
	return result
}
