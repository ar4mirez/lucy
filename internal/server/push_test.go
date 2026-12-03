package server

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
)

type pushTestProofs struct{}

func (pushTestProofs) Sign(context.Context, runner.RunInfo, string, string, int64, policy.Facts, string) error {
	return nil
}

func TestOnlyTheClearedPushResponseCarriesItsCapability(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	const repo, branch = "fixture/repository", "lucy/run"
	head := strings.Repeat("a", 40)
	old := strings.Repeat("0", 40)
	push := gateway.Route{Name: "push", For: gateway.PushOnly, Upstream: "https://github.com", Credential: "git",
		Scope: "repo:" + repo, Allow: []gateway.Rule{{Methods: []string{http.MethodPost}, Path: gitpush.Path(repo)}}}
	read := gateway.Route{Name: "read", Upstream: "https://api.github.com", Credential: "read",
		Scope: "repo:" + repo, Allow: []gateway.Rule{{Methods: []string{http.MethodGet}, Path: "/"}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": {push, read}}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
		o.Proofs = pushTestProofs{}
		// Supply the gate's facts directly. The production daemon still refuses real checkouts
		// and pushes under its takeover gate.
		o.PushFacts = func(_ context.Context, ri runner.RunInfo, commit string) (PushTarget, policy.Facts, error) {
			facts := policy.Facts{HeadSHA: head, BaseRef: "main", DefaultBranch: "main"}
			for _, g := range policy.PushGates {
				facts.Gates = append(facts.Gates, policy.Gate{Name: g, Passed: commit == head && ri.Placed != ""})
			}
			return PushTarget{Branch: branch, Repository: repo, OldSHA: old}, facts, nil
		}
	})
	b := f.srv.opts.Runs
	if err := b.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	remote := runner.Remote{Client: f.client}
	l, ok, err := remote.Lease(ctx, "r1", runner.PlacementContainer, "acme", time.Minute)
	if err != nil || !ok || l.Capability != "" {
		t.Fatalf("container lease issued a capability or failed: leased=%v, err=%v", ok, err)
	}
	before, err := remote.RequestPush(ctx, "r1", l.Run, l.Fence, head)
	if err != nil || before.Cleared || before.Push != nil {
		t.Fatalf("unplaced push cleared or returned a capability: %v", err)
	}
	if _, err := b.Placed(ctx, "r1", l.Run, l.Fence, runner.ProcessName(l.Run), "fixture", "now"); err != nil {
		t.Fatal(err)
	}
	ordinary, err := f.srv.issueRunCapability(ctx, l.Org, l.Run, l.Fence, false)
	if err != nil {
		t.Fatal(err)
	}
	d, err := remote.RequestPush(ctx, "r1", l.Run, l.Fence, head)
	if err != nil || !d.Cleared || d.Push == nil || d.Push.Route != push.Name || d.Push.Repository != repo || d.Push.OldSHA != old || d.Push.Capability == "" {
		t.Fatalf("cleared response did not carry scoped push instructions: %v", err)
	}
	beat, err := remote.Heartbeat(ctx, "r1", l.Run, l.Fence, time.Minute, nil, "")
	if err != nil || beat.Capability == "" || beat.Capability == d.Push.Capability {
		t.Fatalf("heartbeat did not carry an ordinary capability: %v", err)
	}

	rec := gateway.Remote{Client: f.client}
	use := gateway.Use{Route: push.Name, Method: http.MethodPost, Path: "/push" + gitpush.Path(repo), Upstream: "github.com",
		Push: &gateway.PushUse{Repository: repo, Ref: "refs/heads/" + branch, OldSHA: old, NewSHA: head}}
	for _, tok := range []string{ordinary, beat.Capability} {
		use.Capability = tok
		if ok, err := rec.Verify(ctx, l.Org, use); err != nil || ok {
			t.Fatalf("ordinary run capability granted push access: %v, %v", ok, err)
		}
	}
	use.Capability = d.Push.Capability
	if ok, err := rec.Verify(ctx, l.Org, use); err != nil || !ok {
		t.Fatalf("push capability rejected: %v, %v", ok, err)
	}
	if dec, err := rec.Decide(ctx, l.Org, use); err != nil || !dec.Cleared {
		t.Fatalf("one-shot clearance failed: %+v, %v", dec, err)
	}
	if ok, err := rec.Verify(ctx, l.Org, use); err != nil || ok {
		t.Fatalf("spent push capability remained usable: %v, %v", ok, err)
	}

	gen := 0
	evs, err := f.store.ReadAfter(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type == (capability.PushIssued{}).EventType() && e.TypeVersion == (capability.PushIssued{}).EventVersion() {
			gen++
		}
		if bytes.Contains(e.Payload, []byte(d.Push.Capability)) {
			t.Fatal("the push capability was recorded in plaintext")
		}
	}
	if gen != 1 {
		t.Fatalf("issued %d push capabilities, want one", gen)
	}
}

func TestAHostRunsClearedGitHubPushIsRefusedWithAReason(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	const repo, branch = "fixture/repository", "lucy/run"
	head := strings.Repeat("a", 40)
	push := gateway.Route{Name: "push", For: gateway.PushOnly, Upstream: "https://github.com", Credential: "git",
		Scope: "repo:" + repo, Allow: []gateway.Rule{{Methods: []string{http.MethodPost}, Path: gitpush.Path(repo)}}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Gateways = &gateway.StoreRecorder{Store: o.Store}
		if err := o.Gateways.SetRoutes(map[string][]gateway.Route{"acme": {push}}); err != nil {
			t.Fatal(err)
		}
		withCapabilities(o)
		o.Proofs = pushTestProofs{}
		o.PushFacts = func(context.Context, runner.RunInfo, string) (PushTarget, policy.Facts, error) {
			facts := policy.Facts{HeadSHA: head, BaseRef: "main", DefaultBranch: "main"}
			for _, g := range policy.PushGates {
				facts.Gates = append(facts.Gates, policy.Gate{Name: g, Passed: true})
			}
			return PushTarget{Branch: branch, Repository: repo, OldSHA: strings.Repeat("0", 40)}, facts, nil
		}
	})
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	remote := runner.Remote{Client: f.client}
	l, ok, err := remote.Lease(ctx, "r1", runner.PlacementHost, "acme", time.Minute)
	if err != nil || !ok {
		t.Fatalf("lease: %v, %v", ok, err)
	}
	d, err := remote.RequestPush(ctx, "r1", l.Run, l.Fence, head)
	if err != nil || d.Cleared || d.Push != nil || !strings.Contains(d.Reason, "proven container") {
		t.Fatalf("a host run's GitHub push: %+v, %v; want a refusal with its reason", d, err)
	}
}
