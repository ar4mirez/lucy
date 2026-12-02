// Package proof is lucy's signed proof of a run's work (LUCY-VAL-007): an in-toto Statement about
// the commit the push gate cleared, made from the daemon's own records, in a DSSE envelope signed
// with the org's Ed25519 key, packaged as a Sigstore bundle. No network is involved: the bundle
// carries a public key hint, no certificate and no transparency log entry, so it verifies offline
// with the org's recorded public key, here or with any Sigstore verifier told to skip the log.
//
// The org's private key never leaves its gateway: it is sealed in the org's vault, which only the
// gateway process unlocks, and the gateway signs only DSSE in-toto envelopes, for the daemon alone.
// The daemon records every key that ever signed, by id, and the owner may revoke one: a revoked
// key signs no new proof, and its proofs count for nothing.
package proof

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The formats a proof uses.
const (
	StatementType = "https://in-toto.io/Statement/v1"
	PredicateType = "https://lucy.dev/proof/v1"

	// The kinds of proof a Predicate names.
	KindPush       = "push"
	KindValidation = "validation"
	PayloadType    = "application/vnd.in-toto+json"
	BundleType     = "application/vnd.dev.sigstore.bundle.v0.3+json"
)

// MaxPayload bounds a statement, and what a gateway agrees to sign.
const MaxPayload = 64 << 10

// Statement is the in-toto Statement a proof signs.
type Statement struct {
	Type          string    `json:"_type"`
	Subject       []Subject `json:"subject"`
	PredicateType string    `json:"predicateType"`
	Predicate     Predicate `json:"predicate"`
}

// Subject is what a Statement is about: the commit.
type Subject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// Predicate is what lucy attests about the commit: facts from the daemon's own records, never a
// finding's text, a diff or a file's content.
type Predicate struct {
	// Kind says what was proven, so one kind is never taken for the other: KindPush, a run's commit
	// its push gate cleared and lucy pushed; KindValidation, a holder flight's head, a bot's commit
	// lucy checked, reviewed and pushed nothing of (D15). Empty in a proof made before kinds were
	// named, which was a push proof.
	Kind     string  `json:"kind,omitempty"`
	Org      string  `json:"org"`
	Runway   string  `json:"runway"`
	Flight   string  `json:"flight"`
	Run      string  `json:"run"`
	Branch   string  `json:"branch"`
	Base     string  `json:"base"`     // the run's base commit
	Tree     string  `json:"tree"`     // the commit's tree
	KeyID    string  `json:"key_id"`   // the key that signs this proof
	Checks   []Check `json:"checks"`   // each lucy-check stage, as a runner recorded it under its lease
	Review   Review  `json:"review"`   // the review of the commit
	Decision int64   `json:"decision"` // the policy decision's seq: the push's, or a validation's prove
	Facts    string  `json:"facts_sha256"`
	Gates    []Gate  `json:"gates"`
	Signed   string  `json:"signed"` // when, RFC 3339 UTC
}

// Check is one lucy-check stage's recorded result.
type Check struct {
	Stage       string `json:"stage"`
	Kind        string `json:"kind,omitempty"`
	Enforcement string `json:"enforcement"`
	Config      string `json:"config_sha256"`
	Outcome     string `json:"outcome"`
}

// Review summarizes the review's record of the commit.
type Review struct {
	Seq        int64  `json:"seq"`
	Model      string `json:"model"`
	Family     string `json:"family"`
	SameFamily bool   `json:"same_family"`
	Security   bool   `json:"security_lens"`
	Blockers   int    `json:"blockers"`
	Majors     int    `json:"majors"`
	Minors     int    `json:"minors"`
	Docs       *Docs  `json:"docs,omitempty"`
}

// Docs summarizes the docs check's part of the review.
type Docs struct {
	Model    string   `json:"model"`
	Surfaces []string `json:"surfaces,omitempty"`
	Skipped  string   `json:"skipped,omitempty"`
	Stale    int      `json:"stale"`
}

// Gate is one push gate's result.
type Gate struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
}

// NewStatement makes the Statement for commit in repo ("org/runway").
func NewStatement(repo, commit string, p Predicate) Statement {
	return Statement{Type: StatementType, PredicateType: PredicateType, Predicate: p,
		Subject: []Subject{{Name: repo, Digest: map[string]string{"gitCommit": commit}}}}
}

// Commit returns the commit a Statement is about.
func (s Statement) Commit() string {
	if len(s.Subject) != 1 {
		return ""
	}
	return s.Subject[0].Digest["gitCommit"]
}

// PAE is DSSE's pre-authentication encoding of a payload: what is signed.
func PAE(payloadType string, payload []byte) []byte {
	return []byte("DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(payload)) + " " + string(payload))
}

// IsInTotoPAE reports whether msg is the DSSE encoding of an in-toto payload, at most MaxPayload:
// the only thing a gateway signs.
func IsInTotoPAE(msg []byte) bool {
	prefix := "DSSEv1 " + strconv.Itoa(len(PayloadType)) + " " + PayloadType + " "
	rest, ok := strings.CutPrefix(string(msg), prefix)
	if !ok {
		return false
	}
	n, body, ok := strings.Cut(rest, " ")
	size, err := strconv.Atoi(n)
	return ok && err == nil && size == len(body) && size <= MaxPayload && strconv.Itoa(size) == n
}

// KeyID is a public key's id: the hex SHA-256 of its raw bytes.
func KeyID(pub ed25519.PublicKey) string {
	d := sha256.Sum256(pub)
	return hex.EncodeToString(d[:])
}

// Bundle is a Sigstore bundle holding one DSSE envelope, verified by a public key.
type Bundle struct {
	MediaType            string               `json:"mediaType"`
	VerificationMaterial VerificationMaterial `json:"verificationMaterial"`
	DSSEEnvelope         Envelope             `json:"dsseEnvelope"`
}

// VerificationMaterial names the key that verifies a Bundle.
type VerificationMaterial struct {
	PublicKey struct {
		Hint string `json:"hint"`
	} `json:"publicKey"`
}

// Envelope is a DSSE envelope.
type Envelope struct {
	Payload     string      `json:"payload"`
	PayloadType string      `json:"payloadType"`
	Signatures  []Signature `json:"signatures"`
}

// Signature is one DSSE signature.
type Signature struct {
	Sig   string `json:"sig"`
	KeyID string `json:"keyid"`
}

// Payload encodes a Statement as a DSSE payload.
func Payload(s Statement) ([]byte, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxPayload {
		return nil, fmt.Errorf("proof: the statement is %d bytes, over %d", len(b), MaxPayload)
	}
	return b, nil
}

// NewBundle packages a signed payload.
func NewBundle(payload []byte, keyID string, sig []byte) Bundle {
	b := Bundle{MediaType: BundleType, DSSEEnvelope: Envelope{Payload: base64.StdEncoding.EncodeToString(payload), PayloadType: PayloadType,
		Signatures: []Signature{{Sig: base64.StdEncoding.EncodeToString(sig), KeyID: keyID}}}}
	b.VerificationMaterial.PublicKey.Hint = keyID
	return b
}

// Key is a public key the org recorded, by id, and whether it is revoked.
type Key struct {
	ID      string
	Public  ed25519.PublicKey
	Revoked bool
}

// Errors from Verify.
var (
	ErrFormat     = errors.New("proof: not a lucy proof bundle")
	ErrUnknownKey = errors.New("proof: the key is not one the org recorded")
	ErrRevoked    = errors.New("proof: the key is revoked")
	ErrSignature  = errors.New("proof: the signature does not verify")
)

// Verify checks a bundle's signature with keys, the org's recorded keys by id, and returns its
// Statement. A key that is unknown or revoked fails it, as does anything not in lucy's format.
func Verify(raw []byte, keys map[string]Key) (Statement, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var b Bundle
	if err := dec.Decode(&b); err != nil || dec.More() {
		return Statement{}, ErrFormat
	}
	env := b.DSSEEnvelope
	if b.MediaType != BundleType || env.PayloadType != PayloadType || len(env.Signatures) != 1 || env.Signatures[0].KeyID != b.VerificationMaterial.PublicKey.Hint {
		return Statement{}, ErrFormat
	}
	payload, err1 := base64.StdEncoding.DecodeString(env.Payload)
	sig, err2 := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err1 != nil || err2 != nil || len(payload) > MaxPayload {
		return Statement{}, ErrFormat
	}
	k, ok := keys[env.Signatures[0].KeyID]
	switch {
	case !ok || len(k.Public) != ed25519.PublicKeySize || KeyID(k.Public) != k.ID:
		return Statement{}, ErrUnknownKey
	case !ed25519.Verify(k.Public, PAE(env.PayloadType, payload), sig):
		return Statement{}, ErrSignature
	case k.Revoked:
		return Statement{}, ErrRevoked
	}
	var s Statement
	if err := json.Unmarshal(payload, &s); err != nil || s.Type != StatementType || s.PredicateType != PredicateType || s.Commit() == "" ||
		s.Predicate.KeyID != k.ID {
		return Statement{}, ErrFormat
	}
	return s, nil
}

// ProofKind is the predicate's kind, KindPush for a proof made before kinds were named.
func (p Predicate) ProofKind() string {
	if p.Kind == "" {
		return KindPush
	}
	return p.Kind
}
