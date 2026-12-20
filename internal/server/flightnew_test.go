package server

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/remote"
)

// Writing a Flight is the owner's decide scope, as answering, approving and cancelling are: a
// paired device that only reads is refused before the daemon's writer runs, a dry run included,
// and one with decide reaches it, under the device's name.
func TestFlightsNewScopes(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(calls) }
	r := startRemote(t, nil, func(o *Options) {
		o.NewFlight = func(_ context.Context, p api.FlightNewParams, by string) (api.FlightNewResult, error) {
			mu.Lock()
			calls = append(calls, by)
			mu.Unlock()
			return api.FlightNewResult{Org: p.Org, Flight: p.Name, Written: true, By: by}, nil
		}
	})
	_, read, err := remote.Register(ctx, r.store, "local/uid/1000", "reader", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	id, decide, err := remote.Register(ctx, r.store, "local/uid/1000", "decider", []api.Scope{api.ScopeDecide})
	if err != nil {
		t.Fatal(err)
	}
	for _, params := range []string{`{"org":"acme","runway":"web","name":"f2"}`, `{"org":"acme","runway":"web","name":"f2","dry_run":true}`} {
		if _, resp := r.call(t, read, api.MethodFlightNew, params); resp.Error == nil || resp.Error.Code != api.CodeForbidden {
			t.Fatalf("read scope: %+v", resp)
		}
	}
	if count() != 0 {
		t.Fatal("a forbidden call reached the writer")
	}
	_, resp := r.call(t, decide, api.MethodFlightNew, `{"org":"acme","runway":"web","name":"f2"}`)
	var res api.FlightNewResult
	if resp.Error != nil || json.Unmarshal(resp.Result, &res) != nil || !res.Written || res.By != "https/device/"+id || count() != 1 {
		t.Fatalf("decide scope: %+v %+v", resp, res)
	}
}

// A daemon that writes no config answers unavailable.
func TestFlightsNewWithoutAWriter(t *testing.T) {
	f := start(t, os.Geteuid(), 0, nil)
	var res api.FlightNewResult
	wantCode(t, f.client.Call(ctx, api.MethodFlightNew, api.FlightNewParams{Org: "acme", Runway: "web"}, &res), api.CodeUnavailable)
}
