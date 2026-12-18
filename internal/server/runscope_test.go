package server

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Every run's lease carries a capability that covers only its org's model route, read-only: the
// gateway's recorder refuses a ship or a research run a write on the model route beyond a model
// call, and any use of another ordinary route, such as a forge's, and records each refusal. It
// clears their reads and model calls there, each recorded against the run (LUCY-CRED-003).
func TestARunsCapabilityCoversOnlyItsModelAndReads(t *testing.T) {
	routes := []gateway.Route{
		{Name: gateway.ModelRoute, Upstream: "https://example.com", Credential: "models",
			Allow: []gateway.Rule{{Methods: gateway.Methods, Path: "/"}}},
		{Name: "github", Upstream: "https://api.github.com", Credential: "github",
			Allow: []gateway.Rule{{Methods: gateway.Methods, Path: "/"}}},
	}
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
	list, err := f.client.Capabilities(ctx, false)
	if err != nil || len(list.Capabilities) != 2 {
		t.Fatalf("list %+v, %v", list, err)
	}
	for _, c := range list.Capabilities {
		if !slices.Equal(c.Routes, []string{gateway.ModelRoute}) {
			t.Fatalf("run %s's capability covers %v, want only the model route", c.Run, c.Routes)
		}
	}
	use := func(tok, route, method, path string) gateway.Use {
		up := "example.com"
		if route == "github" {
			up = "api.github.com"
		}
		return gateway.Use{Route: route, Method: method, Path: policy.RecordedResource(policy.KindFetch, path), Upstream: up, Capability: tok}
	}
	gatewayEvents := func() []eventstore.Event {
		t.Helper()
		evs, err := f.srv.opts.Store.ReadStream(ctx, gateway.Stream("acme"), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}
	for run, tok := range map[string]string{"f1#1": ship, "scout#1": scout} {
		for _, r := range []struct {
			u    gateway.Use
			want string
		}{
			{use(tok, gateway.ModelRoute, "POST", "/models/v1/messages/batches"), "read-only"},
			{use(tok, gateway.ModelRoute, "DELETE", "/models/v1/files/x"), "read-only"},
			{use(tok, "github", "POST", "/github/repos/acme/web/pulls"), "not for this org or route"},
			{use(tok, "github", "PUT", "/github/repos/acme/web/contents/x"), "not for this org or route"},
			{use(tok, "github", "GET", "/github/repos/acme/web"), "not for this org or route"},
		} {
			before := len(gatewayEvents())
			if ok, err := f.srv.opts.Gateways.Verify(ctx, "acme", r.u); err != nil || ok {
				t.Fatalf("%s's %s %s verified: %v, %v", run, r.u.Method, r.u.Path, ok, err)
			}
			d, err := f.srv.opts.Gateways.Decide(ctx, "acme", r.u)
			if err != nil || d.Cleared || !strings.Contains(d.Reason, r.want) {
				t.Fatalf("%s's %s %s: %+v, %v; want it refused: %s", run, r.u.Method, r.u.Path, d, err, r.want)
			}
			evs := gatewayEvents()
			if len(evs) != before+2 {
				t.Fatalf("%s's %s %s left %d gateway events, want 2", run, r.u.Method, r.u.Path, len(evs)-before)
			}
			for _, e := range evs[before:] {
				dn, err := eventstore.DecodeAs[gateway.Denied](f.srv.opts.Store.Registry(), e)
				if err != nil || dn.Run != run || dn.Capability != capability.ID(tok) || !strings.Contains(dn.Reason, r.want) {
					t.Fatalf("the refusal's record: %+v, %v", dn, err)
				}
			}
		}
		for _, u := range []gateway.Use{
			use(tok, gateway.ModelRoute, "GET", "/models/v1/models"),
			use(tok, gateway.ModelRoute, "HEAD", "/models/v1/models"),
			use(tok, gateway.ModelRoute, "POST", "/models/v1/messages"),
			use(tok, gateway.ModelRoute, "POST", "/models/v1/messages/count_tokens"),
		} {
			d, err := f.srv.opts.Gateways.Decide(ctx, "acme", u)
			if err != nil || !d.Cleared {
				t.Fatalf("%s's %s %s: %+v, %v; want it cleared", run, u.Method, u.Path, d, err)
			}
			// Metered against the run: the forwarded call names the run and its token.
			evs := gatewayEvents()
			fw, err := eventstore.DecodeAs[gateway.Forwarded](f.srv.opts.Store.Registry(), evs[len(evs)-1])
			if err != nil || fw.Run != run || fw.Capability != capability.ID(tok) || fw.Route != gateway.ModelRoute {
				t.Fatalf("the model call's record: %+v, %v", fw, err)
			}
		}
	}
}

// An org without a model route gives its runs a capability that covers no route at all.
func TestARunsCapabilityWithoutAModelRouteCoversNothing(t *testing.T) {
	routes := []gateway.Route{{Name: "github", Upstream: "https://api.github.com", Credential: "github",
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
	if err != nil || len(list.Capabilities) != 1 || len(list.Capabilities[0].Routes) != 0 {
		t.Fatalf("list %+v, %v", list, err)
	}
	d, err := f.srv.opts.Gateways.Decide(ctx, "acme", gateway.Use{Route: "github", Method: "GET", Path: "/github/x", Upstream: "api.github.com", Capability: tok})
	if err != nil || d.Cleared {
		t.Fatalf("a read on another route: %+v, %v; want it refused", d, err)
	}
}
