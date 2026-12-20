package sqlite

import (
	"errors"
	"fmt"

	"github.com/LeanFoundry/pqlite/replication/engine"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// session records the changes one connection makes, as a changeset.
type session struct {
	s *raw.Session
}

// newSession starts recording every table of the main schema, including
// rowid tables without a primary key.
func newSession(h handle) (*session, error) {
	s, err := h.NewSession("main", true)
	if err != nil {
		return nil, fmt.Errorf("sqlite: session_create: %w", err)
	}
	if err := s.Attach(""); err != nil {
		s.Delete()
		return nil, fmt.Errorf("sqlite: session_attach: %w", err)
	}
	return &session{s: s}, nil
}

// changeset returns what was recorded so far. A transaction that changed
// nothing returns nil.
func (s *session) changeset() ([]byte, error) {
	cs, err := s.s.Changeset()
	if err != nil {
		return nil, fmt.Errorf("sqlite: session_changeset: %w", err)
	}
	return cs, nil
}

func (s *session) close() {
	if s.s != nil {
		s.s.Delete()
		s.s = nil
	}
}

// applyChangeset applies cs inside the transaction the caller already
// opened on h (the NOSAVEPOINT flag makes the apply join it). A row that
// differs from the one the leader saw, or any other conflict, returns
// engine.ErrChangeConflict and leaves the rows applied so far in the open
// transaction; the caller undoes them with its own savepoint. foreignKeys
// says the connection enforces foreign keys; the apply runs with them off,
// because the changeset holds the rows that ON DELETE and ON UPDATE actions
// changed on the leader and the leader already checked the references.
func applyChangeset(h handle, cs []byte, foreignKeys bool) error {
	if len(cs) == 0 {
		return nil
	}
	// The changeset already holds the rows that triggers wrote on the
	// leader, so firing them again here would apply those twice.
	if err := h.DBConfigBool(raw.DBConfigEnableTrigger, false); err != nil {
		return err
	}
	defer h.DBConfigBool(raw.DBConfigEnableTrigger, true)
	if foreignKeys {
		if err := h.DBConfigBool(raw.DBConfigEnableFKey, false); err != nil {
			return err
		}
		defer h.DBConfigBool(raw.DBConfigEnableFKey, true)
	}
	ops, err := h.CountChanges(cs)
	if err != nil {
		return fmt.Errorf("sqlite: malformed changeset: %w", err)
	}
	before := h.TotalChanges()
	err = h.ApplyChangeset(cs, raw.ApplyNoSavepoint)
	var se *sqlite.Error
	switch {
	case err == nil:
		// SQLite skips the changes of a table that is missing or differs in
		// its columns or key, without an error. Every change that did apply
		// counts once, so a shortfall means a skipped table.
		if applied := h.TotalChanges() - before; applied != int64(ops) {
			return fmt.Errorf("%w: %d of %d changes applied, the schema differs from the leader's", engine.ErrChangeConflict, applied, ops)
		}
		return nil
	case errors.As(err, &se) && (se.Code() == sqlite.ABORT || se.Code() == sqlite.CONSTRAINT):
		return engine.ErrChangeConflict
	default:
		return fmt.Errorf("sqlite: changeset_apply: %w", err)
	}
}
