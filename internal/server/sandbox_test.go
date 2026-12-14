package server

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// Without a Sandbox binding nothing can wait on the owner: the list is empty, and a confirmation
// is refused as unavailable rather than recorded anywhere.
func TestSandboxWithoutABinding(t *testing.T) {
	f := start(t, os.Geteuid(), 0, nil)
	list, err := f.client.SandboxHeld(ctx)
	if err != nil || list.Held == nil || len(list.Held) != 0 {
		t.Fatalf("held %+v, %v", list, err)
	}
	_, err = f.client.SandboxConfirm(ctx, api.ConfirmParams{Org: "acme", Op: "restart", Decision: 1})
	wantCode(t, err, api.CodeUnavailable)
}

// The owner lists a container operation that waits on them and confirms the decision they were
// shown; a confirmation of a replaced decision, of nothing, or of a malformed operation is refused.
// The oracle is LUCY-SBX-003: only the owner's confirmation of exactly these sessions clears it.
func TestSandboxHeldAndConfirmed(t *testing.T) {
	b := berthtest.Start(t, "acme")
	b.SetRunning("acme", true)
	var sb *sandbox.Sandbox
	var broker *runner.Broker
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		broker = runner.NewBroker(o.Store, nil)
		c, err := berth.New(berth.Options{Socket: b.Socket})
		if err != nil {
			t.Fatal(err)
		}
		if sb, err = sandbox.New(o.Store, c, broker); err != nil {
			t.Fatal(err)
		}
		o.Runs, o.Containers = broker, sb
	})
	if err := broker.Submit(ctx, runner.Task{Run: runner.RunID("f1", 1), Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "fix"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := broker.Lease(ctx, "r1", runner.PlacementContainer, "acme", time.Minute); err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	first, err := sb.Request(ctx, "acme", sandbox.OpRestart, sandbox.Daemon("test"))
	if err != nil || !first.NeedsOwner {
		t.Fatalf("restart: %+v, %v", first, err)
	}
	second, err := sb.Request(ctx, "acme", sandbox.OpRestart, sandbox.Daemon("test"))
	if err != nil {
		t.Fatal(err)
	}

	list, err := f.client.SandboxHeld(ctx)
	if err != nil || len(list.Held) != 1 {
		t.Fatalf("held %+v, %v", list, err)
	}
	if h := list.Held[0]; h.Org != "acme" || h.Op != "restart" || h.Decision != second.DecisionSeq || h.Outcome != "holding" ||
		!slices.Equal(h.LiveSessions, []string{"f1#1"}) || h.Since.IsZero() {
		t.Fatalf("held op %+v", h)
	}
	for _, c := range []struct {
		p     api.ConfirmParams
		field string
	}{
		{api.ConfirmParams{Org: "acme", Op: "restart", Decision: first.DecisionSeq}, "decision"},
		{api.ConfirmParams{Org: "acme", Op: "down", Decision: second.DecisionSeq}, "op"},
		{api.ConfirmParams{Org: "acme", Op: "destroy", Decision: second.DecisionSeq}, "op"},
		{api.ConfirmParams{Org: "Acme", Op: "restart", Decision: second.DecisionSeq}, "org"},
	} {
		_, err := f.client.SandboxConfirm(ctx, c.p)
		if ae := wantCode(t, err, api.CodeInvalidParams); ae.Data.Field != c.field {
			t.Errorf("confirm %+v: field %q, want %q", c.p, ae.Data.Field, c.field)
		}
	}
	res, err := f.client.SandboxConfirm(ctx, api.ConfirmParams{Org: "acme", Op: "restart", Decision: second.DecisionSeq})
	if err != nil || res.Org != "acme" || res.Op != "restart" || res.Approval == "" {
		t.Fatalf("confirm: %+v, %v", res, err)
	}
	if list, _ := f.client.SandboxHeld(ctx); len(list.Held) != 0 {
		t.Fatalf("still held after the confirmation: %+v", list)
	}
	if len(b.Changes()) != 0 {
		t.Fatal("a confirmation alone reached berth")
	}
	// The daemon's next request is cleared on the owner's confirmation, and names it.
	done, err := sb.Request(ctx, "acme", sandbox.OpRestart, sandbox.Daemon("test"))
	if err != nil || !done.Acted || len(b.Changes()) != 1 {
		t.Fatalf("restart after the owner confirmed: %+v, %v", done, err)
	}
}

// containersFixture serves sandbox.request over a fake berth with org "acme" running, as the
// daemon does for an org whose Sandbox binding opened; "lone" has no binding.
func containersFixture(t *testing.T, running bool) (*fixture, *berthtest.Server, *runner.Broker) {
	t.Helper()
	b := berthtest.Start(t, "acme")
	b.SetRunning("acme", running)
	var broker *runner.Broker
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		broker = runner.NewBroker(o.Store, nil)
		c, err := berth.New(berth.Options{Socket: b.Socket})
		if err != nil {
			t.Fatal(err)
		}
		sb, err := sandbox.New(o.Store, c, broker)
		if err != nil {
			t.Fatal(err)
		}
		o.Runs, o.Containers = broker, &boundOrgs{"acme": sb}
	})
	return f, b, broker
}

// boundOrgs is Containers for the orgs it holds a Sandbox for, and sandbox.ErrNoBinding for any
// other, as the daemon's is.
type boundOrgs map[string]*sandbox.Sandbox

func (b boundOrgs) Request(ctx context.Context, org string, op sandbox.Op, by sandbox.Requester) (sandbox.Result, error) {
	sb, ok := b[org]
	if !ok {
		return sandbox.Result{}, sandbox.ErrNoBinding
	}
	return sb.Request(ctx, org, op, by)
}

func (b boundOrgs) Held(ctx context.Context) ([]sandbox.Held, error) {
	for _, sb := range b {
		return sb.Held(ctx)
	}
	return nil, nil
}

func (b boundOrgs) Confirm(ctx context.Context, org string, op sandbox.Op, decision int64) (policy.Approval, error) {
	sb, ok := b[org]
	if !ok {
		return policy.Approval{}, sandbox.ErrNoBinding
	}
	return sb.Confirm(ctx, org, op, decision)
}

// Without a Sandbox binding a request is unavailable and nothing is decided: not for a daemon that
// opened none, and not for an org it holds none for.
func TestSandboxRequestWithoutABinding(t *testing.T) {
	f := start(t, os.Geteuid(), 0, nil)
	_, err := f.client.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "up"})
	wantCode(t, err, api.CodeUnavailable)

	f, b, _ := containersFixture(t, false)
	_, err = f.client.SandboxRequest(ctx, api.RequestParams{Org: "lone", Op: "up"})
	if ae := wantCode(t, err, api.CodeUnavailable); ae.Data.Field != "org" {
		t.Errorf("field %q", ae.Data.Field)
	}
	_, err = f.client.SandboxConfirm(ctx, api.ConfirmParams{Org: "lone", Op: "down", Decision: 1})
	wantCode(t, err, api.CodeUnavailable)
	if len(b.Changes()) != 0 {
		t.Fatal("a request for an org with no binding reached berth")
	}
}

func TestSandboxRequestRefusesBadParams(t *testing.T) {
	f, b, _ := containersFixture(t, false)
	for _, c := range []struct {
		p     api.RequestParams
		field string
	}{
		{api.RequestParams{Org: "Acme", Op: "up"}, "org"},
		{api.RequestParams{Org: "acme", Op: "destroy"}, "op"},
		{api.RequestParams{Org: "acme", Op: "UP"}, "op"},
	} {
		_, err := f.client.SandboxRequest(ctx, c.p)
		if ae := wantCode(t, err, api.CodeInvalidParams); ae.Data.Field != c.field {
			t.Errorf("request %+v: field %q, want %q", c.p, ae.Data.Field, c.field)
		}
	}
	if len(b.Changes()) != 0 {
		t.Fatal("a malformed request reached berth")
	}
}

// The owner starts a stopped container: with no live session the request is cleared on a recorded
// decision, as the owner's, before berth is asked.
func TestSandboxRequestClearsWithNoLiveSession(t *testing.T) {
	f, b, _ := containersFixture(t, false)
	res, err := f.client.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "up"})
	if err != nil || !res.Acted || res.Outcome != "cleared" || res.NeedsOwner || res.Error != "" || res.Decision == 0 || len(res.LiveSessions) != 0 {
		t.Fatalf("up: %+v, %v", res, err)
	}
	if ch := b.Changes(); len(ch) != 1 || ch[0].Path != "/v1/orgs/acme/up" || !b.Running("acme") {
		t.Fatalf("berth changes %+v", ch)
	}
	evs, err := f.store.ReadStream(ctx, policy.Stream, 0, 100)
	if err != nil || len(evs) != 1 {
		t.Fatalf("decisions %d, %v", len(evs), err)
	}
	rec, err := eventstore.DecodeAs[policy.DecisionRecord](f.store.Registry(), evs[0])
	if err != nil || evs[0].Seq != res.Decision || rec.Actor.Role != policy.RoleOwner ||
		rec.Kind != policy.KindContainer || rec.Target.Resource != "up" || rec.Outcome != policy.Cleared {
		t.Fatalf("decision %+v, %v", rec, err)
	}
}

// With a session live in the container the request holds: nothing reaches berth, the answer names
// the sessions, and only the owner's confirmation of exactly those sessions lets the next request
// run, once. The oracle is LUCY-SBX-003.
func TestSandboxRequestHoldsForLiveSessionsThenRunsOnConfirmation(t *testing.T) {
	f, b, broker := containersFixture(t, true)
	if err := broker.Submit(ctx, runner.Task{Run: runner.RunID("f1", 1), Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "fix"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := broker.Lease(ctx, "r1", runner.PlacementContainer, "acme", time.Minute); err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	held, err := f.client.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "restart"})
	if err != nil || held.Acted || held.Outcome != "holding" || !held.NeedsOwner || !slices.Equal(held.LiveSessions, []string{"f1#1"}) {
		t.Fatalf("restart: %+v, %v", held, err)
	}
	if len(b.Changes()) != 0 {
		t.Fatal("a held restart reached berth")
	}
	list, err := f.client.SandboxHeld(ctx)
	if err != nil || len(list.Held) != 1 || list.Held[0].Decision != held.Decision {
		t.Fatalf("held %+v, %v", list, err)
	}
	if _, err := f.client.SandboxConfirm(ctx, api.ConfirmParams{Org: "acme", Op: "restart", Decision: held.Decision}); err != nil {
		t.Fatal(err)
	}
	done, err := f.client.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "restart"})
	if err != nil || !done.Acted || done.Outcome != "cleared" || len(b.Changes()) != 1 {
		t.Fatalf("restart after the confirmation: %+v, %v", done, err)
	}
	// The confirmation was spent: the same sessions hold the next one again.
	again, err := f.client.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "restart"})
	if err != nil || again.Acted || again.Outcome != "holding" || len(b.Changes()) != 1 {
		t.Fatalf("a second restart: %+v, %v", again, err)
	}
}

// A provider failure after the clearance is shown with the decision that stands, and acted is false.
func TestSandboxRequestShowsAProviderFailure(t *testing.T) {
	f, b, _ := containersFixture(t, false)
	b.FailNext("acme", berthtest.ErrInjected)
	res, err := f.client.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "up"})
	if err != nil || res.Acted || res.Outcome != "cleared" || res.Decision == 0 || !strings.Contains(res.Error, "the container engine failed") {
		t.Fatalf("up: %+v, %v", res, err)
	}
	if b.Running("acme") {
		t.Fatal("a failed up left the org running")
	}
}
