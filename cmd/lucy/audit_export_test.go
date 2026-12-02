package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/proof"
)

// lucy audit verify --file checks an export with no daemon (LUCY-OPS-004): the chain from the file
// alone, and with --bundle and --key the signed statement about that very file.
func TestAuditVerifyAnExportOffline(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), "no-daemon")) // nothing listens: verify must not need it
	dir := t.TempDir()
	chain, err := os.ReadFile(filepath.Join("..", "..", "internal", "audit", "testdata", "audit-chain", "samples", "go.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "lucy-audit.jsonl")
	if err := os.WriteFile(file, chain, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := audit.VerifyJSONL(bytes.NewReader(chain))
	if err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed([]byte(strings.Repeat("e", ed25519.SeedSize)))
	other := ed25519.NewKeyFromSeed([]byte(strings.Repeat("f", ed25519.SeedSize)))
	pub := key.Public().(ed25519.PublicKey)
	sign := func(k ed25519.PrivateKey, data []byte, entries int) string {
		sum := sha256.Sum256(data)
		kp := k.Public().(ed25519.PublicKey)
		payload, err := proof.AuditPayload(proof.NewAuditStatement("lucy-audit.jsonl", hex.EncodeToString(sum[:]), proof.AuditPredicate{Org: "acme",
			Entries: entries, Head: rep.Head, ThroughSeq: 9, KeyID: proof.KeyID(kp), Signed: "2026-12-02T00:00:00Z"}))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(proof.NewBundle(payload, proof.KeyID(kp), ed25519.Sign(k, proof.PAE(proof.PayloadType, payload))))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "bundle.json")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b64 := base64.StdEncoding.EncodeToString(pub)
	run := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := runAudit(append([]string{"verify"}, args...), &out, &errb)
		return code, out.String() + errb.String()
	}
	if code, out := run("--file", file); code != 0 || !strings.Contains(out, "audit: verified") || !strings.Contains(out, "signature: not checked") {
		t.Fatalf("the chain alone: %d %s", code, out)
	}
	good := sign(key, chain, rep.Entries)
	if code, out := run("--file", file, "--bundle", good, "--key", b64); code != 0 || !strings.Contains(out, "signature: verified") ||
		!strings.Contains(out, proof.KeyID(pub)) {
		t.Fatalf("signed: %d %s", code, out)
	}
	for name, c := range map[string][]string{
		"another key signed it":       {"--file", file, "--bundle", sign(other, chain, rep.Entries), "--key", b64},
		"a statement on another file": {"--file", file, "--bundle", sign(key, append(append([]byte{}, chain...), '\n', '\n'), rep.Entries), "--key", b64},
		"another chain length":        {"--file", file, "--bundle", sign(key, chain, rep.Entries+1), "--key", b64},
	} {
		if code, out := run(c...); code != 1 || !strings.Contains(out, "signature: broken") {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	// A changed entry breaks the chain itself.
	tampered := filepath.Join(dir, "tampered.jsonl")
	if err := os.WriteFile(tampered, bytes.Replace(chain, []byte(`"`), []byte(`"x`), 3), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := run("--file", tampered); code != 1 || !strings.Contains(out, "audit: broken") {
		t.Errorf("a changed chain: %d %s", code, out)
	}
	for _, args := range [][]string{{"--bundle", good}, {"--file", file, "--bundle", good}, {"--file", file, "--key", b64},
		{"--file", file, "--socket", "/x"}} {
		if code, _ := run(args...); code != 2 {
			t.Errorf("%v: exit %d, want a usage error", args, code)
		}
	}
	if code, _ := run("--file", file, "--bundle", good, "--key", "bm90IGEga2V5"); code != 2 {
		t.Errorf("a key that is not a public key: %d", code)
	}
}
