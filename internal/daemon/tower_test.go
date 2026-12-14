package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/runner"
)

// The daemon hosts the Tower: started with --dispatch, it dispatches the Ready Flights it loads,
// and only those, starting each one's Pilot through the runner protocol; a question the Pilot streams reaches the owner
// through questions.list, and the owner's answer reaches the runner on its next heartbeat. A
// restart does not dispatch a flight again (LUCY-SPEC-012, LUCY-RUN-013).
func TestTheDaemonFliesReadyFlights(t *testing.T) {
	dir := shortTempDir(t)
	o := opts(dir)
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	writeFlights(t, o, "spec: {}")
	ctx := context.Background()
	start := func() (*running, *client.Client) {
		r := startDaemon(t, o)
		c := client.New(r.sock, "test", "0")
		t.Cleanup(func() { c.Close() })
		return r, c
	}
	r, c := start()
	runs := func() []string {
		page, err := c.Runs(ctx, api.RunsParams{})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, ri := range page.Runs {
			ids = append(ids, ri.Run)
		}
		return ids
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not happen in 10 s", what)
			}
		}
	}
	eventually("the ready flight's Pilot run was queued", func() bool { return strings.Join(runs(), ",") == "fix-login#1" })
	if d := dispatched(t, c, "acme", "fix-login"); d.Status != "True" || d.Reason != ReasonDispatched {
		t.Fatalf("the Dispatched condition: %+v", d)
	}

	l, err := c.RunnerLease(ctx, api.LeaseParams{Runner: "acme-host-1", Org: "acme"})
	if err != nil || !l.Leased || l.Run.Run != "fix-login#1" {
		t.Fatalf("lease: %+v, %v", l, err)
	}
	if _, err := c.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "acme-host-1", Run: l.Run.Run, Fence: l.Run.Fence,
		Events: []api.RunEvent{{Seq: 1, Kind: "asking", Text: "which account?", Question: "q-1"}}}); err != nil {
		t.Fatal(err)
	}
	eventually("the Pilot's question reached lucy questions", func() bool {
		q, err := c.Questions(ctx)
		return err == nil && len(q.Questions) == 1 && q.Questions[0].Flight == "fix-login" && q.Questions[0].Question == "which account?"
	})
	// The question is an open decision of the catalog, and only the owner's answer closes it.
	catalog := func(all bool) []api.CatalogDecision {
		var l api.CatalogList
		if err := c.Call(ctx, api.MethodDecList, api.CatalogParams{All: all}, &l); err != nil {
			t.Fatal(err)
		}
		return l.Decisions
	}
	if open := catalog(false); len(open) != 1 || open[0].Kind != "question" || open[0].Lifecycle != "open" ||
		open[0].Scope != "flight:acme/fix-login" || open[0].Body != "which account?" {
		t.Fatalf("open decisions %+v", open)
	}
	var ae *api.Error
	if err := c.Call(ctx, api.MethodApprove, api.ApproveParams{Flight: "fix-login"}, &api.ApproveResult{}); !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams {
		t.Fatalf("approving a flight that holds for no merge: %v", err)
	}
	if _, err := c.Answer(ctx, api.AnswerParams{Flight: "fix-login", Answer: "use the staging account"}); err != nil {
		t.Fatal(err)
	}
	if open := catalog(false); len(open) != 0 {
		t.Fatalf("open after the answer: %+v", open)
	}
	if all := catalog(true); len(all) != 1 || all[0].Lifecycle != "answered" || all[0].AnsweredBy == "" || all[0].AnsweredBy == "daemon" {
		t.Fatalf("the answered decision %+v", all)
	}
	beat, err := c.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "acme-host-1", Run: l.Run.Run, Fence: l.Run.Fence})
	if err != nil || beat.Answer != "use the staging account" || beat.Question != "q-1" {
		t.Fatalf("the answer on the heartbeat: %+v, %v", beat, err)
	}

	// Restarted without --dispatch, the daemon flies the same flight on from its log: it is not
	// dispatched again, and its status says it is in flight.
	if _, err := c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	o.Dispatch = false
	_, c = start()
	time.Sleep(100 * time.Millisecond) // a few Tower steps
	if got := strings.Join(runs(), ","); got != "fix-login#1" {
		t.Fatalf("runs after a restart: %s", got)
	}
	if d := dispatched(t, c, "acme", "fix-login"); d.Status != "True" || d.Reason != ReasonInFlight {
		t.Fatalf("the Dispatched condition after a restart: %+v", d)
	}
}

// writeFlights writes an airspace, its runway with runwaySpec, a Ready Flight fix-login and a
// draft Flight into o's config directory.
func writeFlights(t *testing.T, o Options, runwaySpec string) {
	t.Helper()
	if err := os.MkdirAll(o.ResourcesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{
		"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n",
		"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\n" + runwaySpec + "\n",
		"ready.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: fix-login, namespace: acme }\n" +
			"spec: { shape: ship, goal: fix the login page, runway: web, delivery: pull-request, autonomy: owner, acceptance: the login test passes }\n",
		"draft.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: draft, namespace: acme }\nspec: { goal: someday }\n",
	} {
		if err := os.WriteFile(filepath.Join(o.ResourcesDir, name), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// dispatched returns the recorded Dispatched condition of the Flight ns/name.
func dispatched(t *testing.T, c *client.Client, ns, name string) api.ConditionInfo {
	t.Helper()
	page, err := c.Resources(context.Background(), api.ResourcesParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Resources {
		if r.Kind == "Flight" && r.Namespace == ns && r.Name == name {
			for _, cond := range r.Conditions {
				if cond.Type == ConditionDispatched {
					return cond
				}
			}
			t.Fatalf("%s/%s has no Dispatched condition: %+v", ns, name, r.Conditions)
		}
	}
	t.Fatalf("no Flight %s/%s in %+v", ns, name, page.Resources)
	return api.ConditionInfo{}
}

// queued returns the runs the daemon holds after a few Tower steps, waiting up to 10s for want of
// them: a slow host can queue the first run late. A count other than want is returned once the wait ends.
func queued(t *testing.T, c *client.Client, want int) int {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	deadline := time.Now().Add(10 * time.Second)
	for {
		page, err := c.Runs(context.Background(), api.RunsParams{})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(page.Runs); n == want || time.Now().After(deadline) {
			return n
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startClient(t *testing.T, o Options) *client.Client {
	t.Helper()
	r := startDaemon(t, o)
	c := client.New(r.sock, "test", "0")
	t.Cleanup(func() { c.Close() })
	return c
}

// Without --dispatch the daemon dispatches nothing, and each Ready Flight's status says so; a
// draft Flight carries no Dispatched condition.
func TestTheDaemonDispatchesNothingByDefault(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	writeFlights(t, o, "spec: {}")
	c := startClient(t, o)
	if n := queued(t, c, 0); n != 0 {
		t.Fatalf("%d runs queued without --dispatch", n)
	}
	if d := dispatched(t, c, "acme", "fix-login"); d.Status != "False" || d.Reason != ReasonDispatchDisabled {
		t.Fatalf("the Dispatched condition: %+v", d)
	}
	page, err := c.Resources(context.Background(), api.ResourcesParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Resources {
		for _, cond := range r.Conditions {
			if r.Name == "draft" && cond.Type == ConditionDispatched {
				t.Fatalf("a draft Flight carries %+v", cond)
			}
		}
	}
}

// With --dispatch, a Flight whose Runway names a repository on a real remote is refused at the
// takeover gate and nothing is queued, even when its org has a Sandbox binding that can verify
// container placement; one whose remote is a local fixture in the temp directory is dispatched.
func TestTheTakeoverGate(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	o.WorktreeRoot = filepath.Join(shortTempDir(t), "worktrees")
	writeFlights(t, o, "spec: { repository: acme/web }")
	c := startClient(t, o)
	if n := queued(t, c, 0); n != 0 {
		t.Fatalf("%d runs queued for a real repository", n)
	}
	if d := dispatched(t, c, "acme", "fix-login"); d.Status != "False" || d.Reason != ReasonTakeoverGate ||
		!strings.Contains(d.Message, "takeover gate is closed") || !strings.Contains(d.Message, "has no class") {
		t.Fatalf("the Dispatched condition: %+v", d)
	}

	dir := shortTempDir(t)
	contained := opts(dir)
	contained.TowerPollInterval = o.TowerPollInterval
	contained.Dispatch = true
	contained.WorktreeRoot = filepath.Join(dir, "worktrees")
	writeFlights(t, contained, "spec: { repository: acme/web }")
	writeTakeoverSandbox(t, contained)
	cc := startClient(t, contained)
	if n := queued(t, cc, 0); n != 0 {
		t.Fatalf("%d runs queued for a real repository with an org Sandbox", n)
	}
	if d := dispatched(t, cc, "acme", "fix-login"); d.Status != "False" || d.Reason != ReasonTakeoverGate {
		t.Fatalf("a real Flight with an org Sandbox (Linux: %v): %+v", peerns.Supported, d)
	}

	o2 := opts(shortTempDir(t))
	o2.TowerPollInterval = 20 * time.Millisecond
	o2.Dispatch = true
	o2.WorktreeRoot = filepath.Join(shortTempDir(t), "worktrees")
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	fixture := filepath.Join(dataHome, "lucy", "web.git")
	if err := os.MkdirAll(fixture, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFlights(t, o2, "spec: { fixtureRemote: \"file://"+fixture+"\" }")
	c2 := startClient(t, o2)
	if d := dispatched(t, c2, "acme", "fix-login"); d.Status != "True" || d.Reason != ReasonDispatched {
		t.Fatalf("the Dispatched condition: %+v", d)
	}
	if n := queued(t, c2, 1); n != 1 {
		t.Fatalf("%d runs queued for a local fixture, want 1", n)
	}
}

func writeTakeoverSandbox(t *testing.T, o Options) {
	t.Helper()
	doc := "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: berth, namespace: acme }\n" +
		"spec: { interface: Sandbox, type: berth, version: 1.0.0, config: { socket: " +
		filepath.Join(filepath.Dir(o.SocketPath), "unused.sock") + " } }\n"
	if err := os.WriteFile(filepath.Join(o.ResourcesDir, "sandbox.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFixtureGateRemotes(t *testing.T) {
	root := t.TempDir()
	tmp := filepath.Join(root, "temp")
	data := filepath.Join(root, "data")
	fixture := filepath.Join(tmp, "web.git")
	dataFixture := filepath.Join(data, "lucy", "web.git")
	outside := filepath.Join(root, "temp-other", "web.git")
	for _, dir := range []string{fixture, dataFixture, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_DATA_HOME", data)
	escape := filepath.Join(tmp, "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(tmp, "alias")
	if err := os.Symlink(dataFixture, alias); err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"file://" + fixture, fixture, dataFixture, alias} {
		if err := fixtureGate(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"https://github.com/acme/web.git", "ssh://git@github.com/acme/web.git", "git@github.com:acme/web.git",
		"file://" + escape, escape, outside, "file:///", "/", tmp, "relative/web.git", "file://host" + fixture,
		"file://localhost" + fixture, "file://" + fixture + "?x=y", filepath.Join(tmp, "missing")} {
		if err := fixtureGate(bad); !errors.Is(err, ErrTakeoverGate) {
			t.Errorf("%s: %v, want ErrTakeoverGate", bad, err)
		}
	}
}

// A Ready Flight whose name a flight of another org holds is not dispatched: its status says the
// name is in use, and nothing more is queued.
func TestAFlightNameInUseIsNotDispatched(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	writeFlights(t, o, "spec: {}")
	r := startDaemon(t, o)
	c := client.New(r.sock, "test", "0")
	if n := queued(t, c, 1); n != 1 {
		t.Fatalf("%d runs queued, want 1", n)
	}
	if _, err := c.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{
		"airspace.yaml": "apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: beta, namespace: beta }\nspec: {}\n",
		"runway.yaml":   "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: beta }\nspec: {}\n",
		"ready.yaml": "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: fix-login, namespace: beta }\n" +
			"spec: { shape: ship, goal: fix the login page, runway: web, delivery: pull-request, autonomy: owner, acceptance: the login test passes }\n",
	} {
		if err := os.WriteFile(filepath.Join(o.ResourcesDir, name), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c = startClient(t, o)
	if n := queued(t, c, 1); n != 1 {
		t.Fatalf("%d runs queued, want the first flight's only", n)
	}
	if d := dispatched(t, c, "beta", "fix-login"); d.Status != "False" || d.Reason != ReasonNameInUse || !strings.Contains(d.Message, "acme") {
		t.Fatalf("the Dispatched condition: %+v", d)
	}
}

// When the Runway of an already queued flight gains a real remote, a host runner cannot lease
// the run after a restart without --dispatch, and a container runner of an org with a Sandbox
// leases it with the takeover gate as its worktree error. No slot is reserved.
func TestTheTakeoverGateHoldsAtLease(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	o.WorktreeRoot = filepath.Join(shortTempDir(t), "worktrees")
	writeFlights(t, o, "spec: {}")
	r := startDaemon(t, o)
	c := client.New(r.sock, "test", "0")
	if n := queued(t, c, 1); n != 1 {
		t.Fatalf("%d runs queued, want 1", n)
	}
	if _, err := c.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	o.Dispatch = false
	writeFlights(t, o, "spec: { repository: acme/web }")
	writeTakeoverSandbox(t, o)
	c = startClient(t, o)
	if d := dispatched(t, c, "acme", "fix-login"); d.Status != "False" || d.Reason != ReasonTakeoverGate {
		t.Fatalf("the Dispatched condition of a flight in the log on a real remote: %+v", d)
	}
	ctx := context.Background()
	l, err := c.RunnerLease(ctx, api.LeaseParams{Runner: "acme-host-1", Org: "acme"})
	if err != nil || l.Leased {
		t.Fatalf("host lease: %+v, %v; want no lease for the real repository", l, err)
	}
	if peerns.Supported {
		l, err = c.RunnerLease(ctx, api.LeaseParams{Runner: "acme-container-1", Org: "acme", Placement: string(runner.PlacementContainer)})
		// The slot, and so the takeover gate, wait for the run's proven placement.
		if err != nil || !l.Leased || !l.Run.Deferred || l.Run.Goal != "" || l.Run.WorktreeError != "" || l.Run.Worktree != "" {
			t.Fatalf("container lease: %+v, %v; want a deferred lease with no goal and no slot", l, err)
		}
	}
	slots, err := c.Worktrees(ctx, "")
	if err != nil || len(slots.Slots) != 0 {
		t.Fatalf("slots: %+v, %v", slots, err)
	}
}

// A Ready Flight whose name a finished flight of its org and runway holds is not dispatched, and
// its status says so rather than that the Tower flies it.
func TestAFinishedFlightNameIsNotReused(t *testing.T) {
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	o.Dispatch = true
	writeFlights(t, o, "spec: {}")
	r := startDaemon(t, o)
	c := client.New(r.sock, "test", "0")
	ctx := context.Background()
	var l api.LeaseResult
	for deadline := time.Now().Add(10 * time.Second); !l.Leased; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the flight's run was never leased")
		}
		var err error
		if l, err = c.RunnerLease(ctx, api.LeaseParams{Runner: "acme-host-1", Org: "acme"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.RunnerFinish(ctx, api.FinishParams{Runner: "acme-host-1", Run: l.Run.Run, Fence: l.Run.Fence, Outcome: "failed", Reason: "gave up"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // a few Tower steps: the flight is grounded
	if _, err := c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	c = startClient(t, o)
	if n := queued(t, c, 1); n != 1 {
		t.Fatalf("%d runs, want the first flight's only", n)
	}
	if d := dispatched(t, c, "acme", "fix-login"); d.Status != "False" || d.Reason != ReasonFinished || !strings.Contains(d.Message, "grounded") {
		t.Fatalf("the Dispatched condition: %+v", d)
	}
}

// A Flight's class is listed from its config until the Tower flies it, and from then on as its
// dispatch recorded it: a later change to the config does not reclass a flight in flight (D17).
func TestAFlightsClassIsRecordedAtDispatch(t *testing.T) {
	ctx := context.Background()
	o := opts(shortTempDir(t))
	o.TowerPollInterval = 20 * time.Millisecond
	writeFlights(t, o, "spec: {}")
	path := filepath.Join(o.ResourcesDir, "ready.yaml")
	plain, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	classed := strings.Replace(string(plain), "spec: { ", "spec: { class: docs, ", 1)
	for _, step := range []struct {
		config   string
		dispatch bool
		flown    bool
		class    string
	}{
		{string(plain), false, false, ""},
		{classed, false, false, "docs"},
		{classed, true, true, "docs"},
		{strings.Replace(classed, "class: docs", "class: chores", 1), true, true, "docs"},
		{string(plain), true, true, "docs"},
	} {
		if err := os.WriteFile(path, []byte(step.config), 0o600); err != nil {
			t.Fatal(err)
		}
		o.Dispatch = step.dispatch
		r := startDaemon(t, o)
		c := client.New(r.sock, "test", "0")
		var list api.FlightList
		if err := c.Call(ctx, api.MethodFlights, api.NoParams{}, &list); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list.Flights, func(f api.FlightInfo) bool { return f.Name == "fix-login" })
		if i < 0 || (list.Flights[i].State != "") != step.flown || list.Flights[i].Class != step.class {
			t.Fatalf("%+v: listed %+v", step, list.Flights)
		}
		if _, err := c.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		c.Close()
		if err := r.wait(t); err != nil {
			t.Fatal(err)
		}
	}
}

// flights.adopt is the owner's word only, and dispatches like any flight: refused without
// --dispatch, for a Runway that names no bots or states no posture, and for a pull request the
// forge cannot show (this daemon's forge is a stub), with nothing recorded (D15).
func TestAdoptionThroughTheDaemon(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name     string
		dispatch bool
		runway   string
		code     api.Code
		want     string
	}{
		{"no dispatch", false, `spec: { bots: ["dependabot[bot]"], clientConfirms: true }`, api.CodeUnavailable, "--dispatch"},
		{"no bots", true, `spec: { clientConfirms: true }`, api.CodeInvalidParams, "allows no bot's pull request"},
		{"no posture", true, `spec: { bots: ["dependabot[bot]"] }`, api.CodeInvalidParams, "states no autonomy posture"},
		{"no forge", true, `spec: { bots: ["dependabot[bot]"], clientConfirms: true }`, api.CodeInvalidParams, "cannot be adopted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := opts(shortTempDir(t))
			o.TowerPollInterval, o.Dispatch = 20*time.Millisecond, c.dispatch
			writeFlights(t, o, c.runway)
			cl := startClient(t, o)
			var res api.AdoptResult
			err := cl.Call(ctx, api.MethodAdopt, api.AdoptParams{Org: "acme", Runway: "web", PR: 5}, &res)
			var ae *api.Error
			if !errors.As(err, &ae) || ae.Code != c.code || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("adopt: %v, want code %d naming %q", err, c.code, c.want)
			}
			var list api.FlightList
			if err := cl.Call(ctx, api.MethodFlights, api.NoParams{}, &list); err != nil {
				t.Fatal(err)
			}
			for _, f := range list.Flights {
				if f.Shape == "hold" || f.Adopted != 0 {
					t.Fatalf("a refused adoption left a holder flight: %+v", f)
				}
			}
		})
	}
	o := opts(shortTempDir(t))
	o.Dispatch = true
	writeFlights(t, o, `spec: { bots: ["dependabot[bot]"], clientConfirms: true }`)
	cl := startClient(t, o)
	err := cl.Call(ctx, api.MethodAdopt, api.AdoptParams{Org: "acme", Runway: "api", PR: 5}, &api.AdoptResult{})
	if err == nil || !strings.Contains(err.Error(), "no Runway acme/api") {
		t.Fatalf("an unknown Runway: %v", err)
	}
}
