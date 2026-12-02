package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/skills"
)

// ContainerProvider runs supervised processes in an org's container and reports the container's
// state: berth, from berth#216 (D16).
type ContainerProvider interface {
	sandbox.Processes
	Status(ctx context.Context, org string) (sandbox.Status, error)
}

// ContainerPlacement places a run's Pilot in its org's container instead of on the host (D16). The
// runner stays on the host: it starts `lucy pilot-io` there as a supervised process, verifies the
// placement token the shim sends before anything else, and drives the harness over the run's I/O
// socket. No daemon socket, state directory or host home is in the container, and one run of an
// org lives in its container at a time.
type ContainerPlacement struct {
	Provider ContainerProvider
	// RunsDir is the host directory mounted into the org's container, where the runs' I/O sockets
	// are made; MountDir is where it is in the container (under /run/berth-mounts/).
	RunsDir, MountDir string
	// Shim is lucy's command in the container, ["lucy"] when empty: lucy is pinned there as an org
	// tool. Command is the harness's, ["claude"] when empty. Work is the Pilot's working directory
	// there, "/workspace" when empty.
	Shim, Command []string
	Work          string
	// Accept bounds how long the runner waits for the shim to prove its placement; a minute when
	// zero.
	Accept time.Duration

	mu   sync.Mutex
	live map[string]string // org -> the run living in its container
}

// ErrContainerBusy refuses a second live run in an org's container.
var ErrContainerBusy = errors.New("runner: a run already lives in this org's container")

// ErrContainerCheckout refuses a container run that names a checkout: its code comes through
// lucy's git socket, which the runner does not serve yet.
var ErrContainerCheckout = errors.New("runner: a run in its org's container gets its checkout through lucy's git socket, which is not served yet")

func (c *ContainerPlacement) claim(org, run string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live == nil {
		c.live = map[string]string{}
	}
	if r, ok := c.live[org]; ok && r != run {
		return fmt.Errorf("%w: %s", ErrContainerBusy, r)
	}
	c.live[org] = run
	return nil
}

func (c *ContainerPlacement) release(org, run string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live[org] == run {
		delete(c.live, org)
	}
}

func orDefault(v []string, d ...string) []string {
	if len(v) > 0 && v[0] != "" {
		return v
	}
	return d
}

// processName is the run's supervised process's name: lowercase letters, digits and dashes, from
// the run's id, the same for the run every time.
func processName(run string) string {
	sum := sha256.Sum256([]byte(run))
	return "lucy-" + hex.EncodeToString(sum[:6])
}

// startContainer starts a harness run's Pilot in its org's container. The scratch directory on the
// host keeps the run's gateway socket and lucy's own records; the Pilot never sees it.
func (p *ProcessExecutor) startContainer(pe *processExecution, l Lease, home string, log *slog.Logger) (Execution, error) {
	c := p.Container
	switch {
	case p.Harness == nil:
		pe.cleanup()
		return nil, errors.New("runner: a run in its org's container is a harness's")
	case l.Worktree != "":
		pe.cleanup()
		return nil, ErrContainerCheckout
	case c.Provider == nil || c.RunsDir == "" || !path.IsAbs(c.MountDir):
		pe.cleanup()
		return nil, errors.New("runner: container placement needs its provider, its runs directory and where that is mounted")
	}
	if err := c.claim(l.Org, l.Run); err != nil {
		pe.cleanup()
		return nil, err
	}
	name := processName(l.Run)
	work := c.Work
	if work == "" {
		work = "/workspace"
	}
	session := harness.Session{Goal: l.Goal}
	if p.Permitter != nil {
		session.Permit = permitInContainer(work, p.Harness.Protected(), l, p.Permitter, log)
	}
	var err error
	if session.Role, err = skills.Instructions(string(l.Role())); err != nil {
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, err
	}
	argv := append(append([]string{}, orDefault(c.Command, "claude")...), p.Harness.Args(session)...)
	env := map[string]string{"LUCY_RUN": l.Run, "LUCY_RUN_ORG": l.Org, "LUCY_RUN_PROJECT": l.Project, "LUCY_RUN_FLIGHT": l.Flight,
		"LUCY_RUN_GENERATION": fmt.Sprint(l.Generation), "LUCY_RUN_GOAL": l.Goal, "LUCY_RUN_BASE": l.Base}
	for _, kv := range p.Harness.Env() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	sock := filepath.Join(c.RunsDir, name+".io")
	ln, err := pilotio.Listen(sock)
	if err != nil {
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, err
	}
	// The harness writes its first messages as soon as it opens, before the shim has proven its
	// placement: an OS pipe holds them until the session relays them.
	stdin, stdinW, err := os.Pipe()
	if err != nil {
		_ = ln.Close()
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, err
	}
	if pe.conn, err = p.Harness.Open(stdinW, session); err != nil {
		_ = stdin.Close()
		_ = stdinW.Close()
		_ = ln.Close()
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, err
	}
	pe.proto = &protocolLines{pe: pe}
	pe.research = l.Research()
	var stdout io.Writer = pe.proto
	if p.RecorderDir != "" {
		if rec, err := newRecorder(p.RecorderDir, home, l.Org, l.Run, time.Now, log); err != nil {
			log.Warn("runner: the run's flight recorder is off", "run", l.Run, "err", err)
		} else {
			pe.rec, pe.recStream, pe.recOut = rec, "err", rec.writer("out")
			stdout = io.MultiWriter(pe.proto, pe.recOut)
		}
	}
	pe.ctx, pe.cancel = context.WithCancel(context.Background())
	shim := append(append([]string{}, orDefault(c.Shim, "lucy")...), "pilot-io", "--socket", path.Join(c.MountDir, name+".io"), "--")
	spec := sandbox.ProcessSpec{Argv: append(shim, argv...), Cwd: work, Env: env, Placement: true, StopGrace: p.StopGrace}
	cp := &containerProc{c: c, org: l.Org, run: l.Run, name: name, ln: ln, ctx: pe.ctx, stdin: stdin, stdinW: stdinW, done: make(chan struct{})}
	pe.proc = cp
	if _, err := c.Provider.StartProcess(pe.ctx, l.Org, name, spec); err != nil {
		cp.closeStdin()
		_ = ln.Close()
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, fmt.Errorf("runner: the Pilot's process could not be started in org %s's container: %w", l.Org, err)
	}
	go cp.serve(stdout, pe)
	go pe.wait()
	return pe, nil
}

// permitInContainer is permitFor for a Pilot in its org's container: paths are the container's, so
// they are checked lexically under work, the Pilot's working directory there, and never resolved
// on the host.
func permitInContainer(work string, protected []string, l Lease, pm Permitter, log *slog.Logger) harness.Permit {
	return func(tool string, access harness.Access, p string) (bool, string) {
		if access == harness.Exec || access == harness.Fetch {
			if p == "" || len(p) > MaxPermitResource {
				return false, fmt.Sprintf("the %s names nothing to decide, or more than %d bytes", access, MaxPermitResource)
			}
			return ask(pm, l, log, tool, access, p)
		}
		if harness.VarRef(p) || strings.HasPrefix(p, "~") {
			return false, "the path contains a variable reference or a home"
		}
		if p == "" {
			p = work
		}
		if !path.IsAbs(p) {
			p = path.Join(work, p)
		}
		p = path.Clean(p)
		if p != work && !strings.HasPrefix(p, work+"/") {
			return false, "the path is outside the run's directory"
		}
		if access == harness.Write && holdsAny(strings.TrimPrefix(p, work), protected) {
			return false, "the path is the harness's own configuration"
		}
		return ask(pm, l, log, tool, access, p)
	}
}

// containerProc is a run's Pilot in its org's container, reached through the run's I/O socket.
type containerProc struct {
	c              *ContainerPlacement
	org, run, name string
	ln             *pilotio.Listener
	ctx            context.Context
	stdin, stdinW  *os.File // the harness's input: it writes to stdinW, the session relays stdin
	mu             sync.Mutex
	sess           *pilotio.Session
	killed         bool
	done           chan struct{} // closed when the session ended, or never held
	err            error         // why, when it did not end with a code
	code           int
}

// serve waits for the shim to prove its placement, then relays the harness's streams until the
// program exits.
func (cp *containerProc) serve(stdout io.Writer, pe *processExecution) {
	defer close(cp.done)
	wait := cp.c.Accept
	if wait <= 0 {
		wait = time.Minute
	}
	ctx, cancel := context.WithTimeout(cp.ctx, wait)
	sess, err := cp.ln.Accept(ctx, cp.verify)
	cancel()
	if err != nil {
		_ = cp.ln.Close()
		cp.err = fmt.Errorf("runner: the Pilot's process did not prove its placement in org %s's container: %w", cp.org, err)
		return
	}
	cp.hold(sess)
	go func() {
		_, _ = io.Copy(sess.Stdin(), cp.stdin)
		_ = sess.Stdin().Close()
	}()
	var copies sync.WaitGroup
	copies.Add(2)
	go func() { defer copies.Done(); _, _ = io.Copy(stdout, sess.Stdout()) }()
	go func() { defer copies.Done(); _, _ = io.Copy(pe, sess.Stderr()) }()
	copies.Wait()
	cp.code, cp.err = sess.Wait()
}

// hold stores the session Accept returned, so kill reaches it; a run killed before then has it
// stopped and closed at once.
func (cp *containerProc) hold(sess *pilotio.Session) {
	cp.mu.Lock()
	cp.sess = sess
	killed := cp.killed
	cp.mu.Unlock()
	if killed {
		sess.Stop()
		_ = sess.Close()
	}
}

// verify checks the shim's placement token: signed by the provider, for this org's container as it
// runs now, and for this run's process.
func (cp *containerProc) verify(token string) error {
	keys, err := cp.c.Provider.PlacementKeys(cp.ctx)
	if err != nil {
		return fmt.Errorf("the placement keys could not be read: %w", err)
	}
	claims, err := sandbox.VerifyPlacement(token, keys, time.Now())
	if err != nil {
		return err
	}
	st, err := cp.c.Provider.Status(cp.ctx, cp.org)
	if err != nil {
		return fmt.Errorf("the org's container could not be read: %w", err)
	}
	return sandbox.CheckPlacement(claims, cp.org, cp.name, st)
}

func (cp *containerProc) wait(log *slog.Logger, _ string) error {
	<-cp.done
	cp.closeStdin()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := cp.c.Provider.StopProcess(ctx, cp.org, cp.name); err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		log.Warn("runner could not remove the Pilot's process from its org's container", "run", cp.run, "err", err)
	}
	cp.c.release(cp.org, cp.run)
	switch {
	case cp.err != nil:
		return cp.err
	case cp.code != 0:
		return fmt.Errorf("exit status %d", cp.code)
	}
	return nil
}

// closeStdin closes both ends of the harness's input, ending its relay.
func (cp *containerProc) closeStdin() {
	_ = cp.stdin.Close()
	_ = cp.stdinW.Close()
}

func (cp *containerProc) kill() error {
	cp.mu.Lock()
	cp.killed = true
	sess := cp.sess
	cp.mu.Unlock()
	if sess == nil {
		_ = cp.ln.Close() // nothing has proven its placement: nothing is let in
		return nil
	}
	sess.Stop()
	return sess.Close()
}
