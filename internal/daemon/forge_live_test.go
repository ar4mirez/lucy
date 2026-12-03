//go:build live

package daemon

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

const (
	liveOrg     = "forge-live"
	liveProject = "throwaway"
	liveRunway  = liveOrg + "/" + liveProject
	liveCheck   = "forge-live"
)

func TestGitHubForgeLive(t *testing.T) {
	repo := os.Getenv("LUCY_FORGE_LIVE_REPO")
	if repo == "" {
		t.Skip("set LUCY_FORGE_LIVE_REPO to the throwaway repository described in the runbook")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`).MatchString(repo) ||
		os.Getenv("LUCY_FORGE_LIVE_CONFIRM") != repo {
		t.Fatal("LUCY_FORGE_LIVE_CONFIRM must expressly name the same throwaway owner/repository")
	}
	bindingPath := liveEnvPath(t, "LUCY_FORGE_LIVE_BINDING")
	binary := liveEnvPath(t, "LUCY_FORGE_LIVE_LUCY")
	vaultDir := liveEnvPath(t, "LUCY_FORGE_LIVE_VAULT")
	pass := liveEnvPath(t, "LUCY_FORGE_LIVE_PASSPHRASE")
	captures := liveEnvPath(t, "LUCY_FORGE_LIVE_CAPTURES")
	if err := os.Mkdir(captures, 0o700); err != nil {
		t.Fatalf("capture directory must be new: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	settings, err := os.ReadFile(bindingPath)
	if err != nil {
		t.Fatal(err)
	}
	res := spec.LoadFile("gateway.yaml", settings)
	if len(res) != 1 || !res[0].Valid() || res[0].Resource == nil {
		t.Fatal("provide one valid gateway AdapterBinding")
	}
	org, binding, ok, err := gateway.BindingFrom(*res[0].Resource)
	if err != nil || !ok || org != liveOrg || binding.Forge == "" {
		t.Fatalf("provide a forge gateway binding in namespace %s: %v", liveOrg, err)
	}
	for _, route := range binding.Routes {
		if route.Name == binding.Forge && (route.GitHubApp == nil || route.GitHubApp.IdentityRepository != repo) {
			t.Fatal("the live forge route needs GitHub App authentication with the confirmed repository as identityRepository")
		}
	}

	repoPath := "/repos/" + repo
	remote := "https://github.com/" + repo + ".git"
	state := shortTempDir(t)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(state, "rt"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(state, "xdg-data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(state, "xdg-state"))
	o := opts(state)
	o.SocketPath = "" // Default daemon socket within the isolated XDG runtime directory.
	verified := make(liveForgeLog, 1)
	o.Log = slog.New(slog.NewTextHandler(verified, nil))
	if err := os.Mkdir(o.ResourcesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runway := fmt.Sprintf("apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: {name: %s, namespace: %s}\nspec: {repository: %q}\n", liveProject, liveOrg, repo)
	for name, content := range map[string][]byte{"gateway.yaml": settings, "runway.yaml": []byte(runway)} {
		if err := os.WriteFile(filepath.Join(o.ResourcesDir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	startDaemon(t, o)
	startLiveGateway(t, binary, vaultDir, pass)
	ready, stopWaiting := context.WithTimeout(ctx, 20*time.Second)
	defer stopWaiting()
	select {
	case <-verified:
	case <-ready.Done():
		t.Fatal("daemon did not verify the gateway's GitHub App identity")
	}
	store, err := openStore(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	source := &worktree.Source{}
	source.SetRunways([]spec.Resource{*spec.LoadFile("runway.yaml", []byte(runway))[0].Resource})
	rt, err := RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	dial := supervise.GatewayTransport(filepath.Join(rt, "gateway"))(liveOrg).(*http.Transport)
	t.Cleanup(dial.CloseIdleConnections)
	wire := &liveForgeTransport{dial: dial, dir: captures}
	forge := github.New(github.Config{
		RemoteOf: source.ForgeRemote,
		Binding: func(org string) (github.Binding, bool) {
			return github.Binding{Route: binding.Forge, Identity: binding.Identity}, org == liveOrg
		},
		Transport: func(string) http.RoundTripper { return wire },
		Issuer:    &capability.Issuer{Store: store},
	})
	livePoll(t, ctx, "gateway App identity", func() bool {
		err := forge.VerifyIdentity(ctx, liveOrg)
		if err != nil && !errors.Is(err, github.ErrGatewayConnection) {
			t.Fatal(err)
		}
		return err == nil
	})

	var rules []struct{}
	liveAPI(t, ctx, http.MethodGet, repoPath+"/rulesets", nil, &rules)
	if len(rules) != 0 {
		t.Fatal("start with a throwaway repository that has no rulesets")
	}
	clone := filepath.Join(t.TempDir(), "throwaway")
	liveGit(t, ctx, "", "clone", "--branch", "main", "--", remote, clone)
	initial := liveGit(t, ctx, clone, "rev-parse", "HEAD")
	// Move main before enabling the rule, then open a branch based on the previous main.
	liveCommit(t, ctx, clone, "live-base.txt", "Advance the base")
	liveGit(t, ctx, clone, "push", "origin", "HEAD:refs/heads/main")
	base := liveGit(t, ctx, clone, "rev-parse", "HEAD")
	liveRuleset(t, ctx, repoPath, initial)
	const branch = "lucy-forge-live"
	liveGit(t, ctx, clone, "switch", "-c", branch, initial)
	liveCommit(t, ctx, clone, "live-topic.txt", "Exercise the forge")
	liveGit(t, ctx, clone, "push", "origin", "HEAD:refs/heads/"+branch)
	head := liveGit(t, ctx, clone, "rev-parse", "HEAD")

	var issue struct {
		Number int `json:"number"`
	}
	liveAPI(t, ctx, http.MethodPost, repoPath+"/issues", map[string]string{"title": "Forge live issue"}, &issue)
	issueRef := fmt.Sprintf("#%d", issue.Number)

	push := liveDecision(t, ctx, store, policy.KindPush, branch, head, policy.Facts{})
	pr, err := forge.OpenPullRequest(ctx, liveRunway, branch, head, "main", "Forge live check", "Closes "+issueRef, push)
	if err != nil {
		t.Fatal(err)
	}
	if observed := liveGreen(t, ctx, forge, pr, head); !observed.Behind || observed.BaseSHA != base {
		t.Fatalf("expected the test branch to be behind the advanced base: %+v", observed)
	}

	wire.beforeUpdate = func() {
		liveCommit(t, ctx, clone, "live-topic.txt", "Move the pull request head")
		liveGit(t, ctx, clone, "push", "origin", "HEAD:refs/heads/"+branch)
		head = liveGit(t, ctx, clone, "rev-parse", "HEAD")
		// Wait for GitHub to observe the push before releasing the stale request.
		livePoll(t, ctx, "pushed head on GitHub", func() bool {
			var current struct {
				Head struct {
					SHA string `json:"sha"`
				} `json:"head"`
			}
			liveAPI(t, ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, pr), nil, &current)
			return current.Head.SHA == head
		})
	}
	target := fmt.Sprintf("pr/%d", pr)
	stale := head
	update := liveDecision(t, ctx, store, policy.KindUpdateBranch, target, stale, policy.Facts{Adopted: true, BaseRef: "main", BaseSHA: base})
	if _, err := forge.UpdateBranch(ctx, liveRunway, pr, stale, update); !errors.Is(err, tower.ErrHeadMoved) || wire.beforeUpdate != nil {
		t.Fatalf("update raced a push: %v, want ErrHeadMoved from GitHub", err)
	}

	liveGreen(t, ctx, forge, pr, head)
	// The daemon serves the real gateway and enforces takeover. A test Tower using the isolated
	// event log supplies a proof of this throwaway head and exercises the real merge order.
	proofs := &sim.Proofs{}
	proofs.Prove(head)
	cfg := tower.Config{Store: store, Forge: forge, Clock: wallClock{}, Runtime: &sim.Runtime{}, Proofs: proofs, Takeover: &sim.Takeovers{},
		RepositoryOf: source.RepositoryOf}
	tw, err := tower.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	const flight = "live-forge"
	task := tower.Spec{ID: flight, Org: liveOrg, Project: liveProject, Posture: policy.PostureGreen, Closes: []int{issue.Number}}
	if err := tw.Adopt(ctx, task, pr, []string{binding.Identity}); err != nil {
		t.Fatal(err)
	}
	wire.dropMerge = true
	status, err := tw.MergeNow(ctx, flight)
	if err != nil || status.State != tower.StateReview || !wire.dropped {
		t.Fatalf("merge reply was not lost after GitHub accepted it: %s, %v", status.State, err)
	}
	tw, err = tower.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	livePoll(t, ctx, "merge recovery", func() bool {
		current, err := forge.PullRequest(ctx, liveRunway, pr)
		if err != nil {
			t.Fatal(err)
		}
		if !current.Merged {
			return false
		}
		if current.HeadSHA != head || current.MergedBy != binding.Identity {
			t.Fatalf("GitHub attributed the merge to %q at %q", current.MergedBy, current.HeadSHA)
		}
		status, err := tw.MergeNow(ctx, flight)
		if err != nil || status.State != tower.StateTakeoff || wire.mergeWrites != 1 {
			t.Fatalf("expected recovery on the cleared head with one merge write: %s, %v", status.State, err)
		}
		return true
	})

	livePoll(t, ctx, "issue closed by the merge", func() bool {
		closed, err := forge.ClosedIssues(ctx, liveRunway, pr)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(closed, issue.Number)
	})
	reopen := liveDecision(t, ctx, store, policy.KindReopen, issueRef, "", policy.Facts{ClosingIssues: []string{issueRef}})
	if err := forge.ReopenIssue(ctx, liveRunway, issue.Number, reopen); err != nil {
		t.Fatal(err)
	}
	var reopened struct {
		State string `json:"state"`
	}
	liveAPI(t, ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d", repoPath, issue.Number), nil, &reopened)
	if reopened.State != "open" {
		t.Fatalf("issue state = %q, want open", reopened.State)
	}
}

type liveForgeLog chan struct{}

func (l liveForgeLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`msg="forge identity verified"`)) {
		select {
		case l <- struct{}{}:
		default:
		}
	}
	return os.Stderr.Write(p)
}

func liveEnvPath(t *testing.T, key string) string {
	t.Helper()
	path := os.Getenv(key)
	if !filepath.IsAbs(path) {
		t.Fatalf("%s must be an absolute path", key)
	}
	return path
}

func startLiveGateway(t *testing.T, binary, vaultDir, pass string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "gateway", "--org", liveOrg, "--vault", vaultDir, "--passphrase-file", pass)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := cmd.Wait(); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
}

func liveRuleset(t *testing.T, ctx context.Context, repoPath, initial string) {
	t.Helper()
	var integration int64
	livePoll(t, ctx, "seeded Actions check", func() bool {
		var runs struct {
			CheckRuns []struct {
				Name       string `json:"name"`
				Conclusion string `json:"conclusion"`
				App        struct {
					ID   int64  `json:"id"`
					Slug string `json:"slug"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		liveAPI(t, ctx, http.MethodGet, repoPath+"/commits/"+initial+"/check-runs", nil, &runs)
		for _, check := range runs.CheckRuns {
			if check.Name == liveCheck && check.Conclusion == "success" && check.App.Slug == "github-actions" {
				integration = check.App.ID
				return integration > 0
			}
		}
		return false
	})
	liveAPI(t, ctx, http.MethodPost, repoPath+"/rulesets", map[string]any{
		"name": "lucy forge live", "target": "branch", "enforcement": "active",
		"conditions": map[string]any{"ref_name": map[string][]string{"include": {"refs/heads/main"}, "exclude": {}}},
		"rules": []map[string]any{{"type": "required_status_checks", "parameters": map[string]any{
			"strict_required_status_checks_policy": false,
			"required_status_checks":               []map[string]any{{"context": liveCheck, "integration_id": integration}},
		}}},
	}, nil)
	livePoll(t, ctx, "active Actions-pinned required check", func() bool {
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Checks []struct {
					Context     string `json:"context"`
					Integration int64  `json:"integration_id"`
				} `json:"required_status_checks"`
			} `json:"parameters"`
		}
		liveAPI(t, ctx, http.MethodGet, repoPath+"/rules/branches/main", nil, &rules)
		return len(rules) == 1 && rules[0].Type == "required_status_checks" &&
			len(rules[0].Parameters.Checks) == 1 && rules[0].Parameters.Checks[0].Context == liveCheck &&
			rules[0].Parameters.Checks[0].Integration == integration
	})
}

func liveCommit(t *testing.T, ctx context.Context, dir, filename, message string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(message+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveGit(t, ctx, dir, "add", "--", filename)
	liveGit(t, ctx, dir, "-c", "user.name=Lucy Live", "-c", "user.email=lucy-live@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "-m", message)
}

func liveGit(t *testing.T, ctx context.Context, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func liveAPI(t *testing.T, ctx context.Context, method, path string, input, output any) {
	t.Helper()
	// Prefix the JSON so gh-axi preserves it as a caller-shaped scalar.
	const prefix = "lucy:"
	args := []string{"api", method, path, "--hostname", "github.com", "--full", "--jq", `"lucy:" + tojson`}
	var stdin io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, "--input", "-")
		stdin = bytes.NewReader(data)
	}
	cmd := exec.CommandContext(ctx, "gh-axi", args...)
	cmd.Stdin, cmd.Stderr = stdin, os.Stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("GitHub setup %s: %v", method, err)
	}
	if output != nil {
		raw, ok := strings.CutPrefix(strings.TrimSpace(string(data)), prefix)
		if !ok {
			t.Fatalf("GitHub setup %s returned no JSON", method)
		}
		if err := json.Unmarshal([]byte(raw), output); err != nil {
			t.Fatal(err)
		}
	}
}

func livePoll(t *testing.T, ctx context.Context, what string, ready func() bool) {
	t.Helper()
	for !ready() {
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatalf("wait for %s: %v", what, ctx.Err())
		case <-timer.C:
		}
	}
}

func liveGreen(t *testing.T, ctx context.Context, forge *github.Client, pr int, head string) tower.PullRequest {
	t.Helper()
	var observed tower.PullRequest
	livePoll(t, ctx, "green required check on the expected head", func() bool {
		p, err := forge.PullRequest(ctx, liveRunway, pr)
		if err != nil {
			t.Fatal(err)
		}
		observed = p
		return p.HeadSHA == head && p.Checks == policy.ChecksGreen && !p.RequiredUnreported && !p.Conflict
	})
	return observed
}

func liveDecision(t *testing.T, ctx context.Context, store *eventstore.Store, kind policy.Kind, target, head string, facts policy.Facts) int64 {
	t.Helper()
	req := policy.Request{Actor: policy.Actor{ID: tower.ActorDaemon, Role: policy.RoleDaemon},
		Kind: kind, Target: policy.Target{Org: liveOrg, Project: liveProject, Resource: target},
		Inputs: []policy.Input{{Source: policy.SourceTask, Ref: "live-fixture"}}}
	facts.HeadSHA = head
	decision := policy.Evaluate(req, facts)
	if kind == policy.KindPush {
		// The owner pushed the branch for the fixture. A real push decision is out of scope.
		decision = policy.Decision{Outcome: policy.Cleared}
	}
	if decision.Outcome != policy.Cleared {
		t.Fatalf("fixture decision %s was refused: %s", kind, decision.Reason)
	}
	events, err := store.Append(ctx, policy.Stream, eventstore.AnyVersion, tower.ActorDaemon, policy.NewRecord(req, facts, decision))
	if err != nil {
		t.Fatal(err)
	}
	return events[0].Seq
}

// liveForgeTransport captures only gateway response bodies, holds the update after its pre-read,
// and drops the successful merge's reply after recording it. Calls are driven serially by the test.
type liveForgeTransport struct {
	dial         http.RoundTripper
	dir          string
	beforeUpdate func()
	dropMerge    bool
	dropped      bool
	mergeWrites  int
	count        int
}

func (w *liveForgeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/update-branch") && w.beforeUpdate != nil {
		push := w.beforeUpdate
		w.beforeUpdate = nil
		push()
	}
	merge := r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge")
	if merge {
		w.mergeWrites++
	}
	reply, err := w.dial.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(reply.Body, (8<<20)+1))
	_ = reply.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(data) > 8<<20 {
		return nil, errors.New("live forge capture exceeded the response limit")
	}
	if len(data) != 0 {
		w.count++
		name := fmt.Sprintf("%04d-%s-%s-%d.json", w.count, r.Method, filepath.Base(r.URL.Path), reply.StatusCode)
		if err := os.WriteFile(filepath.Join(w.dir, name), data, 0o600); err != nil {
			return nil, err
		}
	}
	if merge && w.dropMerge && reply.StatusCode == http.StatusOK {
		w.dropped = true
		return nil, errors.New("live test dropped the merge reply")
	}
	reply.Body = io.NopCloser(bytes.NewReader(data))
	return reply, nil
}
