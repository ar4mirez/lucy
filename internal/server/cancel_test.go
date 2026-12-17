package server

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// cancelWorld is a Tower with one flight, f1, whose Pilot works for an hour.
func cancelWorld(t *testing.T) (*sim.World, *sync.Mutex) {
	t.Helper()
	w, err := sim.Open(context.Background(), shortTempDir(t), 7, sim.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	if err := w.Dispatch(ctx, tower.Spec{ID: "f1", Org: "acme", Project: "web", Goal: "migrate", Posture: policy.PostureGreen,
		Delivery: tower.DeliveryPullRequest, Acceptance: "the checks pass"}, sim.Work(time.Hour), sim.Pushed()); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(time.Minute)
	if err := w.Tower.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.Tower.Flight("f1"); st.State != tower.StateFlying {
		t.Fatalf("flight %+v, want a Pilot at work", st)
	}
	return w, &sync.Mutex{}
}

// The owner cancels a flight through the API: the live run is stopped, the flight is grounded as
// cancelled, and the recorded command and the grounding both name the owner. What does not fit is
// refused as invalid, with nothing cancelled.
func TestFlightsCancel(t *testing.T) {
	w, mu := cancelWorld(t)
	f := start(t, os.Geteuid(), 0, func(o *Options) { o.Approvals = TowerQuestions{Tower: w.Tower, Lock: mu} })

	for name, p := range map[string]api.CancelParams{
		"an unknown flight": {Org: "acme", Flight: "nope"},
		"another org":       {Org: "other", Flight: "f1"},
		"another run":       {Org: "acme", Flight: "f1", Run: 9},
	} {
		var res api.CancelResult
		err := f.client.Call(ctx, api.MethodCancel, p, &res)
		if ae := wantCode(t, err, api.CodeInvalidParams); ae.Data.Field == "" {
			t.Errorf("%s: no field named: %+v", name, ae)
		}
	}
	if st, _ := w.Tower.Flight("f1"); st.State != tower.StateFlying {
		t.Fatalf("a refused cancel changed the flight: %+v", st)
	}

	live, _ := w.Tower.Flight("f1")
	var res api.CancelResult
	if err := f.client.Call(ctx, api.MethodCancel, api.CancelParams{Org: "acme", Flight: "f1", Run: 1}, &res); err != nil {
		t.Fatal(err)
	}
	if res.Flight != "f1" || res.Org != "acme" || res.State != "grounded" || res.Reason != "cancelled" || !res.Stopped || res.Run != live.Session ||
		!strings.HasPrefix(res.By, "local/uid/") {
		t.Fatalf("result %+v", res)
	}
	var grounded bool
	log, err := w.Log(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range log {
		if l.Type == "task.grounded" && l.Actor == res.By && strings.Contains(l.Payload, "cancelled by "+res.By) {
			grounded = true
		}
	}
	if !grounded {
		t.Fatalf("no task.grounded by %s in %+v", res.By, log)
	}
	cmds, err := f.store.ReadStream(ctx, CommandStream, 0, 100)
	if err != nil || len(cmds) != 4 || !strings.Contains(string(cmds[3].Payload), "flights.cancel") || cmds[3].Actor != res.By {
		t.Fatalf("recorded commands %v, %v", cmds, err)
	}

	// It is over: a second cancel has no run to stop.
	err = f.client.Call(ctx, api.MethodCancel, api.CancelParams{Org: "acme", Flight: "f1"}, &res)
	if ae := wantCode(t, err, api.CodeInvalidParams); !strings.Contains(ae.Data.Help, "no run to cancel") {
		t.Fatalf("a second cancel: %+v", ae)
	}
}

// A daemon with no Tower cannot cancel.
func TestFlightsCancelWithoutATower(t *testing.T) {
	f := start(t, os.Geteuid(), 0, nil)
	var res api.CancelResult
	wantCode(t, f.client.Call(ctx, api.MethodCancel, api.CancelParams{Org: "acme", Flight: "f1"}, &res), api.CodeUnavailable)
}

// Cancelling is the owner's decide scope, as answering is: a paired device that only reads is
// refused before anything runs, and one with decide cancels, recorded as the device's.
func TestFlightsCancelScopes(t *testing.T) {
	w, mu := cancelWorld(t)
	r := startRemote(t, nil, func(o *Options) { o.Approvals = TowerQuestions{Tower: w.Tower, Lock: mu} })
	_, read, err := remote.Register(ctx, r.store, "local/uid/1000", "reader", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	id, decide, err := remote.Register(ctx, r.store, "local/uid/1000", "decider", []api.Scope{api.ScopeDecide})
	if err != nil {
		t.Fatal(err)
	}
	const params = `{"org":"acme","flight":"f1"}`
	if _, resp := r.call(t, read, api.MethodCancel, params); resp.Error == nil || resp.Error.Code != api.CodeForbidden {
		t.Fatalf("read scope: %+v", resp)
	}
	if st, _ := w.Tower.Flight("f1"); st.State != tower.StateFlying {
		t.Fatalf("a forbidden cancel changed the flight: %+v", st)
	}
	_, resp := r.call(t, decide, api.MethodCancel, params)
	var res api.CancelResult
	if resp.Error != nil || json.Unmarshal(resp.Result, &res) != nil || res.State != "grounded" || res.By != "https/device/"+id {
		t.Fatalf("decide scope: %+v %+v", resp, res)
	}
}
