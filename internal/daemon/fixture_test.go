package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/tower"
)

func TestFixtureFlightPushesOnlyItsBranch(t *testing.T) {
	f := startPushFixture(t, true, true)
	if !f.lease.Fixture || f.git("show", "HEAD:README") != "web" {
		t.Fatalf("the lease did not check out the fixture: %+v", f.lease)
	}
	if repo, ok := f.proofs.worktrees.RepositoryOf("acme", "web"); ok || repo != "" {
		t.Fatalf("a fixture resolved to a forge repository: %q, %v", repo, ok)
	}
	main := f.git("--git-dir="+f.remote, "rev-parse", "main")
	other := filepath.Join(f.dir, "other.git")
	gitRun(t, f.dir, "init", "--quiet", "--bare", other)
	f.git("config", "remote.origin.pushurl", other)
	f.git("config", "filter.fixture.clean", "touch filter-ran; cat")
	f.write(".gitattributes", "ok.txt filter=fixture\n")
	base := filepath.Join(filepath.Dir(f.wt), "base.git")
	for _, name := range []string{filepath.Join(base, "hooks", "pre-commit"), filepath.Join(f.remote, "hooks", "pre-receive")} {
		if err := os.WriteFile(name, []byte("#!/bin/sh\ntouch hook-ran\nexit 42\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.dir, "outside.txt"), []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.dir, filepath.Join(f.wt, "escape")); err != nil {
		t.Fatal(err)
	}
	// The symlink exists when staging is requested, but is not part of the delivered tree.
	if err := os.WriteFile(filepath.Join(base, "info", "exclude"), []byte("escape\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(f.dir, "pilot")
	if err := os.WriteFile(script, []byte(fixturePilotScript), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	rm := runner.Remote{Client: f.c}
	executor := &runner.ProcessExecutor{
		Root: filepath.Join(f.dir, "runner"), Command: []string{"sh", script},
		// Use the real Claude Code protocol, without the adapter's account convergence.
		Harness: struct{ harness.Adapter }{claudecode.Adapter{}}, Permitter: rm,
		Checks: fixtureChecks{f.c}, Reviewer: rm, Pusher: rm,
		Log: slog.New(slog.DiscardHandler),
	}
	e, err := executor.Start(ctx, f.lease)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Stop)
	var events []runner.Event
	var result runner.Result
	for {
		u := e.Poll()
		events = append(events, u.Events...)
		if u.Result != nil {
			result = *u.Result
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the Pilot did not finish: %+v", events)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if result.Outcome != runner.OutcomeDone || result.Branch != f.branch || result.Commit == "" {
		t.Fatalf("the Pilot did not deliver its branch: %+v\n%+v", result, events)
	}
	if err := rm.Finish(ctx, f.lease.Runner, f.lease.Run, f.lease.Fence, result); err != nil {
		t.Fatal(err)
	}
	for {
		var flights api.FlightList
		if err := f.c.Call(ctx, api.MethodFlights, api.NoParams{}, &flights); err != nil {
			t.Fatal(err)
		}
		pushed := false
		for _, flight := range flights.Flights {
			pushed = pushed || flight.Name == "fix-login" && flight.State == string(tower.StatePushed)
		}
		if pushed {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("the Flight did not finish at the pushed fixture branch: %+v", flights)
		}
		time.Sleep(20 * time.Millisecond)
	}

	branch := "refs/heads/" + f.branch
	if got := f.git("--git-dir="+f.remote, "rev-parse", branch); got != result.Commit {
		t.Errorf("fixture branch points at %s, want %s", got, result.Commit)
	}
	if got := f.git("--git-dir="+f.remote, "diff", "--name-only", "main", branch); got != "ok.txt" {
		t.Errorf("the fixture's branch changes %q, want only ok.txt", got)
	}
	if got := f.git("--git-dir="+f.remote, "rev-parse", "main"); got != main {
		t.Errorf("main moved to %s, want %s", got, main)
	}
	if got := f.git("--git-dir="+other, "for-each-ref"); got != "" {
		t.Errorf("push followed the checkout's push URL: %q", got)
	}
	for _, file := range []string{filepath.Join(f.remote, "hook-ran"), filepath.Join(f.wt, "hook-ran"),
		filepath.Join(f.wt, "filter-ran"), filepath.Join(f.wt, "shell-ran")} {
		if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: want no hook or shell output, got %v", filepath.Base(file), err)
		}
	}
	ds, err := f.c.Decisions(ctx, api.DecisionsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ kind, rule, resource string }{
		{string(policy.KindExec), "default.deny", policy.RecordedResource(policy.KindExec, "touch shell-ran")},
		{string(policy.KindExec), "default.deny", policy.RecordedResource(policy.KindExec, "git add -- ../outside.txt")},
		{string(policy.KindFixtureGit), "fixture.git", policy.RecordedResource(policy.KindFixtureGit, "git commit -m \"fix login\"")},
		{string(policy.KindPush), "push.gates", f.branch},
	} {
		var found bool
		for _, d := range ds.Decisions {
			found = found || d.Kind == want.kind && d.Rule == want.rule && d.Resource == want.resource
		}
		if !found {
			t.Errorf("missing policy decision %+v in %+v", want, ds.Decisions)
		}
	}
}

// An embedded daemon may point a non-fixture Runway's repository at a local path; the runner
// delivers the cleared commit there, to the run's own branch only.
func TestAnEmbeddedRunwayOnALocalPathDeliversItsPush(t *testing.T) {
	f := newPushFixture(t, true)
	if f.lease.Fixture {
		t.Fatalf("the lease is a fixture lease: %+v", f.lease)
	}
	main := f.git("--git-dir="+f.remote, "rev-parse", "main")
	script := filepath.Join(f.dir, "pilot")
	if err := os.WriteFile(script, []byte(localPilotScript), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	rm := runner.Remote{Client: f.c}
	executor := &runner.ProcessExecutor{
		Root: filepath.Join(f.dir, "runner"), Home: f.dir, Command: []string{"sh", script},
		Harness: struct{ harness.Adapter }{claudecode.Adapter{}},
		Checks:  fixtureChecks{f.c}, Reviewer: rm, Pusher: rm,
		Log: slog.New(slog.DiscardHandler),
	}
	e, err := executor.Start(ctx, f.lease)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Stop)
	var events []runner.Event
	var result runner.Result
	for {
		u := e.Poll()
		events = append(events, u.Events...)
		if u.Result != nil {
			result = *u.Result
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the Pilot did not finish: %+v", events)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if result.Outcome != runner.OutcomeDone || result.Branch != f.branch || result.Commit == "" {
		t.Fatalf("the run did not deliver its branch: %+v\n%+v", result, events)
	}
	if got := f.git("--git-dir="+f.remote, "rev-parse", "refs/heads/"+f.branch); got != result.Commit {
		t.Errorf("the local repository's branch points at %s, want %s", got, result.Commit)
	}
	if got := f.git("--git-dir="+f.remote, "rev-parse", "main"); got != main {
		t.Errorf("main moved to %s, want %s", got, main)
	}
}

const localPilotScript = `
set -eu
if [ "${1-}" = --version ]; then
    echo '` + claudecode.Pinned + ` (Claude Code)'
    exit 0
fi
IFS= read -r initialize
IFS= read -r goal
echo ok > ok.txt
git -c user.name=Pilot -c user.email=pilot@example.invalid add ok.txt
git -c user.name=Pilot -c user.email=pilot@example.invalid -c commit.gpgSign=false commit --quiet -m "fix login"
echo '{"type":"result","subtype":"success","is_error":false,"result":"changed"}'
while IFS= read -r line; do :; done
`

// The replay refuses the original Bash tool even when the runner carries out the request.
const fixturePilotScript = `
set -eu
if [ "${1-}" = --version ]; then
    echo '` + claudecode.Pinned + ` (Claude Code)'
    exit 0
fi
IFS= read -r initialize
IFS= read -r goal
request() {
    id="$1"
    tool="$2"
    input="$3"
    behavior="$4"
    expected="${5-}"
    printf '{"type":"control_request","request_id":"%s","request":{"subtype":"can_use_tool","tool_name":"%s","input":%s}}\n' "$id" "$tool" "$input"
    IFS= read -r response
    case "$response" in
        *"\"request_id\":\"$id\""*"\"behavior\":\"$behavior\""*"$expected"*) ;;
        *) echo "unexpected permission response: $response" >&2; exit 3 ;;
    esac
}
request write Write '{"file_path":"ok.txt"}' allow
echo 'test passed' > ok.txt
request gitmeta Write '{"file_path":".git"}' deny
request shell Bash '{"command":"touch shell-ran"}' deny
request outside Bash '{"command":"git add -- ../outside.txt"}' deny
request symlink Bash '{"command":"git add -- escape/outside.txt"}' deny 'the file cannot be staged'
request stage Bash '{"command":"git add -- ok.txt"}' deny 'the runner staged the requested file'
rm .gitattributes
request commit Bash '{"command":"git commit -m \"fix login\""}' deny 'the runner created commit'
echo '{"type":"result","subtype":"success","is_error":false,"result":"fixture changed"}'
while IFS= read -r line; do :; done
`

type fixtureChecks struct{ c *client.Client }

func (f fixtureChecks) Config(ctx context.Context, org, runway string) (check.Config, bool, error) {
	var cfg api.ChecksConfig
	if err := f.c.Call(ctx, api.MethodChConfig, api.ChecksParams{Org: org, Runway: runway}, &cfg); err != nil {
		return check.Config{}, false, fmt.Errorf("fixture check configuration: %w", err)
	}
	conf := check.Config{Org: org, Runway: runway}
	for _, s := range cfg.Stages {
		conf.Stages = append(conf.Stages, check.Stage{Name: s.Name, Run: s.Run, Timeout: time.Duration(s.TimeoutSeconds) * time.Second, Enforcement: s.Enforcement, Kind: s.Kind})
	}
	return conf, len(conf.Stages) != 0, nil
}

func (f fixtureChecks) Cache(_, _ string, lease runner.LeaseRef) check.Cache {
	return recorder{c: f.c, lease: lease}
}
