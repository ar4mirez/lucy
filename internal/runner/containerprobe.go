package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/sandbox"
)

// A run placed in a container is leased with no goal and no worktree slot (Lease.Deferred): the
// daemon hands them out only once a process of the run has proven, through runner.placed, that it
// runs in the run's org's container. The Pilot cannot be that process, because it starts with the
// goal and its checkout, so the runner first starts a probe there, placed and verified as the
// Pilot is, and takes what the daemon answers it with.

// probeWait bounds how long a probe's program, which only prints lucy's version, has to exit once
// its placement is proven.
const probeWait = 30 * time.Second

// Place implements Placing. It proves a Deferred lease's run's placement in its org's container
// through the daemon, and returns the lease with the goal and the worktree the daemon then handed
// out: the worktree is being prepared, as a leased slot is (Lease.WorktreeState). Any other lease
// is returned as it is.
func (p *ProcessExecutor) Place(ctx context.Context, l Lease) (Lease, error) {
	if !l.Deferred {
		return l, nil
	}
	c := p.Container
	switch {
	case c == nil || !c.valid():
		return l, errNoContainerChecks
	case c.Placer == nil:
		return l, errors.New("runner: a run leased with no goal is placed through the daemon, and this runner has no way to prove its placement")
	}
	rel, relay, err := c.probe(ctx, l)
	if err != nil {
		return l, err
	}
	l.Deferred, l.Relay = false, relay
	l.Goal, l.Guidance, l.Handoff = rel.Goal, rel.Guidance, rel.Handoff
	l.Worktree, l.Branch, l.Fixture = rel.Worktree, rel.Branch, rel.Fixture
	l.WorktreeState, l.WorktreeError, l.WorktreeDeadline = rel.WorktreeState, rel.WorktreeError, rel.WorktreeDeadline
	return l, nil
}

// maxRelayPath bounds the path the probe says lucy is at.
const maxRelayPath = 4096

// probe starts the run's probe process in its org's container, which dials its own I/O socket and
// proves its placement as the Pilot's shim does, and returns what the daemon answers the proven
// placement with, and the path the probe says the container's lucy is at, "" when it does not say.
func (c *ContainerPlacement) probe(ctx context.Context, l Lease) (Released, string, error) {
	name := ProbeName(l.Run)
	ctx, cancel := context.WithTimeout(ctx, c.accept()+probeWait)
	defer cancel()
	ln, err := pilotio.Listen(filepath.Join(c.RunsDir, name+".io"))
	if err != nil {
		return Released{}, "", err
	}
	defer ln.Close()
	cwd := c.Work
	if cwd == "" {
		cwd = "/workspace"
	}
	shim := orDefault(c.Shim, "lucy")
	argv := append(append([]string{}, shim...), "pilot-io", "--socket", path.Join(c.MountDir, name+".io"),
		pilotio.RunEnvFlag, "--") // fails here, before the goal is released, on an older lucy
	// The program says where lucy is: the relay a checkout's origin names.
	argv = append(append(argv, shim...), gitsock.CheckoutCommand, gitsock.RelayFlag)
	spec := sandbox.ProcessSpec{Argv: argv, Cwd: cwd, Placement: true}
	if _, err := c.Provider.StartProcess(ctx, l.Org, name, spec); err != nil {
		return Released{}, "", fmt.Errorf("runner: the run's placement probe could not be started in org %s's container: %w", l.Org, err)
	}
	defer func() {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer scancel()
		_, _ = c.Provider.StopProcess(sctx, l.Org, name)
	}()
	var (
		mu       sync.Mutex
		released Released
	)
	actx, acancel := context.WithTimeout(ctx, c.accept())
	sess, err := ln.Accept(actx, func(token string) error {
		rel, err := c.Placer.Probed(ctx, l.Runner, l.Run, l.Fence, token)
		if err != nil {
			return err
		}
		mu.Lock()
		released = rel
		mu.Unlock()
		return nil
	})
	acancel()
	if err != nil {
		return Released{}, "", fmt.Errorf("runner: the run's placement probe did not prove its placement in org %s's container: %w", l.Org, err)
	}
	defer sess.Close()
	defer context.AfterFunc(ctx, sess.Stop)()
	// The probe's program only prints lucy's path: read it, and let it end.
	out := &cappedBuffer{max: maxRelayPath}
	var copies sync.WaitGroup
	copies.Go(func() { _, _ = io.Copy(out, sess.Stdout()) })
	copies.Go(func() { _, _ = io.Copy(io.Discard, sess.Stderr()) })
	_ = sess.Stdin().Close()
	copies.Wait()
	_, _ = sess.Wait() // its exit does not matter: the placement was proven
	relay := strings.TrimSpace(string(out.Bytes()))
	if out.over || !path.IsAbs(relay) || strings.ContainsAny(relay, " \t\r\n") {
		relay = "" // an older lucy, which does not say
	}
	mu.Lock()
	defer mu.Unlock()
	return released, relay, nil
}
