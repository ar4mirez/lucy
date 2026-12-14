package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
)

// The oracle for these tests is LUCY-SBX-001 and LUCY-SBX-003: the daemon starts, restarts and
// stops an org's container only through its Sandbox binding and only on a recorded policy
// clearance; live sessions hold it for the owner; an idle container lucy started is stopped by
// the same guarded down; and the rules are the log's, so a restarted daemon keeps them. Every
// provider here is the fake berth.

// containers is a daemon with a Sandbox binding for each org it was given, each to the fake berth.
type containers struct {
	t     *testing.T
	o     Options
	berth *berthtest.Server
}

// newContainers writes a Sandbox binding to a fake berth for each of orgs, which berth knows and
// holds stopped. The idle stop looks every 20ms and after an hour of no work, so it never acts
// unless a test asks it to (idleAfter).
func newContainers(t *testing.T, orgs ...string) *containers {
	t.Helper()
	b := berthtest.Start(t, orgs...)
	o := opts(shortTempDir(t))
	o.IdleEvery, o.IdleAfter = 20*time.Millisecond, time.Hour
	if err := os.MkdirAll(o.ResourcesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &containers{t: t, o: o, berth: b}
	for _, org := range orgs {
		f.bind(org)
	}
	return f
}

func (f *containers) bind(org string) {
	f.t.Helper()
	doc := "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: berth, namespace: " + org + " }\n" +
		"spec: { interface: Sandbox, type: berth, version: 1.0.0, config: { socket: " + f.berth.Socket + " } }\n"
	if err := os.WriteFile(filepath.Join(f.o.ResourcesDir, org+"-sandbox.yaml"), []byte(doc), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// seed queues a run of org in the log before the daemon starts, as a Flight's dispatch does.
func (f *containers) seed(org, flight string) string {
	f.t.Helper()
	ctx := context.Background()
	reg, err := Registry()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.o.DBPath), 0o700); err != nil {
		f.t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, f.o.DBPath, eventstore.Options{Registry: reg, Projectors: Projectors(), SnapshotDir: f.o.SnapshotDir})
	if err != nil {
		f.t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck // test
	task := runner.Task{Run: runner.RunID(flight, 1), Org: org, Project: "web", Flight: flight, Generation: 1, Goal: "fix"}
	if err := runner.NewBroker(store, nil).Submit(ctx, task); err != nil {
		f.t.Fatal(err)
	}
	return task.Run
}

// start runs the daemon and returns a client to it and a function that stops it.
func (f *containers) start() (*client.Client, func()) {
	f.t.Helper()
	r := startDaemon(f.t, f.o)
	c := client.New(r.sock, "test", "0")
	f.t.Cleanup(c.Close)
	return c, func() {
		f.t.Helper()
		r.cancel()
		if err := r.wait(f.t); err != nil {
			f.t.Fatal(err)
		}
	}
}

// lease leases the queued run of org to a runner placed in a container: a live session in it.
func lease(t *testing.T, c *client.Client, org string) {
	t.Helper()
	if _, ok, err := (runner.Remote{Client: c}).Lease(context.Background(), "r1", runner.PlacementContainer, org, 5*time.Minute); err != nil || !ok {
		t.Fatalf("lease in %s: %v, %v", org, ok, err)
	}
}

func request(t *testing.T, c *client.Client, org, op string) api.RequestResult {
	t.Helper()
	res, err := c.SandboxRequest(context.Background(), api.RequestParams{Org: org, Op: op})
	if err != nil {
		t.Fatalf("%s %s: %v", op, org, err)
	}
	return res
}

// changes lists the paths berth was asked to change, like "up acme".
func (f *containers) changes() []string {
	var out []string
	for _, c := range f.berth.Changes() {
		out = append(out, strings.TrimPrefix(c.Path, "/v1/orgs/"))
	}
	return out
}

// eventTypes lists the types of the events on stream, oldest first.
func eventTypes(t *testing.T, c *client.Client, stream string) []string {
	t.Helper()
	var out []string
	for after := int64(0); ; {
		page, err := c.Events(context.Background(), api.EventsParams{AfterSeq: after, Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Events {
			if e.Stream == stream {
				out = append(out, e.Type)
			}
		}
		if !page.More {
			return out
		}
		after = page.Next
	}
}

// within waits for cond for up to five seconds.
func within(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The owner starts, restarts and stops an org's container through the daemon: each is decided
// first and recorded, and berth is asked once each, in order.
func TestTheDaemonStartsRestartsAndStopsAContainerThroughTheGuard(t *testing.T) {
	f := newContainers(t, "acme")
	c, _ := f.start()
	for _, op := range []string{"up", "restart", "down"} {
		if res := request(t, c, "acme", op); !res.Acted || res.Outcome != "cleared" || res.Decision == 0 || res.Error != "" {
			t.Fatalf("%s: %+v", op, res)
		}
	}
	if got := f.changes(); !slices.Equal(got, []string{"acme/up", "acme/restart", "acme/down"}) || f.berth.Running("acme") {
		t.Fatalf("berth changes %v, running %v", got, f.berth.Running("acme"))
	}
	want := []string{"sandbox.requested", "sandbox.acted",
		"sandbox.requested", "sandbox.acted", "sandbox.requested", "sandbox.acted"}
	if got := eventTypes(t, c, sandbox.Stream("acme")); !slices.Equal(got, want) {
		t.Fatalf("sandbox/acme events %v, want %v", got, want)
	}
	if got := eventTypes(t, c, "container/acme"); !slices.Equal(got, []string{"container.held", "container.released", "container.held", "container.released"}) {
		t.Fatalf("container/acme events %v: restart and down hold the container, up does not", got)
	}
}

// An org the daemon holds no Sandbox binding for, and one whose binding was dropped by a reload,
// gets nothing: berth is not asked, and no decision is recorded.
func TestTheDaemonChangesNoContainerWithoutABinding(t *testing.T) {
	f := newContainers(t, "acme")
	f.berth.SetRunning("acme", true)
	c, _ := f.start()
	ctx := context.Background()
	for _, org := range []string{"lone"} {
		_, err := c.SandboxRequest(ctx, api.RequestParams{Org: org, Op: "down"})
		if !api.IsCode(err, api.CodeUnavailable) {
			t.Fatalf("down %s: %v", org, err)
		}
	}
	if err := os.Remove(filepath.Join(f.o.ResourcesDir, "acme-sandbox.yaml")); err != nil {
		t.Fatal(err)
	}
	var r api.ReloadResult
	if err := c.Call(ctx, api.MethodReload, api.NoParams{}, &r); err != nil || !r.Applied {
		t.Fatalf("reload %+v, %v", r, err)
	}
	if _, err := c.SandboxRequest(ctx, api.RequestParams{Org: "acme", Op: "down"}); !api.IsCode(err, api.CodeUnavailable) {
		t.Fatalf("down after the binding was dropped: %v", err)
	}
	if _, err := c.SandboxConfirm(ctx, api.ConfirmParams{Org: "acme", Op: "down", Decision: 1}); !api.IsCode(err, api.CodeUnavailable) {
		t.Fatalf("confirm after the binding was dropped: %v", err)
	}
	if len(f.changes()) != 0 || !f.berth.Running("acme") {
		t.Fatalf("berth was asked to change %v", f.changes())
	}
	if got := eventTypes(t, c, sandbox.Stream("acme")); len(got) != 0 {
		t.Fatalf("a refused request left %v", got)
	}
}

// A session live in the container holds the operation for the owner, across a daemon restart: the
// held list and the owner's confirmation come from the log, a confirmation clears the next request
// once, and until then berth is never asked.
func TestALiveSessionHoldsTheOperationAcrossADaemonRestart(t *testing.T) {
	f := newContainers(t, "acme")
	f.berth.SetRunning("acme", true)
	run := f.seed("acme", "f1")
	c, stop := f.start()
	lease(t, c, "acme")
	held := request(t, c, "acme", "restart")
	if held.Acted || held.Outcome != "holding" || !held.NeedsOwner || !slices.Equal(held.LiveSessions, []string{run}) {
		t.Fatalf("restart with a live session: %+v", held)
	}
	stop()

	c, _ = f.start()
	list, err := c.SandboxHeld(context.Background())
	if err != nil || len(list.Held) != 1 || list.Held[0].Decision != held.Decision || list.Held[0].Op != "restart" {
		t.Fatalf("held after a restart of the daemon: %+v, %v", list, err)
	}
	if again := request(t, c, "acme", "restart"); again.Acted || !again.NeedsOwner {
		t.Fatalf("asked again, unconfirmed: %+v", again)
	}
	list, _ = c.SandboxHeld(context.Background())
	if len(list.Held) != 1 || list.Held[0].Decision == held.Decision {
		t.Fatalf("a new request did not replace the held decision: %+v", list)
	}
	if _, err := c.SandboxConfirm(context.Background(), api.ConfirmParams{Org: "acme", Op: "restart", Decision: held.Decision}); !api.IsCode(err, api.CodeInvalidParams) {
		t.Fatalf("confirming a replaced decision: %v", err)
	}
	if len(f.changes()) != 0 {
		t.Fatalf("berth was asked to change %v with a session live and no confirmation", f.changes())
	}
	if _, err := c.SandboxConfirm(context.Background(), api.ConfirmParams{Org: "acme", Op: "restart", Decision: list.Held[0].Decision}); err != nil {
		t.Fatal(err)
	}
	if done := request(t, c, "acme", "restart"); !done.Acted || done.Outcome != "cleared" {
		t.Fatalf("restart after the owner confirmed: %+v", done)
	}
	if got := f.changes(); !slices.Equal(got, []string{"acme/restart"}) {
		t.Fatalf("berth changes %v", got)
	}
	if spent := request(t, c, "acme", "restart"); spent.Acted || spent.Outcome != "holding" {
		t.Fatalf("a spent confirmation cleared a second restart: %+v", spent)
	}
}

// An idle container lucy started is stopped by the daemon's timer, by the guarded down as the
// daemon's own; a container lucy did not start, or one with a live session, is left alone.
func TestTheDaemonStopsAnIdleContainerOnATimer(t *testing.T) {
	f := newContainers(t, "acme", "beta", "busy")
	f.berth.SetRunning("beta", true) // started by someone else
	f.o.IdleAfter = 300 * time.Millisecond
	f.seed("busy", "b1")
	c, _ := f.start()
	for _, org := range []string{"acme", "busy"} {
		if res := request(t, c, org, "up"); !res.Acted {
			t.Fatalf("up %s: %+v", org, res)
		}
	}
	lease(t, c, "busy")
	within(t, "acme's idle container to be stopped", func() bool { return !f.berth.Running("acme") })
	time.Sleep(300 * time.Millisecond) // several more checks
	if !f.berth.Running("beta") || !f.berth.Running("busy") {
		t.Fatalf("beta (not lucy's) running %v, busy (a session live) running %v", f.berth.Running("beta"), f.berth.Running("busy"))
	}
	if got := f.changes(); !slices.Equal(got, []string{"acme/up", "busy/up", "acme/down"}) {
		t.Fatalf("berth changes %v", got)
	}
	if got := eventTypes(t, c, sandbox.Stream("beta")); len(got) != 0 {
		t.Fatalf("a container lucy did not start was asked about: %v", got)
	}
	// The stop was the daemon's own decision, recorded before berth was asked.
	page, err := c.Events(context.Background(), api.EventsParams{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	var daemonDown bool
	for _, e := range page.Events {
		if e.Type == "policy.decision" && e.Actor == sandbox.ActorDaemon && strings.Contains(string(e.Payload), `"resource":"down"`) {
			daemonDown = true
		}
	}
	if !daemonDown {
		t.Error("no policy decision of the daemon's down is recorded")
	}
}

// Which containers lucy started is the log's: a container lucy started before the daemon stopped is
// stopped once idle by the next daemon, and one it never started is still left alone.
func TestAnIdleStopSurvivesADaemonRestart(t *testing.T) {
	f := newContainers(t, "acme", "beta")
	c, stop := f.start()
	if res := request(t, c, "acme", "up"); !res.Acted {
		t.Fatalf("up: %+v", res)
	}
	f.berth.SetRunning("beta", true)
	stop()

	f.o.IdleAfter = 100 * time.Millisecond
	f.start()
	within(t, "acme's container, which an earlier daemon started, to be stopped as idle", func() bool { return !f.berth.Running("acme") })
	time.Sleep(150 * time.Millisecond)
	if !f.berth.Running("beta") {
		t.Fatal("a container lucy never started was stopped")
	}
}
