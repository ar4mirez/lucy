package proof_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/proof"
)

// The oracle is the audit export's contract (LUCY-OPS-004): an in-toto statement about the export
// file, in lucy's Sigstore bundle, signed with the org's proof key; its predicate type is its own,
// so a proof never passes for an export and an export never passes for a proof.

const exportSum = "ab12000000000000000000000000000000000000000000000000000000000000"

func signedExport(t *testing.T, k ed25519.PrivateKey, edit func(*proof.AuditStatement)) []byte {
	t.Helper()
	s := proof.NewAuditStatement("lucy-audit-20261202T000000Z.jsonl", exportSum, proof.AuditPredicate{Org: "acme", Entries: 40,
		Head: strings.Repeat("c", 64), ThroughSeq: 41, KeyID: proof.KeyID(pub(k)), Signed: "2026-12-02T00:00:00Z"})
	if edit != nil {
		edit(&s)
	}
	payload, err := proof.AuditPayload(s)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(proof.NewBundle(payload, proof.KeyID(pub(k)), ed25519.Sign(k, proof.PAE(proof.PayloadType, payload))))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestVerifyAudit(t *testing.T) {
	s, err := proof.VerifyAudit(signedExport(t, key1, nil), keys(false))
	if err != nil || s.Subject[0].Digest["sha256"] != exportSum || s.Predicate.Entries != 40 || s.Predicate.ThroughSeq != 41 {
		t.Fatalf("a good export: %+v, %v", s, err)
	}
	for name, c := range map[string]struct {
		raw  []byte
		keys map[string]proof.Key
		want error
	}{
		"another key":         {signedExport(t, key2, nil), keys(false), proof.ErrUnknownKey},
		"a revoked key":       {signedExport(t, key1, nil), keys(true), proof.ErrRevoked},
		"a proof, not one":    {signed(t, key1, nil), keys(false), proof.ErrFormat},
		"no subject digest":   {signedExport(t, key1, func(s *proof.AuditStatement) { s.Subject[0].Digest = map[string]string{} }), keys(false), proof.ErrFormat},
		"two subjects":        {signedExport(t, key1, func(s *proof.AuditStatement) { s.Subject = append(s.Subject, s.Subject[0]) }), keys(false), proof.ErrFormat},
		"the wrong key id":    {signedExport(t, key1, func(s *proof.AuditStatement) { s.Predicate.KeyID = proof.KeyID(pub(key2)) }), keys(false), proof.ErrFormat},
		"a proof's predicate": {signedExport(t, key1, func(s *proof.AuditStatement) { s.PredicateType = proof.PredicateType }), keys(false), proof.ErrFormat},
	} {
		if _, err := proof.VerifyAudit(c.raw, c.keys); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// A changed payload no longer matches its signature.
	var b proof.Bundle
	if err := json.Unmarshal(signedExport(t, key1, nil), &b); err != nil {
		t.Fatal(err)
	}
	payload, _ := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Payload)
	b.DSSEEnvelope.Payload = base64.StdEncoding.EncodeToString([]byte(strings.Replace(string(payload), `"entries":40`, `"entries":41`, 1)))
	raw, _ := json.Marshal(b)
	if _, err := proof.VerifyAudit(raw, keys(false)); !errors.Is(err, proof.ErrSignature) {
		t.Errorf("a changed payload: %v", err)
	}
	// An export never passes for a proof.
	if _, err := proof.Verify(signedExport(t, key1, nil), keys(false)); !errors.Is(err, proof.ErrFormat) {
		t.Errorf("an export verified as a proof: %v", err)
	}
}
