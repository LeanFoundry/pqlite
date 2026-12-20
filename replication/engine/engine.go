// Package engine is the storage interface behind every sqlraft database.
// Raft, membership, the peer link, backups, freeze and the consumer
// interfaces reach databases only through these types; a database's engine
// decides how rows reach disk. The SQLite engine in engine/sqlite is the
// only implementation in this release.
package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
)

// Engine opens the stores of one kind of database.
type Engine interface {
	// Name is recorded per database in _pqlite_meta, for example "sqlite".
	Name() string
	Caps() Caps
	// Open opens or creates the database named o.Name inside o.Dir.
	Open(ctx context.Context, o OpenOptions) (Store, error)
}

// OpenOptions tell an engine where its database lives.
type OpenOptions struct {
	Dir    string // data directory of the node; the engine picks its own file names inside it
	Name   string // database name from Config.Databases
	Logger *slog.Logger
	// RelaxedSync lets a commit return before it is on disk. The node sets it
	// only where it replays lost commits from its log after a power loss.
	RelaxedSync bool
}

// Caps describes what an engine can do.
type Caps struct {
	// Transactional: Begin returns a transaction that commits the batch and
	// the applied index together.
	Transactional bool
	// ChangeCapture: Draft records a changeset; otherwise the driver
	// replicates statement lists.
	ChangeCapture bool
}

// Store is one open database.
type Store interface {
	// Begin starts one apply batch on this database. index is the Raft index
	// of the first entry of the batch.
	Begin(ctx context.Context, index uint64) (Apply, error)
	// Applied is the index the last committed batch recorded (Apply.Commit),
	// in the files: after Open and Install too. 0 when none did.
	Applied() uint64
	// ApplyChange applies a changeset or statement list from the log inside
	// the batch a. It returns ErrChangeConflict if the change does not apply
	// to the current rows, and the same error on every node.
	ApplyChange(ctx context.Context, a Apply, c Change) error
	// Draft starts the leader side of a driver write transaction.
	Draft(ctx context.Context) (Draft, error)
	// CheckStatement applies this engine's statement-mode rules to a
	// statement that is about to be proposed as part of a statement list.
	CheckStatement(ctx context.Context, sql string) error
	// ReadDB is the read-only pool of this database. Read-only means the
	// pool cannot write; it sees committed data only.
	ReadDB() *sql.DB
	// Copy writes a consistent copy of the database into dir while writes
	// continue, and returns its files. Files are named relative to dir.
	Copy(ctx context.Context, dir string) ([]File, error)
	// Install replaces the database with the given files, which were
	// produced by Copy of the same engine. Open readers must keep working
	// afterwards, on the new data.
	Install(ctx context.Context, dir string, files []File) error
	// Quiesce makes the files on disk complete and stops further writes to
	// them until Resume. Reads keep working. It returns the paths of the
	// files a volume snapshot must copy.
	Quiesce(ctx context.Context) ([]string, error)
	Resume(ctx context.Context) error
	Close() error
}

// Apply is one apply batch on one database.
type Apply interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	// Commit records index as the store's applied index, in the same
	// transaction as the batch's writes, and commits. Index 0 leaves the
	// record as it is.
	Commit(index uint64) error
	Rollback() error
}

// Draft is a write transaction on the leader whose effect is captured as a
// Change instead of being kept. Statements see their own earlier writes.
type Draft interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	// Commit returns the change the transaction made and discards the
	// transaction's effect on the local files; the change is applied later
	// through the log like on every other node. A transaction that changed
	// nothing returns a Change with Kind NoChange.
	Commit() (Change, error)
	Rollback() error
}

// ChangeKind says how a Change carries its effect.
type ChangeKind uint8

const (
	NoChange   ChangeKind = iota
	Changeset             // Data holds an engine-specific changeset
	Statements            // Stmts holds statements to run in order
	Segments              // Segs holds changesets and schema statements to apply in order, and Extra data for Config.Applied
)

// Change is what a driver write transaction put in the log.
type Change struct {
	Kind  ChangeKind
	Data  []byte
	Stmts []Statement
	Segs  []Segment
	Extra []byte // engine data that rides with a Segments change, such as the notifications of its transaction
}

// Segment is part of a Segments change: the rows of Changeset, an engine-specific changeset, then the schema
// statement DDL with Args, if any.
type Segment struct {
	Changeset []byte
	DDL       string
	Args      []any
}

// Statement is one statement of a statement list. Args are nil, int64,
// float64, string or []byte.
type Statement struct {
	SQL  string
	Args []any
}

// File is one file of a database copy.
type File struct {
	Name   string // relative to the directory it sits in
	Size   int64
	SHA256 string // hex
}

// TableVerification is the read-only inventory of one application table in a
// captured database. Internal sqlraft tables are intentionally excluded.
type TableVerification struct {
	Name string `json:"name"`
	SQL  string `json:"sql"`
	Rows int64  `json:"rows"`
}

// Verification records the checks performed against a finalized copy.
type Verification struct {
	Tables []TableVerification `json:"tables"`
}

// CopyStager separates the application pause from copy finalization. Stage
// writes a consistent copy but does not fsync or hash it. FinalizeCopy must be
// called after the pause is released; it makes the bytes durable and records
// their size and SHA-256.
type CopyStager interface {
	StageCopy(ctx context.Context, dir string) ([]File, error)
	FinalizeCopy(ctx context.Context, dir string, files []File) ([]File, error)
}

// CopyVerifier is implemented by engines that can validate a finalized copy
// without opening it through their normal (possibly creating or migrating)
// path.
type CopyVerifier interface {
	VerifyCopied(ctx context.Context, dir string, files []File) (Verification, error)
}

// CanVerify reports whether store supports read-only verification of a finalized copy.
func CanVerify(store Store) bool {
	_, ok := store.(CopyVerifier)
	return ok
}

// VerifyCopied validates a finalized copy using its engine-specific read-only
// verifier. Engines without such a verifier are unsupported for coordinated
// capture.
func VerifyCopied(ctx context.Context, store Store, dir string, files []File) (Verification, error) {
	v, ok := store.(CopyVerifier)
	if !ok {
		return Verification{}, fmt.Errorf("%w: %T has no copy verifier", ErrUnsupported, store)
	}
	return v.VerifyCopied(ctx, dir, files)
}

// Pather is implemented by stores that have one live file. The node uses it
// to tell other stores of the same engine where the file is (ReadLinker).
type Pather interface {
	Path() string
}

// ReadConner is implemented by stores that hand out read-only connections
// without database/sql, so a driver that wraps them skips a second pool.
// The connection reads what ReadDB reads; Close gives it back to the store,
// which keeps it for the next ReadConn or closes it.
type ReadConner interface {
	ReadConn(ctx context.Context) (driver.Conn, error)
}

// ReadLinker is implemented by stores whose read pool can see other
// databases of the same engine (SQLite: ATTACH). The node calls it once
// after every store is open and again after a snapshot install.
type ReadLinker interface {
	// LinkReadDBs gives the read pool the other databases, by name; the
	// value is the path of the database's live file.
	LinkReadDBs(ctx context.Context, siblings map[string]string) error
}

var (
	// ErrChangeConflict means a change did not apply to the current rows.
	ErrChangeConflict = errors.New("engine: change conflict")
	// ErrUnsupported means the engine cannot do what was asked.
	ErrUnsupported = errors.New("engine: unsupported")

	// ErrConstraint is a constraint violation by one statement: the
	// statement failed and the transaction can go on. ErrUnique (unique or
	// primary key) and ErrForeignKey (foreign key, or a restrict trigger)
	// are the two kinds callers tell apart; both match ErrConstraint too.
	ErrConstraint = errors.New("engine: constraint violation")
	ErrUnique     = fmt.Errorf("%w: unique", ErrConstraint)
	ErrForeignKey = fmt.Errorf("%w: foreign key", ErrConstraint)
)
