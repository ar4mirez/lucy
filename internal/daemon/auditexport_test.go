package daemon

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/proof"
)

// The oracle is the audit export (LUCY-OPS-004, offline export and verification): the chain,
// verified as written, in a new 0600 file in a directory the owner names by backup.copy's rules,
// with a bundle beside it whose statement, signed by the org's gateway with its proof key, names
// that file's SHA-256, entries and head; both verify with no daemon. A failed export leaves nothing.
func TestAuditExportIsSignedAndVerifiesOffline(t *testing.T) {
	f := newPushFixture(t, false)
	ctx := context.Background()
	// The result names the destination by its real path; a temporary directory can be reached
	// through a link (on macOS, /var is /private/var).
	dest, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var res api.AuditExportResult
	if err := f.c.Call(ctx, api.MethodAuditExport, api.AuditExportParams{Org: "acme", To: dest}, &res); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{res.File, res.Bundle} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o600 || filepath.Dir(p) != dest {
			t.Fatalf("%s: %v, %v", p, fi, err)
		}
	}
	data, err := os.ReadFile(res.File)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	rep, err := audit.VerifyJSONL(strings.NewReader(string(data)))
	if err != nil || rep.Entries != res.Entries || rep.Head != res.Head || res.Entries == 0 || hex.EncodeToString(sum[:]) != res.SHA256 {
		t.Fatalf("the export: %+v, %v; result %+v", rep, err, res)
	}
	raw, err := os.ReadFile(res.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	pub := proofTestKey.Public().(ed25519.PublicKey)
	id := proof.KeyID(pub)
	st, err := proof.VerifyAudit(raw, map[string]proof.Key{id: {ID: id, Public: pub}})
	if err != nil || st.Subject[0].Name != filepath.Base(res.File) || st.Subject[0].Digest["sha256"] != res.SHA256 ||
		st.Predicate.Entries != res.Entries || st.Predicate.Head != res.Head || st.Predicate.Org != "acme" || res.KeyID != id {
		t.Fatalf("the signed statement %+v, %v", st, err)
	}
	evs, err := f.c.Events(ctx, api.EventsParams{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	recorded := 0
	for _, e := range evs.Events {
		if e.Type == (audit.Exported{}).EventType() && strings.Contains(string(e.Payload), res.SHA256) {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("the export was recorded %d times", recorded)
	}

	// Refused: a relative path (backup.copy's rules, which backup's tests cover in full), and an org
	// whose gateway is not running, which leaves nothing behind.
	if err := f.c.Call(ctx, api.MethodAuditExport, api.AuditExportParams{Org: "acme", To: "exports"}, &res); err == nil || !strings.Contains(err.Error(), "to") {
		t.Errorf("a relative path: %v", err)
	}
	empty := t.TempDir()
	if err := f.c.Call(ctx, api.MethodAuditExport, api.AuditExportParams{Org: "globex", To: empty}, &res); err == nil {
		t.Fatal("an export signed by an org with no gateway")
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("a failed export left %v", entries)
	}
}

// A name that is not an org name is refused before anything is done for it: no capability is
// issued, no gateway socket is dialled, no key is recorded and no file is written.
func TestAuditExportRefusesANameThatIsNotAnOrg(t *testing.T) {
	f := newPushFixture(t, false)
	ctx := context.Background()
	count := func() (n int) {
		evs, err := f.c.Events(ctx, api.EventsParams{Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs.Events {
			if e.Type == "capability.issued" || e.Type == "proof.key" || e.Type == (audit.Exported{}).EventType() {
				n++
			}
		}
		return n
	}
	before := count()
	dest := t.TempDir()
	for _, org := range []string{"../../tmp/x", "acme/../acme", ".hidden", "a#b", "ac\nme", "..", strings.Repeat("a", 201)} {
		var res api.AuditExportResult
		err := f.c.Call(ctx, api.MethodAuditExport, api.AuditExportParams{Org: org, To: dest}, &res)
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams || !strings.Contains(err.Error(), "org") {
			t.Errorf("org %q: %v", org, err)
		}
	}
	if after := count(); after != before {
		t.Fatalf("a refused export left %d events", after-before)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatalf("a refused export left %v", entries)
	}
}
