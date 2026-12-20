package pqlite

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/LeanFoundry/pqlite/server"
)

// notifyVersion is the first byte of the Extra of a Segments change that
// carries notifications.
const notifyVersion = 1

// EncodeNotifications is what rides in Change.Extra for the notifications of a
// transaction: the version byte, the uvarint count, then per notification the
// uvarint PID and the uvarint-framed channel and payload. It is nil for none,
// so that a change without notifications is the same bytes as before.
func EncodeNotifications(notes []server.Notification) []byte {
	if len(notes) == 0 {
		return nil
	}
	b := append(make([]byte, 0, 16*len(notes)), notifyVersion)
	b = binary.AppendUvarint(b, uint64(len(notes)))
	for _, n := range notes {
		b = binary.AppendUvarint(b, uint64(n.PID))
		b = binary.AppendUvarint(b, uint64(len(n.Channel)))
		b = append(b, n.Channel...)
		b = binary.AppendUvarint(b, uint64(len(n.Payload)))
		b = append(b, n.Payload...)
	}
	return b
}

var errBadNotifications = errors.New("pqlite: malformed notifications")

// DecodeNotifications reads what EncodeNotifications wrote. An empty b is no
// notifications.
func DecodeNotifications(b []byte) ([]server.Notification, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if b[0] != notifyVersion {
		return nil, fmt.Errorf("pqlite: unknown notifications version %d", b[0])
	}
	b = b[1:]
	uv := func() (uint64, bool) {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return 0, false
		}
		b = b[n:]
		return v, true
	}
	str := func() (string, bool) {
		n, ok := uv()
		if !ok || n > uint64(len(b)) {
			return "", false
		}
		s := string(b[:n])
		b = b[n:]
		return s, true
	}
	count, ok := uv()
	if !ok || count > uint64(len(b)) {
		return nil, errBadNotifications
	}
	notes := make([]server.Notification, 0, count)
	for range count {
		pid, ok := uv()
		if !ok || pid > 1<<32-1 {
			return nil, errBadNotifications
		}
		ch, ok := str()
		if !ok {
			return nil, errBadNotifications
		}
		payload, ok := str()
		if !ok {
			return nil, errBadNotifications
		}
		notes = append(notes, server.Notification{PID: uint32(pid), Channel: ch, Payload: payload})
	}
	if len(b) != 0 {
		return nil, errBadNotifications
	}
	return notes, nil
}
