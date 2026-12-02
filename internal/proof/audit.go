package proof

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// AuditPredicateType is the predicate of an audit export's statement (lucy audit export): a
// different type than a proof's, so neither can ever be taken for the other.
const AuditPredicateType = "https://lucy.dev/audit-export/v1"

// AuditStatement is the in-toto Statement an audit export is signed with: its subject is the
// export file, by its SHA-256.
type AuditStatement struct {
	Type          string         `json:"_type"`
	Subject       []Subject      `json:"subject"`
	PredicateType string         `json:"predicateType"`
	Predicate     AuditPredicate `json:"predicate"`
}

// AuditPredicate is what lucy attests about an export: the chain it holds, verified against the
// daemon's events when it was written.
type AuditPredicate struct {
	Org        string `json:"org"`         // the org whose key signs
	Entries    int    `json:"entries"`     // how many entries the file holds
	Head       string `json:"head"`        // the hash of the last entry
	ThroughSeq int64  `json:"through_seq"` // the last event the chain covers
	KeyID      string `json:"key_id"`
	Signed     string `json:"signed"` // when, RFC 3339 UTC
}

// NewAuditStatement is the statement for an export file name whose SHA-256 is sum.
func NewAuditStatement(name, sum string, p AuditPredicate) AuditStatement {
	return AuditStatement{Type: StatementType, Subject: []Subject{{Name: name, Digest: map[string]string{"sha256": sum}}},
		PredicateType: AuditPredicateType, Predicate: p}
}

// AuditPayload is an audit statement as signed: its JSON, at most MaxPayload.
func AuditPayload(s AuditStatement) ([]byte, error) {
	b, err := json.Marshal(s)
	if err == nil && len(b) > MaxPayload {
		err = ErrFormat
	}
	return b, err
}

// VerifyAudit checks an audit export's bundle with keys, by id, as Verify checks a proof, and
// returns its statement. A proof's bundle is not an export's, and fails it.
func VerifyAudit(raw []byte, keys map[string]Key) (AuditStatement, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var b Bundle
	if err := dec.Decode(&b); err != nil || dec.More() {
		return AuditStatement{}, ErrFormat
	}
	env := b.DSSEEnvelope
	if b.MediaType != BundleType || env.PayloadType != PayloadType || len(env.Signatures) != 1 || env.Signatures[0].KeyID != b.VerificationMaterial.PublicKey.Hint {
		return AuditStatement{}, ErrFormat
	}
	payload, err1 := base64.StdEncoding.DecodeString(env.Payload)
	sig, err2 := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err1 != nil || err2 != nil || len(payload) > MaxPayload {
		return AuditStatement{}, ErrFormat
	}
	k, ok := keys[env.Signatures[0].KeyID]
	switch {
	case !ok || len(k.Public) != ed25519.PublicKeySize || KeyID(k.Public) != k.ID:
		return AuditStatement{}, ErrUnknownKey
	case !ed25519.Verify(k.Public, PAE(env.PayloadType, payload), sig):
		return AuditStatement{}, ErrSignature
	case k.Revoked:
		return AuditStatement{}, ErrRevoked
	}
	pdec := json.NewDecoder(strings.NewReader(string(payload)))
	pdec.DisallowUnknownFields()
	var s AuditStatement
	if err := pdec.Decode(&s); err != nil || s.Type != StatementType || s.PredicateType != AuditPredicateType || len(s.Subject) != 1 ||
		s.Subject[0].Digest["sha256"] == "" || s.Predicate.KeyID != k.ID {
		return AuditStatement{}, ErrFormat
	}
	return s, nil
}
