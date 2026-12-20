package catalog

import (
	"database/sql/driver"
	"fmt"
	"slices"
	"strconv"
	"unsafe"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The row types are immutable once loaded: a caller shares the pointer the cache holds and never
// changes it, not even to pass it to an Update writer: it changes a copy (Clone for a row with slices,
// a struct copy for the others) and passes that. A field is named after its column without the catalog prefix.

// Type is a pg_type row.
type Type struct {
	OID                          uint32
	Name                         string
	Namespace, Owner             uint32
	Len                          int16
	ByVal                        bool
	Typtype, Category            byte
	IsPreferred, IsDefined       bool
	Delim                        byte
	Relid, Subscript, Elem       uint32
	Array, Input, Output         uint32
	Receive, Send, ModIn, ModOut uint32
	Align, Storage               byte
	NotNull                      bool
	BaseType                     uint32
	TypMod, NDims                int32
	Collation                    uint32
	Analyze                      uint32
	Default, DefaultBin          string // typdefault and typdefaultbin of a domain; empty is NULL
}

// Proc is a pg_proc row.
type Proc struct {
	OID                                       uint32
	Name                                      string
	Namespace, Owner, Lang, Variadic, Support uint32
	Kind                                      byte
	SecDef, LeakProof, Strict, RetSet         bool
	Volatile, Parallel                        byte
	NArgs, NArgDefaults                       int16
	RetType                                   uint32
	ArgTypes, AllArgTypes                     []uint32
	ArgModes                                  []byte
	ArgNames                                  []string
	Src, Probin                               string
	ArgDefaults                               string   // proargdefaults, the stored text of the default expressions
	Config                                    []string // proconfig, each "name=value"; nil is NULL
	Cost, Rows                                float64  // procost and prorows, which InsertProc and UpdateProc write and a snapshot leaves zero
}

// Operator is a pg_operator row.
type Operator struct {
	OID                                                uint32
	Name                                               string
	Namespace                                          uint32
	Kind                                               byte
	CanMerge, CanHash                                  bool
	Left, Right, Result, Com, Negate, Code, Rest, Join uint32
}

// Cast is a pg_cast row.
type Cast struct {
	OID, Source, Target, Func uint32
	Context, Method           byte
}

// Namespace is a pg_namespace row.
type Namespace struct {
	OID   uint32
	Name  string
	Owner uint32
}

// Class is a pg_class row.
type Class struct {
	OID                                uint32
	Name                               string
	Namespace, Type, OfType, Owner, AM uint32
	Kind, Persistence                  byte
	NAtts                              int16
	IsShared, HasIndex                 bool
	Checks                             int16
	HasRules                           bool
	HasTriggers                        bool
	Tablespace                         uint32
	ReplIdent                          byte     // relreplident; 0 is written as 'n'
	FileNode                           uint32   // relfilenode
	Options                            []string // reloptions, each "name=value"; nil is NULL
	IsPartition, HasSubclass           bool     // relispartition, relhassubclass
	PartBound                          string   // relpartbound, a stored node; "" is NULL
	Parent                             uint32   // the inhparent of a partition: read from pg_inherits, never written
	Root                               uint32   // the top of the pg_inherits chain above the relation, 0 if it has no parent (TreeRoot): read, never written
}

// TreeRoot is the OID of the root of the partition tree that c is a member of: c itself unless it is a partition.
func (c *Class) TreeRoot() uint32 {
	if c.Root != 0 {
		return c.Root
	}
	return c.OID
}

// Attribute is a pg_attribute row.
type Attribute struct {
	RelID                       uint32
	Name                        string
	TypeID                      uint32
	Len, Num                    int16
	TypMod, NDims               int32
	ByVal                       bool
	Align, Storage              byte
	NotNull, HasDef, HasMissing bool
	Identity, Generated         byte
	IsDropped, IsLocal          bool
	InhCount                    int16
	Collation                   uint32
}

// AttrDef is a pg_attrdef row.
type AttrDef struct {
	OID, RelID uint32
	Num        int16
	Bin        string
}

// Constraint is a pg_constraint row. A column that is NULL in the row is a nil slice or an empty string.
type Constraint struct {
	OID                                       uint32
	Name                                      string
	Namespace                                 uint32
	Type                                      byte
	Deferrable, Deferred, Enforced, Validated bool
	RelID, TypID, IndID, ParentID, FRelID     uint32
	UpdType, DelType, MatchType               byte
	IsLocal                                   bool
	InhCount                                  int16
	NoInherit, Period                         bool
	Key, FKey, DelSetCols                     []int16
	PFEqOp, PPEqOp, FFEqOp, ExclOp            []uint32
	Bin                                       string
}

// Clone returns a copy that shares no slice with c.
func (c *Constraint) Clone() *Constraint {
	x := *c
	x.Key, x.FKey, x.DelSetCols = slices.Clone(c.Key), slices.Clone(c.FKey), slices.Clone(c.DelSetCols)
	x.PFEqOp, x.PPEqOp, x.FFEqOp, x.ExclOp = slices.Clone(c.PFEqOp), slices.Clone(c.PPEqOp), slices.Clone(c.FFEqOp), slices.Clone(c.ExclOp)
	return &x
}

// Index is a pg_index row.
type Index struct {
	IndexRelID, RelID                                                  uint32
	NAtts, NKeyAtts                                                    int16
	Unique, NullsNotDistinct, Primary, Exclusion, Immediate, Clustered bool
	Valid, CheckXmin, Ready, Live, ReplIdent                           bool
	Key, Option                                                        []int16
	Collation, Class                                                   []uint32
	Exprs, Pred                                                        string
}

// Clone returns a copy that shares no slice with x.
func (x *Index) Clone() *Index {
	y := *x
	y.Key, y.Option = slices.Clone(x.Key), slices.Clone(x.Option)
	y.Collation, y.Class = slices.Clone(x.Collation), slices.Clone(x.Class)
	return &y
}

// Sequence is a pg_sequence row.
type Sequence struct {
	RelID, TypID                      uint32
	Start, Increment, Max, Min, Cache int64
	Cycle                             bool
}

// Rewrite is a pg_rewrite row.
type Rewrite struct {
	OID          uint32
	Name         string
	Class        uint32
	Type         byte
	Enabled      byte
	IsInstead    bool
	Qual, Action string
}

// Tablespace is a pg_tablespace row.
type Tablespace struct {
	OID     uint32
	Name    string
	Owner   uint32
	Options []string // spcoptions as "name=value", nil for NULL
}

// Role is a pg_authid row.
type Role struct {
	OID                                                                    uint32
	Name                                                                   string
	Super, Inherit, CreateRole, CreateDB, CanLogin, Replication, BypassRLS bool
	ConnLimit                                                              int32
	Password                                                               *string      // rolpassword, nil for NULL
	ValidUntil                                                             driver.Value // rolvaliduntil in its stored form, nil for NULL
}

// AuthMember is a pg_auth_members row: Member was granted the role RoleID by Grantor.
type AuthMember struct {
	OID                       uint32
	RoleID, Member, Grantor   uint32
	Admin, Inherit, SetOption bool
}

// Depend is a pg_depend row: Obj depends on Ref.
type Depend struct {
	Obj, Ref ObjectAddress
	Type     DepType
}

// classRootCol is the top of the pg_inherits chain above a pg_class row, NULL for a row without a parent.
const classRootCol = "(WITH RECURSIVE a(o, d) AS (SELECT p.oid, 0 UNION ALL SELECT i.inhparent, a.d + 1 FROM pg_inherits i JOIN a ON i.inhrelid = a.o) SELECT o FROM a WHERE d > 0 ORDER BY d DESC LIMIT 1)"

// The column lists of the loaders, in the order of the scan functions below.
const (
	typeCols  = "p.oid, p.typname, p.typnamespace, p.typowner, p.typlen, p.typbyval, p.typtype, p.typcategory, p.typispreferred, p.typisdefined, p.typdelim, p.typrelid, p.typsubscript, p.typelem, p.typarray, p.typinput, p.typoutput, p.typreceive, p.typsend, p.typmodin, p.typmodout, p.typalign, p.typstorage, p.typnotnull, p.typbasetype, p.typtypmod, p.typndims, p.typcollation, p.typanalyze, p.typdefault, p.typdefaultbin"
	procCols  = "p.oid, p.proname, p.pronamespace, p.proowner, p.prolang, p.provariadic, p.prosupport, p.prokind, p.prosecdef, p.proleakproof, p.proisstrict, p.proretset, p.provolatile, p.proparallel, p.pronargs, p.pronargdefaults, p.prorettype, p.proargtypes, p.proallargtypes, p.proargmodes, p.proargnames, p.prosrc, p.probin, p.proargdefaults, p.proconfig"
	operCols  = "p.oid, p.oprname, p.oprnamespace, p.oprkind, p.oprcanmerge, p.oprcanhash, p.oprleft, p.oprright, p.oprresult, p.oprcom, p.oprnegate, p.oprcode, p.oprrest, p.oprjoin"
	castCols  = "p.oid, p.castsource, p.casttarget, p.castfunc, p.castcontext, p.castmethod"
	nspCols   = "p.oid, p.nspname, p.nspowner"
	classCols = "p.oid, p.relname, p.relnamespace, p.reltype, p.reloftype, p.relowner, p.relam, p.relkind, p.relpersistence, p.relnatts, p.relisshared, p.relhasindex, p.relchecks, p.relhasrules, p.reltablespace, p.relfilenode, p.relreplident, p.reloptions, p.relhastriggers, p.relhassubclass, p.relispartition, p.relpartbound"
	// classReadCols is classCols, the parent of a partition and the root of its tree, which pg_class does not hold.
	classReadCols = classCols + ", (SELECT i.inhparent FROM pg_inherits i WHERE i.inhrelid = p.oid), " + classRootCol
	attCols       = "p.attrelid, p.attname, p.atttypid, p.attlen, p.attnum, p.atttypmod, p.attndims, p.attbyval, p.attalign, p.attstorage, p.attnotnull, p.atthasdef, p.atthasmissing, p.attidentity, p.attgenerated, p.attisdropped, p.attislocal, p.attinhcount, p.attcollation"
)

const (
	attrDefCols    = "p.oid, p.adrelid, p.adnum, p.adbin"
	constraintCols = "p.oid, p.conname, p.connamespace, p.contype, p.condeferrable, p.condeferred, p.conenforced, p.convalidated, p.conrelid, p.contypid, p.conindid, p.conparentid, p.confrelid, p.confupdtype, p.confdeltype, p.confmatchtype, p.conislocal, p.coninhcount, p.connoinherit, p.conperiod, p.conkey, p.confkey, p.confdelsetcols, p.conpfeqop, p.conppeqop, p.conffeqop, p.conexclop, p.conbin"
	indexCols      = "p.indexrelid, p.indrelid, p.indnatts, p.indnkeyatts, p.indisunique, p.indnullsnotdistinct, p.indisprimary, p.indisexclusion, p.indimmediate, p.indisclustered, p.indisvalid, p.indcheckxmin, p.indisready, p.indislive, p.indisreplident, p.indkey, p.indoption, p.indcollation, p.indclass, p.indexprs, p.indpred"
	sequenceCols   = "p.seqrelid, p.seqtypid, p.seqstart, p.seqincrement, p.seqmax, p.seqmin, p.seqcache, p.seqcycle"
	rewriteCols    = "p.oid, p.rulename, p.ev_class, p.ev_type, p.ev_enabled, p.is_instead, p.ev_qual, p.ev_action"
	tablespaceCols = "p.oid, p.spcname, p.spcowner, p.spcoptions"
	roleCols       = "p.oid, p.rolname, p.rolsuper, p.rolinherit, p.rolcreaterole, p.rolcreatedb, p.rolcanlogin, p.rolreplication, p.rolbypassrls, p.rolconnlimit, p.rolpassword, p.rolvaliduntil"
	authMemberCols = "p.oid, p.roleid, p.member, p.grantor, p.admin_option, p.inherit_option, p.set_option"
	dependCols     = "p.classid, p.objid, p.objsubid, p.refclassid, p.refobjid, p.refobjsubid, p.deptype"
)

func i64(v driver.Value) int64   { n, _ := v.(int64); return n }
func u32(v driver.Value) uint32  { return uint32(i64(v)) }
func flag(v driver.Value) bool   { return i64(v) != 0 }
func text(v driver.Value) string { s, _ := v.(string); return s }

// char is a "char" column: its one byte, or 0 for the empty value.
func char(v driver.Value) byte {
	if s := text(v); s != "" {
		return s[0]
	}
	return 0
}

// decodeArray decodes an array column; nil for NULL.
func decodeArray(v driver.Value) (*pgtypes.Array, error) {
	b, ok := v.([]byte)
	if !ok {
		return nil, nil
	}
	return pgtypes.DecodeArray(b)
}

func oidArray(v driver.Value) ([]uint32, error) {
	a, err := decodeArray(v)
	if err != nil || a == nil {
		return nil, err
	}
	out := make([]uint32, len(a.Elems))
	for i, e := range a.Elems {
		out[i] = u32(e)
	}
	return out, nil
}

func scanType(r []driver.Value) (*Type, error) {
	return &Type{OID: u32(r[0]), Name: text(r[1]), Namespace: u32(r[2]), Owner: u32(r[3]), Len: int16(i64(r[4])),
		ByVal: flag(r[5]), Typtype: char(r[6]), Category: char(r[7]), IsPreferred: flag(r[8]), IsDefined: flag(r[9]),
		Delim: char(r[10]), Relid: u32(r[11]), Subscript: u32(r[12]), Elem: u32(r[13]), Array: u32(r[14]),
		Input: u32(r[15]), Output: u32(r[16]), Receive: u32(r[17]), Send: u32(r[18]), ModIn: u32(r[19]),
		ModOut: u32(r[20]), Align: char(r[21]), Storage: char(r[22]), NotNull: flag(r[23]), BaseType: u32(r[24]),
		TypMod: int32(i64(r[25])), NDims: int32(i64(r[26])), Collation: u32(r[27]), Analyze: u32(r[28]), Default: text(r[29]), DefaultBin: text(r[30])}, nil
}

func scanProc(r []driver.Value) (*Proc, error) {
	p := &Proc{OID: u32(r[0]), Name: text(r[1]), Namespace: u32(r[2]), Owner: u32(r[3]), Lang: u32(r[4]),
		Variadic: u32(r[5]), Support: u32(r[6]), Kind: char(r[7]), SecDef: flag(r[8]), LeakProof: flag(r[9]),
		Strict: flag(r[10]), RetSet: flag(r[11]), Volatile: char(r[12]), Parallel: char(r[13]),
		NArgs: int16(i64(r[14])), NArgDefaults: int16(i64(r[15])), RetType: u32(r[16]), Src: text(r[21]), Probin: text(r[22]), ArgDefaults: text(r[23])}
	var err error
	if p.ArgTypes, err = oidArray(r[17]); err != nil {
		return nil, fmt.Errorf("catalog: pg_proc %d proargtypes: %w", p.OID, err)
	}
	if p.AllArgTypes, err = oidArray(r[18]); err != nil {
		return nil, fmt.Errorf("catalog: pg_proc %d proallargtypes: %w", p.OID, err)
	}
	modes, err := decodeArray(r[19])
	if err != nil {
		return nil, fmt.Errorf("catalog: pg_proc %d proargmodes: %w", p.OID, err)
	}
	if modes != nil {
		p.ArgModes = make([]byte, len(modes.Elems))
		for i, e := range modes.Elems {
			p.ArgModes[i] = char(e)
		}
	}
	names, err := decodeArray(r[20])
	if err != nil {
		return nil, fmt.Errorf("catalog: pg_proc %d proargnames: %w", p.OID, err)
	}
	if names != nil {
		p.ArgNames = make([]string, len(names.Elems))
		for i, e := range names.Elems {
			p.ArgNames[i] = text(e)
		}
	}
	cfg, err := decodeArray(r[24])
	if err != nil {
		return nil, fmt.Errorf("catalog: pg_proc %d proconfig: %w", p.OID, err)
	}
	if cfg != nil {
		p.Config = make([]string, len(cfg.Elems))
		for i, e := range cfg.Elems {
			p.Config[i] = text(e)
		}
	}
	return p, nil
}

func scanOperator(r []driver.Value) (*Operator, error) {
	return &Operator{OID: u32(r[0]), Name: text(r[1]), Namespace: u32(r[2]), Kind: char(r[3]), CanMerge: flag(r[4]),
		CanHash: flag(r[5]), Left: u32(r[6]), Right: u32(r[7]), Result: u32(r[8]), Com: u32(r[9]), Negate: u32(r[10]),
		Code: u32(r[11]), Rest: u32(r[12]), Join: u32(r[13])}, nil
}

func scanCast(r []driver.Value) (*Cast, error) {
	return &Cast{OID: u32(r[0]), Source: u32(r[1]), Target: u32(r[2]), Func: u32(r[3]), Context: char(r[4]), Method: char(r[5])}, nil
}

func scanNamespace(r []driver.Value) (*Namespace, error) {
	return &Namespace{OID: u32(r[0]), Name: text(r[1]), Owner: u32(r[2])}, nil
}

func scanClass(r []driver.Value) (*Class, error) {
	opts, err := decodeArray(r[17])
	if err != nil {
		return nil, err
	}
	c := &Class{OID: u32(r[0]), Name: text(r[1]), Namespace: u32(r[2]), Type: u32(r[3]), OfType: u32(r[4]),
		Owner: u32(r[5]), AM: u32(r[6]), Kind: char(r[7]), Persistence: char(r[8]), NAtts: int16(i64(r[9])),
		IsShared: flag(r[10]), HasIndex: flag(r[11]), Checks: int16(i64(r[12])), HasRules: flag(r[13]), Tablespace: u32(r[14]),
		FileNode: u32(r[15]), ReplIdent: char(r[16]), HasTriggers: flag(r[18]), HasSubclass: flag(r[19]), IsPartition: flag(r[20]),
		PartBound: text(r[21]), Parent: u32(r[22]), Root: u32(r[23])}
	if opts != nil {
		for _, e := range opts.Elems {
			c.Options = append(c.Options, text(e))
		}
	}
	return c, nil
}

func scanAttribute(r []driver.Value) (*Attribute, error) {
	return &Attribute{RelID: u32(r[0]), Name: text(r[1]), TypeID: u32(r[2]), Len: int16(i64(r[3])), Num: int16(i64(r[4])),
		TypMod: int32(i64(r[5])), NDims: int32(i64(r[6])), ByVal: flag(r[7]), Align: char(r[8]), Storage: char(r[9]),
		NotNull: flag(r[10]), HasDef: flag(r[11]), HasMissing: flag(r[12]), Identity: char(r[13]), Generated: char(r[14]),
		IsDropped: flag(r[15]), IsLocal: flag(r[16]), InhCount: int16(i64(r[17])), Collation: u32(r[18])}, nil
}

// int2Array decodes an int2 array column; nil for NULL.
func int2Array(v driver.Value) ([]int16, error) {
	a, err := decodeArray(v)
	if err != nil || a == nil {
		return nil, err
	}
	out := make([]int16, len(a.Elems))
	for i, e := range a.Elems {
		out[i] = int16(i64(e))
	}
	return out, nil
}

func scanAttrDef(r []driver.Value) (*AttrDef, error) {
	return &AttrDef{OID: u32(r[0]), RelID: u32(r[1]), Num: int16(i64(r[2])), Bin: text(r[3])}, nil
}

func scanConstraint(r []driver.Value) (*Constraint, error) {
	c := &Constraint{OID: u32(r[0]), Name: text(r[1]), Namespace: u32(r[2]), Type: char(r[3]), Deferrable: flag(r[4]),
		Deferred: flag(r[5]), Enforced: flag(r[6]), Validated: flag(r[7]), RelID: u32(r[8]), TypID: u32(r[9]),
		IndID: u32(r[10]), ParentID: u32(r[11]), FRelID: u32(r[12]), UpdType: char(r[13]), DelType: char(r[14]),
		MatchType: char(r[15]), IsLocal: flag(r[16]), InhCount: int16(i64(r[17])), NoInherit: flag(r[18]),
		Period: flag(r[19]), Bin: text(r[27])}
	var err error
	for i, dst := range []*[]int16{&c.Key, &c.FKey, &c.DelSetCols} {
		if *dst, err = int2Array(r[20+i]); err != nil {
			return nil, fmt.Errorf("catalog: pg_constraint %d: %w", c.OID, err)
		}
	}
	for i, dst := range []*[]uint32{&c.PFEqOp, &c.PPEqOp, &c.FFEqOp, &c.ExclOp} {
		if *dst, err = oidArray(r[23+i]); err != nil {
			return nil, fmt.Errorf("catalog: pg_constraint %d: %w", c.OID, err)
		}
	}
	return c, nil
}

func scanIndex(r []driver.Value) (*Index, error) {
	x := &Index{IndexRelID: u32(r[0]), RelID: u32(r[1]), NAtts: int16(i64(r[2])), NKeyAtts: int16(i64(r[3])), Unique: flag(r[4]),
		NullsNotDistinct: flag(r[5]), Primary: flag(r[6]), Exclusion: flag(r[7]), Immediate: flag(r[8]), Clustered: flag(r[9]),
		Valid: flag(r[10]), CheckXmin: flag(r[11]), Ready: flag(r[12]), Live: flag(r[13]), ReplIdent: flag(r[14]),
		Exprs: text(r[19]), Pred: text(r[20])}
	var err error
	for i, dst := range []*[]int16{&x.Key, &x.Option} {
		if *dst, err = int2Array(r[15+i]); err != nil {
			return nil, fmt.Errorf("catalog: pg_index %d: %w", x.IndexRelID, err)
		}
	}
	for i, dst := range []*[]uint32{&x.Collation, &x.Class} {
		if *dst, err = oidArray(r[17+i]); err != nil {
			return nil, fmt.Errorf("catalog: pg_index %d: %w", x.IndexRelID, err)
		}
	}
	return x, nil
}

func scanSequence(r []driver.Value) (*Sequence, error) {
	return &Sequence{RelID: u32(r[0]), TypID: u32(r[1]), Start: i64(r[2]), Increment: i64(r[3]), Max: i64(r[4]),
		Min: i64(r[5]), Cache: i64(r[6]), Cycle: flag(r[7])}, nil
}

func scanRewrite(r []driver.Value) (*Rewrite, error) {
	return &Rewrite{OID: u32(r[0]), Name: text(r[1]), Class: u32(r[2]), Type: char(r[3]), Enabled: char(r[4]),
		IsInstead: flag(r[5]), Qual: text(r[6]), Action: text(r[7])}, nil
}

func scanTablespace(r []driver.Value) (*Tablespace, error) {
	opts, err := decodeArray(r[3])
	if err != nil {
		return nil, err
	}
	t := &Tablespace{OID: u32(r[0]), Name: text(r[1]), Owner: u32(r[2])}
	if opts != nil {
		for _, e := range opts.Elems {
			t.Options = append(t.Options, text(e))
		}
	}
	return t, nil
}

func scanRole(r []driver.Value) (*Role, error) {
	ro := &Role{OID: u32(r[0]), Name: text(r[1]), Super: flag(r[2]), Inherit: flag(r[3]), CreateRole: flag(r[4]), CreateDB: flag(r[5]),
		CanLogin: flag(r[6]), Replication: flag(r[7]), BypassRLS: flag(r[8]), ConnLimit: int32(i64(r[9])), ValidUntil: r[11]}
	if p, ok := r[10].(string); ok {
		ro.Password = &p
	}
	return ro, nil
}

func scanAuthMember(r []driver.Value) (*AuthMember, error) {
	return &AuthMember{OID: u32(r[0]), RoleID: u32(r[1]), Member: u32(r[2]), Grantor: u32(r[3]), Admin: flag(r[4]), Inherit: flag(r[5]), SetOption: flag(r[6])}, nil
}

func scanDepend(r []driver.Value) (*Depend, error) {
	return &Depend{Obj: ObjectAddress{u32(r[0]), u32(r[1]), int32(i64(r[2]))},
		Ref: ObjectAddress{u32(r[3]), u32(r[4]), int32(i64(r[5]))}, Type: DepType(char(r[6]))}, nil
}

// entryOverhead is what an entry costs besides its row: the map slot, the key, the list links and
// the allocator's rounding. A test compares the accounted bytes with the Go heap.
const entryOverhead = 288

func sizeType(t *Type) int {
	if t == nil {
		return 0
	}
	return int(unsafe.Sizeof(*t)) + len(t.Name)
}

func sizeProc(p *Proc) int {
	if p == nil {
		return 0
	}
	n := int(unsafe.Sizeof(*p)) + len(p.Name) + len(p.Src) + len(p.Probin) + len(p.ArgDefaults) + 4*len(p.ArgTypes) + 4*len(p.AllArgTypes) + len(p.ArgModes)
	for _, s := range p.ArgNames {
		n += int(unsafe.Sizeof(s)) + len(s)
	}
	for _, s := range p.Config {
		n += int(unsafe.Sizeof(s)) + len(s)
	}
	return n
}

func sizeOperator(o *Operator) int {
	if o == nil {
		return 0
	}
	return int(unsafe.Sizeof(*o)) + len(o.Name)
}

func sizeCast(c *Cast) int {
	if c == nil {
		return 0
	}
	return int(unsafe.Sizeof(*c))
}

func sizeNamespace(n *Namespace) int {
	if n == nil {
		return 0
	}
	return int(unsafe.Sizeof(*n)) + len(n.Name)
}

func sizeClass(c *Class) int {
	if c == nil {
		return 0
	}
	return int(unsafe.Sizeof(*c)) + len(c.Name) + len(c.PartBound)
}

func sizeAttrDef(d *AttrDef) int {
	if d == nil {
		return 0
	}
	return int(unsafe.Sizeof(*d)) + len(d.Bin)
}

func sizeConstraint(c *Constraint) int {
	if c == nil {
		return 0
	}
	return int(unsafe.Sizeof(*c)) + len(c.Name) + len(c.Bin) + 2*(len(c.Key)+len(c.FKey)+len(c.DelSetCols)) +
		4*(len(c.PFEqOp)+len(c.PPEqOp)+len(c.FFEqOp)+len(c.ExclOp))
}

func sizeIndex(x *Index) int {
	if x == nil {
		return 0
	}
	return int(unsafe.Sizeof(*x)) + len(x.Exprs) + len(x.Pred) + 2*(len(x.Key)+len(x.Option)) + 4*(len(x.Collation)+len(x.Class))
}

func sizeSequence(q *Sequence) int {
	if q == nil {
		return 0
	}
	return int(unsafe.Sizeof(*q))
}

func sizeRewrite(r *Rewrite) int {
	if r == nil {
		return 0
	}
	return int(unsafe.Sizeof(*r)) + len(r.Name) + len(r.Qual) + len(r.Action)
}

func sizeTablespace(t *Tablespace) int {
	if t == nil {
		return 0
	}
	n := int(unsafe.Sizeof(*t)) + len(t.Name)
	for _, o := range t.Options {
		n += 16 + len(o)
	}
	return n
}

func sizeDepend(d *Depend) int {
	if d == nil {
		return 0
	}
	return int(unsafe.Sizeof(*d))
}

// attrList is the cached attributes of a relation.
type attrList []*Attribute

func sizeAttrs(l *attrList) int {
	n := int(unsafe.Sizeof(*l))
	for _, a := range *l {
		n += 8 + int(unsafe.Sizeof(*a)) + len(a.Name)
	}
	return n
}

// PhysTable is the name of the SQLite table of a relation: catalogs, which initdb makes below
// firstUnpinnedObjectID, keep their PostgreSQL names; every other table is t<oid>, a partition's that of the root of
// its tree. It names tables only: catalog indexes are i<oid> (createIndex in schema.go), and Part F names the other
// indexes.
func PhysTable(c *Class) string {
	if c.IsPartition {
		return "t" + strconv.FormatUint(uint64(c.Root), 10)
	}
	if c.OID < firstUnpinnedObjectID {
		return quote(c.Name)
	}
	return "t" + strconv.FormatUint(uint64(c.OID), 10)
}

// PhysColumn is the name of the SQLite column of a: the PostgreSQL name for a catalog, else c<attnum>.
func PhysColumn(c *Class, a *Attribute) string {
	if c.OID < firstUnpinnedObjectID {
		return quote(a.Name)
	}
	return "c" + strconv.Itoa(int(a.Num))
}
