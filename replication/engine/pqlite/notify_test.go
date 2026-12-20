package pqlite

import (
	"reflect"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/server"
)

// Notifications survive the round trip in order, with empty and large strings
// and the largest PID; none is nil bytes, which an older entry also is.
func TestNotificationsRoundTrip(t *testing.T) {
	if b := EncodeNotifications(nil); b != nil {
		t.Fatalf("no notifications encode as %v, want nil", b)
	}
	if got, err := DecodeNotifications(nil); got != nil || err != nil {
		t.Fatalf("nil decodes as %v, %v; want none", got, err)
	}
	notes := []server.Notification{
		{PID: 7, Channel: "a", Payload: "x"},
		{PID: 1<<32 - 1, Channel: "", Payload: ""},
		{PID: 0, Channel: "ünï", Payload: strings.Repeat("p", 7999)},
		{PID: 7, Channel: "a", Payload: "y"},
	}
	got, err := DecodeNotifications(EncodeNotifications(notes))
	if err != nil || !reflect.DeepEqual(got, notes) {
		t.Fatalf("round trip: %v, %v; want %v", got, err, notes)
	}
}

// A damaged Extra is an error, never a panic or a partial list.
func TestNotificationsMalformed(t *testing.T) {
	good := EncodeNotifications([]server.Notification{{PID: 300, Channel: "chan", Payload: "payload"}})
	for n := 1; n < len(good); n++ {
		if got, err := DecodeNotifications(good[:n]); err == nil {
			t.Errorf("a cut at %d of %d bytes decodes as %v", n, len(good), got)
		}
	}
	if _, err := DecodeNotifications(append(append([]byte(nil), good...), 0)); err == nil {
		t.Error("a trailing byte is accepted")
	}
	if _, err := DecodeNotifications([]byte{2, 0}); err == nil {
		t.Error("an unknown version is accepted")
	}
	if _, err := DecodeNotifications([]byte{notifyVersion, 0xff, 0xff, 0xff, 0xff, 0x0f}); err == nil {
		t.Error("a count larger than the bytes is accepted")
	}
	if _, err := DecodeNotifications([]byte{notifyVersion, 1, 0xff, 0xff, 0xff, 0xff, 0x1f, 0, 0}); err == nil {
		t.Error("a PID above 32 bits is accepted")
	}
}
