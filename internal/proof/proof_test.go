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

// The oracles are the DSSE v1 protocol (its pre-authentication encoding, with the specification's
// worked example), the in-toto Statement v1 and Sigstore bundle v0.3 field names, and LUCY-VAL-007:
// a proof verifies only with a key the org recorded and has not revoked, and only as signed.

func TestPAEIsDSSEv1(t *testing.T) {
	// The DSSE specification's example: PAE("http://example.com/HelloWorld", "hello world").
	if got := string(proof.PAE("http://example.com/HelloWorld", []byte("hello world"))); got != "DSSEv1 29 http://example.com/HelloWorld 11 hello world" {
		t.Fatalf("PAE = %q", got)
	}
	if !proof.IsInTotoPAE(proof.PAE(proof.PayloadType, []byte(`{"a": "b c"}`))) {
		t.Fatal("an in-toto PAE was not recognised")
	}
	for name, msg := range map[string]string{
		"another payload type": string(proof.PAE("text/plain", []byte("x"))),
		"a wrong length":       "DSSEv1 28 application/vnd.in-toto+json 5 abc",
		"a padded length":      "DSSEv1 28 application/vnd.in-toto+json 03 abc",
		"raw bytes":            "sign me",
		"too long":             string(proof.PAE(proof.PayloadType, []byte(strings.Repeat("x", proof.MaxPayload+1)))),
	} {
		if proof.IsInTotoPAE([]byte(msg)) {
			t.Errorf("%s was taken for an in-toto PAE", name)
		}
	}
}

// fixed test keys, from fixed seeds.
var (
	key1 = ed25519.NewKeyFromSeed([]byte(strings.Repeat("1", ed25519.SeedSize)))
	key2 = ed25519.NewKeyFromSeed([]byte(strings.Repeat("2", ed25519.SeedSize)))
)

func pub(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

const commit = "0123456789abcdef0123456789abcdef01234567"

func signed(t *testing.T, k ed25519.PrivateKey, edit func(*proof.Predicate)) []byte {
	t.Helper()
	p := proof.Predicate{Org: "acme", Runway: "web", Run: "f1#1", Branch: "lucy/f1-1", KeyID: proof.KeyID(pub(k)), Decision: 7}
	if edit != nil {
		edit(&p)
	}
	payload, err := proof.Payload(proof.NewStatement("acme/web", commit, p))
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(k, proof.PAE(proof.PayloadType, payload))
	raw, err := json.Marshal(proof.NewBundle(payload, proof.KeyID(pub(k)), sig))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func keys(revoked bool) map[string]proof.Key {
	return map[string]proof.Key{proof.KeyID(pub(key1)): {ID: proof.KeyID(pub(key1)), Public: pub(key1), Revoked: revoked}}
}

func TestABundleIsSigstoreShaped(t *testing.T) {
	var b map[string]any
	if err := json.Unmarshal(signed(t, key1, nil), &b); err != nil {
		t.Fatal(err)
	}
	env := b["dsseEnvelope"].(map[string]any)
	hint := b["verificationMaterial"].(map[string]any)["publicKey"].(map[string]any)["hint"]
	if b["mediaType"] != "application/vnd.dev.sigstore.bundle.v0.3+json" || env["payloadType"] != "application/vnd.in-toto+json" ||
		hint != proof.KeyID(pub(key1)) {
		t.Fatalf("bundle %v", b)
	}
	payload, _ := base64.StdEncoding.DecodeString(env["payload"].(string))
	var st map[string]any
	if err := json.Unmarshal(payload, &st); err != nil {
		t.Fatal(err)
	}
	subject := st["subject"].([]any)[0].(map[string]any)
	if st["_type"] != "https://in-toto.io/Statement/v1" || subject["digest"].(map[string]any)["gitCommit"] != commit {
		t.Fatalf("statement %v", st)
	}
}

func TestVerify(t *testing.T) {
	st, err := proof.Verify(signed(t, key1, nil), keys(false))
	if err != nil || st.Commit() != commit || st.Predicate.Run != "f1#1" {
		t.Fatalf("%+v %v", st, err)
	}
	tampered := strings.Replace(string(signed(t, key1, nil)), `"payload":"`, `"payload":"e`, 1)
	for name, c := range map[string]struct {
		raw  []byte
		keys map[string]proof.Key
		want error
	}{
		"a revoked key":              {signed(t, key1, nil), keys(true), proof.ErrRevoked},
		"a key the org did not have": {signed(t, key2, nil), keys(false), proof.ErrUnknownKey},
		"a changed payload":          {[]byte(tampered), keys(false), nil},
		"another key id in the body": {signed(t, key1, func(p *proof.Predicate) { p.KeyID = "x" }), keys(false), proof.ErrFormat},
		"an unknown field":           {[]byte(strings.Replace(string(signed(t, key1, nil)), `{"mediaType"`, `{"x":1,"mediaType"`, 1)), keys(false), proof.ErrFormat},
	} {
		_, err := proof.Verify(c.raw, c.keys)
		if err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A record whose key id does not match its public key is not a key.
	bad := keys(false)
	k := bad[proof.KeyID(pub(key1))]
	k.Public = pub(key2)
	bad[k.ID] = k
	if _, err := proof.Verify(signed(t, key1, nil), bad); !errors.Is(err, proof.ErrUnknownKey) {
		t.Fatalf("a mismatched key record: %v", err)
	}
}
