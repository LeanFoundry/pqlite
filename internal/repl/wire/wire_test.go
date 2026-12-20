package wire

import (
	"bytes"
	"encoding/hex"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/replication/engine"
)

// TestWireGolden pins the bytes of one entry of each kind: nodes of different versions read each other's log, and a
// streaming replica applies what its primary stored.
func TestWireGolden(t *testing.T) {
	at := time.Unix(1700000000, 123456789).UTC()
	stmts := engine.Change{Kind: engine.Statements, Stmts: []engine.Statement{{SQL: "INSERT INTO t VALUES (?, ?, ?, ?, ?, ?, ?)", Args: []any{nil, int64(7), 1.5, "s", []byte{9}, true, at}}}}
	segs := engine.Change{Kind: engine.Segments, Segs: []engine.Segment{{Changeset: []byte{1, 2, 3}}, {Changeset: []byte{4}, DDL: "ALTER TABLE t ADD c int DEFAULT ?", Args: []any{nil, int64(7)}}}, Extra: []byte("notify")}
	change := func(c engine.Change) []byte {
		b, err := EncodeChange(at, "db", c)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		name string
		got  []byte
		want string
	}{
		{"command", EncodeCommand(at, []byte("hello")), "010117979cfe3d85cd1568656c6c6f"},
		{"statements", change(stmts), "010217979cfe3d85cd150264620200012a494e5345525420494e544f20742056414c55455320283f2c203f2c203f2c203f2c203f2c203f2c203f290700010000000000000007023ff8000000000000030173040109010000000000000001031e323032332d31312d31345432323a31333a32302e3132333435363738395a"},
		{"segments", change(segs), "010217979cfe3d85cd1502646203000002030102030000010421414c544552205441424c45207420414444206320696e742044454641554c54203f0200010000000000000007066e6f74696679"},
		{"internal", EncodeInternal(at, []byte(`{"op":"bootstrap","cluster_id":"c1"}`)), "010317979cfe3d85cd157b226f70223a22626f6f747374726170222c22636c75737465725f6964223a226331227d"},
	} {
		if got := hex.EncodeToString(tc.got); got != tc.want {
			t.Errorf("%s: bytes %s, want %s", tc.name, got, tc.want)
		}
	}

	e, err := Decode(EncodeCommand(at, []byte("hello")))
	if err != nil || e.Kind != KindCommand || string(e.Command) != "hello" || !e.ProposedAt.Equal(at) {
		t.Fatalf("command decoded as %+v, %v", e, err)
	}
	e, err = Decode(EncodeInternal(at, []byte(`{"op":"x"}`)))
	if err != nil || e.Kind != KindInternal || string(e.Internal) != `{"op":"x"}` {
		t.Fatalf("internal decoded as %+v, %v", e, err)
	}
	e, err = Decode(change(segs))
	if err != nil || e.Kind != KindChange || e.Database != "db" || !reflect.DeepEqual(e.Change.Segs, segs.Segs) || !bytes.Equal(e.Change.Extra, segs.Extra) {
		t.Fatalf("segments decoded as %+v, %v", e, err)
	}
	e, err = Decode(change(stmts))
	// bool and time arguments come back as the integer and the string that they were written as.
	wantArgs := []any{nil, int64(7), 1.5, "s", []byte{9}, int64(1), at.Format(time.RFC3339Nano)}
	if err != nil || len(e.Change.Stmts) != 1 || !reflect.DeepEqual(e.Change.Stmts[0].Args, wantArgs) {
		t.Fatalf("statements decoded as %+v, %v", e, err)
	}
}

func TestDecodeRejects(t *testing.T) {
	at := time.Unix(1, 0)
	good, err := EncodeChange(at, "db", engine.Change{Kind: engine.Statements, Stmts: []engine.Statement{{SQL: "x", Args: []any{"a"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(good[:len(good)-1]); !errors.Is(err, ErrShortEntry) {
		t.Errorf("truncated: %v, want ErrShortEntry", err)
	}
	if _, err := Decode(good[:5]); !errors.Is(err, ErrShortEntry) {
		t.Errorf("short header: %v, want ErrShortEntry", err)
	}
	bad := append([]byte(nil), good...)
	bad[0] = 9
	if _, err := Decode(bad); err == nil {
		t.Error("an unknown version decoded")
	}
	bad = append([]byte(nil), good...)
	bad[1] = 9
	if _, err := Decode(bad); err == nil {
		t.Error("an unknown kind decoded")
	}
	if _, err := EncodeChange(at, "db", engine.Change{Stmts: []engine.Statement{{SQL: "x", Args: []any{struct{}{}}}}}); err == nil {
		t.Error("an unsupported argument type encoded")
	}
}

// Header reads what Decode reads first, without the body, and refuses what Decode refuses first.
func TestHeader(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 123, time.UTC)
	for name, data := range map[string][]byte{
		"command":  EncodeCommand(at, []byte("c")),
		"internal": EncodeInternal(at, []byte("{}")),
		"change":   mustEncodeChange(t, at),
	} {
		kind, got, err := Header(data)
		want, derr := Decode(data)
		if err != nil || derr != nil || kind != want.Kind || !got.Equal(at) {
			t.Errorf("%s: Header = %d, %v, %v; Decode kind %d, %v", name, kind, got, err, want.Kind, derr)
		}
	}
	if _, _, err := Header([]byte{1, 2, 3}); !errors.Is(err, ErrShortEntry) {
		t.Errorf("short data: %v", err)
	}
	if _, _, err := Header(append([]byte{9}, make([]byte, 12)...)); err == nil {
		t.Error("an unknown version was accepted")
	}
}

func mustEncodeChange(t *testing.T, at time.Time) []byte {
	t.Helper()
	b, err := EncodeChange(at, "pg", engine.Change{Kind: engine.Changeset, Data: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
