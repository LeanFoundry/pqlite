package peerlink

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"time"
)

// Handshake labels. The MAC label is also the TLS exporter label, so the
// exporter value of a session differs between peer and client mode.
const (
	labelPeer   = "sqlraft/peer-auth/v1"
	labelClient = "sqlraft/client-auth/v1"
	labelKeyID  = "sqlraft/key-id/v1"
)

const (
	rolDialer   byte = 1
	rolListener byte = 2

	kindPeer   byte = 'P'
	kindClient byte = 'C'

	helloVersion = 1
	keyIDLen     = 8
	exporterLen  = 32
	maxFieldLen  = 255
	maxHelloLen  = 2 + 1 + 1 + keyIDLen + 3*(1+maxFieldLen) + sha256.Size
)

// errAuth marks a failed authentication, as opposed to a network error.
type errAuth struct{ reason string }

func (e *errAuth) Error() string { return "peerlink: authentication failed: " + e.reason }

// keyID returns the key identifier: the first 8 bytes of an HMAC of a fixed
// label under the key.
func keyID(key []byte) [keyIDLen]byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(labelKeyID))
	var id [keyIDLen]byte
	copy(id[:], m.Sum(nil))
	return id
}

// hello is the authentication message each side sends inside the inner TLS.
type hello struct {
	Kind      byte
	KeyID     [keyIDLen]byte
	NodeID    string
	Nonce     string
	ClusterID string
	MAC       []byte
}

func labelFor(kind byte) (string, error) {
	switch kind {
	case kindPeer:
		return labelPeer, nil
	case kindClient:
		return labelClient, nil
	}
	return "", &errAuth{"unknown hello kind"}
}

func appendLP(b []byte, s string) []byte {
	b = append(b, byte(len(s)))
	return append(b, s...)
}

// computeMAC covers the label, the sender's role, 32 bytes of the TLS
// exporter of this session, the key identifier and the identity fields.
func computeMAC(key []byte, kind, role byte, exporter []byte, h *hello) ([]byte, error) {
	label, err := labelFor(kind)
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, key)
	var buf []byte
	buf = appendLP(buf, label)
	buf = append(buf, role)
	buf = append(buf, exporter...)
	buf = append(buf, h.KeyID[:]...)
	buf = appendLP(buf, h.NodeID)
	buf = appendLP(buf, h.Nonce)
	buf = appendLP(buf, h.ClusterID)
	m.Write(buf)
	return m.Sum(nil), nil
}

func exporterFor(cs tls.ConnectionState, kind byte) ([]byte, error) {
	label, err := labelFor(kind)
	if err != nil {
		return nil, err
	}
	return cs.ExportKeyingMaterial(label, nil, exporterLen)
}

func (h *hello) marshal() ([]byte, error) {
	for _, f := range []string{h.NodeID, h.Nonce, h.ClusterID} {
		if len(f) > maxFieldLen {
			return nil, errors.New("peerlink: identity field longer than 255 bytes")
		}
	}
	b := make([]byte, 2, maxHelloLen)
	b = append(b, helloVersion, h.Kind)
	b = append(b, h.KeyID[:]...)
	b = appendLP(b, h.NodeID)
	b = appendLP(b, h.Nonce)
	b = appendLP(b, h.ClusterID)
	b = append(b, h.MAC...)
	binary.BigEndian.PutUint16(b, uint16(len(b)-2))
	return b, nil
}

func readHello(r io.Reader) (*hello, error) {
	var l [2]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(l[:]))
	if n > maxHelloLen {
		return nil, &errAuth{"hello too long"}
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	if len(b) < 2+keyIDLen || b[0] != helloVersion {
		return nil, &errAuth{"bad hello"}
	}
	h := &hello{Kind: b[1]}
	copy(h.KeyID[:], b[2:])
	b = b[2+keyIDLen:]
	var fields [3]string
	for i := range fields {
		if len(b) < 1 || len(b) < 1+int(b[0]) {
			return nil, &errAuth{"bad hello field"}
		}
		fields[i] = string(b[1 : 1+int(b[0])])
		b = b[1+int(b[0]):]
	}
	h.NodeID, h.Nonce, h.ClusterID = fields[0], fields[1], fields[2]
	if len(b) != sha256.Size {
		return nil, &errAuth{"bad hello mac"}
	}
	h.MAC = append([]byte(nil), b...)
	return h, nil
}

// authInfo is the identity a side presents.
type authInfo struct {
	NodeID    string
	Nonce     string
	ClusterID string
}

func buildHello(key []byte, kind, role byte, cs tls.ConnectionState, info authInfo) (*hello, error) {
	h := &hello{Kind: kind, KeyID: keyID(key), NodeID: info.NodeID, Nonce: info.Nonce, ClusterID: info.ClusterID}
	exp, err := exporterFor(cs, kind)
	if err != nil {
		return nil, err
	}
	if h.MAC, err = computeMAC(key, kind, role, exp, h); err != nil {
		return nil, err
	}
	return h, nil
}

// findKey returns the key of keys whose identifier is id.
func findKey(keys [][]byte, id [keyIDLen]byte) []byte {
	for _, k := range keys {
		if keyID(k) == id {
			return k
		}
	}
	return nil
}

// verifyHello checks h as sent by a side that had role senderRole, and returns
// the key it matched.
func verifyHello(h *hello, keys [][]byte, senderRole byte, cs tls.ConnectionState) ([]byte, error) {
	key := findKey(keys, h.KeyID)
	if key == nil {
		return nil, &errAuth{"unknown key"}
	}
	exp, err := exporterFor(cs, h.Kind)
	if err != nil {
		return nil, err
	}
	want, err := computeMAC(key, h.Kind, senderRole, exp, h)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(want, h.MAC) {
		return nil, &errAuth{"bad mac"}
	}
	return key, nil
}

// handshakeDialer runs the dialer side over an established inner TLS
// connection. key is the signing key and kind selects peer or client mode.
// A client sends no node ID. The returned hello is the listener's.
func handshakeDialer(conn *tls.Conn, key []byte, kind byte, info authInfo, accept [][]byte) (*hello, error) {
	cs := conn.ConnectionState()
	if kind == kindClient {
		info = authInfo{}
	}
	out, err := buildHello(key, kind, rolDialer, cs, info)
	if err != nil {
		return nil, err
	}
	b, err := out.marshal()
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(b); err != nil {
		return nil, err
	}
	in, err := readHello(conn)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errors.New("peerlink: peer closed during handshake (key rejected?)")
		}
		return nil, err
	}
	if in.Kind != kind {
		return nil, &errAuth{"hello kind mismatch"}
	}
	if _, err := verifyHello(in, accept, rolListener, cs); err != nil {
		return nil, err
	}
	return in, nil
}

// handshakeListener runs the listener side. The reply is sent only after the
// dialer's MAC verified, under the same key and label the dialer used.
func handshakeListener(conn *tls.Conn, peerKeys, clientKeys [][]byte, info authInfo) (*hello, error) {
	cs := conn.ConnectionState()
	in, err := readHello(conn)
	if err != nil {
		return nil, err
	}
	var keys [][]byte
	switch in.Kind {
	case kindPeer:
		keys = peerKeys
	case kindClient:
		keys = clientKeys
	default:
		return nil, &errAuth{"unknown hello kind"}
	}
	key, err := verifyHello(in, keys, rolDialer, cs)
	if err != nil {
		return nil, err
	}
	out, err := buildHello(key, in.Kind, rolListener, cs, info)
	if err != nil {
		return nil, err
	}
	b, err := out.marshal()
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(b); err != nil {
		return nil, err
	}
	return in, nil
}

// identityFromHello converts the remote hello to an Identity.
func identityFromHello(h *hello) Identity {
	return Identity{
		NodeID:    h.NodeID,
		Nonce:     h.Nonce,
		ClusterID: h.ClusterID,
		Client:    h.Kind == kindClient,
	}
}

// newCertificate creates the self-signed certificate a Link presents. It is
// generated once per Link and never verified: the inner TLS provides
// encryption only.
func newCertificate() (tls.Certificate, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "sqlraft"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(100 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

func serverTLS(cert tls.Certificate) *tls.Config {
	return &tls.Config{
		Certificates:     []tls.Certificate{cert},
		MinVersion:       tls.VersionTLS13,
		MaxVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	}
}

func clientTLS() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		CurvePreferences:   []tls.CurveID{tls.X25519MLKEM768},
		InsecureSkipVerify: true, // encryption only; peers authenticate with the HMAC handshake
		ServerName:         "sqlraft",
	}
}
