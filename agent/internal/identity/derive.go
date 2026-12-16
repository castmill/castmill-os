package identity

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
)

// AlgEd25519 is the COSE algorithm id of Ed25519 in Castmill's protocol.
const AlgEd25519 = -19

// Derivation names the key derivation of release 1 (Castmill stores it with
// each key).
const Derivation = "castmill-os/key/v1"

// MinReleaseV1 is the first Castmill OS release that derives the v1 keys.
// Castmill refuses OS targets below a device's active key's minimum
// release, and the rotation gate checks the other slot against it, so this
// must be the release that ships this code: 0.8.0, the release that follows
// 0.7.1 with this feat commit (scripts/next-version.sh). Update it if
// another release ships first.
const MinReleaseV1 = "0.8.0"

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// RootFromSecret is K for the OTP secret S: HMAC-SHA256(S, LabelRoot).
func RootFromSecret(s []byte) []byte { return hmacSHA256(s, LabelRoot) }

// PCID is the pc_id of a fresh root: hex(HMAC-SHA256(K, LabelPC)[:16]).
func PCID(k []byte) string { return hex.EncodeToString(hmacSHA256(k, LabelPC)[:16]) }

// check is a record's check: HMAC-SHA256(K, LabelCheck + pc_id)[:16].
func check(k []byte, pcID string) []byte { return hmacSHA256(k, LabelCheck+pcID)[:16] }

// Label is one key derivation this release knows.
type Label struct {
	String     string // the HKDF info
	Derivation string
	MinRelease string
	Scope      string // "output" or "host"
	Alg        int
}

// Port keys may not contain "|", which separates a label's fields, nor
// anything that could change a label's meaning.
var portKeyRE = regexp.MustCompile(`^[A-Za-z0-9_.@:-]+$`)

// ValidPortKey reports whether s can be a port key in a key label.
func ValidPortKey(s string) bool { return len(s) <= 128 && portKeyRE.MatchString(s) }

// Labels are the keys of an output with port key portKey and of the host,
// for every derivation this release knows, output first.
func Labels(portKey string) ([]Label, error) {
	if !ValidPortKey(portKey) {
		return nil, fmt.Errorf("invalid port key %q", portKey)
	}
	return append([]Label{
		{String: "castmill-os/key/v1|Ed25519|output|" + portKey, Derivation: Derivation, MinRelease: MinReleaseV1, Scope: "output", Alg: AlgEd25519},
	}, hostLabels()...), nil
}

func hostLabels() []Label {
	return []Label{
		{String: "castmill-os/key/v1|Ed25519|host|-", Derivation: Derivation, MinRelease: MinReleaseV1, Scope: "host", Alg: AlgEd25519},
	}
}

// DeriveKey is the private key of a label: the seed is
// HKDF-SHA256(IKM=K, salt="", info=label, L=32).
func DeriveKey(k []byte, label string) (ed25519.PrivateKey, error) {
	if len(k) != 32 {
		return nil, fmt.Errorf("root is %d bytes, not 32", len(k))
	}
	seed, err := hkdf.Key(sha256.New, k, nil, label, ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// SPKI is the DER SubjectPublicKeyInfo of an Ed25519 public key.
func SPKI(pub ed25519.PublicKey) []byte {
	b, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		panic(err) // only for a key of the wrong length
	}
	return b
}

// KID is a key's id: base64url(SHA-256(SPKI DER)), without padding.
func KID(spki []byte) string {
	h := sha256.Sum256(spki)
	return b64(h[:])
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
