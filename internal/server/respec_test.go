package server

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/remote"
)

// respecSeen records what flights.respec asked the hosted Tower for.
type respecSeen struct {
	params []api.RespecParams
	by     []string
}

func (s *respecSeen) call(_ context.Context, p api.RespecParams, by string) (api.RespecResult, error) {
	s.params, s.by = append(s.params, p), append(s.by, by)
	return api.RespecResult{Flight: p.Flight, Org: p.Org, State: "holding", Changed: true, Goal: "g", Acceptance: "a", By: by}, nil
}

// flights.respec is the owner's decide scope, as cancelling is: a paired device that only reads is
// refused before anything runs, and one with decide re-specifies, recorded as the device's.
func TestFlightsRespecScopes(t *testing.T) {
	seen := &respecSeen{}
	r := startRemote(t, nil, func(o *Options) { o.Respec = seen.call })
	_, read, err := remote.Register(ctx, r.store, "local/uid/1000", "reader", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	_, steer, err := remote.Register(ctx, r.store, "local/uid/1000", "steerer", []api.Scope{api.ScopeRead, api.ScopeSteer})
	if err != nil {
		t.Fatal(err)
	}
	id, decide, err := remote.Register(ctx, r.store, "local/uid/1000", "decider", []api.Scope{api.ScopeDecide})
	if err != nil {
		t.Fatal(err)
	}
	const params = `{"org":"acme","flight":"f1"}`
	for name, tok := range map[string]string{"read": read, "steer": steer} {
		if _, resp := r.call(t, tok, api.MethodRespec, params); resp.Error == nil || resp.Error.Code != api.CodeForbidden {
			t.Fatalf("%s scope: %+v", name, resp)
		}
	}
	if len(seen.params) != 0 {
		t.Fatalf("a forbidden call reached the Tower: %+v", seen.params)
	}
	_, resp := r.call(t, decide, api.MethodRespec, params)
	var res api.RespecResult
	if resp.Error != nil || json.Unmarshal(resp.Result, &res) != nil || !res.Changed || res.By != "https/device/"+id {
		t.Fatalf("decide scope: %+v %+v", resp, res)
	}
	if len(seen.params) != 1 || seen.params[0] != (api.RespecParams{Org: "acme", Flight: "f1"}) || seen.by[0] != "https/device/"+id {
		t.Fatalf("the Tower was asked %+v by %v", seen.params, seen.by)
	}
	cmds, err := r.store.ReadStream(ctx, CommandStream, 0, 100)
	if err != nil || !strings.Contains(string(cmds[len(cmds)-1].Payload), "flights.respec") {
		t.Fatalf("recorded commands %v, %v", cmds, err)
	}
}

// A daemon with no Tower cannot re-specify; a missing flight name is refused as invalid.
func TestFlightsRespecWithoutATowerAndBadParams(t *testing.T) {
	f := start(t, os.Geteuid(), 0, nil)
	var res api.RespecResult
	wantCode(t, f.client.Call(ctx, api.MethodRespec, api.RespecParams{Org: "acme", Flight: "f1"}, &res), api.CodeUnavailable)
	wantCode(t, f.client.Call(ctx, api.MethodRespec, api.RespecParams{Org: "acme"}, &res), api.CodeInvalidParams)
}
