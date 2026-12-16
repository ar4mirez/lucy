package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/sandbox"
)

// maxStageResults bounds what a check process in the container may write back.
const maxStageResults = 4 << 20

// containerChecks runs a run's check stages in its org's container (D16), never on the host, where
// they would run the Pilot's or a bot's code as the daemon's user. Each time, the runner starts a
// supervised process there, placed and verified as the Pilot's is:
// `lucy pilot-io -- lucy pilot-checkout --git <its socket> --dir <work>/<dir>/src -- lucy
// check-stages --root <work> --fresh`, which an older lucy, without fresh directories, refuses. The
// check's own directory <work>/<dir> (CheckDirName) holds its checkout and the fresh home, temporary and cache
// directories check-stages makes for its stages, and check-stages removes it once their results
// are written. Its checkout is of the work tree's HEAD on the host, served by a git socket of its own that serves fetch only, and only once
// its placement is proven. lucy on the host hashes the work tree, keys and keeps the results
// (check.Runner); the container gives back each stage's outcome only.
type containerChecks struct {
	c                 *ContainerPlacement
	lease             placedRun
	org, project, run string
	work              string   // the run's work tree on the host, at the commit to check
	env               []string // the runner's environment for git on the host
	dir               string   // the run's scratch directory on the host
	grace             time.Duration
	onRefuse          func(service, why string)
	mu                sync.Mutex
	n                 int
}

func (cc *containerChecks) RunStages(ctx context.Context, stages []check.Stage) ([]check.Result, error) {
	c := cc.c
	cc.mu.Lock()
	cc.n++
	name := fmt.Sprintf("%s-c%d", ProcessName(cc.run), cc.n)  // the process and its sockets
	dirName := CheckDirName(cc.org, cc.project, cc.run, cc.n) // its directory in the container
	cc.mu.Unlock()
	var bound time.Duration
	for _, s := range stages {
		bound += s.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, bound+c.accept()+2*time.Minute)
	defer cancel()
	head, err := runGit(ctx, cc.work, cc.env, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("runner: the work tree has no commit to check: %w", err)
	}
	export := filepath.Join(cc.dir, name)
	defer func() { _ = os.RemoveAll(export) }()
	repos, err := gitsock.PrepareExport(ctx, export, cc.work, head, "lucy/check")
	if err != nil {
		return nil, err
	}
	gln, err := net.Listen("unix", filepath.Join(c.RunsDir, name+".git"))
	if err != nil {
		return nil, err
	}
	defer gln.Close() // closing a Unix listener removes its socket
	if err := os.Chmod(filepath.Join(c.RunsDir, name+".git"), 0o600); err != nil {
		return nil, err
	}
	ln, err := pilotio.Listen(filepath.Join(c.RunsDir, name+".io"))
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	in, err := json.Marshal(stages)
	if err != nil {
		return nil, err
	}
	cwd := c.Work
	if cwd == "" {
		cwd = "/workspace"
	}
	shim := orDefault(c.Shim, "lucy")
	argv := append(append([]string{}, shim...), "pilot-io", "--socket", path.Join(c.MountDir, name+".io"), "--")
	argv = append(append(argv, shim...), gitsock.CheckoutCommand, "--git", path.Join(c.MountDir, name+".git"),
		"--dir", path.Join(cwd, dirName, check.CheckoutDir), "--")
	argv = append(append(argv, shim...), check.StagesCommand, "--root", cwd, check.FreshFlag)
	spec := sandbox.ProcessSpec{Argv: argv, Cwd: cwd, Placement: true, StopGrace: cc.grace}
	if _, err := c.Provider.StartProcess(ctx, cc.org, name, spec); err != nil {
		return nil, fmt.Errorf("runner: the run's check process could not be started in org %s's container: %w", cc.org, err)
	}
	defer func() {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer scancel()
		_, _ = c.Provider.StopProcess(sctx, cc.org, name)
	}()
	actx, acancel := context.WithTimeout(ctx, c.accept())
	sess, err := ln.Accept(actx, c.verifier(ctx, cc.lease, name, nil))
	acancel()
	if err != nil {
		return nil, fmt.Errorf("runner: the run's check process did not prove its placement in org %s's container: %w", cc.org, err)
	}
	defer sess.Close()
	defer context.AfterFunc(ctx, sess.Stop)()
	ns, err := sess.PeerMountNS()
	if err != nil {
		sess.Stop()
		return nil, fmt.Errorf("runner: the run's check process's mount namespace could not be read: %w", err)
	}
	// Only now, with the placement proven, is the commit served, and only to the process's own
	// namespace, the org's container.
	gctx, gcancel := context.WithCancel(ctx)
	gdone := make(chan struct{})
	go func() {
		defer close(gdone)
		_ = gitsock.Serve(gctx, peerChecked(gln, ns, cc.onRefuse), repos, gitsock.Options{OnRefuse: cc.onRefuse, Lucy: c.Lucy})
	}()
	defer func() { gcancel(); <-gdone }()
	go func() {
		_, _ = sess.Stdin().Write(in)
		_ = sess.Stdin().Close()
	}()
	out := &cappedBuffer{max: maxStageResults}
	errTail := &cappedBuffer{max: check.TailBytes, keepEnd: true}
	var copies sync.WaitGroup
	copies.Go(func() { _, _ = io.Copy(out, sess.Stdout()) })
	copies.Go(func() { _, _ = io.Copy(errTail, sess.Stderr()) })
	copies.Wait()
	code, err := sess.Wait()
	switch {
	case err != nil:
		return nil, fmt.Errorf("runner: the run's check process: %w", err)
	case code != 0:
		return nil, fmt.Errorf("runner: the run's check process exited %d: %s", code, check.Tail(errTail.Bytes()))
	case out.over:
		return nil, fmt.Errorf("runner: the run's check process wrote more than %d bytes of results", maxStageResults)
	}
	var results []check.Result
	if err := json.Unmarshal(out.Bytes(), &results); err != nil {
		return nil, fmt.Errorf("runner: the run's check process's results are not JSON: %w", err)
	}
	return results, nil
}

// accept is how long the runner waits for a process in the container to prove its placement.
func (c *ContainerPlacement) accept() time.Duration {
	if c.Accept > 0 {
		return c.Accept
	}
	return time.Minute
}

// Placer proves a run's process's placement through the daemon (runner.placed, D16): the daemon
// verifies the token against the org's Sandbox provider and records it. It returns the container's
// id and, for the run's Pilot, the run's capability for its org's gateway.
type Placer interface {
	Placed(ctx context.Context, runner, run string, fence int64, process, token string) (container, capability string, err error)
	// Probed proves the run's probe process (ProbeName) and returns what the daemon withheld from
	// the run's lease until then.
	Probed(ctx context.Context, runner, run string, fence int64, token string) (Released, error)
}

// Released is what the daemon hands out once a run's placement is proven: the container, and the
// goal and worktree its lease withheld (Lease.Deferred).
type Released struct {
	Container                    string
	Goal                         string
	Worktree, Branch             string
	Fixture                      bool
	WorktreeState, WorktreeError string
	WorktreeDeadline             time.Time
}

// placedRun is the lease a process in the container belongs to.
type placedRun struct {
	runner, run, org string
	fence            int64
}

// verifier checks a process's placement token: through the daemon when the placement has a Placer,
// which records it; otherwise here, signed by the provider, for org's container as it runs now, and
// for the process named name (local fixtures and tests). placed, when set, is told the container
// and the run's capability once the placement is proven.
func (c *ContainerPlacement) verifier(ctx context.Context, lease placedRun, name string, placed func(container, capability string)) func(token string) error {
	org := lease.org
	return func(token string) error {
		if c.Placer != nil {
			container, capability, err := c.Placer.Placed(ctx, lease.runner, lease.run, lease.fence, name, token)
			if err != nil {
				return err
			}
			if placed != nil {
				placed(container, capability)
			}
			return nil
		}
		keys, err := c.Provider.PlacementKeys(ctx)
		if err != nil {
			return fmt.Errorf("the placement keys could not be read: %w", err)
		}
		claims, err := sandbox.VerifyPlacement(token, keys, time.Now())
		if err != nil {
			return err
		}
		st, err := c.Provider.Status(ctx, org)
		if err != nil {
			return fmt.Errorf("the org's container could not be read: %w", err)
		}
		if err := sandbox.CheckPlacement(claims, org, name, st); err != nil {
			return err
		}
		if placed != nil {
			placed(claims.Container, "")
		}
		return nil
	}
}

// cappedBuffer keeps at most max bytes: the first ones, or with keepEnd the last ones; over says
// whether more came.
type cappedBuffer struct {
	max     int
	keepEnd bool
	b       []byte
	over    bool
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	if len(w.b) > w.max {
		w.over = true
		if w.keepEnd {
			w.b = append(w.b[:0], w.b[len(w.b)-w.max:]...)
		} else {
			w.b = w.b[:w.max]
		}
	}
	return len(p), nil
}

func (w *cappedBuffer) Bytes() []byte { return w.b }

// errNoContainerChecks refuses a placement that cannot start anything in a container.
var errNoContainerChecks = errors.New("runner: container placement needs its provider, its runs directory and where that is mounted")
