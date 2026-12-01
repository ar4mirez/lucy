package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/proof"
)

// The oracle is LUCY-VAL-007 and the decision on key revocation: lucy proof shows a run's proof,
// verifies a bundle offline against the org's recorded keys, lists every key that ever signed, and
// lets the owner revoke one, after which its proofs no longer verify. The key is a fixed test key.
func TestProofCommands(t *testing.T) {
	key := ed25519.NewKeyFromSeed([]byte(strings.Repeat("c", ed25519.SeedSize)))
	pub := key.Public().(ed25519.PublicKey)
	id := proof.KeyID(pub)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	payload, err := proof.Payload(proof.NewStatement("acme/web", commit, proof.Predicate{Org: "acme", Runway: "web", Run: "f1#1", Branch: "lucy/f1-1", KeyID: id, Decision: 9}))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(proof.NewBundle(payload, id, ed25519.Sign(key, proof.PAE(proof.PayloadType, payload))))
	if err != nil {
		t.Fatal(err)
	}
	sock := startDaemonWith(t, func(db string) {
		ctx := context.Background()
		reg, err := daemon.Registry()
		if err != nil {
			t.Fatal(err)
		}
		st, err := eventstore.Open(ctx, db, eventstore.Options{Registry: reg, Projectors: daemon.Projectors(), SnapshotDir: filepath.Join(filepath.Dir(db), "state")})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if _, err := st.Append(ctx, proof.Stream("acme"), eventstore.NoStream, "daemon",
			proof.KeyRecorded{KeyID: id, PublicKey: base64.StdEncoding.EncodeToString(pub)},
			proof.Signed{Run: "f1#1", Commit: commit, KeyID: id, Decision: 9, Bundle: string(raw)}); err != nil {
			t.Fatal(err)
		}
	})
	code, out, errOut := lucy("proof", "show", "--socket", sock, "acme/f1#1")
	if code != 0 || !strings.Contains(out, "verified: true") || !strings.Contains(out, "commit: "+commit) {
		t.Fatalf("show: %d %q %q", code, out, errOut)
	}
	file := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := lucy("proof", "verify", "--socket", sock, "--org", "acme", file); code != 0 || !strings.Contains(out, "verified: true") ||
		!strings.Contains(out, "run: f1#1") {
		t.Fatalf("verify: %d %q %q", code, out, errOut)
	}
	if code, out, _ := lucy("proof", "key", "ls", "--socket", sock, "acme"); code != 0 || !strings.Contains(out, id+",") || !strings.Contains(out, ",false,") {
		t.Fatalf("key ls: %d %q", code, out)
	}
	if code, out, errOut := lucy("proof", "key", "revoke", "--socket", sock, "acme", id[:16], "leaked", "in", "a", "log"); code != 0 || out != "revoked: "+id+"\n" {
		t.Fatalf("revoke: %d %q %q", code, out, errOut)
	}
	if code, out, _ := lucy("proof", "verify", "--socket", sock, "--org", "acme", file); code != 1 || !strings.Contains(out, "revoked") {
		t.Fatalf("verify after the revocation: %d %q", code, out)
	}
	if code, out, _ := lucy("proof", "key", "ls", "--socket", sock, "acme"); code != 0 || !strings.Contains(out, ",true,leaked in a log") {
		t.Fatalf("key ls after the revocation: %d %q", code, out)
	}
	if code, _, errOut := lucy("proof", "key", "revoke", "--socket", sock, "acme", "0000000000000000"); code == 0 || !strings.Contains(errOut, "no proof key") {
		t.Fatalf("revoking an unknown key: %d %q", code, errOut)
	}
}
