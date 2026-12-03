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
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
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

// A research run's lease carries a read-only capability: the gateway's recorder refuses it a
// write on a route that allows one, and records the refusal, but clears its read. A ship run's
// capability on the same write is cleared as before.
func TestAResearchRunsCapabilityIsReadOnly(t *testing.T) {
	routes := []gateway.Route{{Name: "github", Upstream: "https://example.com", Credential: "github",
		Allow: []gateway.Rule{{Methods: []string{"GET", "POST"}, Path: "/"}}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": routes}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
	})
	ship := leaseCapability(t, f)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "scout#1", Org: "acme", Project: "web", Flight: "scout", Generation: 1, Goal: "why?",
		Delivery: tower.DeliveryReport}); err != nil {
		t.Fatal(err)
	}
	l, err := f.client.RunnerLease(ctx, api.LeaseParams{Runner: "r1", Org: "acme", TTLSeconds: 300})
	if err != nil || !l.Leased || l.Run.Run != "scout#1" || l.Run.Capability == "" {
		t.Fatalf("lease %+v, %v", l, err)
	}
	scout := l.Run.Capability
	use := func(tok, method string) gateway.Use {
		return gateway.Use{Route: "github", Method: method, Path: "/repos/acme/web/issues", Upstream: "example.com", Capability: tok}
	}
	if d, err := f.srv.opts.Gateways.Decide(ctx, "acme", use(scout, "POST")); err != nil || d.Cleared || !strings.Contains(d.Reason, "read-only") {
		t.Fatalf("a research run's POST: %+v, %v; want it refused as read-only", d, err)
	}
	if ok, err := f.srv.opts.Gateways.Verify(ctx, "acme", use(scout, "PATCH")); err != nil || ok {
		t.Fatalf("a research run's PATCH verified: %v, %v", ok, err)
	}
	evs, err := f.srv.opts.Store.ReadStream(ctx, gateway.Stream("acme"), 0, 100)
	if err != nil || len(evs) != 2 {
		t.Fatalf("gateway events %v, %v", evs, err)
	}
	for _, e := range evs {
		d, err := eventstore.DecodeAs[gateway.Denied](f.srv.opts.Store.Registry(), e)
		if err != nil || d.Run != "scout#1" || d.Capability != capability.ID(scout) || !strings.Contains(d.Reason, "read-only") {
			t.Fatalf("the refusal's record: %+v, %v", d, err)
		}
	}
	for _, method := range []string{"GET", "HEAD"} {
		if d, err := f.srv.opts.Gateways.Decide(ctx, "acme", use(scout, method)); err != nil || !d.Cleared {
			t.Fatalf("a research run's %s: %+v, %v; want it cleared", method, d, err)
		}
	}
	if d, err := f.srv.opts.Gateways.Decide(ctx, "acme", use(ship, "POST")); err != nil || !d.Cleared {
		t.Fatalf("a ship run's POST: %+v, %v; want it cleared", d, err)
	}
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
