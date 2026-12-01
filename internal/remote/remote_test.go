package remote_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/remote"
)

// The oracle is the remote transport as decided (LUCY-VIEW-006, LUCY-SEC-006): off by default,
// loopback or explicitly named tailnet addresses only, never 0.0.0.0; a self-signed certificate
// whose fingerprint devices pin; device credentials stored hashed, scoped, revocable and recorded;
// rate limits per device and on failed authentications.

func TestBinds(t *testing.T) {
	ok, err := remote.Binds([]string{"127.0.0.1:7443", " [::1]:7443", "100.64.0.1:7443", "100.127.255.254:1", "[fd7a:115c:a1e0::1]:7443"})
	if err != nil || len(ok) != 5 {
		t.Fatalf("%v %v", ok, err)
	}
	for _, bad := range []string{
		"0.0.0.0:7443", "[::]:7443", "192.168.1.10:7443", "10.0.0.1:7443", "100.128.0.1:7443", "100.63.255.255:7443",
		"8.8.8.8:443", "[fd7a:115c:a1e1::1]:7443", "localhost:7443", "127.0.0.1", "127.0.0.1:0", "[fe80::1%eth0]:7443", ":7443",
	} {
		if _, err := remote.Binds([]string{bad}); !errors.Is(err, remote.ErrBind) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := remote.Binds([]string{"127.0.0.1:7443", "127.0.0.1:7443"}); !errors.Is(err, remote.ErrBind) {
		t.Error("the same address twice")
	}
	if b, err := remote.Binds(nil); err != nil || len(b) != 0 {
		t.Error("no address is off, not an error")
	}
}

func TestCertIsMadeOnceAndKept(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "remote")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ips := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("100.101.102.103")}
	c1, err := remote.LoadOrCreate(dir, ips, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c1.Fingerprint, "sha256:") || len(c1.Fingerprint) != 7+64 || c1.Fingerprint != remote.Fingerprint(c1.TLS.Certificate[0]) {
		t.Fatalf("fingerprint %q", c1.Fingerprint)
	}
	if len(c1.TLS.Leaf.IPAddresses) != 2 || !c1.NotAfter.After(now.Add(365*24*time.Hour)) {
		t.Fatalf("leaf %v %v", c1.TLS.Leaf.IPAddresses, c1.NotAfter)
	}
	key, err := os.Stat(filepath.Join(dir, "key.pem"))
	if err != nil || key.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v %v", key, err)
	}
	// Started again, even on other addresses, the daemon keeps the certificate devices pinned.
	c2, err := remote.LoadOrCreate(dir, []netip.Addr{netip.MustParseAddr("127.0.0.2")}, now.Add(time.Hour))
	if err != nil || c2.Fingerprint != c1.Fingerprint {
		t.Fatalf("reloaded %q %v", c2.Fingerprint, err)
	}
	// Half a certificate, or a directory others can read, is refused rather than replaced.
	if err := os.Remove(filepath.Join(dir, "cert.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.LoadOrCreate(dir, ips, now); err == nil {
		t.Fatal("a key without its certificate was accepted")
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.LoadOrCreate(open, ips, now); err == nil {
		t.Fatal("a directory others can read was used")
	}
}

func openStore(t *testing.T) *eventstore.Store {
	t.Helper()
	reg, err := eventstore.NewRegistry(remote.Payloads()...)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := eventstore.Open(context.Background(), filepath.Join(dir, "events.db"),
		eventstore.Options{Registry: reg, Projectors: []eventstore.Projector{remote.Projector{}}, SnapshotDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestDevices(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	id, cred, err := remote.Register(ctx, s, "local/uid/1000", "phone", []api.Scope{api.ScopeRead, api.ScopeDecide, api.ScopeRead})
	if err != nil || !strings.HasPrefix(id, "dev-") || !strings.HasPrefix(cred, remote.CredentialPrefix) || len(cred) < 40 {
		t.Fatalf("%q %q %v", id, cred, err)
	}
	// The log keeps the credential's SHA-256, never the credential.
	evs, err := s.ReadStream(ctx, remote.Stream, 0, 10)
	if err != nil || len(evs) != 1 || strings.Contains(string(evs[0].Payload), cred) || !strings.Contains(string(evs[0].Payload), remote.HashCredential(cred)) {
		t.Fatalf("recorded %v %v", evs, err)
	}
	d, ok, err := remote.Lookup(ctx, s, cred)
	if err != nil || !ok || d.ID != id || d.Name != "phone" || len(d.Scopes) != 2 {
		t.Fatalf("lookup %+v %v %v", d, ok, err)
	}
	for _, wrong := range []string{"", cred + "x", strings.TrimPrefix(cred, remote.CredentialPrefix), remote.HashCredential(cred)} {
		if _, ok, _ := remote.Lookup(ctx, s, wrong); ok {
			t.Fatalf("%q looked up a device", wrong)
		}
	}
	// A device may never hold admin, a runner's or a gateway's scope.
	for _, sc := range []api.Scope{api.ScopeAdmin, api.ScopeRun, api.ScopeGateway} {
		if _, _, err := remote.Register(ctx, s, "local/uid/1000", "x", []api.Scope{api.ScopeRead, sc}); !errors.Is(err, remote.ErrInvalid) {
			t.Errorf("%s: %v", sc, err)
		}
	}
	// Revoked, its credential no longer works; revoking again changes nothing.
	if already, err := remote.Revoke(ctx, s, "local/uid/1000", id); err != nil || already {
		t.Fatalf("revoke %v %v", already, err)
	}
	if _, ok, _ := remote.Lookup(ctx, s, cred); ok {
		t.Fatal("a revoked device's credential still works")
	}
	if already, err := remote.Revoke(ctx, s, "local/uid/1000", id); err != nil || !already {
		t.Fatalf("revoke again %v %v", already, err)
	}
	if _, err := remote.Revoke(ctx, s, "local/uid/1000", "dev-0000000000000000"); !errors.Is(err, remote.ErrNoDevice) {
		t.Fatalf("an unknown device %v", err)
	}
	ds, err := remote.List(ctx, s)
	if err != nil || len(ds) != 1 || !ds[0].Revoked {
		t.Fatalf("list %+v %v", ds, err)
	}
}

func TestLimiter(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	l := remote.NewLimiter(1.0/60, 3, func() time.Time { return now })
	for i := range 3 {
		if !l.Allow("a") {
			t.Fatalf("call %d refused", i)
		}
	}
	if l.Allow("a") || !l.Blocked("a") {
		t.Fatal("a fourth call within the burst was allowed")
	}
	if !l.Allow("b") {
		t.Fatal("another key shares the first one's bucket")
	}
	now = now.Add(time.Minute)
	if !l.Allow("a") || l.Allow("a") {
		t.Fatal("a minute earns exactly one call")
	}
}
