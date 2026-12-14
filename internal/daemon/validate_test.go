package daemon

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/proof"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/tower"
)

// apiRunChecks gives the runner's executor the Runway's checks and keeps their results through the
// API, under the run's lease, as lucy runner does.
type apiRunChecks struct{ c *client.Client }

func (a apiRunChecks) Config(ctx context.Context, org, runway string) (check.Config, bool, error) {
	var cfg api.ChecksConfig
	if err := a.c.Call(ctx, api.MethodChConfig, api.ChecksParams{Org: org, Runway: runway}, &cfg); err != nil {
		return check.Config{}, false, err
	}
	conf := check.Config{Org: org, Runway: runway}
	for _, s := range cfg.Stages {
		conf.Stages = append(conf.Stages, check.Stage{Name: s.Name, Run: s.Run, Timeout: time.Duration(s.TimeoutSeconds) * time.Second, Enforcement: s.Enforcement, Kind: s.Kind})
	}
	return conf, len(conf.Stages) > 0, nil
}

func (a apiRunChecks) Cache(_, _ string, lease runner.LeaseRef) check.Cache {
	return recorder{c: a.c, lease: lease}
}

// A validation run of a bot's head on a real repository is never leased on the host: it cannot
// block a host runner from taking fixture work queued behind it, and a host lease leaves it queued.
// A container runner leases it, but the takeover gate gives it no checkout, even with a Sandbox.
func TestARealValidationRunIsRefusedAHostLeaseAndACheckout(t *testing.T) {
	ctx := t.Context()
	dir := shortTempDir(t)
	o := opts(dir)
	o.WorktreeRoot = filepath.Join(dir, "worktrees")
	o.WorktreeGit = "false" // there is no real forge in this test
	writeFlights(t, o, "spec: { repository: acme/web }")
	writeTakeoverSandbox(t, o)
	reg, err := Registry()
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, o.DBPath, eventstore.Options{Registry: reg, Projectors: Projectors(), SnapshotDir: o.SnapshotDir})
	if err != nil {
		t.Fatal(err)
	}
	broker := runner.NewBroker(store, nil)
	head := strings.Repeat("a", 40)
	for _, task := range []runner.Task{
		{Run: "hold#1", Org: "acme", Project: "web", Flight: "hold", Generation: 1, Goal: "validate", Delivery: tower.DeliveryValidate, Head: head, PullRequest: 7},
		{Run: "fixture#1", Org: "acme", Project: "fixture", Flight: "fixture", Generation: 1, Goal: "run a fixture"},
	} {
		if err := broker.Submit(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	c := startClient(t, o)
	q, err := c.RunnerQueued(ctx, api.QueuedParams{Org: "acme"})
	if err != nil || q.Queued != 1 {
		t.Fatalf("host's queue: %+v, %v; want only the fixture", q, err)
	}
	host := api.LeaseParams{Runner: "acme-host-1", Org: "acme"}
	l, err := c.RunnerLease(ctx, host)
	if err != nil || !l.Leased || l.Run.Run != "fixture#1" {
		t.Fatalf("host lease: %+v, %v; want the fixture", l, err)
	}
	l, err = c.RunnerLease(ctx, host)
	if err != nil || l.Leased {
		t.Fatalf("host lease: %+v, %v; want no lease of the bot's head", l, err)
	}
	if slots, err := c.Worktrees(ctx, "acme"); err != nil || len(slots.Slots) != 0 {
		t.Fatalf("slots after the host leases: %+v, %v", slots, err)
	}
	if peerns.Supported {
		l, err = c.RunnerLease(ctx, api.LeaseParams{Runner: "acme-container-1", Org: "acme", Placement: string(runner.PlacementContainer)})
		// The slot, and so the takeover gate, wait for the run's proven placement.
		if err != nil || !l.Leased || l.Run.Run != "hold#1" || l.Run.Capability != "" || !l.Run.Deferred || l.Run.Goal != "" ||
			l.Run.WorktreeState != "" || l.Run.WorktreeError != "" {
			t.Fatalf("container lease: %+v, %v; want a deferred lease with no goal, slot or gateway capability", l, err)
		}
		if slots, err := c.Worktrees(ctx, "acme"); err != nil || len(slots.Slots) != 0 {
			t.Fatalf("slots after the container lease: %+v, %v", slots, err)
		}
	}
}

// A validation run of a bot's pull request head, end to end on a throwaway repository (D15): the
// daemon checks its slot out at refs/pull/7/head, the runner's executor runs lucy check and asks for
// the review with no program and no Pilot, and the daemon proves the head with no push, a
// validation proof, with no gateway capability issued. The merge gates then pass on that head; a
// head that changes a blocked path is refused its proof; and the run is never cleared to push.
func TestAValidationRunProvesABotsHead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, c := range []struct {
		name   string
		file   string
		proven bool
	}{{"a dependency bump", "ok.txt", true}, {"a blocked path", "secrets/key.txt", false}} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			dir := shortTempDir(t)
			o := opts(dir)
			src, remote := filepath.Join(dir, "src"), filepath.Join(dir, "remote.git")
			if err := os.MkdirAll(src, 0o700); err != nil {
				t.Fatal(err)
			}
			gitRun(t, dir, "init", "--quiet", "--bare", "--initial-branch=main", remote)
			gitRun(t, src, "init", "--quiet", "--initial-branch=main")
			write := func(name, body string) {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("README", "web\n")
			gitRun(t, src, "add", "-A")
			gitRun(t, src, "commit", "--quiet", "-m", "start")
			gitRun(t, src, "push", "--quiet", remote, "HEAD:main")
			gitRun(t, src, "checkout", "--quiet", "-b", "dependabot/go/x")
			write("ok.txt", "ok\n")
			if c.file != "ok.txt" {
				write(c.file, "changed\n")
			}
			gitRun(t, src, "add", "-A")
			gitRun(t, src, "commit", "--quiet", "-m", "Bump x from 1.0 to 1.1 (@dependabot)")
			out, err := exec.Command("git", "-C", src, "rev-parse", "HEAD").Output()
			if err != nil {
				t.Fatal(err)
			}
			head := strings.TrimSpace(string(out))
			gitRun(t, src, "push", "--quiet", remote, "HEAD:refs/pull/7/head")

			if err := os.MkdirAll(o.ResourcesDir, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, doc := range map[string]string{
				"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
				"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: { repository: acme/web, defaultBranch: main }\n",
				"worker.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AgentRole\nmetadata: { name: worker, namespace: acme }\n" +
					"spec: { role: ship worker, goal: land changes, tools: [read, write], constraints: { blockedPaths: [\"**/secrets/**\"] } }\n",
				"checks.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-checks, namespace: acme }\n" +
					"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: web\n    stages:\n      - { name: test, run: [sh, -c, 'test -f ok.txt'] }\n" +
					"      - { name: sast, run: [sh, -c, 'true'], kind: sast }\n      - { name: deps, run: [sh, -c, 'true'], kind: dependencies }\n",
				"review.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-review, namespace: acme }\n" +
					"spec:\n  interface: CodeAnalysis\n  type: lucy-review\n  version: 1.0.0\n  config: { runway: web, route: models, model: review-test, family: openai, dailyTokens: 100000 }\n",
			} {
				if err := os.WriteFile(filepath.Join(o.ResourcesDir, name), []byte(doc), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			o.WorktreeRoot = filepath.Join(dir, "worktrees")
			o.WorktreeRemote = func(string) string { return remote }
			srv := httptest.NewServer(&fakeReviewModel{reply: `{"findings": []}`})
			t.Cleanup(srv.Close)
			o.ReviewTransport = func(string) http.RoundTripper { return toServer{srv.URL} }
			o.GatewayDir = filepath.Join(dir, "gw")
			var prfs *proofs
			o.onProofs = func(p *proofs) { prfs = p }
			reg, err := Registry()
			if err != nil {
				t.Fatal(err)
			}
			store, err := eventstore.Open(ctx, o.DBPath, eventstore.Options{Registry: reg, Projectors: Projectors(), SnapshotDir: o.SnapshotDir})
			if err != nil {
				t.Fatal(err)
			}
			if err := runner.NewBroker(store, nil).Submit(ctx, runner.Task{Run: "hold#1", Org: "acme", Project: "web", Flight: "hold", Generation: 1,
				Goal: "validate", Base: "main", Delivery: tower.DeliveryValidate, Head: head, PullRequest: 7}); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			cl := clientFor(t, startDaemon(t, o))
			startProofGateway(t, cl, o.GatewayDir)
			l, err := cl.RunnerLease(ctx, api.LeaseParams{Runner: "acme-host-1", Org: "acme"})
			if err != nil || !l.Leased || l.Run.Delivery != tower.DeliveryValidate || l.Run.Head != head || l.Run.PullRequest != 7 || l.Run.Capability != "" {
				t.Fatalf("the lease: %+v, %v; want the validation run, its head and pull request, and no gateway capability", l, err)
			}
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				beat, err := cl.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "acme-host-1", Run: "hold#1", Fence: l.Run.Fence})
				if err != nil {
					t.Fatal(err)
				}
				if beat.WorktreeState == "ready" {
					break
				}
				if time.Now().After(deadline) || beat.WorktreeState == "failed" {
					t.Fatalf("the slot is not ready: %+v", beat)
				}
			}
			if out, err := exec.Command("git", "-C", l.Run.Worktree, "rev-parse", "HEAD").Output(); err != nil || strings.TrimSpace(string(out)) != head {
				t.Fatalf("the slot is at %q (%v), want the pull request's head %s", out, err, head)
			}
			rm := runner.Remote{Client: cl}
			var pd api.PushDecision
			if err := cl.Call(ctx, api.MethodPushReq, api.PushParams{Runner: "acme-host-1", Run: "hold#1", Fence: l.Run.Fence, Commit: head}, &pd); err != nil ||
				pd.Cleared || !strings.Contains(pd.Reason, "never pushes") {
				t.Fatalf("a validation run's push: %+v, %v", pd, err)
			}
			ex := &runner.ProcessExecutor{Root: filepath.Join(dir, "runner"), Home: dir, Checks: apiRunChecks{cl}, Reviewer: rm, Prover: rm, Pusher: rm}
			x, err := ex.Start(ctx, runner.Lease{Task: runner.Task{Run: "hold#1", Org: "acme", Project: "web", Flight: "hold", Generation: 1, Goal: "validate",
				Base: "main", Delivery: tower.DeliveryValidate, Head: head, PullRequest: 7}, Runner: "acme-host-1", Fence: l.Run.Fence, Worktree: l.Run.Worktree})
			if err != nil {
				t.Fatal(err)
			}
			var res *runner.Result
			var lines []string
			for deadline := time.Now().Add(60 * time.Second); res == nil; time.Sleep(20 * time.Millisecond) {
				u := x.Poll()
				for _, e := range u.Events {
					lines = append(lines, e.Text)
				}
				res = u.Result
				if time.Now().After(deadline) {
					t.Fatalf("the validation run did not end: %q", lines)
				}
			}
			if !c.proven {
				if res.Outcome != runner.OutcomeFailed || !strings.Contains(strings.Join(lines, "\n"), "blocked-paths") {
					t.Fatalf("a head with a blocked path: %+v; events %q", res, lines)
				}
				return
			}
			if *res != (runner.Result{Outcome: runner.OutcomeDone, Commit: head}) {
				t.Fatalf("the validation run: %+v; events %q", res, lines)
			}
			if err := rm.Finish(ctx, "acme-host-1", "hold#1", l.Run.Fence, *res); err != nil {
				t.Fatal(err)
			}
			var p api.ProofInfo
			if err := cl.Call(ctx, api.MethodProofShow, api.ProofShowParams{Org: "acme", Run: "hold#1"}, &p); err != nil {
				t.Fatal(err)
			}
			keyID := proof.KeyID(proofTestKey.Public().(ed25519.PublicKey))
			st, err := proof.Verify([]byte(p.Bundle), map[string]proof.Key{keyID: {ID: keyID, Public: proofTestKey.Public().(ed25519.PublicKey)}})
			if err != nil || !p.Verified || p.Kind != proof.KindValidation || st.Commit() != head || st.Predicate.Kind != proof.KindValidation ||
				st.Predicate.Branch != "" || st.Predicate.Base == head || len(st.Predicate.Gates) != 9 {
				t.Fatalf("the proof %+v, statement %+v, %v; want a validation proof of the head, with no branch, from its merge-base", p, st, err)
			}
			gates, err := prfs.MergeGates(ctx, "acme", "web", head)
			if err != nil {
				t.Fatal(err)
			}
			for _, g := range gates {
				if !g.Passed {
					t.Fatalf("merge gate %s on the proven head: %s", g.Name, g.Why)
				}
			}
			if out, _ := exec.Command("git", "-C", remote, "for-each-ref", "refs/heads").Output(); strings.Contains(string(out), "lucy/") {
				t.Fatalf("a validation run pushed a branch: %s", out)
			}
		})
	}
}
