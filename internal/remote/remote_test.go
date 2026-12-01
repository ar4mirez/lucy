package remote_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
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

// Pairing as decided: a code is single-use, works for five minutes, is recorded only as its
// SHA-256, and a new one replaces the outstanding one; five wrong codes cancel it.
func TestPairing(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if _, _, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", "ABCDE-FGHIJ", now); !errors.Is(err, remote.ErrNoOffer) {
		t.Fatalf("no offer: %v", err)
	}
	o, err := remote.Offer(ctx, s, "local/uid/1000", " phone ", []api.Scope{api.ScopeRead, api.ScopeDecide, api.ScopeRead}, now)
	code := o.Code
	if err != nil || len(code) != 10 || !o.Expires.Equal(now.Add(remote.OfferTTL)) || o.Name != "phone" ||
		!slices.Equal(o.Scopes, []api.Scope{api.ScopeDecide, api.ScopeRead}) {
		t.Fatalf("offer %+v %v", o, err)
	}
	evs, err := s.ReadStream(ctx, remote.Stream, 0, 10)
	if err != nil || strings.Contains(string(evs[len(evs)-1].Payload), code) {
		t.Fatalf("the code itself was recorded: %v", err)
	}
	// Four wrong codes leave the offer open; the right one, typed loosely, pairs once.
	for range remote.MaxPairFailures - 1 {
		if _, _, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", "AAAAAAAAAA", now); !errors.Is(err, remote.ErrWrongCode) {
			t.Fatalf("a wrong code: %v", err)
		}
	}
	loose := strings.ToLower(code[:5]) + " - " + code[5:]
	id, cred, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", loose, now.Add(time.Minute))
	if err != nil || !strings.HasPrefix(cred, remote.CredentialPrefix) {
		t.Fatalf("pair %q %v", id, err)
	}
	d, ok, err := remote.Lookup(ctx, s, cred)
	if err != nil || !ok || d.ID != id || d.Name != o.Name || !slices.Equal(d.Scopes, o.Scopes) {
		t.Fatalf("the paired device %+v %v %v", d, ok, err)
	}
	if _, _, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", code, now.Add(time.Minute)); !errors.Is(err, remote.ErrNoOffer) {
		t.Fatalf("a code used twice: %v", err)
	}
	// Five wrong codes cancel an offer: its right code no longer pairs.
	o2, _ := remote.Offer(ctx, s, "local/uid/1000", "laptop", []api.Scope{api.ScopeRead}, now)
	for range remote.MaxPairFailures {
		_, _, _ = remote.Pair(ctx, s, "https/pair/127.0.0.1", "BBBBBBBBBB", now)
	}
	if _, _, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", o2.Code, now); !errors.Is(err, remote.ErrNoOffer) {
		t.Fatalf("after five failures: %v", err)
	}
	// A new offer replaces the outstanding one; an expired one does not pair.
	old, _ := remote.Offer(ctx, s, "local/uid/1000", "a", nil, now)
	fresh, _ := remote.Offer(ctx, s, "local/uid/1000", "b", nil, now)
	if _, _, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", old.Code, now); !errors.Is(err, remote.ErrWrongCode) {
		t.Fatalf("a replaced code: %v", err)
	}
	if _, _, err := remote.Pair(ctx, s, "https/pair/127.0.0.1", fresh.Code, now.Add(remote.OfferTTL)); !errors.Is(err, remote.ErrExpired) {
		t.Fatalf("an expired code: %v", err)
	}
	// Never admin, even offered.
	if _, err := remote.Offer(ctx, s, "local/uid/1000", "x", []api.Scope{api.ScopeAdmin}, now); !errors.Is(err, remote.ErrInvalid) {
		t.Fatalf("an admin offer: %v", err)
	}
	// Last use is recorded at most once an hour.
	before, _ := s.Head(ctx)
	for range 3 {
		d, _, _ = remote.Lookup(ctx, s, cred)
		if err := remote.MarkUsed(ctx, s, d, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := s.Head(ctx)
	d, _, _ = remote.Lookup(ctx, s, cred)
	if after-before != 1 || d.LastUsed.IsZero() || d.PairedAt.IsZero() {
		t.Fatalf("uses recorded %d, last used %v, paired %v", after-before, d.LastUsed, d.PairedAt)
	}
}
