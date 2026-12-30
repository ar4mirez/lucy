package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/skills"
	"github.com/ar4mirez/lucy/internal/worktree"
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
	// Lucy is the lucy executable on the host that runs each git the run's git socket serves under
	// its memory bound; "" is this process's own.
	Lucy string
	// Placer proves each process's placement through the daemon, which verifies and records it
	// (D16); nil verifies here, against Provider (local fixtures and tests).
	Placer Placer
	// Repository gives the repository (owner/name) of org's Runway project, "" when it names none.
	// With it, a run's Runway is registered with the provider as a managed checkout before the run
	// makes a directory in the container (sandbox.Checkouts); nil registers nothing (local fixtures
	// and tests).
	Repository func(org, project string) (string, error)
	// Egress gives the egress set of org's Runway project, its spec.egress: the hosts a run may
	// reach while it holds the org's container, and whether the Runway names one at all. With it, a
	// provider that narrows a container's network for a run (sandbox.Egress) narrows it to that set
	// for every run, a Pilot's, a validation's or a review alone, until the run releases the
	// container. A Runway that names no egress set keeps its org's existing firewall; an empty set it
	// names allows no outbound network. nil narrows nothing (local fixtures and tests).
	Egress func(org, project string) (hosts []string, declared bool, err error)
	// RequireEgress refuses to start a run whose container cannot be narrowed to its egress set,
	// or whose Runway names none, instead of running it on the org's existing firewall and
	// saying so.
	RequireEgress bool

	maxBlob, maxTree int64 // a pushed commit's bounds: gitsock's MaxBlob and MaxTree when zero; tests set others

	mu       sync.Mutex
	live     map[string]string // org -> the run living in its container
	narrowed map[string]string // org -> the run whose egress set its container is narrowed to
}

// valid reports whether the placement names its provider, its runs directory and where that is
// mounted in the container.
func (c *ContainerPlacement) valid() bool {
	return c.Provider != nil && c.RunsDir != "" && path.IsAbs(c.MountDir)
}

// ErrContainerBusy refuses a second live run in an org's container: the daemon refuses the lease
// to every runner placed in a container while a run of the org leased to any of them is live
// (Broker.Lease), and a runner refuses to start a second one itself.
var ErrContainerBusy = errors.New("runner: a run already lives in this org's container")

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
	narrowed := c.narrowed[org] == run
	if narrowed {
		delete(c.narrowed, org)
	}
	c.mu.Unlock()
	// Attempt the lift before freeing the local claim. A later run's hold replaces any stale one.
	if narrowed {
		c.lift(org, egressHolder(org, run))
	}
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

// ProcessName is the name of a run's Pilot process in its org's container: lowercase letters,
// digits and dashes, from the run's id, the same for the run every time. Its check processes are
// ProcessName(run) followed by "-c" and a number.
func ProcessName(run string) string {
	sum := sha256.Sum256([]byte(run))
	return "lucy-" + hex.EncodeToString(sum[:6])
}

// ProbeName is the name of the process a run placed in a container starts there before its Pilot,
// to prove the run's placement while its goal and worktree slot are still withheld: ProcessName(run)
// and "-p". The daemon answers its placement with the goal and the slot.
func ProbeName(run string) string { return ProcessName(run) + "-p" }

// checkoutName is what a run's directories in the container are named from: the Runway's prefix,
// which the runner registers with the provider (register), and the run's own part.
func checkoutName(org, project, run string) string {
	return sandbox.CheckoutPrefix(org, project) + strings.TrimPrefix(ProcessName(run), "lucy-")
}

// PilotCheckoutName is the generation-specific directory reserved for a Pilot.
func PilotCheckoutName(org, project, run string, generation int) string {
	return fmt.Sprintf("%s-%d", checkoutName(org, project, run), generation)
}

// CheckDirName is the directory of the run's n-th check process, which holds its checkout.
func CheckDirName(org, project, run string, n int) string {
	return fmt.Sprintf("%s-c%d", checkoutName(org, project, run), n)
}

// PilotCheckoutNameFrom is PilotCheckoutName of the run env holds: LUCY_RUN_ORG,
// LUCY_RUN_PROJECT, LUCY_RUN and LUCY_RUN_GENERATION, as the Pilot's shim holds them once its
// placement is proven.
func PilotCheckoutNameFrom(env []string) (string, error) {
	var org, project, run, generation string
	for _, kv := range env {
		switch name, value, _ := strings.Cut(kv, "="); name {
		case "LUCY_RUN_ORG":
			org = value
		case "LUCY_RUN_PROJECT":
			project = value
		case "LUCY_RUN":
			run = value
		case "LUCY_RUN_GENERATION":
			generation = value
		}
	}
	n, err := strconv.Atoi(generation)
	if org == "" || project == "" || run == "" || err != nil || n < 1 {
		return "", errors.New("a Pilot checkout needs the run's lease")
	}
	return PilotCheckoutName(org, project, run, n), nil
}

// runIdentity is the run's variables as its Pilot sees them, its names and goal among them. They
// reach a container over the run's I/O socket (pilotio.Listener.RunEnv), never as variables berth
// starts the process with. berth then does not classify them, so lucy itself refuses one that has
// the shape of a known token or key: no credential enters the container (LUCY-CRED-005).
func runIdentity(l Lease) (map[string]string, error) {
	env := map[string]string{"LUCY_RUN": l.Run, "LUCY_RUN_ORG": l.Org, "LUCY_RUN_PROJECT": l.Project, "LUCY_RUN_FLIGHT": l.Flight,
		"LUCY_RUN_GENERATION": strconv.Itoa(l.Generation), "LUCY_RUN_GOAL": l.Goal, "LUCY_RUN_BASE": l.Base}
	for _, name := range pilotio.RunEnvNames {
		if holdsCredential(env[name]) {
			return nil, fmt.Errorf("runner: %s holds what has the shape of a token or private key, which an org's container isn't given: take it out of the flight", name)
		}
	}
	return env, nil
}

// startContainer starts a harness run's Pilot in its org's container. The scratch directory on the
// host keeps lucy's own records of the run; the Pilot never sees it. A run with a checkout gets it
// in the container from the run's git socket: the base only, and its pushes into a quarantine. Its
// work tree on the host, work, is where lucy checks, reviews and pushes the commit the Pilot
// pushed there, through the push gate, as for a run on the host; its checks never run on the host.
func (p *ProcessExecutor) startContainer(ctx context.Context, pe *processExecution, l Lease, goal, work string, env []string, home string, log *slog.Logger) (Execution, error) {
	c := p.Container
	switch {
	case !peerns.Supported:
		pe.cleanup()
		return nil, ErrContainerUnsupported
	case p.Harness == nil:
		pe.cleanup()
		return nil, errors.New("runner: a run in its org's container is a harness's")
	case l.Worktree != "" && l.Branch == "":
		pe.cleanup()
		return nil, errors.New("runner: a run's checkout in its org's container needs the run's branch")
	case !c.valid():
		pe.cleanup()
		return nil, errNoContainerChecks
	}
	identity, err := runIdentity(l)
	if err != nil {
		pe.cleanup()
		return nil, err
	}
	if err := c.claim(l.Org, l.Run); err != nil {
		pe.cleanup()
		return nil, err
	}
	// The placement probe has no goal or checkout. Narrow before starting the Pilot or checks.
	if note, err := c.narrow(ctx, l); err != nil {
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, err
	} else if note != "" {
		pe.note(note)
	}
	name := ProcessName(l.Run)
	cwd := c.Work
	if cwd == "" {
		cwd = "/workspace"
	}
	pilotWork := cwd // where the Pilot works in the container
	var g *containerGit
	if l.Worktree != "" {
		pilotWork = path.Join(cwd, PilotCheckoutName(l.Org, l.Project, l.Run, l.Generation))
		if pe.session.limits.Active() || pe.routingCandidate {
			pilotWork += pilotio.RetainedCheckoutSuffix
		}
		// Before anything makes a directory there: a container that sweeps would move it out.
		if err := c.register(context.Background(), l); err != nil {
			c.release(l.Org, l.Run)
			pe.cleanup()
			return nil, err
		}
		var err error
		if g, err = c.prepareGit(pe, l, work, env, name); err != nil {
			c.release(l.Org, l.Run)
			pe.cleanup()
			return nil, err
		}
	}
	var gw *containerGateway
	fail := func(err error) (Execution, error) {
		if g != nil {
			g.close()
		}
		if gw != nil {
			gw.close()
		}
		c.release(l.Org, l.Run)
		pe.cleanup()
		return nil, err
	}
	session := harness.Session{Goal: goal, Selection: l.Policy.Routing.Setting}
	pe.bound(&session, l.Branch)
	// The harness reaches its model only through the run's gateway socket, at its path in the
	// container: the container holds no model key or login (LUCY-CRED-001).
	router, routed := p.Harness.(harness.ModelRouter)
	if routed && p.GatewayDir != "" {
		session.ModelSocket = path.Join(c.MountDir, name+".gw")
	}
	if p.Permitter != nil {
		protected := p.Harness.Protected()
		if l.Fixture {
			protected = append(slices.Clip(protected), ".git")
		}
		session.Permit = permitInContainer(pilotWork, protected, l, p.Permitter, log)
	}
	if session.Role, err = skills.Instructions(string(l.Role())); err != nil {
		return fail(err)
	}
	if g != nil {
		// The repository's instructions come from the run's work tree on the host: the base, as
		// the Pilot's checkout starts.
		if session.Instructions, err = harness.Instructions(work); err != nil {
			return fail(err)
		}
		session.Role += fmt.Sprintf(checkoutNote, pilotWork, l.Branch)
	}
	session.Role += sessionRole(l)
	argv := append(append([]string{}, orDefault(c.Command, "claude")...), p.Harness.Args(session)...)
	if g != nil {
		argv = append(append(append([]string{}, orDefault(c.Shim, "lucy")...), gitsock.CheckoutCommand,
			"--git", path.Join(c.MountDir, name+".git"), "--dir", pilotWork, gitsock.PreparedFlag, "--"), argv...)
	}
	// berth classifies every variable here: each is a fixed switch or a path lucy builds. The
	// run's own go over its I/O socket (identity).
	penv := map[string]string{}
	henv := p.Harness.Env()
	if session.ModelSocket != "" {
		henv = append(henv, router.ModelEnv(session)...)
	}
	for _, kv := range henv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			penv[k] = v
		}
	}
	if p.GatewayDir != "" {
		// The run's gateway: its socket in the runs directory, named to the Pilot by its path in
		// the container. Its capability comes from the Pilot's placement, renewed by heartbeats.
		token := func() string {
			pe.mu.Lock()
			defer pe.mu.Unlock()
			return cmp.Or(pe.capability, l.Capability)
		}
		if gw, err = newContainerGateway(c.RunsDir, name, filepath.Join(p.GatewayDir, l.Org+".sock"), token, log); err != nil {
			return fail(err)
		}
		penv["LUCY_RUN_GATEWAY"] = path.Join(c.MountDir, name+".gw")
	}
	sock := filepath.Join(c.RunsDir, name+".io")
	ln, err := pilotio.Listen(sock)
	if err != nil {
		return fail(err)
	}
	ln.RunEnv = identity
	// The harness writes its first messages as soon as it opens, before the shim has proven its
	// placement: an OS pipe holds them until the session relays them.
	stdin, stdinW, err := os.Pipe()
	if err != nil {
		_ = ln.Close()
		return fail(err)
	}
	if pe.conn, err = p.Harness.Open(stdinW, session); err != nil {
		_ = stdin.Close()
		_ = stdinW.Close()
		_ = ln.Close()
		return fail(err)
	}
	pe.proto = &protocolLines{pe: pe}
	pe.research = l.Research()
	if g != nil && (p.Checks != nil || p.Pusher != nil) && !pe.research {
		// As a run on the host: review and the push gate, in the run's work tree on the host, once
		// the Pilot's pushed commit is taken into it after each turn. Its checks do not run there.
		pe.checks, pe.backoff, pe.org, pe.project, pe.work, pe.env = p.Checks, p.CheckBackoff, l.Org, l.Project, work, slices.Clone(env)
		pe.pusher, pe.runner, pe.run, pe.fence = p.Pusher, l.Runner, l.Run, l.Fence
		pe.reviewer, pe.reviewWait = p.Reviewer, p.ReviewWait
		pe.leased, pe.contained = true, true
		pe.sync = func() string { return g.take(pe) }
		// Its checks run in the org's container, in a checkout of the commit taken.
		pe.stages = &containerChecks{c: c, lease: leaseOf(l), org: l.Org, project: l.Project, run: l.Run, work: work, env: slices.Clone(env), dir: pe.dir, grace: p.StopGrace,
			onRefuse: func(service, why string) {
				pe.note(fmt.Sprintf("lucy: a check's git socket refused %s: %s", cmp.Or(service, "a connection"), why))
			}}
	}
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
	retain := g != nil && (pe.session.limits.Active() || pe.routingCandidate)
	if retain {
		pe.note(fmt.Sprintf("lucy: the Pilot's retained checkout is %s in org %s's container; it stays there if the run ends with work lucy has not verified", pilotWork, l.Org))
	}
	shim := append(append([]string{}, orDefault(c.Shim, "lucy")...), "pilot-io", "--socket", path.Join(c.MountDir, name+".io"))
	if g != nil {
		shim = append(shim, "--checkout-root", cwd, "--checkout-dir", pilotWork)
		if retain {
			shim = append(shim, pilotio.RetainCheckoutFlag)
		}
	}
	// A lucy in the container older than this runner would drop the run's variables: it refuses
	// the flag instead.
	shim = append(shim, pilotio.RunEnvFlag)
	spec := sandbox.ProcessSpec{Argv: append(append(shim, "--"), argv...), Cwd: cwd, Env: penv, Placement: true, StopGrace: p.StopGrace}
	cp := &containerProc{c: c, lease: leaseOf(l), org: l.Org, run: l.Run, name: name, ln: ln, git: g, gw: gw, ctx: pe.ctx, stdin: stdin, stdinW: stdinW,
		done: make(chan struct{}), placed: func(container, capability string) {
			pe.note("lucy: the run's Pilot is placed in its org's container " + container)
			pe.mu.Lock()
			pe.capability = cmp.Or(capability, pe.capability)
			pe.mu.Unlock()
			pe.startSessionClock()
		}}
	cp.onGatewayRefuse = func(_, why string) { pe.note("lucy: the run's gateway socket refused a connection: " + why) }
	if g != nil {
		cp.onRefuse = func(service, why string) {
			pe.note(fmt.Sprintf("lucy: the run's git socket refused %s: %s", cmp.Or(service, "a connection"), why))
		}
	}
	if retain {
		cp.retained = pilotWork
		cp.kept = func() {
			pe.note(fmt.Sprintf("lucy: kept the Pilot's checkout %s in org %s's container; remove it there once its work is recovered", pilotWork, l.Org))
		}
		if l.Ship() {
			pe.sync = func() string { return g.take(pe) }
			pe.handoffCheckpoint = func() string { return cp.checkpoint(pe) }
		}
	}
	pe.proc = cp
	if _, err := c.Provider.StartProcess(pe.ctx, l.Org, name, spec); err != nil {
		cp.closeStdin()
		_ = ln.Close()
		return fail(fmt.Errorf("runner: the Pilot's process could not be started in org %s's container: %w", l.Org, err))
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
	c               *ContainerPlacement
	lease           placedRun
	placed          func(container, capability string) // told once the Pilot's placement is proven
	org, run, name  string
	ln              *pilotio.Listener
	git             *containerGit     // the run's git socket, when it has a checkout
	gw              *containerGateway // the run's gateway socket, when the runner has a gateway
	onRefuse        func(service, why string)
	onGatewayRefuse func(service, why string)
	kept            func() // told when the retained checkout stays in the container
	ctx             context.Context
	stdin, stdinW   *os.File // the harness's input: it writes to stdinW, the session relays stdin
	mu              sync.Mutex
	sess            *pilotio.Session
	killed          bool
	done            chan struct{} // closed when the session ended, or never held
	err             error         // why, when it did not end with a code
	code            int
	retained        string                 // the checkout the shim keeps unless told to remove it
	checkout        *pilotio.CheckoutState // what it held when the program exited, once the shim said
	removed         bool                   // the shim was told to remove it
}

// serve waits for the shim to prove its placement, then relays the harness's streams until the
// program exits.
func (cp *containerProc) serve(stdout io.Writer, pe *processExecution) {
	defer close(cp.done)
	ctx, cancel := context.WithTimeout(cp.ctx, cp.c.accept())
	sess, err := cp.ln.Accept(ctx, cp.verify)
	cancel()
	if err != nil {
		_ = cp.ln.Close()
		cp.err = fmt.Errorf("runner: the Pilot's process did not prove its placement in org %s's container: %w", cp.org, err)
		return
	}
	if cp.hold(sess) {
		if cp.git != nil {
			cp.relay(sess, stdout, pe) // the shim removes its checkout, then reports its exit
		}
		return
	}
	ns, err := sess.PeerMountNS()
	if err != nil {
		sess.Stop()
		_ = sess.Close()
		cp.err = fmt.Errorf("runner: the Pilot's mount namespace could not be read: %w", err)
		return
	}
	// Only now, with the placement proven, are the run's git and gateway served, and only to the
	// shim's own namespace, the org's container: not to other host processes that connect by
	// accident or naively (internal/peerns says what the check does not stop).
	if cp.git != nil {
		cp.git.serve(cp.ctx, peerChecked(cp.git.ln, ns, cp.onRefuse), cp.c.Lucy, cp.onRefuse)
	}
	if cp.gw != nil {
		cp.gw.serve(peerChecked(cp.gw.ln, ns, cp.onGatewayRefuse))
	}
	go func() {
		_, _ = io.Copy(sess.Stdin(), cp.stdin)
		_ = sess.Stdin().Close()
	}()
	cp.relay(sess, stdout, pe)
}

// hold stores the session Accept returned, so kill reaches it, and reports whether the run was
// killed before then; such a run has its session stopped at once.
func (cp *containerProc) hold(sess *pilotio.Session) bool {
	cp.mu.Lock()
	cp.sess = sess
	killed := cp.killed
	cp.mu.Unlock()
	if killed {
		_ = cp.stop(sess)
	}
	return killed
}

// checkoutStopWait bounds how long a stopped Pilot with a checkout has for its program to exit.
// Its shim removes the checkout after that and reports its exit only then; the session's exit idle
// bound takes over once the program's leader has exited.
var checkoutStopWait = 30 * time.Second

// stop asks the shim to stop the program. A run without a checkout has its session closed at
// once. A shim with one is left connected, so it can remove the checkout and report its exit,
// unless the program has not exited within checkoutStopWait.
func (cp *containerProc) stop(sess *pilotio.Session) error {
	sess.Stop()
	if cp.git == nil {
		return sess.Close()
	}
	go func() {
		t := time.NewTimer(checkoutStopWait)
		defer t.Stop()
		select {
		case <-sess.LeaderExited():
		case <-cp.done:
		case <-t.C:
			_ = sess.Close()
		}
	}()
	return nil
}

// relay copies the session's output until the shim reports the program's exit, and keeps it.
func (cp *containerProc) relay(sess *pilotio.Session, stdout io.Writer, pe *processExecution) {
	var copies sync.WaitGroup
	copies.Go(func() {
		_, _ = io.Copy(stdout, sess.Stdout())
		if st, ok := sess.Checkout(); ok {
			cp.settleCheckout(sess, st, pe)
		}
	})
	copies.Go(func() { _, _ = io.Copy(pe, sess.Stderr()) })
	copies.Wait()
	cp.code, cp.err = sess.Wait()
}

// settleCheckout tells the shim, whose program has exited and whose output is all taken, whether
// the run's work is safe without the checkout it retains.
func (cp *containerProc) settleCheckout(sess *pilotio.Session, st pilotio.CheckoutState, pe *processExecution) {
	pe.proto.flush()
	cp.checkout = &st
	pe.verifyHandoff()
	pe.verifyRoutingRetry()
	pe.mu.Lock()
	pe.stopSessionClock()
	res := pe.outcome(nil)
	pe.mu.Unlock()
	remove := st.Err == "" && (res.Outcome == OutcomeDone || res.RoutingRetry || res.Outcome != OutcomeNeedsOwner && cp.unverified() == "")
	cp.removed = sess.SettleCheckout(remove) == nil && remove
}

// checkpoint takes what the Pilot last pushed and says why it is not all of the Pilot's work, or "".
func (cp *containerProc) checkpoint(pe *processExecution) string {
	if cp.checkout != nil && cp.checkout.Err == "" {
		if why := cp.git.take(pe); why != "" {
			return why
		}
	}
	return cp.unverified()
}

// unverified says why the checkout holds work that lucy has not taken, or "".
func (cp *containerProc) unverified() string {
	switch {
	case cp.checkout == nil:
		return "the state of the Pilot's checkout was not reported"
	case cp.checkout.Err != "":
		return "the state of the Pilot's checkout could not be established: " + cp.checkout.Err
	case !cp.checkout.Clean:
		return "the Pilot's checkout holds work that is not committed"
	case cp.checkout.Head != cmp.Or(cp.git.taken, cp.git.base):
		return "the Pilot's last commit was not sent to its Git socket"
	}
	return ""
}

// verify checks the shim's placement token: signed by the provider, for this org's container as it
// runs now, and for this run's process.
func (cp *containerProc) verify(token string) error {
	return cp.c.verifier(cp.ctx, cp.lease, cp.name, cp.placed)(token)
}

func (cp *containerProc) wait(log *slog.Logger, _ string) error {
	<-cp.done
	if cp.retained != "" && cp.sess != nil && !cp.removed {
		cp.kept()
	}
	cp.closeStdin()
	if cp.git != nil {
		cp.git.close() // before the scratch directory, which holds its repositories, is removed
	}
	if cp.gw != nil {
		cp.gw.close()
	}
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
	return cp.stop(sess)
}

// checkoutNote is lucy's word to a Pilot whose checkout is in its org's container: where it is, and
// that its work reaches lucy only by its push to the run's git socket.
const checkoutNote = `

This run's checkout is %s, in your org's container, cloned from lucy's git socket: its origin is
that socket, which serves the run's base and takes a push to the run's branch, %s, and nothing
else. Commit your work and run git push origin HEAD before you end each turn. lucy checks,
reviews and pushes only the commit you pushed there, through its push gate.`

// containerGit is a container run's git socket on the host: its repositories, made from the run's
// work tree at the base, and the socket in the runs directory.
type containerGit struct {
	repos            gitsock.Repos
	ln               net.Listener // a unix listener from net.Listen: closing it removes its socket file
	work, base       string       // the run's work tree on the host, and the base commit it starts at
	env              []string
	maxBlob, maxTree int64
	cancel           context.CancelFunc
	done             chan struct{} // closed when Serve returned; nil when it never started
	taken            string        // the Pilot's commit last taken into the work tree
}

// prepareGit makes the run's repositories in its scratch directory, from its work tree's HEAD (the
// run's base, as the worktree pool prepared it on the run's branch), and listens on its socket.
func (c *ContainerPlacement) prepareGit(pe *processExecution, l Lease, work string, env []string, name string) (*containerGit, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	base, err := runGit(ctx, work, env, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("runner: the run's work tree has no base commit: %w", err)
	}
	repos, err := gitsock.Prepare(ctx, filepath.Join(pe.dir, "git"), work, base, l.Branch)
	if err != nil {
		return nil, err
	}
	if l.Refresh != "" {
		// A refresh run merges the base: its commit is served beside the run's branch.
		onto, err := runGit(ctx, work, env, "rev-parse", "--verify", worktree.BaseRef(l.Branch)+"^{commit}")
		if err != nil {
			return nil, fmt.Errorf("runner: a refresh run's work tree names no base commit: %w", err)
		}
		if err := repos.ExportAlso(ctx, work, onto, refreshBaseBranch); err != nil {
			return nil, err
		}
	}
	sock := filepath.Join(c.RunsDir, name+".git")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	g := &containerGit{repos: repos, ln: ln, work: work, base: base, env: slices.Clone(env),
		maxBlob: c.maxBlob, maxTree: c.maxTree}
	if g.maxBlob == 0 {
		g.maxBlob = gitsock.MaxBlob
	}
	if g.maxTree == 0 {
		g.maxTree = gitsock.MaxTree
	}
	return g, nil
}

// refreshBaseBranch names, in a refresh run's export, the base commit the run merges.
const refreshBaseBranch = "lucy/base"

// serve serves the run's git until close.
func (g *containerGit) serve(ctx context.Context, ln net.Listener, lucy string, onRefuse func(service, why string)) {
	ctx, g.cancel = context.WithCancel(ctx)
	g.done = make(chan struct{})
	go func() {
		defer close(g.done)
		_ = gitsock.Serve(ctx, ln, g.repos, gitsock.Options{OnRefuse: onRefuse, Lucy: lucy})
	}()
}

// peerChecked admits to ln only peers in mount namespace ns, telling onRefuse of the others.
func peerChecked(ln net.Listener, ns string, onRefuse func(service, why string)) net.Listener {
	return &peerns.Listener{Listener: ln, NS: ns, OnRefuse: func(err error) {
		if onRefuse != nil {
			onRefuse("", err.Error())
		}
	}}
}

// close ends the socket, which removes its file, and waits for every git it served.
func (g *containerGit) close() {
	if g.cancel != nil {
		g.cancel()
	}
	_ = g.ln.Close()
	if g.done != nil {
		<-g.done
	}
}

// take brings the commit the Pilot last pushed to the run's branch on its git socket into the run's
// work tree on the host, so lucy check, review and the push gate see it: only a commit on the
// run's base whose files since the base are within MaxBlob and MaxTree, checked before anything of
// it is fetched. It returns why the work stops for the owner, or "" when it goes on; a Pilot that pushed
// nothing leaves the work tree at the base.
func (g *containerGit) take(pe *processExecution) string {
	pushed, err := g.repos.Pushed(pe.ctx)
	switch {
	case err != nil:
		return "the Pilot's push could not be read from the run's git socket: " + err.Error()
	case pushed == "":
		pe.note("lucy: the Pilot pushed nothing to the run's git socket; the work tree stays at the run's base")
		return ""
	case pushed == g.taken:
		return ""
	}
	if err := gitsock.CheckSizes(pe.ctx, g.repos.Quarantine, g.base, pushed, g.maxBlob, g.maxTree); err != nil {
		return "the Pilot's commit was refused: " + err.Error()
	}
	if _, err := runGit(pe.ctx, g.repos.Quarantine, g.env, "merge-base", "--is-ancestor", g.base, pushed); err != nil {
		return "the Pilot's commit " + pushed + " is not on the run's base"
	}
	// Fetched by its id, so a later push cannot slip in; every object checked again.
	if _, err := runGit(pe.ctx, g.work, g.env, "-c", "fetch.fsckObjects=true", "fetch", "--quiet", "--no-tags", "--", g.repos.Quarantine, pushed); err != nil {
		return "the Pilot's commit could not be taken into the run's work tree: " + err.Error()
	}
	if _, err := runGit(pe.ctx, g.work, g.env, "reset", "--quiet", "--keep", pushed); err != nil {
		return "the Pilot's commit could not be checked out in the run's work tree: " + err.Error()
	}
	g.taken = pushed
	pe.note("lucy: took the Pilot's commit " + pushed + " from the run's git socket into its work tree")
	return ""
}

// leaseOf is the lease a run's processes in the container belong to.
func leaseOf(l Lease) placedRun {
	return placedRun{runner: l.Runner, run: l.Run, org: l.Org, fence: l.Fence}
}
