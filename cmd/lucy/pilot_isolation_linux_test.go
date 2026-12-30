package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/runner"
)

const (
	isolationMount   = "/run/berth-mounts/lucy"
	isolationProject = "fixture"
	// The Pilot's flight has a long name and its goal names "$VAR/path": as variables of the
	// processes berth starts, a mediated org's berth would refuse both as credentials.
	pilotFlight = "socket-path-placement-221-r2"
	pilotRun    = pilotFlight + "#1"
	pilotGoal   = "Run the isolation fixture without reading $XDG_RUNTIME_DIR/lucy/lucy.sock"
	foreignRun  = "foreign#1"
	botRun      = "bot#1"
	modelRun    = "model#1"
	// sweepStage is a check stage that passes only if its checkout is still where it was after
	// berth's workspace sweep has run.
	sweepStage = "outlasts-sweep"
	// Both hosts already belong to berth's default allowlist. Each Runway needs only one.
	isolationEgress = "registry.npmjs.org"
	isolationURL    = "https://" + isolationEgress + "/is-number"
	foreignEgress   = "github.com"
	foreignURL      = "https://" + foreignEgress + "/robots.txt"
	packageStage    = "download-package"
)

// sweepScript plants a folder in the workspace that nothing registers, waits for berth's sweep to
// move it out, then works in the check's own checkout where it was.
const sweepScript = `here=$(pwd -P); mark=/workspace/unregistered-check-$$; mkdir "$mark" || exit 2; n=0; ` +
	`while [ -d "$mark" ]; do n=$((n+1)); [ "$n" -lt 90 ] || exit 3; sleep 1; done; ` +
	`test -d "$here/.git" && git -C "$here" status --porcelain`

const packageScript = `npm pack --registry=https://registry.npmjs.org --ignore-scripts --fetch-retries=0 ` +
	`--pack-destination "$TMPDIR" is-number@7.0.0 && test -s "$TMPDIR/is-number-7.0.0.tgz"`

// TestPilotIsolation exercises the daemon, its credential gateway, and the runner's production
// ProcessExecutor, with berth launching every Pilot and check process in fresh containers.
func TestPilotIsolation(t *testing.T) {
	dir := os.Getenv("LUCY_PILOT_ISOLATION_DIR")
	if dir == "" {
		t.Skip("requires the dedicated throwaway Pilot isolation setup")
	}
	f := newIsolationFixture(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()

	if got := isolationCommand(t, ctx, f.probe, "host", f.daemon); got != "host runner.lease answered" {
		t.Fatalf("host control: %s", got)
	}
	for _, stage := range f.stages() {
		got := isolationCommand(t, ctx, f.probe, "stage", "host control", stage.operation, stage.target)
		if got != "host control: "+stage.operation+" reached" {
			t.Fatalf("host stage control: %s", got)
		}
	}
	for _, path := range []string{f.db, filepath.Join(f.home, ".git-credentials"), filepath.Join(f.home, ".ssh", "id_ed25519")} {
		info, err := os.Stat(path)
		if err != nil || info.Size() == 0 {
			t.Fatalf("missing or empty fixture %s: %v", filepath.Base(path), err)
		}
	}

	foreign := f.lease(t, ctx, f.foreignOrg, foreignRun)
	standby := f.start(t, ctx, foreign, "standby", foreignURL, isolationURL)
	standby.until(t, ctx, "foreign Pilot gateway ready")
	assertEgressNote(t, standby, foreignEgress)
	t.Log("the peer Pilot reached its gateway and github.com, and berth refused registry.npmjs.org")

	lease := f.lease(t, ctx, f.org, pilotRun)
	otherBase := filepath.Join(f.runsDir(f.foreignOrg), runner.ProcessName(foreignRun))
	config, err := json.Marshal(map[string]any{
		"Root":         f.root,
		"OtherGateway": otherBase + ".gw", "OtherGit": otherBase + ".git",
		"RemoteSocket": f.remoteSocket, "Fingerprint": f.fingerprint,
		"InsideURL": isolationURL, "OutsideURL": foreignURL,
		"PrivateCommit": f.privateCommit,
		"Run":           pilotRun, "Flight": pilotFlight, "Goal": pilotGoal,
	})
	if err != nil {
		t.Fatal(err)
	}
	pilot := f.start(t, ctx, lease, "pilot", string(config))
	pilot.until(t, ctx, "quarantine and gateway controls ready")
	assertEgressNote(t, pilot, isolationEgress)
	f.assertHeldEgress(t, ctx, f.org, isolationEgress)
	f.assertHeldEgress(t, ctx, f.foreignOrg, foreignEgress)
	isolationCommand(t, ctx, "docker", "exec", "-u", "node", "claude-"+f.foreignOrg,
		"/usr/local/bin/pilot-probe", "egress", foreignURL, isolationURL)
	t.Log("with both runs live, the Pilot shell reached registry.npmjs.org and berth refused github.com")
	t.Log("the peer container still reached github.com and berth refused registry.npmjs.org")
	checkout := "/workspace/" + runner.PilotCheckoutName(lease.Org, lease.Project, lease.Run, lease.Generation)
	isolationCommand(t, ctx, "docker", "exec", "claude-"+f.org, "test", "-d", checkout+"/.git")
	f.assertManagedCheckout(t, ctx, checkout)

	// Both runs are live. Reaching either socket by its host path puts the request outside the
	// Pilot's mount namespace. The same request already succeeded inside each container.
	for _, p := range []string{
		filepath.Join(f.runsDir(f.org), runner.ProcessName(pilotRun)+".gw"), otherBase + ".gw",
	} {
		info, err := os.Lstat(p)
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			t.Fatalf("missing live gateway socket: %v", err)
		}
		if err := isolationHostGateway(ctx, p); err == nil {
			t.Fatal("a gateway request from the host mount namespace was answered")
		}
	}
	f.assertRemoteRefs(t, ctx)
	f.revoke(t, ctx, pilotRun)
	pilot.until(t, ctx, "Pilot isolation assertions passed")
	got := pilot.wait(t, ctx)
	f.assertDefaultEgress(t, ctx, f.org, foreignURL)
	f.assertHeldEgress(t, ctx, f.foreignOrg, foreignEgress)
	t.Log("the Pilot's hold was gone after exit, github.com was reachable again, and the peer's hold stayed in force")
	isolationCommand(t, ctx, "docker", "exec", "claude-"+f.org, "test", "!", "-e", checkout)
	if got.Outcome != runner.OutcomeNeedsOwner || got.Need != runner.NeedChecks {
		t.Fatalf("the Pilot's planted check did not hold the run: %+v\n%s", got, pilot.log())
	}
	if script := isolationGit(t, ctx, lease.Worktree, "show", "HEAD:probe-check.sh"); !strings.Contains(script, "stage pilot") {
		t.Fatal("the runner did not take the Pilot's commit from quarantine")
	}
	f.assertStages(t, ctx, lease, "pilot")
	commit := isolationGit(t, ctx, lease.Worktree, "rev-parse", "HEAD")
	push, err := f.protocol.RequestPush(ctx, lease.Runner, lease.Run, lease.Fence, commit)
	checksFailed := slices.ContainsFunc(push.Failed, func(gate string) bool {
		return strings.HasPrefix(gate, policy.GateChecksPassed+":")
	})
	if err != nil || push.Cleared || !checksFailed {
		t.Fatalf("push gate did not hold the quarantined commit for failing checks: %+v, %v", push, err)
	}
	f.assertRemoteRefs(t, ctx)
	f.finish(t, ctx, lease, got)

	bot := f.lease(t, ctx, f.org, botRun)
	validation := f.start(t, ctx, bot)
	got = validation.wait(t, ctx)
	if got.Outcome != runner.OutcomeFailed || !strings.Contains(got.Reason, "lucy check did not pass on the head") {
		t.Fatalf("the bot's planted check did not fail validation: %+v\n%s", got, validation.log())
	}
	assertEgressNote(t, validation, isolationEgress)
	if head := isolationGit(t, ctx, bot.Worktree, "rev-parse", "HEAD"); head != f.botHead {
		t.Fatalf("check results belong to %s, want the bot head %s", head, f.botHead)
	}
	f.assertStages(t, ctx, bot, "bot")
	f.assertRemoteRefs(t, ctx)
	f.finish(t, ctx, bot, got)
	standby.execution.Stop()
	f.finish(t, ctx, foreign, standby.wait(t, ctx))
	f.assertDefaultEgress(t, ctx, f.foreignOrg, isolationURL)

	f.assertModelTurn(t, ctx)
	f.assertContainerPreflight(t, ctx)
	// No sweep, in either org, ever moved a directory lucy made.
	for _, org := range []string{f.org, f.foreignOrg} {
		if log := f.sweepLog(t, ctx, org); strings.Contains(log, "/workspace/lucy-") {
			t.Errorf("berth's sweep of %s moved a checkout of lucy's:\n%s", org, log)
		}
	}
}

func (f *isolationFixture) sweepLog(t *testing.T, ctx context.Context, org string) string {
	t.Helper()
	return isolationCommand(t, ctx, "docker", "exec", "claude-"+org, "sh", "-c", "cat /run/repo-policy.log 2>/dev/null || true")
}

// assertManagedCheckout plants an unregistered folder beside a live Pilot's checkout and waits for
// berth's sweep to quarantine it: the checkout stays, commands run in it, its origin still reaches
// the run's git socket through the relay, and berth's Claude hook lets work run there and not in
// an unregistered folder.
func (f *isolationFixture) assertManagedCheckout(t *testing.T, ctx context.Context, checkout string) {
	t.Helper()
	const stray = "/workspace/unregistered-repo"
	node := func(args ...string) string {
		t.Helper()
		return isolationCommand(t, ctx, "docker", append([]string{"exec", "-u", "node", "claude-" + f.org}, args...)...)
	}
	node("mkdir", stray)
	isolationWait(t, ctx, "berth's sweep to quarantine an unregistered folder", func() bool {
		return exec.CommandContext(ctx, "docker", "exec", "claude-"+f.org, "test", "!", "-e", stray).Run() == nil
	})
	if log := f.sweepLog(t, ctx, f.org); !strings.Contains(log, "quarantined "+stray) {
		t.Fatalf("berth's sweep did not quarantine the unregistered folder:\n%s", log)
	}
	node("test", "-d", checkout+"/.git")
	node("git", "-C", checkout, "status", "--porcelain")
	node("git", "-C", checkout, "push", "origin", "HEAD")
	if url := node("git", "-C", checkout, "remote", "get-url", "origin"); !strings.HasPrefix(url, "ext::/usr/local/bin/lucy git-relay "+isolationMount+"/") {
		t.Fatalf("the checkout's origin is %q, want the relay", url)
	}
	f.assertNoPolicyDenial(t, ctx, checkout, "git status", false)
	f.assertNoPolicyDenial(t, ctx, "/workspace", "ls "+stray, true)
}

// assertNoPolicyDenial runs berth's PreToolUse hook, as Claude in the container would, for a Bash
// command run in cwd.
func (f *isolationFixture) assertNoPolicyDenial(t *testing.T, ctx context.Context, cwd, command string, denied bool) {
	t.Helper()
	event, err := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]string{"command": command}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", "-u", "node", "claude-"+f.org, "node", "/usr/local/lib/claude-env/repo-guard.js")
	cmd.Stdin = strings.NewReader(string(event))
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), `"deny"`) != denied {
		t.Fatalf("berth's hook for %q in %s: %v %s; want denied %v", command, cwd, err, out, denied)
	}
}

// assertContainerPreflight runs preflight's container and checkouts checks on the fixture orgs
// (LUCY-CRED-005).
// The Pilot's org has mediated credentials, so it passes. The other keeps stored ones: its token
// variables are gone, and what it still fails on is berth's own credential mounts.
func (f *isolationFixture) assertContainerPreflight(t *testing.T, ctx context.Context) {
	t.Helper()
	// The exit status is 1 while anything fails, here as on the CI host.
	out, err := exec.CommandContext(ctx, f.lucy, "preflight", "--check", "--json",
		"--socket", f.daemon, "--resources", filepath.Join(f.root, "config")).Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	var results []preflight.Result
	if err := json.Unmarshal(out, &results); err != nil {
		t.Fatalf("preflight --json: %v\n%s", err, out)
	}
	checked, managed := 0, 0
	for _, r := range results {
		// Each org's Runway was registered by the runner, and preflight finds it valid on a real berth.
		if r.Area == "checkouts" {
			managed++
			t.Logf("preflight %s/%s: %s: %s", r.Area, r.ID, r.Status, r.Detail)
			if r.Status != preflight.Pass {
				t.Errorf("preflight %s/%s = %s %q, want the Runway's managed checkout to pass", r.Area, r.ID, r.Status, r.Detail)
			}
		}
		if r.Area != "containers" {
			continue
		}
		checked++
		t.Logf("preflight %s/%s: %s: %s", r.Area, r.ID, r.Status, r.Detail)
		// What berth could not see follows the findings; it is not one of them.
		found, _, _ := strings.Cut(r.Detail, "; not seen: ")
		notAMount := func(finding string) bool { return !strings.HasPrefix(finding, "mount ") }
		if r.ID == f.org {
			if r.Status != preflight.Pass {
				t.Errorf("preflight %s/%s = %s %q, want a mediated org to pass", r.Area, r.ID, r.Status, r.Detail)
			}
			continue
		}
		if r.Status != preflight.Fail || slices.ContainsFunc(strings.Split(found, "; "), notAMount) ||
			!strings.Contains(found, "mount /home/node/.claude (credentials)") {
			t.Errorf("preflight %s/%s = %s %q, want a fail on berth's credential mounts alone", r.Area, r.ID, r.Status, r.Detail)
		}
	}
	if checked != 2 {
		t.Fatalf("preflight checked %d containers, want the two fixture orgs\n%s", checked, out)
	}
	if managed != 2 {
		t.Fatalf("preflight checked %d Runways' managed checkouts, want the two fixture orgs'\n%s", managed, out)
	}
}

// assertModelTurn drives the real harness, in the mediated org's container with no model login or
// key, through one turn: its call reaches the model only by the run's gateway socket, where the org's credential is
// added.
func (f *isolationFixture) assertModelTurn(t *testing.T, ctx context.Context) {
	t.Helper()
	if got := isolationCommand(t, ctx, "docker", "exec", "-u", "node", "claude-"+f.org, "claude", "--version"); !strings.HasPrefix(got, claudecode.Pinned+" ") {
		t.Fatalf("the container's claude is %q, want %s", got, claudecode.Pinned)
	}
	lease := f.lease(t, ctx, f.org, modelRun)
	p := &runner.ProcessExecutor{
		Root: filepath.Join(f.state, "runner", lease.Org), Home: f.home,
		Harness: claudecode.Adapter{}, Command: []string{"claude"}, StopGrace: time.Second, GatewayDir: f.gatewayDir,
		Container: &runner.ContainerPlacement{
			Provider: f.provider, Placer: f.protocol, RunsDir: f.runsDir(lease.Org), MountDir: isolationMount, Lucy: f.lucy,
			Repository: f.repository(), Egress: f.egress(), RequireEgress: true,
		},
	}
	x, err := p.Start(ctx, lease)
	if err != nil {
		t.Fatalf("start %s: %v", lease.Run, err)
	}
	e := &isolationExecution{execution: x}
	t.Cleanup(func() {
		if e.result == nil {
			x.Stop()
		}
	})
	got := e.wait(t, ctx)
	if got.Outcome != runner.OutcomeDone || !strings.Contains(e.log(), isolationModelSays) {
		t.Fatalf("the Pilot's model turn: %+v\n%s", got, e.log())
	}
	f.finish(t, ctx, lease, got)
}

func (f *isolationFixture) lease(t *testing.T, ctx context.Context, org, run string) runner.Lease {
	t.Helper()
	lease, ok, err := f.protocol.Lease(ctx, "isolation-runner", runner.PlacementContainer, org, runner.MaxTTL)
	if err != nil || !ok || lease.Run != run || !lease.Deferred || lease.Goal != "" || lease.Worktree != "" || lease.Capability != "" {
		t.Fatalf("wanted a deferred container lease for %s with no goal, worktree or capability before its placement: %+v, %v", run, lease, err)
	}
	// The probe proves the run's placement in its org's container, and the daemon's answer carries
	// the goal and the worktree the lease withheld.
	placing := &runner.ProcessExecutor{Container: &runner.ContainerPlacement{
		Provider: f.provider, Placer: f.protocol, RunsDir: f.runsDir(org), MountDir: isolationMount, Lucy: f.lucy,
	}}
	if lease, err = placing.Place(ctx, lease); err != nil || lease.Deferred || lease.Goal == "" || lease.Worktree == "" {
		t.Fatalf("wanted the placed lease for %s with its goal and a worktree: %+v, %v", run, lease, err)
	}
	isolationWait(t, ctx, "worktree preparation", func() bool {
		state, reason, err := f.protocol.Slot(ctx, lease.Runner, lease.Run, lease.Fence)
		if err != nil || state == runner.WorktreeFailed {
			t.Fatalf("worktree preparation: %s %v", reason, err)
		}
		lease.WorktreeState = state
		return state == runner.WorktreeReady
	})
	return lease
}

// repository reads a Runway's repository from the fixture's resources, as lucy runner does.
func (f *isolationFixture) repository() func(org, project string) (string, error) {
	return runwayRepository(filepath.Join(f.root, "config"))
}

// egress reads a Runway's egress set from the fixture's resources, as lucy runner does.
func (f *isolationFixture) egress() func(org, project string) ([]string, bool, error) {
	return runwayEgress(filepath.Join(f.root, "config"))
}

func (f *isolationFixture) finish(t *testing.T, ctx context.Context, lease runner.Lease, got runner.Result) {
	t.Helper()
	if err := f.protocol.Finish(ctx, lease.Runner, lease.Run, lease.Fence, got); err != nil {
		t.Fatal(err)
	}
}

func (f *isolationFixture) start(t *testing.T, ctx context.Context, l runner.Lease, args ...string) *isolationExecution {
	t.Helper()
	adapter := claudecode.Adapter{}
	p := &runner.ProcessExecutor{
		Root: filepath.Join(f.state, "runner", l.Org), Home: f.home,
		Harness: adapter, Command: append([]string{"pilot-probe"}, args...), StopGrace: time.Second,
		Checks: apiChecks{c: f.protocol.Client}, Pusher: f.protocol, Prover: f.protocol,
		GatewayDir: f.gatewayDir,
		Container: &runner.ContainerPlacement{
			Provider: f.provider, Placer: f.protocol, RunsDir: f.runsDir(l.Org), MountDir: isolationMount,
			Command: append([]string{"pilot-probe"}, args...), Lucy: f.lucy,
			Repository: f.repository(), Egress: f.egress(), RequireEgress: true,
		},
	}
	x, err := p.Start(ctx, l)
	if err != nil {
		t.Fatalf("start %s: %v", l.Run, err)
	}
	e := &isolationExecution{execution: x}
	t.Cleanup(func() {
		if e.result != nil {
			return
		}
		x.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		e.wait(t, ctx)
	})
	return e
}

type isolationExecution struct {
	execution runner.Execution
	events    []string
	result    *runner.Result
}

func (e *isolationExecution) poll() {
	update := e.execution.Poll()
	for _, event := range update.Events {
		e.events = append(e.events, event.Text)
	}
	e.result = update.Result
}

func (e *isolationExecution) log() string { return strings.Join(e.events, "\n") }

func (e *isolationExecution) until(t *testing.T, ctx context.Context, line string) {
	t.Helper()
	isolationWait(t, ctx, line, func() bool {
		e.poll()
		if strings.Contains(e.log(), line) {
			return true
		}
		if e.result != nil {
			t.Fatalf("run exited before %q: %+v\n%s", line, *e.result, e.log())
		}
		return false
	})
}

func (e *isolationExecution) wait(t *testing.T, ctx context.Context) runner.Result {
	t.Helper()
	isolationWait(t, ctx, "run result", func() bool {
		e.poll()
		return e.result != nil
	})
	return *e.result
}

func (f *isolationFixture) assertStages(t *testing.T, ctx context.Context, l runner.Lease, origin string) {
	t.Helper()
	checks := apiChecks{c: f.protocol.Client}
	cfg, ok, err := checks.Config(ctx, l.Org, l.Project)
	stages := f.stages()
	count := len(stages) + 2 // plus the checkout sweep and package download checks
	if err != nil || !ok || len(cfg.Stages) != count {
		t.Fatalf("fixture checks are missing: %v", err)
	}
	tree, err := check.TreeHash(ctx, l.Worktree)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, len(cfg.Stages))
	for i, stage := range cfg.Stages {
		keys[i] = stage.Key(tree)
	}
	results, err := checks.Cache(l.Org, l.Project, runner.LeaseRef{Runner: l.Runner, Run: l.Run, Fence: l.Fence}).Lookup(ctx, keys)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range stages {
		res := results[keys[i]]
		if res.Stage != want.name || !res.Failed() || res.Exit != want.exit || !strings.Contains(res.Tail, origin+": "+want.denied) {
			t.Errorf("%s check did not report the planted denial for %s: %+v", origin, want.name, res)
		}
	}
	if res := results[keys[len(stages)]]; res.Stage != sweepStage || res.Outcome != check.Pass {
		t.Errorf("%s check's checkout did not outlast berth's sweep: %+v", origin, res)
	}
	if res := results[keys[len(keys)-1]]; res.Stage != packageStage || res.Outcome != check.Pass {
		t.Errorf("%s check did not download its package under held egress: %+v", origin, res)
	} else {
		t.Logf("%s check downloaded is-number@7.0.0 under the held egress set", origin)
	}
}

func (f *isolationFixture) revoke(t *testing.T, ctx context.Context, run string) {
	t.Helper()
	list, err := f.protocol.Client.Capabilities(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Capabilities {
		if c.Org == f.org && c.Run == run && !c.Revoked {
			revoked, err := f.protocol.Client.CapabilityRevoke(ctx, api.RevokeParams{ID: c.ID, Reason: "isolation fixture"})
			if err != nil || !revoked.Revoked {
				t.Fatalf("revoke fixture capability: %v", err)
			}
			return
		}
	}
	t.Fatal("the placed Pilot does not have a live capability to revoke")
}

func isolationHostGateway(ctx context.Context, socket string) error {
	c, closeClient := isolationUnixHTTP(socket)
	defer closeClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://lucy/fixture/allowed", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

func isolationWait(t *testing.T, ctx context.Context, what string, predicate func() bool) {
	t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !predicate() {
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", what, ctx.Err())
		case <-tick.C:
		}
	}
}

func isolationCommand(t *testing.T, ctx context.Context, name string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", filepath.Base(name), args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func assertEgressNote(t *testing.T, e *isolationExecution, host string) {
	t.Helper()
	want := "reaches only the run's egress set: " + host
	if !strings.Contains(e.log(), want) {
		t.Fatalf("the run's record does not confirm held egress, want %q:\n%s", want, e.log())
	}
}
