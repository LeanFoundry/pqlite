package wire

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

const (
	scramMechanism  = "SCRAM-SHA-256"
	scramIterations = 4096 // PostgreSQL's scram_iterations default
)

// scramVerifier is the SCRAM-SHA-256 secret derived from the configured
// password (RFC 5802, as PostgreSQL's SCRAM-SHA-256$iter:salt$stored:server).
// The password is not kept.
type scramVerifier struct {
	salt                 []byte
	storedKey, serverKey []byte
}

func newScramVerifier(password string) (*scramVerifier, error) {
	// SASLprep (RFC 4013) leaves printable ASCII as it is; nothing else is
	// prepared yet, so nothing else is accepted.
	for _, r := range password {
		if r < 0x20 || r > 0x7e {
			return nil, errors.New("wire: the password has characters outside printable ASCII (0x20-0x7E); non-ASCII passwords are not supported in pqlite yet")
		}
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	salted, err := pbkdf2.Key(sha256.New, password, salt, scramIterations, sha256.Size)
	if err != nil {
		return nil, err
	}
	clientKey := hmacSHA256(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	return &scramVerifier{salt: salt, storedKey: stored[:], serverKey: hmacSHA256(salted, "Server Key")}, nil
}

func hmacSHA256(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}

// scramExchange is one authentication in progress.
type scramExchange struct {
	v               *scramVerifier
	gs2Header       string // "n,," or "y,,"
	clientFirstBare string
	serverFirst     string
	nonce           string // client nonce followed by server nonce
}

var errScram = errors.New("malformed SCRAM message")

// first handles the client-first-message and returns the server-first-message.
// Channel binding is not offered, so only the "n" and "y" flags are accepted.
func (x *scramExchange) first(msg string) (string, error) {
	if !strings.HasPrefix(msg, "n,,") && !strings.HasPrefix(msg, "y,,") {
		return "", errScram
	}
	x.gs2Header, x.clientFirstBare = msg[:3], msg[3:]
	var cnonce string
	for _, attr := range strings.Split(x.clientFirstBare, ",") {
		if v, ok := strings.CutPrefix(attr, "r="); ok {
			cnonce = v
		}
	}
	if cnonce == "" {
		return "", errScram
	}
	snonce := make([]byte, 18)
	rand.Read(snonce)
	x.nonce = cnonce + base64.StdEncoding.EncodeToString(snonce)
	x.serverFirst = "r=" + x.nonce + ",s=" + base64.StdEncoding.EncodeToString(x.v.salt) + ",i=" + strconv.Itoa(scramIterations)
	return x.serverFirst, nil
}

// final checks the client-final-message and returns the server-final-message.
// ok is false when the client proved a different password.
func (x *scramExchange) final(msg string) (reply string, ok bool, err error) {
	withoutProof, proofAttr, found := strings.Cut(msg, ",p=")
	if !found {
		return "", false, errScram
	}
	var channel, nonce string
	for _, attr := range strings.Split(withoutProof, ",") {
		if v, ok := strings.CutPrefix(attr, "c="); ok {
			channel = v
		}
		if v, ok := strings.CutPrefix(attr, "r="); ok {
			nonce = v
		}
	}
	if channel != base64.StdEncoding.EncodeToString([]byte(x.gs2Header)) || nonce != x.nonce {
		return "", false, errScram
	}
	proof, err := base64.StdEncoding.DecodeString(proofAttr)
	if err != nil || len(proof) != sha256.Size {
		return "", false, errScram
	}
	authMessage := x.clientFirstBare + "," + x.serverFirst + "," + withoutProof
	signature := hmacSHA256(x.v.storedKey, authMessage)
	clientKey := make([]byte, sha256.Size)
	for i := range clientKey {
		clientKey[i] = proof[i] ^ signature[i]
	}
	stored := sha256.Sum256(clientKey)
	if subtle.ConstantTimeCompare(stored[:], x.v.storedKey) != 1 {
		return "", false, nil
	}
	return "v=" + base64.StdEncoding.EncodeToString(hmacSHA256(x.v.serverKey, authMessage)), true, nil
}
