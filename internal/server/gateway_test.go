package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/tower"
)

// A gateway process records through the API: the daemon decides each credential use from its own
// routes and records it, and the gateway forwards only on that decision. Credentials are made up by
// the test; the upstream is a local TLS server behind a fake resolver.

type gwCreds map[string][]byte

func (c gwCreds) Credential(_ context.Context, org, name string) ([]byte, error) {
	v, ok := c[org+"/"+name]
	if !ok {
		return nil, errors.New("none")
	}
	return bytes.Clone(v), nil
}

type gwResolver map[string][]netip.Addr

func (r gwResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := r[host]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

// withCapabilities gives the server a broker and a capability issuer the gateway recorder checks
// with, the way the daemon wires them.
func withCapabilities(o *Options) {
	o.Runs = runner.NewBroker(o.Store, nil)
	o.Capabilities = &capability.Issuer{Store: o.Store, Leases: o.Runs}
	o.Gateways.Capabilities = o.Capabilities
}

// leaseCapability queues a run of acme and leases it through the API, as a runner does, and
// returns the capability token the lease carries.
func leaseCapability(t *testing.T, f *fixture) string {
	t.Helper()
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	l, err := f.client.RunnerLease(ctx, api.LeaseParams{Runner: "r1", Org: "acme", TTLSeconds: 300})
	if err != nil || !l.Leased || !strings.HasPrefix(l.Run.Capability, capability.Prefix) {
		t.Fatalf("lease %+v, %v", l, err)
	}
	return l.Run.Capability
}

// withToken is an HTTP client that presents tok to the gateway, as a run's tools would.
func withToken(tok string) *http.Client {
	return &http.Client{Transport: tokenTransport{tok}}
}

type tokenTransport struct{ tok string }

func (t tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(gateway.CapabilityHeader, t.tok)
	return http.DefaultTransport.RoundTrip(r)
}

func TestGitHubAppRouteThroughTheAPI(t *testing.T) {
	app := &gateway.GitHubApp{AppIDEntry: "forge-id", PrivateKeyEntry: "forge-key", Installation: "repository",
		IdentityRepository: "fixture/project"}
	routes := []gateway.Route{{Name: "forge", Upstream: "https://api.github.com", For: gateway.DaemonOnly,
		GitHubApp: app, Allow: []gateway.Rule{{Methods: []string{http.MethodGet}, Path: "/repos/fixture/project"},
			{Methods: []string{http.MethodPost}, Path: "/graphql"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
	})
	rec := gateway.Remote{Client: f.client}
	got, err := rec.Routes(t.Context(), "acme")
	if err != nil || len(got) != 1 || got[0].GitHubApp == nil || *got[0].GitHubApp != *app || got[0].Credential != "" {
		t.Fatalf("unexpected App route returned by the daemon: %+v, %v", got, err)
	}
}

func TestGatewayRecordsThroughTheAPI(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok "+r.URL.Path+" auth="+r.Header.Get("Authorization"))
	}))
	t.Cleanup(up.Close)
	_, port, _ := strings.Cut(strings.TrimPrefix(up.URL, "https://"), ":")
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com:" + port, Credential: "github", Scope: "repo:acme/web",
		Prefix: "Bearer ", Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/repos/acme/web"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	tok := leaseCapability(t, f)
	hc := withToken(tok)
	rec := gateway.Remote{Client: f.client}
	got, err := rec.Routes(ctx, "acme")
	if err != nil || len(got) != 1 || got[0].Name != "github" || got[0].Upstream != routes[0].Upstream || got[0].Credential != "github" {
		t.Fatalf("routes %+v, %v", got, err)
	}
	if none, err := rec.Routes(ctx, "beta"); err != nil || len(none) != 0 {
		t.Fatalf("an org without a binding: %+v, %v", none, err)
	}

	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	cred := []byte("test_" + hex.EncodeToString(b))
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	loop := netip.MustParseAddr("127.0.0.1")
	g, err := gateway.New(gateway.Config{Org: "acme", Recorder: rec, Routes: got, Credentials: gwCreds{"acme/github": cred},
		Resolver: gwResolver{"example.com": {loop}}, TLS: &tls.Config{RootCAs: pool},
		Addresses: func(a netip.Addr) error {
			if a == loop {
				return nil
			}
			return gateway.PublicOnly(a)
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	front := httptest.NewServer(g)
	t.Cleanup(front.Close)
	resp, err := hc.Get(front.URL + "/github/repos/acme/web/pulls")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok /repos/acme/web/pulls auth=Bearer "+gateway.Redacted {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	resp, err = hc.Get(front.URL + "/github/repos/acme/other")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a refused path: status %d", resp.StatusCode)
	}

	evs, err := f.store.ReadAfter(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range evs {
		if bytes.Contains(e.Payload, cred) || bytes.Contains(e.Payload, []byte(tok)) {
			t.Fatalf("event %s holds the credential or the capability token", e.Type)
		}
		if e.Stream == gateway.Stream("acme") {
			types = append(types, e.Type)
		}
		if e.Type == (policy.DecisionRecord{}).EventType() && !strings.Contains(string(e.Payload), `"cleared"`) {
			t.Errorf("decision %s", e.Payload)
		}
	}
	if strings.Join(types, ",") != "gateway.forwarded,gateway.completed,gateway.denied" {
		t.Fatalf("gateway events %v", types)
	}

	// The daemon decides from its own routes: a route it does not have, or another upstream, is refused.
	if _, err := rec.Decide(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "evil.example:443", Capability: tok}); !errors.Is(err, gateway.ErrUnknownRoute) {
		t.Fatalf("another upstream: %v", err)
	}
}

// Every request is recorded whatever its path or method: a path longer than any API field on an
// allowed route is decided and recorded with the hash of the whole path, and a method lucy does
// not forward is refused and recorded with the method clipped.
func TestGatewayRecordsEveryRequestThroughTheAPI(t *testing.T) {
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github", Scope: "repo:acme/web",
		Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/repos/acme/web"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	tok := leaseCapability(t, f)
	hc := withToken(tok)
	loop := netip.MustParseAddr("127.0.0.1")
	g, err := gateway.New(gateway.Config{Org: "acme", Recorder: gateway.Remote{Client: f.client}, Routes: routes,
		Credentials: gwCreds{"acme/github": []byte("test_made_up_credential")}, Resolver: gwResolver{"example.com": {loop}},
		Addresses: func(a netip.Addr) error {
			if a == loop {
				return nil
			}
			return gateway.PublicOnly(a)
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	front := httptest.NewServer(g)
	t.Cleanup(front.Close)

	gatewayEvents := func() []eventstore.Event {
		t.Helper()
		evs, err := f.store.ReadStream(ctx, gateway.Stream("acme"), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}

	long := "/repos/acme/web/" + strings.Repeat("a/", 2100) + "z"
	resp, err := hc.Get(front.URL + "/github" + long)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	evs := gatewayEvents()
	if len(evs) == 0 || evs[0].Type != (gateway.Forwarded{}).EventType() {
		t.Fatalf("a %d-byte path on an allowed route (status %d) left %d gateway events", len(long), resp.StatusCode, len(evs))
	}
	var fw gateway.Forwarded
	if err := json.Unmarshal(evs[0].Payload, &fw); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("/github" + long))
	if !strings.HasSuffix(fw.Path, " sha256:"+hex.EncodeToString(sum[:])) {
		t.Fatalf("the recorded path %q does not hash the whole path", fw.Path)
	}
	all, err := f.store.ReadAfter(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var decided bool
	for _, e := range all {
		decided = decided || e.Type == (policy.DecisionRecord{}).EventType()
	}
	if !decided {
		t.Fatal("the long path's credential use has no decision")
	}

	conn, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET http://gw HTTP/1.1\r\nHost: gw\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err = http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	conn.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an empty absolute-form path: status %d", resp.StatusCode)
	}
	evs = gatewayEvents()
	if last := evs[len(evs)-1]; last.Type != (gateway.Denied{}).EventType() || !strings.Contains(string(last.Payload), `"(empty path)"`) {
		t.Fatalf("an empty absolute-form path was not recorded as denied: %s %s", last.Type, last.Payload)
	}

	method := strings.Repeat("A", 20)
	req, err := http.NewRequest(method, front.URL+"/github/repos/acme/web", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("a 20-byte method: status %d", resp.StatusCode)
	}
	evs = gatewayEvents()
	last := evs[len(evs)-1]
	var dn gateway.Denied
	if err := json.Unmarshal(last.Payload, &dn); err != nil || last.Type != (gateway.Denied{}).EventType() {
		t.Fatalf("a 20-byte method was not recorded as denied: %s %s %v", last.Type, last.Payload, err)
	}
	if dn.Method != method[:gateway.MaxMethod] || !strings.Contains(dn.Reason, "not an HTTP method lucy forwards") {
		t.Fatalf("denial %+v", dn)
	}
}

func TestGatewayMethodsWithoutARecorder(t *testing.T) {
	f := start(t, os.Geteuid(), 0, nil)
	if r, err := f.client.GatewayRoutes(ctx, "acme"); err != nil || len(r.Routes) != 0 {
		t.Fatalf("routes %+v, %v", r, err)
	}
	_, err := f.client.GatewayUse(ctx, api.GatewayUseParams{Org: "acme", Route: "github", Method: "GET", Path: "/x", Upstream: "example.com"})
	wantCode(t, err, api.CodeUnavailable)
}

// The owner sees the capabilities issued, by id and never the token, and revokes one; the gateway's
// recorder then refuses it.
func TestCapabilitiesListAndRevoke(t *testing.T) {
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github",
		Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	tok := leaseCapability(t, f)
	list, err := f.client.Capabilities(ctx, false)
	if err != nil || len(list.Capabilities) != 1 {
		t.Fatalf("list %+v, %v", list, err)
	}
	c := list.Capabilities[0]
	if c.ID != capability.ID(tok) || c.Org != "acme" || c.Run != "f1#1" || strings.Join(c.Routes, ",") != "github" || c.Revoked {
		t.Fatalf("capability %+v", c)
	}
	use := gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "example.com", Capability: tok}
	if d, err := f.srv.opts.Gateways.Decide(ctx, "acme", use); err != nil || !d.Cleared {
		t.Fatalf("before revoking: %+v, %v", d, err)
	}
	rev, err := f.client.CapabilityRevoke(ctx, api.RevokeParams{ID: c.ID, Reason: "test"})
	if err != nil || !rev.Revoked || rev.RevokedReason != "test" {
		t.Fatalf("revoke %+v, %v", rev, err)
	}
	if d, err := f.srv.opts.Gateways.Decide(ctx, "acme", use); err != nil || d.Cleared || !strings.Contains(d.Reason, "revoked") {
		t.Fatalf("after revoking: %+v, %v", d, err)
	}
	_, err = f.client.CapabilityRevoke(ctx, api.RevokeParams{ID: "0000000000000000"})
	if ae := wantCode(t, err, api.CodeInvalidParams); ae.Data.Field != "id" {
		t.Fatalf("an unknown id: %+v", ae)
	}

	bare := start(t, os.Geteuid(), 0, nil)
	if l, err := bare.client.Capabilities(ctx, true); err != nil || len(l.Capabilities) != 0 {
		t.Fatalf("no issuer: %+v, %v", l, err)
	}
	_, err = bare.client.CapabilityRevoke(ctx, api.RevokeParams{ID: c.ID})
	wantCode(t, err, api.CodeUnavailable)
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// Each runner.heartbeat renews a live run's capability: the run keeps gateway access past
// capability.DefaultTTL with its newest token while the rotated one is refused, and a run whose
// lease ran out and was replaced loses it at once, its old tokens revoked.
func TestHeartbeatRenewsTheCapability(t *testing.T) {
	clock := &testClock{now: time.Now()}
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github",
		Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		o.Runs = runner.NewBroker(o.Store, clock.Now)
		o.Capabilities = &capability.Issuer{Store: o.Store, Leases: o.Runs, Now: clock.Now}
		o.Gateways.Capabilities = o.Capabilities
	})
	tok := leaseCapability(t, f)
	use := func(tok string) gateway.Decision {
		t.Helper()
		ok, err := f.srv.opts.Gateways.Verify(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "example.com", Capability: tok})
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.srv.opts.Gateways.Decide(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "example.com", Capability: tok})
		if err != nil || ok != d.Cleared {
			t.Fatalf("verified %v, decided %+v, %v", ok, d, err)
		}
		return d
	}
	runs, err := f.client.Runs(ctx, api.RunsParams{})
	if err != nil || len(runs.Runs) != 1 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	fence := runs.Runs[0].Fence
	for range 7 {
		clock.add(50 * time.Second)
		beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 60})
		if err != nil || !strings.HasPrefix(beat.Capability, capability.Prefix) || beat.Capability == tok {
			t.Fatalf("heartbeat %+v, %v", beat, err)
		}
		if d := use(tok); d.Cleared || !strings.Contains(d.Reason, "revoked") {
			t.Fatalf("the rotated token: %+v", d)
		}
		tok = beat.Capability
	}
	if d := use(tok); !d.Cleared {
		t.Fatalf("the newest token past DefaultTTL: %+v", d)
	}

	// Finishing the run revokes its token.
	if _, err := f.client.RunnerFinish(ctx, api.FinishParams{Runner: "r1", Run: "f1#1", Fence: fence, Outcome: "failed", Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	list, err := f.client.Capabilities(ctx, true)
	if err != nil || len(list.Capabilities) != 8 {
		t.Fatalf("list %+v, %v", list, err)
	}
	for _, c := range list.Capabilities {
		if !c.Revoked {
			t.Fatalf("a finished run's token is live: %+v", c)
		}
	}
	if d := use(tok); d.Cleared || !strings.Contains(d.Reason, "revoked") {
		t.Fatalf("a finished run's token: %+v", d)
	}
}

// A run whose lease ran out loses gateway access at once, gets no renewal, and its tokens are
// revoked by the daemon's expiry sweep.
func TestAnExpiredLeaseLosesItsCapability(t *testing.T) {
	clock := &testClock{now: time.Now()}
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github",
		Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		o.Runs = runner.NewBroker(o.Store, clock.Now)
		o.Capabilities = &capability.Issuer{Store: o.Store, Leases: o.Runs, Now: clock.Now}
		o.Gateways.Capabilities = o.Capabilities
	})
	tok := leaseCapability(t, f)
	runs, err := f.client.Runs(ctx, api.RunsParams{})
	if err != nil || len(runs.Runs) != 1 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	fence := runs.Runs[0].Fence
	clock.add(30 * time.Second)
	beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 60})
	if err != nil || beat.Capability == "" {
		t.Fatalf("heartbeat %+v, %v", beat, err)
	}
	tok = beat.Capability
	clock.add(90 * time.Second) // the lease ran out; the token's own expiry has not
	ok, err := f.srv.opts.Gateways.Verify(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "example.com", Capability: tok})
	if err != nil || ok {
		t.Fatalf("after the lease ran out: %v, %v", ok, err)
	}
	if n, err := f.srv.opts.Capabilities.RevokeEnded(ctx); err != nil || n != 1 {
		t.Fatalf("the sweep revoked %d, %v", n, err)
	}
	_, err = f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 60})
	wantCode(t, err, api.CodeFenced)
	list, err := f.client.Capabilities(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Capabilities {
		if !c.Revoked {
			t.Fatalf("a token of the expired lease is live: %+v", c)
		}
	}
}

// A run the Tower asked to stop gets no renewal, and its token is revoked.
func TestAStoppedRunLosesItsCapability(t *testing.T) {
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github",
		Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	tok := leaseCapability(t, f)
	if err := f.srv.opts.Runs.Stop(ctx, "f1#1"); err != nil {
		t.Fatal(err)
	}
	runs, err := f.client.Runs(ctx, api.RunsParams{})
	if err != nil || len(runs.Runs) != 1 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: runs.Runs[0].Fence, TTLSeconds: 60})
	if err != nil || !beat.Stop || beat.Capability != "" {
		t.Fatalf("heartbeat %+v, %v", beat, err)
	}
	ok, err := f.srv.opts.Gateways.Verify(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "example.com", Capability: tok})
	if err != nil || ok {
		t.Fatalf("a stopped run's token: %v, %v", ok, err)
	}
}

// capabilityWindowFixture leases a run of acme with a read-only token for the "github" route, as a runner
// does, and makes a clock the heartbeat and the gateway share. It returns the fixture, the token
// the lease carries, the run's fence and a function that tells how the gateway decides on a token.
func capabilityWindowFixture(t *testing.T) (*fixture, *testClock, string, int64, func(string) gateway.Decision) {
	t.Helper()
	clock := &testClock{now: time.Now()}
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github",
		Allow: []gateway.Rule{{Methods: []string{"GET"}, Path: "/"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		o.Runs = runner.NewBroker(o.Store, clock.Now)
		o.Capabilities = &capability.Issuer{Store: o.Store, Leases: o.Runs, Now: clock.Now}
		o.Gateways.Capabilities = o.Capabilities
	})
	tok := leaseCapability(t, f)
	runs, err := f.client.Runs(ctx, api.RunsParams{})
	if err != nil || len(runs.Runs) != 1 {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	use := func(tok string) gateway.Decision {
		t.Helper()
		d, err := f.srv.opts.Gateways.Decide(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/x", Upstream: "example.com", Capability: tok})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	return f, clock, tok, runs.Runs[0].Fence, use
}

// park asks the owner a question and then heartbeats the run, as its runner does every few
// minutes, for d, keeping the token the daemon last gave it.
func park(t *testing.T, f *fixture, clock *testClock, tok string, fence int64, d time.Duration) string {
	t.Helper()
	beat := func(events ...api.RunEvent) {
		t.Helper()
		res, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300, Events: events})
		if err != nil || res.Stop || !res.Asking {
			t.Fatalf("heartbeat while parked: %+v, %v", res, err)
		}
		if res.Capability != "" {
			tok = res.Capability
		}
	}
	beat(api.RunEvent{Seq: 1, Kind: "asking", Text: "which approach?", Question: "q1"})
	for end := clock.Now().Add(d); clock.Now().Before(end); {
		clock.add(4 * time.Minute)
		beat()
	}
	return tok
}

// A run parked on an owner question for longer than capability.MaxTTL resumes when the owner
// answers: the heartbeat that carries the answer carries a fresh capability of the same scope, with
// a MaxTTL of its own, the gateway accepts it, and refuses the old one. Nothing past MaxTTL is
// ever renewed, and the run is not ended.
func TestAnOwnersAnswerReissuesTheCapabilityOfARunParkedPastMaxTTL(t *testing.T) {
	f, clock, tok, fence, use := capabilityWindowFixture(t)
	before, err := f.srv.opts.Capabilities.List(ctx, true)
	if err != nil || len(before) != 1 {
		t.Fatalf("capabilities %+v, %v", before, err)
	}
	orig := before[0]

	held := park(t, f, clock, tok, fence, capability.MaxTTL+time.Hour)
	if d := use(held); d.Cleared || !strings.Contains(d.Reason, "expired") {
		t.Fatalf("the token the parked run holds, past MaxTTL: %+v", d)
	}
	if beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300}); err != nil || beat.Capability != "" || beat.Stop || !beat.Asking {
		t.Fatalf("a heartbeat past MaxTTL, with no answer: %+v, %v", beat, err)
	}

	if err := f.srv.opts.Runs.Answer(ctx, "f1#1", "use the second approach"); err != nil {
		t.Fatal(err)
	}
	answered := clock.Now()
	beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300})
	if err != nil || beat.Stop || beat.Answer != "use the second approach" || beat.Question != "q1" {
		t.Fatalf("the heartbeat that carries the answer: %+v, %v", beat, err)
	}
	if !strings.HasPrefix(beat.Capability, capability.Prefix) || beat.Capability == held || beat.Capability == tok {
		t.Fatalf("the answer came with capability %q", beat.Capability)
	}
	if d := use(beat.Capability); !d.Cleared {
		t.Fatalf("the reissued capability: %+v", d)
	}
	if d := use(held); d.Cleared {
		t.Fatalf("the old capability after the reissue: %+v", d)
	}
	if d := use(tok); d.Cleared {
		t.Fatalf("the first capability after the reissue: %+v", d)
	}

	list, err := f.srv.opts.Capabilities.List(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, c := range list {
		if c.Expires.After(c.Start.Add(capability.MaxTTL)) {
			t.Fatalf("a capability outlives MaxTTL: %+v", c)
		}
		if c.ID == capability.ID(beat.Capability) {
			if c.Org != orig.Org || c.Run != orig.Run || c.Fence != orig.Fence || !slices.Equal(c.Routes, orig.Routes) || c.ReadOnly != orig.ReadOnly ||
				!c.Start.Equal(answered) || c.Expires.Sub(answered) != capability.DefaultTTL {
				t.Fatalf("the reissued capability %+v differs in scope or window from %+v", c, orig)
			}
		}
		if !c.Revoked {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("%d live capabilities after the reissue", live)
	}

	// The runner acknowledges the answer; renewal carries on from the new window and stops at its end.
	cur := beat.Capability
	res, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300, Acked: beat.Question})
	if err != nil || res.Answer != "" || res.Stop || res.Capability == "" || res.Capability == cur {
		t.Fatalf("the heartbeat that acknowledges the answer: %+v, %v", res, err)
	}
	cur = res.Capability
	for end := answered.Add(capability.MaxTTL); clock.Now().Add(4 * time.Minute).Before(end); {
		clock.add(4 * time.Minute)
		res, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300})
		if err != nil || res.Stop || res.Capability == "" {
			t.Fatalf("heartbeat %+v, %v", res, err)
		}
		cur = res.Capability
	}
	clock.add(4 * time.Minute)
	res, err = f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300})
	if err != nil || !res.Stop || res.Capability != "" {
		t.Fatalf("heartbeat at the end of the new window: %+v, %v", res, err)
	}
	if d := use(cur); d.Cleared {
		t.Fatalf("the new window's last token past its MaxTTL: %+v", d)
	}
}

// When the daemon cannot give a parked run new access (the owner revoked it while the run waited)
// the answer does not resume the run into a gateway refusal: the run is stopped, the reason is in
// its events, no answer is handed to its Pilot, and no capability of the run is live.
func TestARunWhoseAccessWasRevokedIsEndedCleanlyWhenTheOwnerAnswers(t *testing.T) {
	f, clock, tok, fence, use := capabilityWindowFixture(t)
	held := park(t, f, clock, tok, fence, capability.MaxTTL/2)
	if _, err := f.client.CapabilityRevoke(ctx, api.RevokeParams{ID: capability.ID(held), Reason: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.opts.Runs.Answer(ctx, "f1#1", "go on"); err != nil {
		t.Fatal(err)
	}
	beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300})
	if err != nil || !beat.Stop || beat.Answer != "" || beat.Capability != "" {
		t.Fatalf("the heartbeat that carries the answer: %+v, %v", beat, err)
	}
	list, err := f.client.Capabilities(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Capabilities {
		if !c.Revoked {
			t.Fatalf("a capability of the stopped run is live: %+v", c)
		}
	}
	if d := use(held); d.Cleared {
		t.Fatalf("the revoked token: %+v", d)
	}
	evs, err := f.store.ReadAfter(ctx, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	reason := ""
	for _, e := range evs {
		if kind, text, ok := attachEvent(e); ok && kind == "lucy" && strings.HasPrefix(text, "a stop was requested: ") {
			reason = text
		}
	}
	if !strings.Contains(reason, "revoked") || !strings.Contains(reason, "start a new run") {
		t.Fatalf("the owner reads %q", reason)
	}
	// The runner stops the Pilot and finishes the run as stopped.
	if _, err := f.client.RunnerFinish(ctx, api.FinishParams{Runner: "r1", Run: "f1#1", Fence: fence, Outcome: "stopped", Reason: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if ri, err := f.srv.opts.Runs.Run(ctx, "f1#1"); err != nil || ri.State != runner.StateStopped || !strings.Contains(ri.Reason, "revoked") {
		t.Fatalf("run %+v, %v", ri, err)
	}
	// The Tower, which records why the flight's Pilot ended, is told the same.
	rep, err := (runner.Runtime{Broker: f.srv.opts.Runs}).Poll(ctx, "f1#1")
	if err != nil || rep.State != tower.PilotFailed || !strings.Contains(rep.Reason, "revoked") || !strings.Contains(rep.Reason, "start a new run") {
		t.Fatalf("the Tower is told %+v, %v", rep, err)
	}
}

// parkedExec is work that asks one question, records the answers it is given, and takes a few polls
// to end once it is told to stop, as a Pilot's process does.
type parkedExec struct {
	asked   bool
	stops   int
	ending  int
	answers []string
}

func (x *parkedExec) Poll() runner.Update {
	if !x.asked {
		x.asked = true
		return runner.Update{Events: []runner.Event{{Kind: runner.KindAsking, Text: "which approach?", Question: "q1"}}}
	}
	if x.stops > 0 {
		if x.ending++; x.ending > 3 {
			return runner.Update{Result: &runner.Result{Outcome: runner.OutcomeStopped, Reason: "stopped"}}
		}
	}
	return runner.Update{}
}
func (x *parkedExec) Stop()                    { x.stops++ }
func (x *parkedExec) Answer(text string) error { x.answers = append(x.answers, text); return nil }

type parkedExecutor struct{ exec *parkedExec }

func (e parkedExecutor) Start(context.Context, runner.Lease) (runner.Execution, error) {
	return e.exec, nil
}

// A real runner whose parked run is ended by the owner's answer, its access having been revoked,
// stops the Pilot without giving it the answer, and does not put the answered question to the owner
// again while the Pilot takes its time to stop.
func TestARunnerDoesNotAskAgainWhenTheAnswerEndsItsRun(t *testing.T) {
	f, clock, _, _, _ := capabilityWindowFixture(t)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f2#1", Org: "acme", Project: "web", Flight: "f2", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	x := &parkedExec{}
	r, err := runner.New(runner.Config{ID: "r2", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: parkedExecutor{x},
		Now: clock.Now, TTL: time.Minute, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	beat := func() {
		t.Helper()
		clock.add(21 * time.Second)
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 { // lease, ask, and hear that the daemon holds the question
		beat()
	}
	if ri, err := f.srv.opts.Runs.Run(ctx, "f2#1"); err != nil || !ri.Asking {
		t.Fatalf("the parked run %+v, %v", ri, err)
	}
	list, err := f.client.Capabilities(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Capabilities {
		if c.Run == "f2#1" && !c.Revoked {
			if _, err := f.client.CapabilityRevoke(ctx, api.RevokeParams{ID: c.ID, Reason: "owner"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.srv.opts.Runs.Answer(ctx, "f2#1", "go on"); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		beat()
		if ri, err := f.srv.opts.Runs.Run(ctx, "f2#1"); err != nil || ri.Asking {
			t.Fatalf("the owner is asked again: %+v, %v", ri, err)
		}
	}
	if x.stops != 1 || len(x.answers) != 0 {
		t.Fatalf("the Pilot was stopped %d times and given %q", x.stops, x.answers)
	}
	if ri, err := f.srv.opts.Runs.Run(ctx, "f2#1"); err != nil || ri.State != runner.StateStopped || !strings.Contains(ri.Reason, "revoked") {
		t.Fatalf("run %+v, %v", ri, err)
	}
	asked := 0
	for _, e := range attachRead(t, f, api.AttachParams{Run: "acme/f2#1"}).Events {
		if e.Kind == "asking" {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("the run's record holds %d questions; the Pilot asked one", asked)
	}
}

// One answer opens one access window: a runner that never acknowledges the answer is given it on
// each heartbeat, but its token is renewed within the window the first of them opened, and ends
// with it, four hours after the answer. The log records one reissue for the question.
func TestAnUnacknowledgedAnswerOpensOneAccessWindow(t *testing.T) {
	f, clock, tok, fence, use := capabilityWindowFixture(t)
	park(t, f, clock, tok, fence, capability.MaxTTL+time.Hour)
	if err := f.srv.opts.Runs.Answer(ctx, "f1#1", "go on"); err != nil {
		t.Fatal(err)
	}
	answered := clock.Now()
	cur := ""
	for clock.Now().Before(answered.Add(capability.MaxTTL)) {
		beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300})
		if err != nil || beat.Stop || beat.Answer != "go on" || beat.Capability == "" || beat.Capability == cur {
			t.Fatalf("a heartbeat %s after the answer: %+v, %v", clock.Now().Sub(answered), beat, err)
		}
		cur = beat.Capability
		if d := use(cur); !d.Cleared {
			t.Fatalf("the token %s after the answer: %+v", clock.Now().Sub(answered), d)
		}
		clock.add(4 * time.Minute)
	}
	beat, err := f.client.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300})
	if err != nil || !beat.Stop || beat.Answer != "" || beat.Question != "" || beat.Capability != "" {
		t.Fatalf("a heartbeat past the answer's window: %+v, %v", beat, err)
	}
	if d := use(cur); d.Cleared {
		t.Fatalf("the window's last token past its end: %+v", d)
	}
	evs, err := f.store.ReadAfter(ctx, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	reissued := 0
	for _, e := range evs {
		if e.Type == "capability.reissued" {
			reissued++
		}
	}
	if reissued != 1 {
		t.Fatalf("%d capability.reissued events for one answer", reissued)
	}
}

func TestAnActiveRunStopsAtTheAccessWindowCap(t *testing.T) {
	f, clock, tok, fence, use := capabilityWindowFixture(t)
	p := api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300}
	tokens := []string{tok}
	end := clock.Now().Add(4 * time.Hour)
	for clock.Now().Add(4 * time.Minute).Before(end) {
		clock.add(4 * time.Minute)
		beat, err := f.client.RunnerHeartbeat(ctx, p)
		if err != nil || beat.Stop || beat.Capability == "" {
			t.Fatalf("heartbeat before the cap: %+v, %v", beat, err)
		}
		tokens = append(tokens, beat.Capability)
	}
	last := tokens[len(tokens)-1]
	clock.add(end.Sub(clock.Now()) - time.Second)
	if d := use(last); !d.Cleared {
		t.Fatalf("the current token just before the cap: %+v", d)
	}
	clock.add(time.Second)
	if d := use(last); d.Cleared || !strings.Contains(d.Reason, "expired") {
		t.Fatalf("the current token at the cap before the stop: %+v", d)
	}
	for j, token := range tokens[:len(tokens)-1] {
		if d := use(token); d.Cleared {
			t.Fatalf("earlier token %d at the cap: %+v", j, d)
		}
	}
	beat, err := f.client.RunnerHeartbeat(ctx, p)
	if err != nil || !beat.Stop || beat.Capability != "" {
		t.Fatalf("heartbeat at the cap: %+v, %v", beat, err)
	}
	checkRunStoppedAtAccessWindowCap(t, f, p)
}

func TestAnExpiredAnswerWindowStopsRedelivery(t *testing.T) {
	f, clock, tok, fence, use := capabilityWindowFixture(t)
	park(t, f, clock, tok, fence, 4*time.Hour+time.Minute)
	if err := f.srv.opts.Runs.Answer(ctx, "f1#1", "go on"); err != nil {
		t.Fatal(err)
	}
	p := api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300}
	var last string
	for end := clock.Now().Add(4 * time.Hour); clock.Now().Before(end); {
		beat, err := f.client.RunnerHeartbeat(ctx, p)
		if err != nil || beat.Stop || beat.Answer != "go on" || beat.Question != "q1" || beat.Capability == "" {
			t.Fatalf("answer within its access window: %+v, %v", beat, err)
		}
		last = beat.Capability
		clock.add(4 * time.Minute)
	}
	clock.add(time.Second)
	if d := use(last); d.Cleared || !strings.Contains(d.Reason, "expired") {
		t.Fatalf("the answer's last token past the cap before the stop: %+v", d)
	}
	for range 2 {
		beat, err := f.client.RunnerHeartbeat(ctx, p)
		if err != nil || !beat.Stop || beat.Answer != "" || beat.Question != "" || beat.Capability != "" {
			t.Fatalf("heartbeat past the answer's window: %+v, %v", beat, err)
		}
	}
	checkRunStoppedAtAccessWindowCap(t, f, p)
}

func checkRunStoppedAtAccessWindowCap(t *testing.T, f *fixture, p api.HeartbeatParams) {
	t.Helper()
	const reason = "access window of 4h reached"
	if ri, err := f.srv.opts.Runs.Run(ctx, p.Run); err != nil || !ri.Stop || ri.Reason != reason {
		t.Fatalf("run with a stop requested at the cap: %+v, %v", ri, err)
	}
	if _, err := f.client.RunnerFinish(ctx, api.FinishParams{Runner: p.Runner, Run: p.Run, Fence: p.Fence, Outcome: "stopped", Reason: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if ri, err := f.srv.opts.Runs.Run(ctx, p.Run); err != nil || ri.State != runner.StateStopped || ri.Reason != reason {
		t.Fatalf("run stopped at the cap: %+v, %v", ri, err)
	}
}

// restartBroker replaces the daemon's broker with a new one on the same store, as a restart does:
// an answer the runner has not acknowledged is lost.
func restartBroker(f *fixture, clock *testClock) {
	b := runner.NewBroker(f.store, clock.Now)
	f.srv.opts.Runs, f.srv.opts.Capabilities.Leases = b, b
}

// A real runner whose run was parked past the cap asks again when a restart loses the owner's
// answer, and the next answer reaches the Pilot with a capability the gateway accepts.
func TestAnAnswerLostPastTheCapIsAskedForAgain(t *testing.T) {
	f, clock, _, _, use := capabilityWindowFixture(t)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f2#1", Org: "acme", Project: "web", Flight: "f2", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	x := &parkedExec{}
	proto := &capabilityProtocol{Protocol: runner.Remote{Client: f.client}}
	r, err := runner.New(runner.Config{ID: "r2", Org: "acme", Protocol: proto, Executor: parkedExecutor{x},
		Now: clock.Now, TTL: 5 * time.Minute, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	step := func() {
		t.Helper()
		clock.add(2 * time.Minute)
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for end := clock.Now().Add(4*time.Hour + 10*time.Minute); clock.Now().Before(end); {
		step()
	}
	if err := f.srv.opts.Runs.Answer(ctx, "f2#1", "lost"); err != nil {
		t.Fatal(err)
	}
	restartBroker(f, clock)
	step()
	if ri, err := f.srv.opts.Runs.Run(ctx, "f2#1"); err != nil || ri.Stop || !ri.Asking || ri.QuestionID != "q1" {
		t.Fatalf("the run after its answer was lost: %+v, %v", ri, err)
	}
	if err := f.srv.opts.Runs.Answer(ctx, "f2#1", "go on"); err != nil {
		t.Fatal(err)
	}
	proto.last = ""
	step()
	if x.stops != 0 || !slices.Equal(x.answers, []string{"go on"}) {
		t.Fatalf("the Pilot was stopped %d times and given %q", x.stops, x.answers)
	}
	if d := use(proto.last); !d.Cleared {
		t.Fatalf("the capability given with the answer: %+v", d)
	}
}

// capabilityProtocol keeps the last capability a heartbeat gave the runner.
type capabilityProtocol struct {
	runner.Protocol
	last string
}

func (p *capabilityProtocol) Heartbeat(ctx context.Context, id, run string, fence int64, ttl time.Duration, events []runner.Event, acked string) (runner.Beat, error) {
	beat, err := p.Protocol.Heartbeat(ctx, id, run, fence, ttl, events, acked)
	if beat.Capability != "" {
		p.last = beat.Capability
	}
	return beat, err
}

// A run that streams other work after its answer was lost has moved on from the question, so it
// is stopped at the cap, on that heartbeat or a later one.
func TestARunThatMovesOnFromALostAnswerStopsAtTheCap(t *testing.T) {
	f, clock, tok, fence, _ := capabilityWindowFixture(t)
	park(t, f, clock, tok, fence, 3*time.Hour)
	if err := f.srv.opts.Runs.Answer(ctx, "f1#1", "lost"); err != nil {
		t.Fatal(err)
	}
	restartBroker(f, clock)
	p := api.HeartbeatParams{Runner: "r1", Run: "f1#1", Fence: fence, TTLSeconds: 300}
	working := p
	working.Events = []api.RunEvent{{Seq: 2, Kind: "activity", Text: "working"}}
	if beat, err := f.client.RunnerHeartbeat(ctx, working); err != nil || beat.Stop || beat.Capability == "" {
		t.Fatalf("heartbeat with work before the cap: %+v, %v", beat, err)
	}
	for end := clock.Now().Add(56 * time.Minute); clock.Now().Before(end); {
		clock.add(4 * time.Minute)
		if beat, err := f.client.RunnerHeartbeat(ctx, p); err != nil || beat.Stop {
			t.Fatalf("heartbeat before the cap: %+v, %v", beat, err)
		}
	}
	clock.add(4 * time.Minute)
	if beat, err := f.client.RunnerHeartbeat(ctx, p); err != nil || !beat.Stop || beat.Capability != "" {
		t.Fatalf("heartbeat at the cap: %+v, %v", beat, err)
	}
	checkRunStoppedAtAccessWindowCap(t, f, p)
}

// endingExec is work that runs until end returns its result, given the capability it holds. Its
// last event and its result arrive together, as when a Pilot's process exits between two polls.
type endingExec struct {
	capability string
	end        func(capability string) *runner.Result
	stops      int
}

func (x *endingExec) Start(_ context.Context, l runner.Lease) (runner.Execution, error) {
	x.capability = l.Capability
	return x, nil
}

func (x *endingExec) Poll() runner.Update {
	if x.end == nil {
		return runner.Update{}
	}
	return runner.Update{Events: []runner.Event{{Kind: runner.KindActivity, Text: "session ended"}}, Result: x.end(x.capability)}
}
func (x *endingExec) Stop()                   { x.stops++ }
func (x *endingExec) Renew(capability string) { x.capability = capability }

// A run whose work fails on a call the gateway refused at the cap, before the stop reaches it, ends
// with the cap's reason and keeps its failure text in its events. Any other end keeps its own.
func TestWorkThatEndsBeforeTheCapStopReachesIt(t *testing.T) {
	const capReason = "access window of 4h reached"
	const crash = "exit status 1"
	failed := func(string) *runner.Result {
		return &runner.Result{Outcome: runner.OutcomeFailed, Reason: crash}
	}
	for _, tc := range []struct {
		name    string
		wait    time.Duration
		stop    string                      // a stop the daemon recorded for another reason
		end     func(string) *runner.Result // nil: a call the gateway refuses
		state   runner.State
		reason  string
		inEvent string
	}{
		{name: "refused at the cap", wait: 4 * time.Hour, state: runner.StateFailed, reason: capReason, inEvent: "403 refused: "},
		{name: "failed before the cap", wait: 3 * time.Hour, end: failed, state: runner.StateFailed, reason: crash, inEvent: crash},
		{name: "failed after another stop", wait: 3 * time.Hour, stop: "another reason", end: failed, state: runner.StateFailed, reason: crash, inEvent: crash},
		{name: "done at the cap", wait: 4 * time.Hour, end: func(string) *runner.Result { return &runner.Result{Outcome: runner.OutcomeDone} },
			state: runner.StateDone, inEvent: `"outcome":"done"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, clock, _, _, use := capabilityWindowFixture(t)
			if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f2#1", Org: "acme", Project: "web", Flight: "f2", Generation: 1, Goal: "g"}); err != nil {
				t.Fatal(err)
			}
			x := &endingExec{}
			r, err := runner.New(runner.Config{ID: "r2", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: x,
				Now: clock.Now, TTL: 5 * time.Minute, Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			step := func() {
				t.Helper()
				if err := r.Step(ctx); err != nil {
					t.Fatal(err)
				}
			}
			step()
			for end := clock.Now().Add(tc.wait); clock.Now().Add(2 * time.Minute).Before(end); {
				clock.add(2 * time.Minute)
				step()
			}
			if d := use(x.capability); !d.Cleared {
				t.Fatalf("the run's capability before its last step: %+v", d)
			}
			if tc.stop != "" {
				ri, err := f.srv.opts.Runs.Run(ctx, "f2#1")
				if err != nil {
					t.Fatal(err)
				}
				if err := f.srv.opts.Runs.StopWith(ctx, "f2#1", ri.Fence, tc.stop); err != nil {
					t.Fatal(err)
				}
			}
			x.end = tc.end
			if x.end == nil {
				x.end = func(token string) *runner.Result {
					d := use(token)
					if d.Cleared {
						t.Fatalf("a call at the cap was cleared: %+v", d)
					}
					return &runner.Result{Outcome: runner.OutcomeFailed, Reason: "403 refused: " + d.Reason}
				}
			}
			clock.add(2 * time.Minute)
			step()
			if ri, err := f.srv.opts.Runs.Run(ctx, "f2#1"); err != nil || ri.State != tc.state || ri.Reason != tc.reason {
				t.Fatalf("the finished run: %+v, %v", ri, err)
			}
			if tc.state == runner.StateFailed {
				rep, err := (runner.Runtime{Broker: f.srv.opts.Runs}).Poll(ctx, "f2#1")
				if err != nil || rep.State != tower.PilotFailed || rep.Reason != tc.reason {
					t.Fatalf("the Tower is told %+v, %v", rep, err)
				}
			}
			evs, err := f.store.ReadAfter(ctx, 0, 10000)
			if err != nil {
				t.Fatal(err)
			}
			var finished []string
			for _, e := range evs {
				if e.Type == "run.finished" {
					finished = append(finished, string(e.Payload))
				}
			}
			if len(finished) != 1 || !strings.Contains(finished[0], tc.inEvent) {
				t.Fatalf("the run's finished events lack %q: %q", tc.inEvent, finished)
			}
		})
	}
}
