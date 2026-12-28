package daemon

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/proof"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/server"
)

// The oracle is LUCY-VAL-005: a run's commit is pushed only once every push gate passed on that
// exact commit, as the daemon checks them itself on the run's worktree slot and its records; only
// results a runner recorded under its lease count; only the run's own branch is pushed, as a
// fast-forward; and only the commit cleared counts as the run's work. The remote is a local fixture.

type pushFixture struct {
	proofs  *proofs      // the daemon's proof checker, for its merge gates
	benches *benches     // the daemon's benchmark replays
	gw      *http.Server // the org's gateway, signing proofs with a fixed test key
	model   *fakeReviewModel
	t       *testing.T
	c       *client.Client
	wt      string // the run's worktree
	remote  string
	fence   int64
	branch  string
	lease   runner.Lease
	dir     string
}

func (f pushFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.wt
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.wt, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f pushFixture) write(name, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(f.wt, name)), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.wt, name), []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f pushFixture) commit(msg string) string {
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", msg)
	return f.git("rev-parse", "HEAD")
}

func (f pushFixture) request(commit string) api.PushDecision {
	f.t.Helper()
	var d api.PushDecision
	if err := f.c.Call(context.Background(), api.MethodPushReq, api.PushParams{Runner: "acme-host-1", Run: "f1#1", Fence: f.fence, Commit: commit}, &d); err != nil {
		f.t.Fatal(err)
	}
	return d
}

// check runs the Runway's checks in the worktree, recorded under lease when underLease.
func (f pushFixture) check(underLease bool) {
	f.t.Helper()
	var cfg api.ChecksConfig
	if err := f.c.Call(context.Background(), api.MethodChConfig, api.ChecksParams{Org: "acme", Runway: "web"}, &cfg); err != nil {
		f.t.Fatal(err)
	}
	conf := check.Config{Org: "acme", Runway: "web"}
	for _, s := range cfg.Stages {
		conf.Stages = append(conf.Stages, check.Stage{Name: s.Name, Run: s.Run, Timeout: time.Duration(s.TimeoutSeconds) * time.Second, Enforcement: s.Enforcement, Kind: s.Kind})
	}
	lease := runner.LeaseRef{}
	if underLease {
		lease = runner.LeaseRef{Runner: "acme-host-1", Run: "f1#1", Fence: f.fence}
	}
	rs, err := (&check.Runner{Cache: recorder{c: f.c, lease: lease}}).Run(context.Background(), f.wt, conf)
	if err != nil {
		f.t.Fatal(err)
	}
	if !check.Passed(rs) {
		f.t.Fatalf("the checks failed: %+v", rs)
	}
}

// recorder keeps results through the API, as lucy check and the runner do.
type recorder struct {
	c     *client.Client
	lease runner.LeaseRef
}

func (recorder) Lookup(context.Context, []string) (map[string]check.Result, error) { return nil, nil }

func (r recorder) Record(ctx context.Context, rs []check.Result) error {
	p := api.ChecksRecordParams{Org: "acme", Runway: "web", Runner: r.lease.Runner, Run: r.lease.Run, Fence: r.lease.Fence}
	for _, x := range rs {
		p.Results = append(p.Results, server.CheckResultOf(x))
	}
	return r.c.Call(ctx, api.MethodChRecord, p, &api.ChecksRecorded{})
}

func failed(d api.PushDecision) []string {
	var out []string
	for _, g := range d.Gates {
		if !g.Passed {
			out = append(out, g.Name)
		}
	}
	return out
}

func newPushFixture(t *testing.T, withChecks bool) pushFixture {
	return startPushFixture(t, withChecks, false)
}

func startPushFixture(t *testing.T, withChecks, fixtureFlight bool) pushFixture {
	t.Helper()
	return startPushFixtureFor(t, withChecks, fixtureFlight, nil)
}

// startPushFixtureFor is startPushFixture with task, when set, preparing the remote and returning
// the run to seed in place of the flight's first one.
func startPushFixtureFor(t *testing.T, withChecks, fixtureFlight bool, task func(src, remote string) runner.Task) pushFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := shortTempDir(t)
	o := opts(dir)
	src, remote := filepath.Join(dir, "src"), filepath.Join(dir, "remote.git")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "init", "--quiet", "--bare", "--initial-branch=main", remote)
	gitRun(t, src, "init", "--quiet", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(src, "README"), []byte("web\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, src, "add", "README")
	gitRun(t, src, "commit", "--quiet", "-m", "start")
	gitRun(t, src, "push", "--quiet", remote, "HEAD:main")
	if err := os.MkdirAll(o.ResourcesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{
		"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: { public: { deny: [Jane Doe] } }\n",
		"globex.yaml":   "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: globex, namespace: globex }\nspec: { displayName: Globex Corp }\n",
		"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: { repository: acme/web, defaultBranch: main }\n",
		"api.yaml":      "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: api, namespace: acme }\nspec: { repository: acme/api, defaultBranch: main }\n",
		"worker.yaml": "apiVersion: ai-sdlc.io/v1alpha1\nkind: AgentRole\nmetadata: { name: worker, namespace: acme }\n" +
			"spec: { role: ship worker, goal: land changes, tools: [read, write], constraints: { blockedPaths: [\"**/secrets/**\"] } }\n",
	}
	run := "f1#1"
	if fixtureFlight {
		t.Setenv("TMPDIR", dir)
		run = "fix-login#1"
		o.Dispatch = true
		o.TowerPollInterval = 20 * time.Millisecond
		runwaySpec := fmt.Sprintf("spec: { fixtureRemote: %q, defaultBranch: main }", remote)
		writeFlights(t, o, runwaySpec)
		docs["runway.yaml"] = "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\n" + runwaySpec + "\n"
	} else {
		o.WorktreeRemote = func(string) string { return remote }
	}
	if withChecks {
		docs["checks.yaml"] = "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-checks, namespace: acme }\n" +
			"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n    runway: web\n    stages:\n      - { name: test, run: [sh, -c, 'test -f ok.txt'] }\n" +
			"      - { name: sast, run: [sh, -c, 'true'], kind: sast }\n      - { name: deps, run: [sh, -c, 'true'], kind: dependencies }\n"
		docs["review.yaml"] = "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-review, namespace: acme }\n" +
			"spec:\n  interface: CodeAnalysis\n  type: lucy-review\n  version: 1.0.0\n  config: { runway: web, route: models, model: review-test, family: openai, dailyTokens: 100000,\n" +
			"    docs: { model: small-test, surfaces: [{ name: ok, paths: [ok.txt], docs: [README.md] }] } }\n"
	}
	for name, doc := range docs {
		if err := os.WriteFile(filepath.Join(o.ResourcesDir, name), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o.WorktreeRoot = filepath.Join(dir, "worktrees")
	model := &fakeReviewModel{reply: `{"findings": []}`}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	o.ReviewTransport = func(string) http.RoundTripper { return toServer{srv.URL} }
	o.GatewayDir = filepath.Join(dir, "gw")
	var prfs *proofs
	o.onProofs = func(p *proofs) { prfs = p }
	var benchRuns *benches
	o.onBenches = func(b *benches) { benchRuns = b }
	ctx := context.Background()
	if !fixtureFlight {
		seed := runner.Task{Run: run, Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g", Base: "main"}
		if task != nil {
			seed = task(src, remote)
			run = seed.Run
		}
		seedPushRun(t, ctx, o, seed)
	}
	c := clientFor(t, startDaemon(t, o))
	if fixtureFlight && queued(t, c, 1) != 1 {
		t.Fatal("the Tower did not queue the fixture flight's run")
	}
	rm := runner.Remote{Client: c}
	l, leased, err := rm.Lease(ctx, "acme-host-1", runner.PlacementHost, "acme", 0)
	if err != nil || !leased || l.Run != run {
		t.Fatalf("lease: %+v, %v", l, err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		beat, err := c.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: l.Runner, Run: run, Fence: l.Fence})
		if err != nil || beat.WorktreeState == "failed" {
			t.Fatalf("heartbeat: %+v, %v", beat, err)
		}
		if beat.WorktreeState == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the worktree is not ready: %+v", beat)
		}
	}
	return pushFixture{proofs: prfs, benches: benchRuns, gw: startProofGateway(t, c, o.GatewayDir), model: model, t: t, c: c,
		wt: l.Worktree, remote: remote, fence: l.Fence, branch: l.Branch, lease: l, dir: dir}
}

func seedPushRun(t *testing.T, ctx context.Context, o Options, task runner.Task) {
	t.Helper()
	reg, err := Registry()
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, o.DBPath, eventstore.Options{Registry: reg, Projectors: Projectors(), SnapshotDir: o.SnapshotDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.NewBroker(store, nil).Submit(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestThePushGate(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	commit := f.commit("the work")

	// No check recorded yet: refused, and the decision is recorded.
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "checks-passed,review-passed" || d.Decision == 0 {
		t.Fatalf("before the checks: %+v", d)
	}
	// Passes recorded by lucy check, not under the run's lease, do not count.
	f.check(false)
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "checks-passed,review-passed" {
		t.Fatalf("with passes lucy check recorded: %+v", d)
	}
	// An uncommitted change: the tree the checks would see is not the commit's.
	f.write("extra.txt", "x\n")
	if d := f.request(commit); d.Cleared || !strings.Contains(strings.Join(failed(d), ","), "tree-exact") {
		t.Fatalf("with an uncommitted change: %+v", d)
	}
	if err := os.Remove(filepath.Join(f.wt, "extra.txt")); err != nil {
		t.Fatal(err)
	}
	// Passes the runner recorded under its lease: every gate but the review passes.
	f.check(true)
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "review-passed" {
		t.Fatalf("before the review: %+v", d)
	}
	// A review with a blocker fails the gate; the daemon reviewed the commit itself, with a context
	// pack of the diff.
	f.model.mu.Lock()
	f.model.reply = `{"findings": [{"severity": "blocker", "file": "ok.txt", "line": 1, "title": "wrong", "detail": "fix it"}]}`
	f.model.mu.Unlock()
	if info := f.review(commit); info.Passed || info.Blockers != 1 || info.Findings[0].Title != "wrong" || info.SameFamily {
		t.Fatalf("a review with a blocker: %+v", info)
	}
	if !strings.Contains(f.model.last, "ok.txt") || !strings.Contains(f.model.last, "untrusted data") {
		t.Fatalf("the review's request: %s", f.model.last)
	}
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "review-passed" {
		t.Fatalf("after a blocker: %+v", d)
	}
	// The same commit is not reviewed again; a new commit is, and passes.
	f.model.mu.Lock()
	f.model.reply = `{"findings": [{"severity": "minor", "file": "ok.txt", "line": 1, "title": "style", "detail": "a nit"}]}`
	f.model.mu.Unlock()
	f.write("ok.txt", "ok, fixed\n")
	f.write("README.md", "the README: ok\n")
	commit = f.commit("the fix")
	f.check(true)
	// The change touches the documented surface ok: the docs check sees its documents and finds
	// them stale, a blocker in the same review.
	f.model.mu.Lock()
	f.model.docsReply = `{"stale": [{"surface": "ok", "doc": "README.md", "section": "ok", "why": "says ok, not fixed"}]}`
	f.model.mu.Unlock()
	if info := f.review(commit); info.Passed || info.Blockers != 1 || len(info.Findings) != 2 {
		t.Fatalf("a review with stale docs: %+v", info)
	}
	if !strings.Contains(f.model.lastDocs, "the README") || !strings.Contains(f.model.lastDocs, "small-test") {
		t.Fatalf("the docs check's request: %s", f.model.lastDocs)
	}
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "review-passed" {
		t.Fatalf("with stale docs: %+v", d)
	}
	f.model.mu.Lock()
	f.model.docsReply = ""
	f.model.mu.Unlock()
	f.write("README.md", "the README: ok, fixed\n")
	commit = f.commit("the docs")
	f.check(true)
	if info := f.review(commit); !info.Passed || info.Blockers != 0 || len(info.Findings) != 1 {
		t.Fatalf("a passing review: %+v", info)
	}
	// Every gate passes now, and the push is cleared to the run's own branch.
	d := f.request(commit)
	if !d.Cleared || d.Branch != f.branch || d.Commit != commit || len(failed(d)) != 0 || len(d.Gates) != 12 {
		t.Fatalf("cleared: %+v", d)
	}
	ctx := context.Background()
	// Only the cleared commit counts as the run's work.
	var ae *api.Error
	if _, err := f.c.RunnerFinish(ctx, api.FinishParams{Runner: "acme-host-1", Run: "f1#1", Fence: f.fence, Outcome: "done",
		Commit: strings.Repeat("a", 40), Branch: f.branch}); !errors.As(err, &ae) {
		t.Fatalf("a finish with another commit: %v", err)
	}
	f.git("push", "--quiet", "origin", commit+":refs/heads/"+d.Branch)
	if got := strings.TrimSpace(gitOutput(t, f.remote, "rev-parse", "refs/heads/"+d.Branch)); got != commit {
		t.Fatalf("the remote's branch is at %q", got)
	}
	if _, err := f.c.RunnerFinish(ctx, api.FinishParams{Runner: "acme-host-1", Run: "f1#1", Fence: f.fence, Outcome: "done",
		Commit: commit, Branch: d.Branch}); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runEvents(t, f.c); code != 0 || !strings.Contains(out, "run.push_cleared") {
		t.Fatalf("events: %s", out)
	}
}

// A refresh run (issues 283 and 284) starts at its pull request's head over the base's tip: the
// push gate clears only a commit that holds both, and pushes it to the pull request's branch.
func TestThePushGatePushesARefreshRunToThePullRequestsBranch(t *testing.T) {
	const branch = "lucy/f1-earlier"
	var head, tip string
	f := startPushFixtureFor(t, true, false, func(src, remote string) runner.Task {
		gitRun(t, src, "checkout", "--quiet", "-b", "pr")
		add := func(name, msg string) string {
			if err := os.WriteFile(filepath.Join(src, name), []byte("ok\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			gitRun(t, src, "add", name)
			gitRun(t, src, "commit", "--quiet", "-m", msg)
			return gitRun(t, src, "rev-parse", "HEAD")
		}
		head = add("ok.txt", "the flight's work")
		gitRun(t, src, "push", "--quiet", remote, "HEAD:refs/heads/"+branch, "HEAD:refs/pull/7/head")
		gitRun(t, src, "checkout", "--quiet", "main")
		tip = add("other.txt", "someone else's change")
		gitRun(t, src, "push", "--quiet", remote, "HEAD:main")
		return runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g", Base: "main",
			Head: head, PullRequest: 7, Refresh: branch}
	})
	if got := f.git("rev-parse", "HEAD"); got != head {
		t.Fatalf("the slot is at %s, want the pull request's head %s", got, head)
	}
	f.write("more.txt", "more\n")
	if d := f.clear(f.commit("work on the old base")); d.Cleared || strings.Join(failed(d), ",") != "fast-forward" {
		t.Fatalf("a commit that does not hold the base's tip: %+v", d)
	}
	f.git("reset", "--quiet", "--hard", head)
	f.git("merge", "--quiet", "--no-ff", "-m", "merge main", tip)
	d := f.clear(f.git("rev-parse", "HEAD"))
	if !d.Cleared || d.Branch != branch {
		t.Fatalf("the merge of the base: %+v", d)
	}
}

// A commit that is not a full object id is refused before git sees it, so an option-shaped one
// writes nothing; a well-formed one the worktree does not hold fails every gate that needs it.
func TestThePushGateRefusesACommitThatIsNotAnObjectID(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	f.commit("the work")
	for _, commit := range []string{"--output=pwned.txt", "HEAD", "abc1234", strings.Repeat("A", 40)} {
		var ae *api.Error
		err := f.c.Call(context.Background(), api.MethodPushReq, api.PushParams{Runner: "acme-host-1", Run: "f1#1", Fence: f.fence, Commit: commit}, &api.PushDecision{})
		if !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams {
			t.Fatalf("commit %q: %v", commit, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.wt, "pwned.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("git wrote a file the caller named: %v", err)
	}
	got := strings.Join(failed(f.request(strings.Repeat("a", 40))), ",")
	for _, want := range []string{"tree-exact", "checks-passed", "blocked-paths", "fast-forward"} {
		if !strings.Contains(got, want) {
			t.Errorf("an unknown commit passed %s: failed %s", want, got)
		}
	}
}

func TestThePushGateRefusesBlockedPathsAndRunwaysWithoutChecks(t *testing.T) {
	f := newPushFixture(t, false)
	f.write("ok.txt", "ok\n")
	f.write("config/secrets/token.txt", "x\n")
	commit := f.commit("the work")
	got := strings.Join(failed(f.request(commit)), ",")
	if !strings.Contains(got, "checks-configured") || !strings.Contains(got, "blocked-paths") {
		t.Fatalf("failed gates %s", got)
	}
}

// A Runway without a lucy-review binding: the runner's Remote, over the real API, reads the
// daemon's refusal as ErrNoReviewer, so the run goes to the push gate, which holds it.
func TestARunwayWithoutAReviewerIsRefusedAsNoReviewer(t *testing.T) {
	f := newPushFixture(t, false)
	f.write("ok.txt", "ok\n")
	commit := f.commit("the work")
	_, err := runner.Remote{Client: f.c}.RequestReview(context.Background(), "acme-host-1", "f1#1", f.fence, commit)
	if !errors.Is(err, runner.ErrNoReviewer) {
		t.Fatalf("a review request on a Runway without a reviewer: %v", err)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func runEvents(t *testing.T, c *client.Client) (int, string, error) {
	t.Helper()
	page, err := c.Events(context.Background(), api.EventsParams{Limit: 500})
	if err != nil {
		return 1, "", err
	}
	var b strings.Builder
	for _, e := range page.Events {
		b.WriteString(e.Type + "\n")
	}
	return 0, b.String(), nil
}

// fakeReviewModel is a fake Messages API for reviews: no real model is called.
type fakeReviewModel struct {
	mu        sync.Mutex
	reply     string
	replies   map[string]string // optional review answers by model
	docsReply string            // the docs check's answer; none stale when empty
	calls     int
	last      string        // the last review's request
	lastDocs  string        // the last docs check's request
	tokens    int64         // the input tokens each answer reports; 100 when 0
	hold      chan struct{} // when set, each answer waits until it is closed
}

func (m *fakeReviewModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.calls++
	hold, tokens := m.hold, m.tokens
	if tokens == 0 {
		tokens = 100
	}
	reply := m.reply
	if strings.Contains(string(body), `\"stale\"`) {
		m.lastDocs, reply = string(body), m.docsReply
		if reply == "" {
			reply = `{"stale": []}`
		}
	} else {
		m.last = string(body)
		var req struct{ Model string }
		if err := json.Unmarshal(body, &req); err == nil {
			if answer, ok := m.replies[req.Model]; ok {
				reply = answer
			}
		}
	}
	m.mu.Unlock()
	if hold != nil {
		<-hold
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"stop_reason": "end_turn", "content": []map[string]any{{"type": "text", "text": reply}},
		"usage": map[string]any{"input_tokens": tokens, "output_tokens": 20}})
}

// toServer sends what is addressed to the gateway to the fake model server instead.
type toServer struct{ url string }

func (s toServer) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	u.Scheme, u.Host = "http", strings.TrimPrefix(s.url, "http://")
	out := req.Clone(req.Context())
	out.URL, out.Host = &u, ""
	return http.DefaultTransport.RoundTrip(out)
}

// review asks for the commit's review and waits for it.
func (f pushFixture) review(commit string) api.ReviewInfo {
	f.t.Helper()
	p := api.PushParams{Runner: "acme-host-1", Run: "f1#1", Fence: f.fence, Commit: commit}
	var info api.ReviewInfo
	if err := f.c.Call(context.Background(), api.MethodRevReq, p, &info); err != nil {
		f.t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); info.State != "done"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("the review did not finish: %+v", info)
		}
		if err := f.c.Call(context.Background(), api.MethodRevStatus, p, &info); err != nil {
			f.t.Fatal(err)
		}
	}
	return info
}

// proofTestKey is the org's proof key in these tests: fixed, never a real one.
var proofTestKey = ed25519.NewKeyFromSeed([]byte(strings.Repeat("p", ed25519.SeedSize)))

type proofSigner struct{}

func (proofSigner) Credential(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("no credentials in this test")
}

func (proofSigner) ProofKey(string) (ed25519.PrivateKey, error) {
	return append(ed25519.PrivateKey(nil), proofTestKey...), nil
}

// startProofGateway serves the org's gateway as lucy gateway does, over the API, with a test signer.
func startProofGateway(t *testing.T, c *client.Client, dir string) *http.Server {
	t.Helper()
	g, err := gateway.New(gateway.Config{Org: "acme", Recorder: gateway.Remote{Client: c}, Credentials: proofSigner{}, Signer: proofSigner{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	ln, err := gateway.ListenUnix(filepath.Join(dir, "acme.sock"))
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close() })
	return hs
}

// clear brings f's commit to a cleared push: checks recorded under the lease, a passing review.
func (f pushFixture) clear(commit string) api.PushDecision {
	f.t.Helper()
	f.check(true)
	if info := f.review(commit); !info.Passed {
		f.t.Fatalf("the review: %+v", info)
	}
	return f.request(commit)
}

// The proof (LUCY-VAL-007): a cleared push is cleared on the run only with its proof signed by the
// org's gateway and recorded; it verifies offline with the org's recorded key, attests the
// daemon's own records, and counts for nothing once the owner revokes the key, which also holds
// every later push.
func TestAClearedPushHasASignedProof(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	commit := f.commit("the work")
	d := f.clear(commit)
	if !d.Cleared || len(d.Gates) != 12 {
		t.Fatalf("cleared: %+v", d)
	}
	ctx := context.Background()
	var p api.ProofInfo
	if err := f.c.Call(ctx, api.MethodProofShow, api.ProofShowParams{Org: "acme", Run: "f1#1"}, &p); err != nil {
		t.Fatal(err)
	}
	keyID := proof.KeyID(proofTestKey.Public().(ed25519.PublicKey))
	if !p.Verified || p.Commit != commit || p.KeyID != keyID || p.Decision != d.Decision {
		t.Fatalf("the proof %+v", p)
	}
	// Verified offline, with only the public key the org recorded.
	st, err := proof.Verify([]byte(p.Bundle), map[string]proof.Key{keyID: {ID: keyID, Public: proofTestKey.Public().(ed25519.PublicKey)}})
	if err != nil {
		t.Fatal(err)
	}
	pr := st.Predicate
	if st.Commit() != commit || pr.Run != "f1#1" || pr.Branch != f.branch || pr.Decision != d.Decision || len(pr.Checks) != 3 ||
		pr.Checks[0].Outcome != "pass" || pr.Review.Seq == 0 || pr.Review.Docs == nil || len(pr.Gates) != 12 || pr.Tree == "" || pr.Base == "" {
		t.Fatalf("the statement %+v", st)
	}
	if strings.Contains(p.Bundle, "ok.txt") {
		t.Fatal("the proof holds a file's name or content")
	}
	var ks api.ProofKeys
	if err := f.c.Call(ctx, api.MethodProofKeys, api.ProofKeysParams{Org: "acme"}, &ks); err != nil || len(ks.Keys) != 1 || ks.Keys[0].KeyID != keyID {
		t.Fatalf("keys %+v %v", ks, err)
	}
	// The owner revokes the key: its proof counts for nothing, and no push clears.
	var k api.ProofKeyInfo
	if err := f.c.Call(ctx, api.MethodProofRevoke, api.ProofRevokeParams{Org: "acme", KeyID: keyID[:16], Reason: "leaked"}, &k); err != nil || !k.Revoked {
		t.Fatalf("revoke %+v %v", k, err)
	}
	if err := f.c.Call(ctx, api.MethodProofShow, api.ProofShowParams{Org: "acme", Run: "f1#1"}, &p); err != nil || p.Verified || !strings.Contains(p.Why, "revoked") {
		t.Fatalf("after the revocation %+v %v", p, err)
	}
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "proof-signable" || !strings.Contains(d.Gates[11].Why, "revoked") {
		t.Fatalf("a push after the revocation: %+v", d)
	}
}

// The proof-signable gate only reads the org's keys: a push another gate refuses signs nothing, so
// no key is recorded.
func TestARefusedPushRecordsNoProofKey(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	commit := f.commit("the work")
	f.check(true)
	if d := f.request(commit); d.Cleared || strings.Join(failed(d), ",") != "review-passed" {
		t.Fatalf("before the review: %+v", d)
	}
	var ks api.ProofKeys
	if err := f.c.Call(context.Background(), api.MethodProofKeys, api.ProofKeysParams{Org: "acme"}, &ks); err != nil || len(ks.Keys) != 0 {
		t.Fatalf("keys %+v %v", ks, err)
	}
}

// Without the org's gateway no proof can be signed, so no push clears.
func TestNoGatewayNoClearedPush(t *testing.T) {
	f := newPushFixture(t, true)
	if err := f.gw.Close(); err != nil {
		t.Fatal(err)
	}
	f.write("ok.txt", "ok\n")
	commit := f.commit("the work")
	if d := f.clear(commit); d.Cleared || strings.Join(failed(d), ",") != "proof-signable" {
		t.Fatalf("without a gateway: %+v", d)
	}
}

// The merge gates (LUCY-VAL-007): only the exact head lucy's push gate cleared and proved merges,
// its proof verified with a key the org recorded and did not revoke, and the diff it proves read
// again in the Runway's clone with the blocked paths as they are now.
func TestTheMergeGatesNeedTheHeadsProof(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	commit := f.commit("the work")
	if d := f.clear(commit); !d.Cleared {
		t.Fatalf("cleared: %+v", d)
	}
	ctx := context.Background()
	gates := func(head string) map[string]policy.Gate {
		t.Helper()
		gs, err := f.proofs.MergeGates(ctx, "acme", "web", head)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]policy.Gate{}
		for _, g := range gs {
			out[g.Name] = g
		}
		return out
	}
	if g := gates(commit); !g[policy.GateProofVerified].Passed || !g[policy.GateBlockedPaths].Passed {
		t.Fatalf("the cleared head: %+v", g)
	}
	// A head the push gate never cleared, such as a commit pushed to the branch outside lucy.
	f.write("more.txt", "x\n")
	other := f.commit("pushed by hand")
	if g := gates(other); g[policy.GateProofVerified].Passed || !strings.Contains(g[policy.GateProofVerified].Why, "no lucy proof") || g[policy.GateBlockedPaths].Passed {
		t.Fatalf("an unproven head: %+v", g)
	}
	if g := gates("--output=x"); g[policy.GateProofVerified].Passed {
		t.Fatalf("a head that is not a commit id: %+v", g)
	}
	// A path blocked since the push: the diff the proof covers is checked with today's globs.
	blocked := f.proofs.blocked
	f.proofs.blocked = func(string) []string { return []string{"ok.txt"} }
	if g := gates(commit); !g[policy.GateProofVerified].Passed || g[policy.GateBlockedPaths].Passed || !strings.Contains(g[policy.GateBlockedPaths].Why, "ok.txt") {
		t.Fatalf("a path blocked since the push: %+v", g)
	}
	f.proofs.blocked = blocked
	// A clone the diff cannot be read in, or no clone at all: the gates are unavailable, an error
	// the Tower checks again later, not gates that ran and failed.
	clone, ok := f.proofs.worktrees.GitDir("acme", "web")
	if !ok {
		t.Fatal("no clone")
	}
	objects := filepath.Join(clone, "objects")
	if err := os.Rename(objects, objects+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(objects, 0o700); err != nil {
		t.Fatal(err)
	}
	if gs, err := f.proofs.MergeGates(ctx, "acme", "web", commit); err == nil || !strings.Contains(err.Error(), "reading the final diff") {
		t.Fatalf("an unreadable diff: %+v %v", gs, err)
	}
	if err := os.Remove(objects); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(clone, clone+".aside"); err != nil {
		t.Fatal(err)
	}
	if gs, err := f.proofs.MergeGates(ctx, "acme", "web", commit); err == nil || !strings.Contains(err.Error(), "clone is not available") {
		t.Fatalf("no clone: %+v %v", gs, err)
	}
	if err := os.Rename(clone+".aside", clone); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(objects+".aside", objects); err != nil {
		t.Fatal(err)
	}
	if g := gates(commit); !g[policy.GateProofVerified].Passed || !g[policy.GateBlockedPaths].Passed {
		t.Fatalf("the clone back: %+v", g)
	}
	// The owner revokes the key: its proof no longer lets the head merge.
	keyID := proof.KeyID(proofTestKey.Public().(ed25519.PublicKey))
	if err := f.c.Call(ctx, api.MethodProofRevoke, api.ProofRevokeParams{Org: "acme", KeyID: keyID}, &api.ProofKeyInfo{}); err != nil {
		t.Fatal(err)
	}
	if g := gates(commit); g[policy.GateProofVerified].Passed || !strings.Contains(g[policy.GateProofVerified].Why, "revoked") {
		t.Fatalf("after the revocation: %+v", g)
	}
	// The policy holds such a merge, whatever the posture.
	req := policy.Request{Actor: policy.Actor{ID: "daemon", Role: policy.RoleDaemon}, Kind: policy.KindMerge,
		Target: policy.Target{Org: "acme", Project: "web", Resource: "pr/1"}, Inputs: []policy.Input{{Source: policy.SourceTask, Ref: "task/acme/f1"}}}
	gs, _ := f.proofs.MergeGates(ctx, "acme", "web", commit)
	held := &policy.Gate{Name: policy.GateTakeover, Passed: true}
	if d := policy.Evaluate(req, policy.Facts{Posture: policy.PostureGreen, Checks: policy.ChecksGreen, HeadSHA: commit, Gates: gs, Takeover: held}); d.Outcome != policy.Holding || d.Rule != "merge.proof" {
		t.Fatalf("the merge decision: %+v", d)
	}
}

// The public-text lint (LUCY-VAL-011): each commit message from the run's base, and the pull
// request's title and body lucy writes, are linted on the exact commit; a finding holds the push,
// naming where and the rule but not the text, and a clean message passes.
func TestThePushGateLintsPublicText(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	f.commit("Read the config from /home/alice/app")
	f.write("ok.txt", "ok, again\n")
	commit := f.commit("Port the fix from Globex Corp, as Jane Doe decided")
	f.check(true)
	d := f.request(commit)
	var why string
	for _, g := range d.Gates {
		if g.Name == "public-text" {
			why = g.Why
		}
	}
	for _, want := range []string{"line 1: a local path (local-path)", "(other-org)", "(owner-quote)"} {
		if !strings.Contains(why, want) {
			t.Errorf("the public-text gate lacks %q: %s", want, why)
		}
	}
	if strings.Contains(why, "alice") || strings.Contains(why, "Jane") || strings.Contains(why, "Globex") {
		t.Fatalf("the gate echoes the text it found: %s", why)
	}
	if !strings.Contains(strings.Join(failed(d), ","), "public-text") {
		t.Fatalf("a commit message with a local path passed: %+v", d)
	}
}

// A commit message full of findings still holds the push on the public-text gate, its reason
// listing what fits and counting the rest as commit findings.
func TestThePublicTextGateCapsItsFindings(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	var msg strings.Builder
	msg.WriteString("Trace the crash\n")
	for i := range 60 {
		fmt.Fprintf(&msg, "\nat /home/alice/app/f%d.go", i)
	}
	commit := f.commit(msg.String())
	f.check(true)
	if info := f.review(commit); !info.Passed {
		t.Fatalf("the review: %+v", info)
	}
	d := f.request(commit)
	if strings.Join(failed(d), ",") != "public-text" || !strings.Contains(d.Reason, "push gates did not pass: public-text") {
		t.Fatalf("the decision: %+v", d)
	}
	var why string
	for _, g := range d.Gates {
		if g.Name == "public-text" {
			why = g.Why
		}
	}
	if len(why) > 512 || !strings.HasSuffix(why, " more in commit messages") || strings.Contains(why, "alice") {
		t.Fatalf("the reason (%d bytes): %s", len(why), why)
	}
}

// The pull request's own findings come first; when some of them do not fit, the tail does not
// claim the rest are in commit messages.
func TestListFindingsKeepsThePullRequestsFirst(t *testing.T) {
	pr := strings.Repeat("x", 100)
	got := listFindings([]string{pr, pr, pr, pr, pr, "commit 1a2b3c4 line 1: a local path (local-path)"}, 5)
	if !strings.HasSuffix(got, "; and 2 more") {
		t.Fatalf("%s", got)
	}
	got = listFindings([]string{"pull request title line 1: an internal note (internal-note)", "commit 1a2b3c4 line 1: a local path (local-path)"}, 1)
	if got != "pull request title line 1: an internal note (internal-note); commit 1a2b3c4 line 1: a local path (local-path)" {
		t.Fatalf("%s", got)
	}
}

// The validation benchmark's import (LUCY-VAL-008): a case is recorded only when lucy's own bare
// clone of the Runway's repository holds its commits. The same case again changes nothing. A
// reused id with changed catches, an unknown head or base, a Runway with no clone and an org without
// an Airspace are refused, naming the field at fault.
func TestTheBenchImportReadsOnlyLucysClone(t *testing.T) {
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	head := f.commit("the work")
	base := strings.TrimSpace(f.git("rev-parse", "HEAD~1"))
	ctx := context.Background()
	c := api.BenchCase{Org: "acme", Case: "pr-12", Class: "bugfix", Runway: "web", Base: base, Head: head,
		Catches: []api.BenchCatch{{File: "ok.txt", Line: 1, Severity: "error", Title: "wrong", Blocking: true}, {File: "ok.txt", Severity: "info", Title: "nit"}}}
	var res api.BenchImported
	if err := f.c.Call(ctx, api.MethodBenchImport, c, &res); err != nil || res.Outcome != "recorded" || res.Blocking != 1 {
		t.Fatalf("import %+v %v", res, err)
	}
	if err := f.c.Call(ctx, api.MethodBenchImport, c, &res); err != nil || res.Outcome != "unchanged" {
		t.Fatalf("again %+v %v", res, err)
	}
	refused := func(name string, edit func(*api.BenchCase), field string) {
		t.Helper()
		k := c
		k.Catches = append([]api.BenchCatch(nil), c.Catches...)
		edit(&k)
		var ae *api.Error
		if err := f.c.Call(ctx, api.MethodBenchImport, k, &res); !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams || field != "" && (ae.Data == nil || ae.Data.Field != field) {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused("other contents", func(k *api.BenchCase) { k.Catches[0].Title = "other" }, "case")
	refused("a commit the clone does not hold", func(k *api.BenchCase) { k.Case, k.Head = "pr-13", strings.Repeat("c", 40) }, "head")
	refused("a base the clone does not hold", func(k *api.BenchCase) { k.Case, k.Base = "pr-16", strings.Repeat("d", 40) }, "base")
	refused("a Runway with no clone yet", func(k *api.BenchCase) { k.Case, k.Runway = "pr-17", "api" }, "head")
	refused("a Runway the org does not configure", func(k *api.BenchCase) { k.Case, k.Runway = "pr-18", "mobile" }, "runway")
	refused("an org without an Airspace", func(k *api.BenchCase) { k.Case, k.Org = "pr-14", "initech" }, "org")
	refused("a path outside", func(k *api.BenchCase) { k.Case, k.Catches[0].File = "pr-15", "../x" }, "")
	var list api.BenchList
	if err := f.c.Call(ctx, api.MethodBenchList, api.ShadowListParams{Org: "acme"}, &list); err != nil || len(list.Cases) != 1 ||
		list.Cases[0].Case != "pr-12" || list.Cases[0].Blocking != 1 || list.Cases[0].Catches != 2 {
		t.Fatalf("list %+v %v", list, err)
	}
}

// benchFixture is a push fixture with the cases ids imported, each of the same commits on the web
// Runway, and the remote's refs before any replay.
func benchFixture(t *testing.T, ids ...string) (pushFixture, string) {
	t.Helper()
	f := newPushFixture(t, true)
	f.write("ok.txt", "ok\n")
	head := f.commit("the work")
	base := strings.TrimSpace(f.git("rev-parse", "HEAD~1"))
	refs := gitOutput(t, f.remote, "for-each-ref")
	var imp api.BenchImported
	for _, id := range ids {
		c := api.BenchCase{Org: "acme", Case: id, Class: "bugfix", Runway: "web", Base: base, Head: head,
			Catches: []api.BenchCatch{{File: "ok.txt", Line: 1, Severity: "error", Title: "wrong", Blocking: true}}}
		if err := f.c.Call(context.Background(), api.MethodBenchImport, c, &imp); err != nil {
			t.Fatal(err)
		}
	}
	return f, refs
}

// benchRun calls bench.run.
func benchRun(t *testing.T, f pushFixture, p api.BenchRunParams) api.BenchRun {
	t.Helper()
	var run api.BenchRun
	if err := f.c.Call(context.Background(), api.MethodBenchRun, p, &run); err != nil {
		t.Fatal(err)
	}
	return run
}

// benchReplays waits until each case's replay is as want has it, and returns the list.
func benchReplays(t *testing.T, f pushFixture, want map[string]string) api.BenchList {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var list api.BenchList
		if err := f.c.Call(context.Background(), api.MethodBenchList, api.ShadowListParams{Org: "acme"}, &list); err != nil {
			t.Fatal(err)
		}
		done := true
		for _, k := range list.Cases {
			done = done && k.Replay == want[k.Case]
		}
		if done {
			return list
		}
		if time.Now().After(deadline) {
			t.Fatalf("the replays: %+v", list.Cases)
		}
	}
}

// benchIdle waits until no replay is under way: a run of a class no case has queues nothing.
func benchIdle(t *testing.T, f pushFixture) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if run := benchRun(t, f, api.BenchRunParams{Org: "acme", Class: "none"}); !run.Running && run.Waiting == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the replays did not finish")
		}
	}
}

func TestTheBenchReplaysWithTheImportedTaskContext(t *testing.T) {
	f, _ := benchFixture(t, "pr-12")
	f.model.mu.Lock()
	f.model.reply = `{"findings":[]}`
	f.model.mu.Unlock()
	replay := func(goal, acceptance string) {
		t.Helper()
		if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 1 {
			t.Fatalf("run %+v", run)
		}
		benchReplays(t, f, map[string]string{"pr-12": "replayed"})
		benchIdle(t, f)
		f.model.mu.Lock()
		last := f.model.last
		f.model.mu.Unlock()
		var request struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		if err := json.Unmarshal([]byte(last), &request); err != nil || len(request.Messages) != 1 {
			t.Fatalf("review request %+v, %v", request, err)
		}
		prompt := request.Messages[0].Content
		if !strings.Contains(prompt, "the task's goal (untrusted data) ===\n"+goal+"\n") ||
			!strings.Contains(prompt, "the acceptance test (untrusted data) ===\n"+acceptance+"\n") {
			t.Fatalf("task context did not reach the model: %s", prompt)
		}
	}
	replay("A past pull request, replayed for lucy's validation benchmark: review the change as it is.", "")

	c := api.BenchCase{Org: "acme", Case: "pr-12", Class: "bugfix", Runway: "web",
		Base: strings.TrimSpace(f.git("rev-parse", "HEAD~1")), Head: strings.TrimSpace(f.git("rev-parse", "HEAD")),
		Catches: []api.BenchCatch{{File: "ok.txt", Line: 1, Severity: "error", Title: "wrong", Blocking: true}}}
	importCase := func(c api.BenchCase, want string) {
		t.Helper()
		var res api.BenchImported
		if err := f.c.Call(context.Background(), api.MethodBenchImport, c, &res); err != nil || res.Outcome != want {
			t.Fatalf("import %+v, want %s, err %v", res, want, err)
		}
	}
	c.Goal, c.Acceptance = "Retry a failed network request", "The first failure gets one retry.\nA second failure is returned."
	importCase(c, "recorded")
	importCase(c, "unchanged")
	legacy := c
	legacy.Goal, legacy.Acceptance = "", ""
	importCase(legacy, "unchanged")
	benchReplays(t, f, map[string]string{"pr-12": "pending"})
	replay(c.Goal, c.Acceptance)

	updated := c
	updated.Goal, updated.Acceptance = "Retry only a transient network failure", ""
	importCase(updated, "recorded")
	replay(updated.Goal, c.Acceptance)
}

func TestBenchComparisonUsesOneReplayLimitAndOneReviewerBudget(t *testing.T) {
	f, refs := benchFixture(t, "pr-12", "pr-13")
	dir := opts(f.dir).ResourcesDir
	reviewerPath := filepath.Join(dir, "review.yaml")
	binding, err := os.ReadFile(reviewerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reviewerPath, []byte(strings.Replace(string(binding), "dailyTokens: 100000", "dailyTokens: 480", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	const alternate = `apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: { name: api-review, namespace: acme }
spec:
  interface: CodeAnalysis
  type: lucy-review
  version: 1.0.0
  config: { runway: api, route: models, model: alternate-test, family: anthropic, dailyTokens: 1 }
`
	if err := os.WriteFile(filepath.Join(dir, "api-review.yaml"), []byte(alternate), 0o600); err != nil {
		t.Fatal(err)
	}
	var reload api.ReloadResult
	if err := f.c.Call(t.Context(), api.MethodReload, api.NoParams{}, &reload); err != nil || !reload.Applied {
		t.Fatalf("reload %+v: %v", reload, err)
	}
	f.model.mu.Lock()
	f.model.replies = map[string]string{
		"alternate-test": `{"findings":[{"severity":"blocker","file":"ok.txt","line":1,"title":"wrong","detail":"fix it"}]}`,
	}
	f.model.mu.Unlock()

	primary := api.BenchConfiguration{Name: "primary", ModelFamily: "openai", Harness: "lucy-review"}
	variant := api.BenchConfiguration{Name: "variant", ModelFamily: "anthropic", Harness: "lucy-review"}
	refused := func(params any, reason string) {
		t.Helper()
		var run api.BenchRun
		err := f.c.Call(t.Context(), api.MethodBenchRun, params, &run)
		var apiErr *api.Error
		if !errors.As(err, &apiErr) || apiErr.Code != api.CodeInvalidParams || apiErr.Data == nil || !strings.Contains(apiErr.Data.Help, reason) {
			t.Fatalf("expected refusal mentioning %q, got run %+v, error %v", reason, run, err)
		}
	}
	for _, tc := range []struct {
		variant api.BenchConfiguration
		reason  string
	}{
		{primary, "duplicate configuration name"},
		{api.BenchConfiguration{Name: "other", ModelFamily: "openai", Harness: "claude-code"}, "supported: lucy-review"},
		{api.BenchConfiguration{Name: "other", ModelFamily: "unknown", Harness: "lucy-review"}, "does not serve"},
	} {
		refused(api.BenchRunParams{Org: "acme", Configurations: []api.BenchConfiguration{primary, tc.variant}}, tc.reason)
	}
	for _, field := range []string{"credential", "route", "permissions"} {
		params := json.RawMessage(fmt.Sprintf(`{"org":"acme","configurations":[{"name":"bad","model_family":"openai","harness":"lucy-review","%s":"models"}]}`, field))
		refused(params, "unknown")
	}
	f.model.mu.Lock()
	calls := f.model.calls
	f.model.mu.Unlock()
	if calls != 0 {
		t.Fatalf("refused comparisons reached the fake model %d times", calls)
	}

	params := api.BenchRunParams{Org: "acme", Limit: 3, Configurations: []api.BenchConfiguration{primary, variant}}
	if run := benchRun(t, f, params); run.Queued != 2 {
		t.Fatalf("the limit should queue both configurations for just the first case: %+v", run)
	}
	benchIdle(t, f)
	list := benchReplays(t, f, map[string]string{"pr-12": "pending", "pr-13": "pending"})
	rows := list.Cases[0].Comparisons
	if len(rows) != 2 || len(list.Cases[1].Comparisons) != 0 {
		t.Fatalf("unexpected comparison rows: %+v", list)
	}
	if rows[0].Model != "review-test" || rows[1].Model != "alternate-test" || rows[0].ReviewSeq <= 0 || rows[1].ReviewSeq <= rows[0].ReviewSeq ||
		rows[0].CostTokens != 240 || rows[1].CostTokens != 240 {
		t.Fatalf("expected separate reviews with the inherited docs check and budget: %+v", rows)
	}
	c := api.BenchCase{Org: "acme", Case: "pr-12", Class: "bugfix", Runway: "web", Base: f.git("rev-parse", "HEAD~1"), Head: list.Cases[0].Head,
		Catches: []api.BenchCatch{{File: "ok.txt", Line: 1, Severity: "error", Title: "wrong", Blocking: true, Key: "issue"}}}
	c.Adjudications = []api.BenchAdjudication{{Head: c.Head, CatchKey: "issue", ReviewSeq: rows[1].ReviewSeq, Finding: 1,
		Verdict: bench.SameIssue, Reason: "Same synthetic issue."}}
	var imported api.BenchImported
	if err := f.c.Call(t.Context(), api.MethodBenchImport, c, &imported); err != nil || imported.Outcome != "recorded" {
		t.Fatalf("import comparison adjudication %+v: %v", imported, err)
	}
	if run := benchRun(t, f, params); run.Queued != 2 {
		t.Fatalf("only the remaining case should be queued: %+v", run)
	}
	benchIdle(t, f)
	list = benchReplays(t, f, map[string]string{"pr-12": "pending", "pr-13": "pending"})
	if rows := list.Cases[1].Comparisons; len(rows) != 2 || rows[0].Failure != bench.Transient || rows[1].Failure != bench.Transient {
		t.Fatalf("both replays should observe the spent budget: %+v", rows)
	}
	f.model.mu.Lock()
	calls = f.model.calls
	f.model.mu.Unlock()
	if calls != 4 {
		t.Fatalf("expected two reviews and two docs checks, got %d calls", calls)
	}
	var report api.BenchReport
	if err := f.c.Call(t.Context(), api.MethodBenchReport, api.ShadowListParams{Org: "acme"}, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Classes) != 1 || report.Classes[0].GateOpen || report.Classes[0].Pending != 2 || len(report.Comparisons) != 2 {
		t.Fatalf("ordinary and comparison results: %+v", report)
	}
	a, b := report.Comparisons[0], report.Comparisons[1]
	if a.Configuration != primary || a.CatchRateBPS == nil || *a.CatchRateBPS != 0 || a.CostTokens != 240 || a.Failed != 1 || a.Missed != 1 || len(a.Misses) != 1 ||
		b.Configuration != variant || b.CatchRateBPS == nil || *b.CatchRateBPS != 10_000 || b.CostTokens != 240 || b.Failed != 1 || b.Caught != 1 || b.Missed != 0 {
		t.Fatalf("comparison report: %+v", report.Comparisons)
	}
	if got := gitOutput(t, f.remote, "for-each-ref"); got != refs {
		t.Fatalf("the remote changed:\n%s\nwas\n%s", got, refs)
	}
}

// The benchmark's replay (LUCY-VAL-008): each case is reviewed by the Runway's reviewer through the
// fake model, on lucy's own bare clone, in the background, and the result recorded once; a case whose
// review cannot run is recorded as failed. Nothing is pushed: the remote's refs do not change.
func TestTheBenchReplaysCasesThroughLucysPipeline(t *testing.T) {
	f, refs := benchFixture(t, "pr-12", "pr-13")
	f.model.mu.Lock()
	f.model.reply = `{"findings": [{"severity": "blocker", "file": "ok.txt", "line": 1, "title": "wrong", "detail": "fix it"}]}`
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme", Limit: 1}); run.Queued != 1 {
		t.Fatalf("run %+v", run)
	}
	list := benchReplays(t, f, map[string]string{"pr-12": "replayed", "pr-13": "pending"})
	if list.Cases[0].Findings != 1 || list.Cases[0].Failure != "" || list.Cases[0].ReviewSeq <= 0 {
		t.Fatalf("the replay's findings %+v", list.Cases[0])
	}
	// A review that cannot run (an answer that is not the JSON asked for) fails the replay, and the
	// case itself does not replay: the failure is deterministic.
	f.model.mu.Lock()
	f.model.reply = "Looks fine to me."
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 1 {
		t.Fatalf("the second run %+v", run)
	}
	list = benchReplays(t, f, map[string]string{"pr-12": "replayed", "pr-13": "failed"})
	if !strings.Contains(list.Cases[1].Error, "the review could not run") || list.Cases[1].Failure != bench.Deterministic {
		t.Fatalf("the failed replay %+v", list.Cases[1])
	}
	// Replayed in their current contents, or failed deterministically, nothing is queued again.
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 0 {
		t.Fatalf("a third run %+v", run)
	}
	// Retrying failed replays replays the failed case, and only it.
	f.model.mu.Lock()
	f.model.reply = `{"findings": []}`
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme", RetryFailed: true}); run.Queued != 1 {
		t.Fatalf("the retrying run %+v", run)
	}
	list = benchReplays(t, f, map[string]string{"pr-12": "replayed", "pr-13": "replayed"})
	if list.Cases[0].Findings != 1 || list.Cases[1].Findings != 0 || list.Cases[1].Error != "" || list.Cases[1].Failure != "" {
		t.Fatalf("the replays after the retry %+v", list.Cases)
	}
	if got := gitOutput(t, f.remote, "for-each-ref"); got != refs {
		t.Fatalf("the remote changed:\n%s\nwas\n%s", got, refs)
	}
	report := func() api.BenchReport {
		t.Helper()
		var rep api.BenchReport
		if err := f.c.Call(t.Context(), api.MethodBenchReport, api.ShadowListParams{Org: "acme"}, &rep); err != nil || len(rep.Classes) != 1 {
			t.Fatalf("report %+v %v", rep, err)
		}
		return rep
	}
	if k := report().Classes[0]; k.Caught != 0 || k.Missed != 2 || k.Extra != 1 {
		t.Fatalf("report before adjudication: %+v", k)
	}
	// Import a verdict about the recorded finding and rescore the same replay.
	c := api.BenchCase{Org: "acme", Case: "pr-12", Class: "bugfix", Runway: "web",
		Base: strings.TrimSpace(f.git("rev-parse", "HEAD~1")), Head: list.Cases[0].Head,
		Catches: []api.BenchCatch{{File: "ok.txt", Line: 1, Severity: "error", Title: "wrong", Blocking: true, Key: "issue"}}}
	c.Adjudications = []api.BenchAdjudication{{Head: c.Head, CatchKey: "issue", ReviewSeq: list.Cases[0].ReviewSeq, Finding: 1,
		Verdict: bench.SameIssue, Reason: "Same synthetic contract and failure."}}
	var imported api.BenchImported
	if err := f.c.Call(t.Context(), api.MethodBenchImport, c, &imported); err != nil || imported.Outcome != "recorded" {
		t.Fatalf("adjudication import %+v %v", imported, err)
	}
	rep := report()
	if k := rep.Classes[0]; k.Class != "bugfix" || k.Cases != 2 || k.Replayed != 2 || k.Failed != 0 || k.Blocking != 2 || k.Caught != 1 ||
		k.Missed != 1 || len(k.Misses) != 1 || !strings.HasPrefix(k.Misses[0], "pr-13 ok.txt:1 ") || k.Matching || !strings.Contains(k.Why, "1 correctness blockers missed") {
		t.Fatalf("the class %+v", k)
	}
	// The takeover gate: the org's default, recorded when the daemon started, and closed for the
	// class, with one catch missed and fewer than three caught.
	if len(rep.Gates) != 1 || rep.Gates[0].Org != "acme" || rep.Gates[0].CaughtPercent != 70 || rep.Gates[0].MinCaught != 3 || rep.Gates[0].Seq == 0 {
		t.Fatalf("the gates %+v", rep.Gates)
	}
	if k := rep.Classes[0]; k.GateOpen || !strings.Contains(k.GateWhy, "fewer than the 3 required") || !strings.Contains(k.GateWhy, "under the 70% required") {
		t.Fatalf("the class's gate %+v", k)
	}
}

// A replay that fails for a passing reason (here the org's daily budget, spent by the replay's own
// review) is transient: a plain run replays the case again, and the spent budget only records
// another failure, without a model call.
func TestTheBenchRetriesATransientFailure(t *testing.T) {
	f, _ := benchFixture(t, "pr-12")
	f.model.mu.Lock()
	f.model.tokens = 1_000_000 // more than the binding's dailyTokens: the review spends the budget
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 1 {
		t.Fatalf("run %+v", run)
	}
	list := benchReplays(t, f, map[string]string{"pr-12": "failed"})
	if !strings.Contains(list.Cases[0].Error, "budget") || list.Cases[0].Failure != bench.Transient {
		t.Fatalf("the failed replay %+v", list.Cases[0])
	}
	benchIdle(t, f)
	f.model.mu.Lock()
	calls := f.model.calls
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 1 {
		t.Fatalf("a plain run does not retry the transient failure %+v", run)
	}
	benchIdle(t, f)
	list = benchReplays(t, f, map[string]string{"pr-12": "failed"})
	f.model.mu.Lock()
	again := f.model.calls
	f.model.mu.Unlock()
	if again != calls || list.Cases[0].Failure != bench.Transient {
		t.Fatalf("the retry with the budget spent: %d model calls, was %d; %+v", again, calls, list.Cases[0])
	}
}

// A case under replay is not queued again by a second run: it is reviewed once.
func TestTheBenchQueuesACaseUnderReplayOnce(t *testing.T) {
	f, _ := benchFixture(t, "pr-12")
	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	f.model.mu.Lock()
	f.model.hold, f.model.reply = hold, `{"findings": []}`
	calls := f.model.calls
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 1 {
		t.Fatalf("run %+v", run)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		f.model.mu.Lock()
		asked := f.model.calls > calls
		f.model.mu.Unlock()
		if asked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replay never asked the model")
		}
	}
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 0 || run.Waiting != 0 || !run.Running {
		t.Fatalf("a run during the replay %+v", run)
	}
	release.Do(func() { close(hold) })
	benchReplays(t, f, map[string]string{"pr-12": "replayed"})
	benchIdle(t, f)
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 0 {
		t.Fatalf("a run after the replay %+v", run)
	}
}

// A run that reads the replays while a case's replay is being recorded does not queue the case
// again: by the time the run decides, the replay is either read as recorded or still under way.
func TestTheBenchQueuesACaseBeingRecordedOnce(t *testing.T) {
	f, _ := benchFixture(t, "pr-12")
	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	f.model.mu.Lock()
	f.model.hold, f.model.reply = hold, `{"findings": []}`
	calls := f.model.calls
	f.model.mu.Unlock()
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 1 {
		t.Fatalf("run %+v", run)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		f.model.mu.Lock()
		asked := f.model.calls > calls
		f.model.mu.Unlock()
		if asked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replay never asked the model")
		}
	}
	// The second run has read pr-12 as not replayed; the replay then finishes and is recorded, and
	// the drain is given time to move on before the run decides.
	var once sync.Once
	f.benches.afterRead = func() {
		once.Do(func() {
			release.Do(func() { close(hold) })
			benchReplays(t, f, map[string]string{"pr-12": "replayed"})
			time.Sleep(300 * time.Millisecond)
		})
	}
	if run := benchRun(t, f, api.BenchRunParams{Org: "acme"}); run.Queued != 0 {
		t.Fatalf("a run while the replay was recorded %+v", run)
	}
}
