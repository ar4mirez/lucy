package daemon

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/testenv"
)

// The oracle is LUCY-SIM-003's real-process half: the daemon killed (SIGKILL, no shutdown) while a
// runner streams a run's events loses no event it acknowledged, records none twice, keeps the
// run's lease under its fence, and starts again with its audit chain intact and one live run.

const killEnv = "LUCY_DAEMON_KILL_DIR"

// TestDaemonKillHelper is the child process of TestDaemonKilledMidRun: the daemon, run until it is
// killed, saying "ready" when its socket answers.
func TestDaemonKillHelper(t *testing.T) {
	dir := os.Getenv(killEnv)
	if dir == "" {
		t.Skip("helper process for TestDaemonKilledMidRun")
	}
	testenv.IsolateIn(t, dir)
	o := opts(dir)
	o.OnReady = func(string) { fmt.Println("ready") }
	if err := Run(context.Background(), o); err != nil {
		fmt.Println("run:", err)
		os.Exit(2)
	}
}

// startDaemonProcess starts the daemon in a child process on dir and waits until it is ready.
func startDaemonProcess(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDaemonKillHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), killEnv+"="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) // a second kill of an exited child is harmless
	ready := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if sc.Text() == "ready" {
				ready <- nil
				for sc.Scan() { // keep the pipe drained
				}
				return
			}
		}
		ready <- fmt.Errorf("the daemon exited before it was ready: %v", sc.Err())
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon was not ready in 30s")
	}
	return cmd
}

func TestDaemonKilledMidRun(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns the daemon as a process")
	}
	dir := shortTempDir(t)
	o := opts(dir)
	ctx := context.Background()
	// A run queued and leased to runner r1 before the daemon starts.
	reg, err := Registry()
	if err != nil {
		t.Fatal(err)
	}
	store, err := eventstore.Open(ctx, o.DBPath, eventstore.Options{Registry: reg, Projectors: Projectors(), SnapshotDir: o.SnapshotDir})
	if err != nil {
		t.Fatal(err)
	}
	b := runner.NewBroker(store, time.Now)
	if err := b.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	l, ok, err := b.Lease(ctx, "r1", runner.PlacementHost, "acme", 0)
	if err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// The runner streams one event per heartbeat while the daemon is killed under it, publishing
	// the last event the daemon acknowledged.
	var acked atomic.Int64
	stream := func(c *client.Client, from, to int64) (int64, error) {
		accepted := int64(0)
		for seq := from; seq <= to; seq++ {
			r, err := c.RunnerHeartbeat(ctx, api.HeartbeatParams{Runner: "r1", Run: l.Run, Fence: l.Fence,
				Events: []api.RunEvent{{Seq: seq, Kind: "output", Text: fmt.Sprintf("line-%d", seq)}}})
			if err != nil {
				return accepted, err
			}
			accepted = r.Accepted
			acked.Store(accepted)
		}
		return accepted, nil
	}
	first := startDaemonProcess(t, dir)
	c := client.New(o.SocketPath, "test", "0")
	accepted, err := stream(c, 1, 40)
	if err != nil || accepted != 40 {
		t.Fatalf("before the kill: accepted %d, %v", accepted, err)
	}
	killed := make(chan int64, 1)
	go func() { // keep streaming; the kill lands mid-stream
		a, _ := stream(c, 41, 10000)
		killed <- a
	}()
	for deadline := time.Now().Add(30 * time.Second); acked.Load() <= 40; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no event past the first 40 was acknowledged in 30s")
		}
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait() // killed on purpose
	var last int64
	select {
	case last = <-killed:
	case <-time.After(30 * time.Second):
		t.Fatal("the runner did not notice the daemon was gone")
	}
	c.Close()
	if last <= 40 {
		t.Fatalf("no event was acknowledged after the first 40 (last %d): the kill did not land mid-stream", last)
	}

	// The daemon starts again on the same store; the runner resends from five before its last
	// acknowledged event, as a runner whose replies were lost does, then streams on.
	startDaemonProcess(t, dir)
	c = client.New(o.SocketPath, "test", "0")
	defer c.Close()
	total := last + 20
	accepted, err = stream(c, last-4, total)
	if err != nil || accepted != total {
		t.Fatalf("after the restart: accepted %d of %d, %v", accepted, total, err)
	}

	// Every event once, in order: none lost, none twice.
	seen := map[string]int{}
	var after int64
	for {
		page, err := c.Events(ctx, api.EventsParams{AfterSeq: after, Limit: 500, Run: "acme/" + l.Run})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Events {
			for i := int64(1); i <= total; i++ {
				if strings.Contains(string(e.Payload), fmt.Sprintf(`"line-%d"`, i)) {
					seen[fmt.Sprint(i)]++
				}
			}
		}
		if len(page.Events) == 0 || page.Next == after {
			break
		}
		after = page.Next
	}
	for i := int64(1); i <= total; i++ {
		if n := seen[fmt.Sprint(i)]; n != 1 {
			t.Errorf("event %d recorded %d times", i, n)
		}
	}
	var rep api.AuditReport
	if err := c.Call(ctx, api.MethodAudit, nil, &rep); err != nil || !rep.Verified {
		t.Fatalf("the audit chain after the kill: %+v, %v", rep, err)
	}
	runs, err := c.Runs(ctx, api.RunsParams{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, r := range runs.Runs {
		if r.State == "leased" || r.State == "queued" {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("%d live runs after the kill, want the one run: %+v", live, runs.Runs)
	}
}
