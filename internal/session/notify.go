package session

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// NOTIFY, LISTEN and UNLISTEN (async.c). A transaction collects its notifications and its LISTEN and UNLISTEN
// actions; at COMMIT the actions take effect, and then each notification goes to the inbox of every session that
// listens to its channel, the sender included. The connection sends an inbox to its client when the session is not
// in a transaction block (wire.Notifier). pqlite has one process, so there is no queue in a file: an inbox is a
// slice in memory, which grows for as long as its client does not read.

const (
	maxChannel = 63   // NAMEDATALEN - 1
	maxPayload = 7999 // NOTIFY_PAYLOAD_MAX_LENGTH - 1 (BLCKSZ - NAMEDATALEN - 128)
)

// notifyHub is the listening sessions of the server. Its lock covers every session's listening and inbox.
type notifyHub struct {
	mu        sync.Mutex
	listeners map[*Session]struct{}
}

// pendingNote is a notification that the transaction has sent.
type pendingNote struct{ channel, payload string }

// listenAct is a LISTEN, an UNLISTEN, or an UNLISTEN * of the transaction.
type listenAct struct {
	channel string
	on, all bool
}

// notifyState is the part of a Session that belongs to NOTIFY and LISTEN.
type notifyState struct {
	pid       uint32
	forwarded bool // with Config.ReplicateNotify, the session runs for one of another node: pid is its, and LISTEN stays there
	wake      chan struct{}
	listening map[string]struct{} // the channels the session listens to; the hub's lock covers it
	inbox     []wire.Notification // what waits to be sent; the hub's lock covers it

	notes   []pendingNote
	noteSet map[pendingNote]struct{} // notes as a set, so that a duplicate is found at once
	acts    []listenAct
	saved   map[string]struct{} // what the session listened to before preCommitNotify applied the actions, nil if it has not
}

// SetPID implements wire.Notifier. A forwarded session keeps the PID of the session that it runs for.
func (s *Session) SetPID(pid uint32) {
	if !s.notify.forwarded {
		s.notify.pid = pid
	}
}

// Wake implements wire.Notifier.
func (s *Session) Wake() <-chan struct{} { return s.notify.wake }

// Notifications implements wire.Notifier: the notifications for the channels that the session still listens to.
func (s *Session) Notifications() []wire.Notification {
	h := &s.handler.notes
	h.mu.Lock()
	defer h.mu.Unlock()
	in := s.notify.inbox
	s.notify.inbox = nil
	return slices.DeleteFunc(in, func(n wire.Notification) bool {
		_, ok := s.notify.listening[n.Channel]
		return !ok
	})
}

// Notify implements pgfunc.NotifyInfo and is Async_Notify (async.c:590): it checks the notification and keeps it
// until COMMIT, unless the transaction has sent the same channel and payload already.
func (s *Session) Notify(channel, payload string) error {
	switch {
	case channel == "":
		return pgerr.New(pgerr.InvalidParameterValue, "channel name cannot be empty")
	case len(channel) > maxChannel:
		return pgerr.New(pgerr.InvalidParameterValue, "channel name too long")
	case len(payload) > maxPayload:
		return pgerr.New(pgerr.InvalidParameterValue, "payload string too long")
	}
	n := pendingNote{channel, payload}
	if _, dup := s.notify.noteSet[n]; dup {
		return nil
	}
	if s.notify.noteSet == nil {
		s.notify.noteSet = map[pendingNote]struct{}{}
	}
	s.notify.noteSet[n] = struct{}{}
	s.notify.notes = append(s.notify.notes, n)
	return nil
}

func (s *Session) execNotify(n *nodes.NotifyStmt) (string, error) {
	return "NOTIFY", s.Notify(n.Conditionname, n.Payload)
}

func (s *Session) execListen(n *nodes.ListenStmt) (string, error) {
	if s.notify.forwarded {
		return "LISTEN", nil
	}
	s.notify.acts = append(s.notify.acts, listenAct{channel: n.Conditionname, on: true})
	return "LISTEN", nil
}

func (s *Session) execUnlisten(n *nodes.UnlistenStmt) (string, error) {
	if s.notify.forwarded {
		return "UNLISTEN", nil
	}
	s.notify.acts = append(s.notify.acts, listenAct{channel: n.Conditionname, all: n.Conditionname == ""})
	return "UNLISTEN", nil
}

// rewindNotify forgets what a subtransaction has done since the savepoint noted the sizes, or all of it for 0, 0.
func (s *Session) rewindNotify(notes, acts int) {
	st := &s.notify
	if len(st.notes) > notes {
		st.notes = st.notes[:notes]
		clear(st.noteSet)
		for _, n := range st.notes {
			st.noteSet[n] = struct{}{}
		}
	}
	st.acts = st.acts[:min(acts, len(st.acts))]
}

// applyActs makes the LISTEN and UNLISTEN actions of the session take effect, and puts the session in the hub or takes
// it out as it listens or not. The hub's lock is held.
func (s *Session) applyActs(h *notifyHub) {
	st := &s.notify
	for _, a := range st.acts {
		switch {
		case a.on:
			if st.listening == nil {
				st.listening = map[string]struct{}{}
			}
			st.listening[a.channel] = struct{}{}
		case a.all:
			clear(st.listening)
		default:
			delete(st.listening, a.channel)
		}
	}
	s.enrol(h)
}

// enrol puts the session in the hub if it listens to a channel and takes it out if it does not. The hub's lock is held.
func (s *Session) enrol(h *notifyHub) {
	if len(s.notify.listening) > 0 {
		if h.listeners == nil {
			h.listeners = map[*Session]struct{}{}
		}
		h.listeners[s] = struct{}{}
	} else {
		delete(h.listeners, s)
	}
}

// deliver puts each notification in the inbox of every listening session that listens to its channel, and wakes it.
// The hub's lock is held.
func (h *notifyHub) deliver(notes []wire.Notification) {
	for l := range h.listeners {
		woke := false
		for _, n := range notes {
			if _, ok := l.notify.listening[n.Channel]; ok {
				l.notify.inbox = append(l.notify.inbox, n)
				woke = true
			}
		}
		if woke {
			select {
			case l.notify.wake <- struct{}{}:
			default:
			}
		}
	}
}

// DeliverNotifications sends notifications to the sessions of this server that listen to their channels, in the order
// given, as the commit of the transaction that sent them does when Config.ReplicateNotify is not set: with it set,
// the Commit hook decides when, on every server (Server.Deliver). It does not wait for any session.
func (h *Handler) DeliverNotifications(notes []wire.Notification) {
	h.notes.mu.Lock()
	h.notes.deliver(notes)
	h.notes.mu.Unlock()
}

// pendingNotifications is the notifications of the transaction with the session's PID.
func (s *Session) pendingNotifications() []wire.Notification {
	out := make([]wire.Notification, len(s.notify.notes))
	for i, n := range s.notify.notes {
		out[i] = wire.Notification{PID: s.notify.pid, Channel: n.channel, Payload: n.payload}
	}
	return out
}

// preCommitNotify is PreCommit_Notify (async.c:860) when the Commit hook delivers: the LISTEN actions of the transaction
// take effect before the hook runs, so that the session is listening when the hook delivers the notification of its own
// transaction. An UNLISTEN waits for the commit (there is no Exec_UnlistenPreCommit), and the actions stay in the list,
// so that a savepoint still undoes them and commitNotify applies them all. Until the transaction ends, notify.saved
// holds the channels the session listened to before, for undoListen.
func (s *Session) preCommitNotify() {
	st := &s.notify
	if !s.handler.replicate || !slices.ContainsFunc(st.acts, func(a listenAct) bool { return a.on }) {
		return
	}
	h := &s.handler.notes
	h.mu.Lock()
	if st.saved == nil {
		st.saved = maps.Clone(st.listening)
		if st.saved == nil {
			st.saved = map[string]struct{}{}
		}
	}
	for _, a := range st.acts {
		if a.on {
			if st.listening == nil {
				st.listening = map[string]struct{}{}
			}
			st.listening[a.channel] = struct{}{}
		}
	}
	s.enrol(h)
	h.mu.Unlock()
}

// undoListen is AtAbort_Notify for what preCommitNotify did: the session listens to what it did before the transaction.
func (s *Session) undoListen() {
	st := &s.notify
	if st.saved == nil {
		return
	}
	h := &s.handler.notes
	h.mu.Lock()
	st.listening, st.saved = st.saved, nil
	s.enrol(h)
	h.mu.Unlock()
}

// commitNotify is PreCommit_Notify and AtCommit_Notify (async.c:860, 967): the LISTEN and UNLISTEN of the transaction
// take effect, then every notification goes to the sessions that listen. With Config.ReplicateNotify the notifications
// went to the Commit hook, which delivers them, and the actions take effect here: the LISTEN ones again if preCommitNotify
// has applied them, which changes nothing.
func (s *Session) commitNotify() {
	st := &s.notify
	st.saved = nil
	if len(st.acts) == 0 && len(st.notes) == 0 {
		return
	}
	h := &s.handler.notes
	h.mu.Lock()
	s.applyActs(h)
	if !s.handler.replicate {
		h.deliver(s.pendingNotifications())
	}
	h.mu.Unlock()
	s.rewindNotify(0, 0)
}

// readyCommit is readyNotes for a COMMIT or the end of an implicit transaction, before finish, which runs without the
// cancel of the statement: a transaction that only notifies waits for the writer here, and a cancel or a timeout ends
// the wait. A failure ends the transaction.
func (s *Session) readyCommit(ctx context.Context) error {
	if !s.handler.replicate || s.write != nil || len(s.notify.notes) == 0 {
		return nil
	}
	sctx, cancel := s.stmtContext(ctx)
	defer cancel()
	s.startWait()
	if err := s.readyNotes(sctx); err != nil {
		s.keepListenIfUnknown(err)
		s.AbortTx()
		return err
	}
	return nil
}

// readyNotes makes a transaction that has notifications and has written nothing here go through the Commit hook of
// whichever node writes, with Config.ReplicateNotify. Config.Route is asked once: a Backend gets the notifications to
// send in a transaction of its own, which it commits, and none means that this node writes: the session takes the
// writer, whose COMMIT calls the hook with no segments. The transaction's own snapshot does not matter to either: it
// has written nothing, so a REPEATABLE READ transaction does not fail with 40001 here.
func (s *Session) readyNotes(ctx context.Context) error {
	if !s.handler.replicate || s.write != nil || len(s.notify.notes) == 0 {
		return nil
	}
	s.preCommitNotify()
	b, mine := s.backend, false
	if b == nil && s.handler.route != nil {
		var err error
		if b, err = s.handler.route(ctx, s.routeInfo()); err != nil {
			return err
		}
		mine = b != nil
	}
	if b == nil {
		s.releasePin()
		_, err := s.openWriter(ctx)
		return err
	}
	if mine {
		defer b.Close()
	}
	if err := s.checkCarry(); err != nil {
		return err
	}
	if err := b.Simple(ctx, strings.Join(notesSQL(s.notify.notes), ";"), discard{}); err != nil {
		return err
	}
	s.rewindNotify(0, 0)
	return nil
}

// keepListenIfUnknown keeps the LISTEN actions that preCommitNotify applied when err says that the outcome of the
// commit is not known (08007): the transaction may have committed and the node that wrote it may still deliver.
func (s *Session) keepListenIfUnknown(err error) {
	var pe *pgerr.Error
	if errors.As(err, &pe) && pe.Code == "08007" {
		s.notify.saved = nil
	}
}

// leaveNotify takes a closing session out of the hub.
func (s *Session) leaveNotify() {
	h := &s.handler.notes
	h.mu.Lock()
	delete(h.listeners, s)
	h.mu.Unlock()
}
