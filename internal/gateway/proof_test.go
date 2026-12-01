package gateway_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/proof"
)

// The oracle is LUCY-VAL-007 and LUCY-CRED-003: the org's gateway signs a proof only for the
// daemon's proof capability of that org, only a DSSE encoding of an in-toto statement, with the
// org's key, which never leaves it; any other request is refused and recorded.

type fixedSigner struct{ key ed25519.PrivateKey }

func (s fixedSigner) ProofKey(org string) (ed25519.PrivateKey, error) {
	return append(ed25519.PrivateKey(nil), s.key...), nil
}

var testKey = ed25519.NewKeyFromSeed([]byte(strings.Repeat("k", ed25519.SeedSize)))

func proofFixture(t *testing.T) (*fixture, string) {
	f := open(t, func(c *gateway.Config) { c.Signer = fixedSigner{testKey} })
	tok := "lcap_" + strings.TrimPrefix(token(t), "test_")
	f.verifier.mu.Lock()
	f.verifier.tokens[tok] = capability.Capability{ID: "c0ffee0000000002", Org: "acme", Run: capability.ProofPrefix + "acme", Routes: []string{capability.ProofRoute}}
	f.verifier.mu.Unlock()
	return f, tok
}

func (f *fixture) proofCall(method, path, tok string, body string) (int, gateway.ProofKey) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.front.URL+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set(gateway.CapabilityHeader, tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var k gateway.ProofKey
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&k); err != nil {
			f.t.Fatal(err)
		}
	}
	return resp.StatusCode, k
}

func TestTheGatewaySignsProofsForTheDaemonOnly(t *testing.T) {
	f, tok := proofFixture(t)
	pub := testKey.Public().(ed25519.PublicKey)
	status, k := f.proofCall(http.MethodGet, gateway.ProofKeyPath, tok, "")
	if status != http.StatusOK || k.KeyID != proof.KeyID(pub) || k.Signature != "" {
		t.Fatalf("the key: %d %+v", status, k)
	}
	msg := proof.PAE(proof.PayloadType, []byte(`{"_type":"https://in-toto.io/Statement/v1"}`))
	status, k = f.proofCall(http.MethodPost, gateway.ProofSignPath, tok, string(msg))
	sig, _ := base64.StdEncoding.DecodeString(k.Signature)
	if status != http.StatusOK || !ed25519.Verify(pub, msg, sig) {
		t.Fatalf("the signature: %d %+v", status, k)
	}
	if strings.Contains(strings.Join(f.events(), ","), "gateway.denied") {
		t.Fatalf("a signing was refused: %v", f.events())
	}
	for name, c := range map[string]struct {
		method, path, tok, body string
		want                    int
	}{
		"no capability":          {http.MethodPost, gateway.ProofSignPath, "", string(msg), http.StatusUnauthorized},
		"a run's capability":     {http.MethodPost, gateway.ProofSignPath, f.cap, string(msg), http.StatusForbidden},
		"anything but in-toto":   {http.MethodPost, gateway.ProofSignPath, tok, "sign this commit", http.StatusBadRequest},
		"another payload type":   {http.MethodPost, gateway.ProofSignPath, tok, string(proof.PAE("text/plain", []byte("x"))), http.StatusBadRequest},
		"a GET to the sign path": {http.MethodGet, gateway.ProofSignPath, tok, "", http.StatusMethodNotAllowed},
	} {
		if status, _ := f.proofCall(c.method, c.path, c.tok, c.body); status != c.want {
			t.Errorf("%s: %d, want %d", name, status, c.want)
		}
	}
	if n := strings.Count(strings.Join(f.events(), ","), "gateway.denied"); n != 5 {
		t.Fatalf("refusals recorded %d: %v", n, f.events())
	}
}

func TestAGatewayWithoutASignerSignsNothing(t *testing.T) {
	f2 := open(t, nil)
	tok := "lcap_" + strings.TrimPrefix(token(t), "test_")
	f2.verifier.tokens[tok] = capability.Capability{ID: "c0ffee0000000003", Org: "acme", Run: capability.ProofPrefix + "acme", Routes: []string{capability.ProofRoute}}
	if status, _ := f2.proofCall(http.MethodGet, gateway.ProofKeyPath, tok, ""); status != http.StatusNotFound {
		t.Fatalf("%d", status)
	}
}
