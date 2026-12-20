package stream

import (
	"context"
	"errors"
	"time"

	pqserver "github.com/LeanFoundry/pqlite/server"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

// ErrNotReplica is the error of Promote on a node that is not a replica.
var ErrNotReplica = errors.New("stream: the node is not a replica")

// Promoted returns a channel that closes once the node takes writes: at once for a primary, and after Promote for a
// replica.
func (s *StreamNode) Promoted() <-chan struct{} { return s.promoted }

func (s *StreamNode) markPromoted() { s.promotedOnce.Do(func() { close(s.promoted) }) }

// Promote makes a replica a primary. It stops the receiver, which finishes the batch it is applying, and in one
// write gives the database a new stream id and the role primary, so that the replicas of the old primary, and the old
// primary itself, can follow it only by copying its database. The node then takes client writes, and its change log
// starts at its applied index. Changes that the old primary had not sent are lost. It returns ErrNotReplica on a
// primary, also one that a concurrent Promote has just made.
func (s *StreamNode) Promote(ctx context.Context) error {
	s.promoteMu.Lock()
	defer s.promoteMu.Unlock()
	switch {
	case s.isPrimary():
		return ErrNotReplica
	case s.ident.Load().role == "":
		return errors.New("stream: the replica has not copied the primary's database yet: there is nothing to promote")
	}
	if s.rep.done != nil {
		s.rep.cancel()
		select {
		case <-s.rep.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	id := nodeutil.RandHex(16)
	err := s.write(ctx, func(w *pqserver.Writer) error {
		_, err := w.Exec(ctx, `UPDATE _pqlite_stream SET id = ?, role = 'primary'`, id)
		return err
	})
	if err != nil {
		if s.rep.done != nil && s.ctx.Err() == nil {
			s.startReceiver() // still a replica
		}
		return err
	}
	old := s.ident.Swap(&streamIdent{id: id, role: "primary"})
	s.rep.connected.Store(false)
	s.markPromoted()
	s.log.Info("promoted to primary", "stream", nodeutil.ShortID(id), "was", nodeutil.ShortID(old.id), "index", s.applied.Load())
	// The temporary schemas of the old primary's sessions are in the database.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := s.store.Server().DropOtherTemp(s.ctx); err != nil && s.ctx.Err() == nil {
			s.log.Warn("dropping the temporary schemas of the old primary's sessions", "err", err)
		}
	}()
	return nil
}

// pgPromote is the pqlite hook of pg_promote(wait, wait_seconds): it promotes the node, and with wait it answers
// whether that is done within the seconds, while the promotion goes on if not.
func (s *StreamNode) pgPromote(ctx context.Context, wait bool, seconds int) (bool, error) {
	done := make(chan error, 1)
	go func() { done <- s.Promote(s.ctx) }()
	if !wait {
		return true, nil
	}
	select {
	case err := <-done:
		return err == nil, err
	case <-time.After(time.Duration(seconds) * time.Second):
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
