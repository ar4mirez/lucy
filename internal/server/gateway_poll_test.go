package server

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
)

// The daemon's repeated, unchanged poll of a pull request is on record once; anything else it
// sends, and everything a run sends, is recorded every time (LUCY-CRED-004, LUCY-API-005).
func TestForgePollsAreRecordedOnChange(t *testing.T) {
	var status atomic.Int64
	status.Store(http.StatusOK)
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(up.Close)
	_, port, _ := strings.Cut(strings.TrimPrefix(up.URL, "https://"), ":")
	forge := gateway.Route{Name: "forge", For: gateway.DaemonOnly, Upstream: "https://example.com:" + port, Credential: "github",
		Allow: []gateway.Rule{{Methods: gateway.Methods, Path: "/"}}}
	ordinary := forge
	ordinary.Name, ordinary.For = "ordinary", ""
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": {forge, ordinary}}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	rec := gateway.Remote{Client: f.client}
	routes, err := rec.Routes(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	runToken := leaseCapability(t, f)
	forgeToken, _, err := f.srv.opts.Capabilities.IssueForge(ctx, "acme", "forge")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	loop := netip.MustParseAddr("127.0.0.1")
	g, err := gateway.New(gateway.Config{Org: "acme", Recorder: rec, Routes: routes, Credentials: gwCreds{"acme/github": []byte("fixture-forge-credential")},
		Resolver: gwResolver{"example.com": {loop}}, TLS: &tls.Config{RootCAs: pool},
		Addresses: func(netip.Addr) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	front := httptest.NewServer(g)
	t.Cleanup(front.Close)

	var after int64
	// added returns the events appended since it was last asked, by type.
	added := func() []string {
		t.Helper()
		var types []string
		if err := f.store.Replay(ctx, after, func(e eventstore.Event) error {
			after = e.Seq
			types = append(types, e.Type)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(types)
		return types
	}
	call := func(path, token string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, front.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(gateway.CapabilityHeader, token)
		res, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != int(status.Load()) {
			t.Fatalf("GET %s: status %d, want %d", path, res.StatusCode, status.Load())
		}
	}
	full := []string{"api.command", "api.command", "api.command", "gateway.completed", "gateway.forwarded", "policy.decision"}
	changed := []string{"api.command", "gateway.completed"}
	head := strings.Repeat("a", 40)
	polled := []string{"/forge/repos/o/r/pulls/1", "/forge/repos/o/r/compare/main..." + head,
		"/forge/repos/o/r/commits/" + head + "/check-runs", "/forge/repos/o/r/commits/" + head + "/status",
		"/forge/repos/o/r/pulls/1/commits", "/forge/repos/o/r/rules/branches/main"}
	added()
	for _, path := range polled {
		call(path, forgeToken)
		if got := added(); !slices.Equal(got, full) {
			t.Fatalf("first poll of %s recorded %v", path, got)
		}
		for range 3 {
			call(path, forgeToken)
		}
		if got := added(); len(got) != 0 {
			t.Fatalf("unchanged polls of %s recorded %v", path, got)
		}
	}
	// A change in how it ends is one record; staying so, none; recovering, one.
	for _, s := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusOK} {
		status.Store(int64(s))
		call(polled[0], forgeToken)
		if got := added(); !slices.Equal(got, changed) {
			t.Fatalf("status %d recorded %v", s, got)
		}
		call(polled[0], forgeToken)
		if got := added(); len(got) != 0 {
			t.Fatalf("a repeated status %d recorded %v", s, got)
		}
	}
	// A run's requests, and the daemon's reads that are not a poll, are recorded every time.
	for name, c := range map[string]struct{ path, token string }{
		"a run":           {"/ordinary/repos/o/r/pulls/1", runToken},
		"not a poll path": {"/forge/repos/o/r/issues/1", forgeToken},
	} {
		for range 2 {
			call(c.path, c.token)
			if got := added(); !slices.Equal(got, full) {
				t.Fatalf("%s recorded %v", name, got)
			}
		}
	}
	// A new config's reads are recorded afresh.
	if err := f.srv.opts.Gateways.SetRoutes(map[string][]gateway.Route{"acme": {forge, ordinary}}); err != nil {
		t.Fatal(err)
	}
	call(polled[0], forgeToken)
	if got := added(); !slices.Equal(got, full) {
		t.Fatalf("the first poll after a reload recorded %v", got)
	}
}
