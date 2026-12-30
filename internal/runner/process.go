package runner

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/skills"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// ProcessExecutor runs one program per leased run, directly on this machine. With a Harness it
// drives an agent harness over the harness's structured protocol (LUCY-RUN-002); without one it
// runs a plain program and streams its output. Root is bound to the lease's org on first use and
// refused to any other (ClaimRoot). Each run gets a fresh scratch directory under Root as its
// working directory and TMPDIR, as HOME the org's synthetic home, home/ in Root, 0700, kept across
// the org's runs and never the user's (LUCY-RUN-006), and an environment of only PATH, HOME,
// TMPDIR and the run's LUCY_RUN_* variables, so nothing else in the runner's environment, such as
// a token, reaches the work. Every line the program writes to stdout or stderr is streamed as an output event; a line "lucy:pr=<n>" is never trusted:
// it is ignored and noted, since a run's work reaches the Tower only through lucy's push gate. Exit status 0 is done; any other is failed.
//
// When the program has exited, its scratch directory is deleted, but only after the path guard
// has resolved it to a path strictly inside Root: never "/", the home directory or anything
// outside Root.
type ProcessExecutor struct {
	Root    string   // absolute; one scratch directory per run is made inside it; created 0700
	Command []string // the program and its arguments; required
	Home    string   // the user's home directory, which no delete may touch and no run gets; os.UserHomeDir when empty
	Path    string   // the work's PATH; the runner's own when empty
	Log     *slog.Logger
	// StopGrace is how long a stopped program's output may stay open after it is killed;
	// 2 s when zero.
	StopGrace time.Duration
	// RecorderDir, when set, keeps each run's flight recorder there (LUCY-OPS-004): every line the
	// program writes, redacted, in <org>/<run>.jsonl, 0600, at most RecorderMax bytes, kept
	// RecorderKeep. A recording that cannot be opened is logged; the run goes on without one.
	RecorderDir string
	// Harness, when set, is the structured protocol the program speaks. Command is then the
	// harness program; the adapter's arguments follow Command's own and its variables join the
	// environment. Before each run the program must report the adapter's pinned version, or the
	// run fails without starting (LUCY-RUN-003). Its standard output is decoded as the protocol,
	// not streamed as lines; its standard error is streamed as output. The session's end is what
	// the protocol reports, not the exit status, and the work takes the owner's answers, relayed
	// by the Tower, on its input (LUCY-RUN-013).
	Harness harness.Adapter
	// Permitter, with a Harness, decides the session's prompted file tools through the policy
	// engine; without one every prompted tool is refused. A path outside the run's directory is
	// refused before the engine is asked.
	Permitter Permitter
	// GatewayDir, when set, is the directory holding each org's credential gateway socket,
	// <org>.sock (lucy gateway's default). A run whose lease carries a capability token then gets
	// its own gateway socket in its scratch directory, named in LUCY_RUN_GATEWAY, through which
	// the runner forwards to its org's gateway with the token added; the token itself never
	// reaches the work (LUCY-CRED-003, LUCY-CRED-005).
	GatewayDir string
	// Checks, with a Harness, runs lucy check in the run's work tree when a Pilot's turn ends well,
	// and gives the failures back to the same warm session, at most MaxFixRounds times, before the
	// run ends for the owner (NeedChecks, LUCY-VAL-002). Nil runs no checks.
	Checks Checks
	// Pusher, with a Harness, is the push gate: when the checks pass (or the Runway has none), the
	// runner asks it to clear pushing the run's commit, pushes only a cleared commit to the run's
	// own branch as a fast-forward, and otherwise ends the run for the owner (NeedPush,
	// LUCY-VAL-005). The Pilot never pushes. Nil pushes nothing.
	Pusher Pusher
	// Prover proves a validation run's head with no push (D15). A validation run needs it, its
	// worktree and Checks: it runs no program, only lucy check, the review and the proof.
	Prover Prover
	// Container, when set, places each run's Pilot in its org's container rather than on the host
	// (D16): the runner stays here and drives it through berth and the run's I/O socket.
	Container *ContainerPlacement
	// Reviewer, with a Pusher, asks the daemon to review the run's commit once its checks pass, and
	// gives a review's blockers back to the same warm session within the same fix rounds, before the
	// push gate is asked (LUCY-VAL-003). Nil asks for no review: the push gate then holds the work.
	Reviewer Reviewer
	// ReviewWait bounds how long the runner waits for a review to finish; 20 minutes when zero.
	ReviewWait time.Duration
	// CheckBackoff times the retries of a lucy check step that could not run (converge's Backoff
	// rule, as for the Pilot's start retries); zero values take converge's defaults. After
	// MaxCheckAttempts tries the run ends for the owner (NeedChecksUnavailable).
	CheckBackoff converge.Options

	prepare func(dir string) error // tests: seeds a run's directory before the harness reads it
}

// Bounds on what one process run buffers between polls.
const (
	maxBufferedLines = 4096
	maxLineBytes     = 64 << 10 // a longer line is cut into pieces of this size
	maxProtocolLine  = 4 << 20  // a longer protocol message is dropped whole
	versionTimeout   = 10 * time.Second
)

// prDirective starts the line a program writes to report a pull request: never trusted.
const prDirective = harness.PRDirective

// Start implements Executor. A run whose lease names a worktree works in it: the program's working
// directory, the directory its prompted file tools are allowed in and the one its harness reads
// repository instructions from (LUCY-RUN-007); its TMPDIR stays its scratch directory. A run whose
// worktree could not be leased fails without starting.
func (p *ProcessExecutor) Start(ctx context.Context, l Lease) (Execution, error) {
	if (len(p.Command) == 0 || p.Command[0] == "") && !l.Validation() && !l.ReviewOnly() {
		return nil, errors.New("runner: the process executor has no command")
	}
	selection := l.Policy.Routing.Setting
	if l.Policy.Routing.Reason != "" {
		selector, ok := p.Harness.(harness.Selector)
		if !ok || p.Harness.Name() != selection.Harness || p.Harness.Pinned() != selection.Version {
			return nil, fmt.Errorf("runner: this executor does not support the Runway's %s %s harness", selection.Harness, selection.Version)
		}
		if err := selector.ValidateSelection(selection); err != nil {
			return nil, fmt.Errorf("runner: unsupported Pilot setting: %w", err)
		}
		command := p.Command
		if p.Container != nil {
			command = orDefault(p.Container.Command, "claude")
		}
		for _, arg := range command[1:] {
			switch name, _, _ := strings.Cut(arg, "="); name {
			case "--model", "--effort", "--fallback-model":
				return nil, fmt.Errorf("runner: remove %s from the harness command to use Runway routing", name)
			}
		}
	}
	if l.WorktreeError != "" {
		return nil, fmt.Errorf("runner: the run's worktree could not be leased: %s", l.WorktreeError)
	}
	if !filepath.IsAbs(p.Root) || filepath.Clean(p.Root) != p.Root {
		return nil, fmt.Errorf("runner: the process executor's root %q is not absolute and clean", p.Root)
	}
	home := p.Home
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(p.Root, 0o700); err != nil {
		return nil, err
	}
	guard, err := pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: p.Root})
	if err != nil {
		return nil, err
	}
	// Make the scratch directory under the guard's symlink-resolved root (on macOS /var is a
	// symlink to /private/var), so the path the program sees as its cwd and TMPDIR and the path
	// the guard checks before the delete are the same spelling.
	root := guard.Roots()[0].Path
	if err := ClaimRoot(root, l.Org); err != nil {
		return nil, err
	}
	orgHome, err := prepareOrgHome(root)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(root, "run-")
	if err != nil {
		return nil, err
	}
	path := p.Path
	if path == "" {
		path = os.Getenv("PATH")
	}
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	pe := &processExecution{guard: guard, dir: dir, log: log, checkLevel: l.Policy.CheckLevel, routingCandidate: l.Policy.Routing.Candidate}
	if l.Policy.Session.Active() && !l.Validation() && !l.ReviewOnly() {
		if p.Harness == nil {
			return nil, errors.Join(errors.New("runner: a bounded Pilot session needs a harness"), removeScratch(guard, dir))
		}
		pe.session.limits = l.Policy.Session
	}
	if p.GatewayDir != "" {
		pe.pushGateway = filepath.Join(p.GatewayDir, l.Org+".sock")
	}
	work := dir
	if l.Worktree != "" {
		if work, err = checkWorktree(l.Worktree); err != nil {
			pe.cleanup()
			return nil, err
		}
	}
	if l.Fixture && !l.Research() && !l.Validation() {
		initCtx, cancel := context.WithTimeout(ctx, versionTimeout)
		pe.fixture, err = newFixtureGit(initCtx, dir, work, l.Branch)
		cancel()
		if err != nil {
			pe.cleanup()
			return nil, err
		}
	}
	if p.prepare != nil {
		if err := p.prepare(work); err != nil {
			pe.cleanup()
			return nil, err
		}
	}
	env := []string{
		"PATH=" + path,
		"HOME=" + orgHome,
		"TMPDIR=" + dir,
		"LUCY_RUN=" + l.Run,
		"LUCY_RUN_ORG=" + l.Org,
		"LUCY_RUN_PROJECT=" + l.Project,
		"LUCY_RUN_FLIGHT=" + l.Flight,
		"LUCY_RUN_GENERATION=" + strconv.Itoa(l.Generation),
		"LUCY_RUN_GOAL=" + l.Goal,
		"LUCY_RUN_BASE=" + l.Base,
	}
	if l.Validation() {
		return p.startValidation(ctx, pe, l, work, env)
	}
	if l.ReviewOnly() {
		return p.startReviewOnly(ctx, pe, l, work, env)
	}
	goal := l.Goal
	if l.Generation > 1 {
		// A later run of the flight: its slot may hold the work an earlier Pilot left, and the Pilot
		// is told so, and what the owner has answered since.
		gctx, cancel := context.WithTimeout(ctx, versionTimeout)
		resumed := resumedAt(gctx, work, env, l.Branch)
		cancel()
		goal = pilotGoal(l, resumed)
		if l.Refresh != "" {
			gctx, cancel := context.WithTimeout(ctx, versionTimeout)
			base, err := runGit(gctx, work, env, "rev-parse", "--verify", worktree.BaseRef(l.Branch)+"^{commit}")
			cancel()
			if err != nil {
				pe.cleanup()
				return nil, fmt.Errorf("runner: a refresh run's worktree names no base commit: %w", err)
			}
			goal += refreshNote(l, base)
		}
		if resumed != "" {
			pe.lines = append(pe.lines, Event{Kind: KindOutput, Text: "lucy: this run continues an earlier run's work: its checkout starts at " + resumed})
		}
	}
	if p.Container != nil {
		return p.startContainer(ctx, pe, l, goal, work, env, home, log)
	}
	if p.GatewayDir != "" && l.Capability != "" {
		upstream := filepath.Join(p.GatewayDir, l.Org+".sock")
		if pe.gw, err = startRunGateway(dir, upstream, l.Capability, log); err != nil {
			pe.cleanup()
			return nil, err
		}
		env = append(env, "LUCY_RUN_GATEWAY="+pe.gw.socket)
	}
	args := slices.Clip(p.Command[1:])
	session := harness.Session{Goal: goal, Selection: selection}
	pe.bound(&session, l.Branch)
	if p.Permitter != nil {
		var protected []string
		if p.Harness != nil {
			protected = p.Harness.Protected()
		}
		if l.Fixture {
			protected = append(slices.Clip(protected), ".git")
		}
		session.Permit = permitFor(work, protected, l, p.Permitter, log)
		if pe.fixture != nil {
			session.MediateCommand = func(command string) (bool, string) {
				return pe.fixture.mediate(pe.ctx, l, p.Permitter, log, protected, command)
			}
		}
	}
	if conv, ok := p.Harness.(harness.Converger); ok {
		// Re-assert the harness's account state in the org's home before every spawn, through a
		// Root on that home, so nothing lands outside it (LUCY-RUN-008). A failed converge refuses
		// the spawn.
		changed, err := convergeHome(conv, orgHome, work)
		if err != nil {
			pe.cleanup()
			return nil, err
		}
		if host, ok := p.Harness.(harness.SkillHost); ok {
			// lucy's bundled skills, and only they, re-linked and verified before every spawn
			// (LUCY-RUN-009); a mismatch refuses the spawn.
			installed, err := installSkills(guard, orgHome, host.SkillsDir())
			if err != nil {
				pe.cleanup()
				return nil, err
			}
			changed = append(changed, installed...)
		}
		if need := harnessNeeds(p.Harness, orgHome); need != "" {
			// The harness cannot run on its own (no login in the org's home): hold the run for the
			// owner rather than start a session that would wait on a prompt for ever (LUCY-RUN-008).
			pe.cleanup()
			log.Warn("the harness needs the owner first: the run is held, not started", "run", l.Run, "need", need)
			return needsOwner{need}, nil
		}
		if len(changed) > 0 {
			log.Info("harness account state re-asserted in the org's home", "run", l.Run, "changed", changed)
			pe.lines = append(pe.lines, Event{Kind: KindOutput, Text: "lucy: the harness's account state was re-asserted in the org's home: " + strings.Join(changed, ", ")})
		}
	}
	if p.Harness != nil {
		env = append(env, p.Harness.Env()...)
		if err := checkHarness(p.Harness, p.Command, work, env); err != nil {
			pe.cleanup()
			return nil, err
		}
		// The repository's instructions come from the run's checkout; a run with none (its project
		// names no repository) has an empty scratch directory, and nothing is injected. The lease
		// names the Pilot's role: a research run's Pilot is a researcher (LUCY-SPEC-015).
		if session.Role, err = skills.Instructions(string(l.Role())); err != nil {
			pe.cleanup()
			return nil, err
		}
		session.Role += sessionRole(l)
		if session.MediateCommand != nil {
			session.Role += "\nThis Flight delivers to a local fixture. Use separate Bash requests for " +
				"git add -- <one relative file> and git commit -m '<message>'. The runner carries them out " +
				"and reports the result in the tool response. After committing, end your turn so lucy " +
				"can run checks, request review and deliver the branch through its push gate.\n"
		}
		if session.Instructions, err = harness.Instructions(work); err != nil {
			pe.cleanup()
			return nil, err
		}
		args = append(args, p.Harness.Args(session)...)
	}
	cmd := exec.Command(p.Command[0], args...) // #nosec G204 -- the runner's own configured program, never text from a task
	cmd.Dir = work
	cmd.Env = env
	pe.research = l.Research()
	if p.Harness != nil && (p.Checks != nil || p.Pusher != nil) && !pe.research {
		// A research run is never checked, reviewed or pushed: it reports, and its push is
		// refused by the policy engine besides (push.delivery).
		pe.checks, pe.backoff, pe.org, pe.project, pe.work, pe.env = p.Checks, p.CheckBackoff, l.Org, l.Project, work, slices.Clone(env)
		pe.pusher, pe.runner, pe.run, pe.fence = p.Pusher, l.Runner, l.Run, l.Fence
		pe.reviewer, pe.reviewWait = p.Reviewer, p.ReviewWait // checks are recorded under the lease
		pe.leased = l.Worktree != ""
	}
	pe.ctx, pe.cancel = context.WithCancel(context.Background())
	cmd.Stdout = pe
	cmd.Stderr = pe
	if p.Harness != nil {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			pe.cleanup()
			return nil, err
		}
		if pe.conn, err = p.Harness.Open(stdin, session); err != nil {
			_ = stdin.Close()
			pe.cleanup()
			return nil, err
		}
		pe.proto = &protocolLines{pe: pe}
		cmd.Stdout = pe.proto
	}
	if (pe.session.limits.Active() || pe.routingCandidate) && l.Worktree != "" && l.Ship() {
		pe.handoffCheckpoint = func() string {
			ctx, cancel := context.WithTimeout(pe.ctx, versionTimeout)
			defer cancel()
			dirty, err := runGit(ctx, work, env, "-c", "core.fsmonitor=false", "status", "--porcelain=v1", "--untracked-files=normal")
			if err != nil {
				return "the worktree's state could not be read: " + err.Error()
			}
			if dirty != "" {
				return "the worktree holds work that is not committed"
			}
			if at, err := runGit(ctx, work, env, "symbolic-ref", "HEAD"); err != nil || at != "refs/heads/"+l.Branch {
				return "the worktree is not on the run's branch"
			}
			return ""
		}
	}
	if p.RecorderDir != "" {
		rec, err := newRecorder(p.RecorderDir, home, l.Org, l.Run, time.Now, log)
		switch {
		case err != nil:
			log.Warn("runner: the run's flight recorder is off", "run", l.Run, "err", err)
		case pe.proto != nil:
			pe.rec, pe.recStream, pe.recOut = rec, "err", rec.writer("out")
			cmd.Stdout = io.MultiWriter(pe.proto, pe.recOut)
		default:
			// a plain program's stdout and stderr stay one pipe, so they are recorded as one stream
			pe.rec, pe.recStream = rec, "out"
		}
	}
	ownProcessGroup(cmd)
	cmd.WaitDelay = p.StopGrace
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = 2 * time.Second
	}
	pe.proc = hostProc{cmd} // before Start: the protocol's reader may stop the program as soon as it runs
	if err := cmd.Start(); err != nil {
		pe.cleanup()
		return nil, err
	}
	pe.startSessionClock()
	go pe.wait()
	return pe, nil
}

type processExecution struct {
	routingCandidate bool
	qualityFailures  int
	routingFailure   bool
	routingRetry     bool
	routingChecked   bool

	handoffCheckpoint func() string
	session           sessionMeter
	checkLevel        string
	handoffIssue      string
	handoffChecked    bool
	guard             *pathguard.Guard
	dir               string
	log               *slog.Logger
	fixture           *fixtureGit
	proc              pilotProc       // the Pilot's program: on the host, or in its org's container (D16)
	gw                *runGateway     // the run's gateway socket, when it has one
	conn              harness.Conn    // with a harness: the session's protocol
	proto             *protocolLines  // with a harness: its standard output, split into messages
	rec               *flightRecorder // the run's flight recorder, when it has one

	recStream string       // the stream pe's own lines are recorded as
	recOut    *recordLines // with a harness and a recorder: its standard output, recorded

	mu      sync.Mutex
	partial []byte
	lines   []Event
	dropped int
	leased  bool          // the lease named a worktree: the work tree must stay a top-level checkout of it
	exit    *harness.Exit // with a harness: the session's latest turn end, as the protocol reported it
	need    string        // the session ended needing the owner: NeedChecks or NeedChecksUnavailable

	// For lucy check after a Pilot's turn (Checks).
	checks       Checks
	backoff      converge.Options
	ctx          context.Context // ends when the run is stopped
	cancel       context.CancelFunc
	org, project string
	work         string
	env          []string
	rounds       int
	needReason   string
	pusher       Pusher
	pushGateway  string // host socket for a cleared Git push, separate from the Pilot proxy
	reviewer     Reviewer
	reviewWait   time.Duration
	runner, run  string
	fence        int64
	pushedCommit string            // what the run pushed, as the push gate cleared it
	research     bool              // a research run: it reports, and is never checked, reviewed or pushed
	contained    bool              // the run's code is a Pilot's in a container, or a bot's: no check stage of it runs on the host
	stages       check.StageRunner // where a contained run's check stages run: its org's container
	capability   string            // a container run's capability for its org's gateway, from its Pilot's placement and the heartbeats since
	sync         func() string     // a container run: takes the Pilot's pushed commit into work, or says why not
	pushedBranch string
	asked        bool           // the last event buffered was the open question
	refusals     refusalBreaker // the session's refused tool calls: past RefusalLimit the session ends (NeedRefused)
	stopped      bool
	result       *Result
}

// checkHarness runs the harness program for its version and refuses any but the pinned one.
func checkHarness(a harness.Adapter, command []string, dir string, env []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], append(slices.Clip(command[1:]), a.VersionArgs()...)...) // #nosec G204 -- as in Start
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("runner: %s did not report its version: %w", a.Name(), err)
	}
	_, err = a.CheckVersion(out)
	return err
}

// protocolLines splits a harness's standard output into protocol messages, one per line. It is
// written from one goroutine, and flushed once the program has exited. A write may run lucy check
// after a turn, so it can outlast the program: the flush waits for it, and nothing is taken after.
type protocolLines struct {
	pe       *processExecution
	mu       sync.Mutex // held for each write and the flush
	partial  []byte
	skipping bool // the rest of an overlong message is being dropped
	flushed  bool
}

func (w *protocolLines) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(b)
	if w.flushed {
		return n, nil
	}
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if !w.skipping {
				w.partial = append(w.partial, b...)
				if len(w.partial) > maxProtocolLine {
					w.partial, w.skipping = w.partial[:0], true
					w.pe.message(nil, fmt.Sprintf("lucy: dropped a harness message over %d MiB", maxProtocolLine>>20))
				}
			}
			return n, nil
		}
		if !w.skipping {
			w.partial = append(w.partial, b[:i]...)
			w.pe.harnessLine(w.partial)
		}
		w.partial, w.skipping = w.partial[:0], false
		b = b[i+1:]
	}
	return n, nil
}

func (w *protocolLines) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 && !w.skipping {
		w.pe.harnessLine(w.partial)
	}
	w.partial, w.flushed = nil, true
}

// harnessLine decodes one protocol message. Decoding may answer the harness on its input, so it
// runs without the lock. A session the protocol ends as failed, such as one that reports a
// version other than the pin, is killed with everything it started, so it carries out nothing
// more of the goal.
func (pe *processExecution) harnessLine(b []byte) {
	defer pe.lucyWorks()()
	evs, exit := pe.conn.Decode(b)
	pe.observeSession(evs, exit)
	if exit != nil && exit.OK {
		pe.mu.Lock()
		pe.breakRefusals(evs, false) // the turn ended: nothing more is spent, so only the count is kept
		for _, e := range evs {
			kind := EventKind(e.Kind)
			if !kind.Valid() {
				kind = KindActivity
			}
			pe.push(harnessEvent(kind, e))
		}
		pe.mu.Unlock()
		pe.afterTurn(exit) // lucy check, then the session ends or goes on
		return
	}
	pe.message(exit, "")
	if exit != nil && !exit.OK {
		if err := pe.proc.kill(); err != nil {
			pe.log.Warn("runner could not kill a failed harness session", "dir", pe.dir, "err", err)
		}
	}
	pe.mu.Lock()
	for _, e := range evs {
		kind := EventKind(e.Kind)
		if !kind.Valid() {
			kind = KindActivity
		}
		pe.push(harnessEvent(kind, e))
	}
	broken := exit == nil && pe.breakRefusals(evs, true) != ""
	pe.mu.Unlock()
	if broken { // the Pilot's tool calls keep being refused: it can only spend tokens
		if err := pe.proc.kill(); err != nil {
			pe.log.Warn("runner could not kill a session its refusal breaker ended", "dir", pe.dir, "err", err)
		}
	}
}

// message records a turn's end, and a note from lucy itself as an activity event. A session has a
// turn per fix round: the latest end is the session's, and a failed end is final. A pull request
// the turn reports is never trusted: it is ignored and noted.
func (pe *processExecution) message(exit *harness.Exit, note string) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	if exit != nil && exit.PR != 0 {
		pe.ignoredPR(strconv.Itoa(exit.PR))
	}
	if exit != nil && (pe.exit == nil || pe.exit.OK) {
		latest := *exit
		latest.PR = 0
		pe.exit = &latest
	}
	if note != "" {
		pe.push(Event{Kind: KindActivity, Text: note})
		pe.keepAsking()
	}
}

// push buffers one event; pe.mu is held.
func (pe *processExecution) push(e Event) {
	if len(pe.lines) >= maxBufferedLines {
		pe.dropped++
		return
	}
	pe.lines = append(pe.lines, e)
	pe.asked = e.Kind == KindAsking
}

// keepAsking buffers the session's open question again after events of lucy's own or the
// harness's standard error, so the last event streamed stays the question; pe.mu is held.
func (pe *processExecution) keepAsking() {
	if pe.conn == nil || pe.asked {
		return
	}
	if q, ok := pe.conn.Asking(); ok {
		pe.push(harnessEvent(KindAsking, q))
	}
}

// harnessEvent is one of the harness's events as kind, capped.
func harnessEvent(kind EventKind, e harness.Event) Event {
	out := Event{Kind: kind, Text: capText(e.Text), Question: e.Question, Hook: e.Hook}
	if kind == KindUsage {
		clamp := func(n int64) int64 { return max(0, min(n, MaxTokens)) }
		out.Tokens = Tokens{Input: clamp(e.Tokens.Input), Output: clamp(e.Tokens.Output), CacheRead: clamp(e.Tokens.CacheRead), CacheWrite: clamp(e.Tokens.CacheWrite)}
	}
	return out
}

// Answer implements Answerer: it gives the harness the owner's answer to its question.
func (pe *processExecution) Answer(text string) error {
	if pe.conn == nil {
		return ErrNoInput
	}
	err := pe.conn.Answer(text)
	pe.mu.Lock()
	defer pe.mu.Unlock()
	pe.runClock() // the Pilot works again
	return err
}

// Write implements io.Writer for the program's stdout and stderr.
func (pe *processExecution) Write(b []byte) (int, error) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	defer pe.keepAsking()
	pe.partial = append(pe.partial, b...)
	for {
		i := bytes.IndexByte(pe.partial, '\n')
		if i < 0 {
			if len(pe.partial) >= maxLineBytes {
				pe.line(string(pe.partial[:maxLineBytes]))
				pe.partial = pe.partial[maxLineBytes:]
				continue
			}
			return len(b), nil
		}
		pe.line(string(pe.partial[:i]))
		pe.partial = pe.partial[i+1:]
	}
}

// line takes one line of output; pe.mu is held.
func (pe *processExecution) line(s string) {
	s = strings.TrimSuffix(s, "\r")
	if pe.rec != nil {
		pe.rec.record(pe.recStream, s)
	}
	if v, ok := strings.CutPrefix(s, prDirective); ok {
		pe.ignoredPR(v)
		return
	}
	pe.push(Event{Kind: KindOutput, Text: capText(s)})
}

// ignoredPR notes a pull request the work reported, which lucy never trusts; pe.mu is held.
func (pe *processExecution) ignoredPR(number string) {
	pe.push(Event{Kind: KindActivity, Text: capText("lucy: ignored a pull request the work reported (untrusted text: " +
		strconv.Quote(strings.TrimSpace(number)) + "); only lucy's push gate delivers a run's work")})
}

func (pe *processExecution) wait() {
	err := pe.proc.wait(pe.log, pe.dir)
	if pe.proto != nil {
		pe.proto.flush()
	}
	if pe.recOut != nil {
		pe.recOut.flush()
	}
	pe.verifyHandoff()
	pe.verifyRoutingRetry()
	pe.mu.Lock()
	if len(pe.partial) > 0 {
		pe.line(string(pe.partial))
		pe.partial = nil
	}
	pe.stopSessionClock()
	res := pe.outcome(err)
	pe.mu.Unlock()
	pe.cleanup()
	pe.mu.Lock()
	pe.result = res
	pe.mu.Unlock()
}

// outcome is how the run ended, its program having exited with err; pe.mu is held.
func (pe *processExecution) outcome(err error) *Result {
	switch {
	case pe.stopped:
		res := &Result{Outcome: OutcomeStopped, Reason: "stopped"}
		if pe.handedOff() {
			res.Handoff = pe.session.handoff
		}
		return res
	case pe.need != "":
		res := &Result{Outcome: OutcomeNeedsOwner, Need: pe.need, Reason: capText(pe.needReason), RoutingRetry: pe.routingRetry}
		if pe.exit != nil {
			res.CostMicros = pe.exit.CostMicros
		}
		return res
	case pe.handedOff():
		return pe.sessionHandoffResult()
	case pe.conn != nil && pe.exit != nil && pe.exit.OK && pe.research:
		return &Result{Outcome: OutcomeDone, Report: capBytes(pe.exit.Report, tower.MaxReportBytes), CostMicros: pe.exit.CostMicros}
	case pe.conn != nil && pe.exit != nil && pe.exit.OK && pe.pushedCommit != "":
		return &Result{Outcome: OutcomeDone, Commit: pe.pushedCommit, Branch: pe.pushedBranch, CostMicros: pe.exit.CostMicros}
	case pe.conn != nil && pe.exit != nil && pe.exit.OK:
		return &Result{Outcome: OutcomeDone, CostMicros: pe.exit.CostMicros}
	case pe.conn != nil && pe.exit != nil:
		return &Result{Outcome: OutcomeFailed, Reason: capText(pe.exit.Reason), CostMicros: pe.exit.CostMicros}
	case pe.conn != nil:
		reason := "the harness ended without reporting a result"
		if err != nil {
			reason += ": " + err.Error()
		}
		return &Result{Outcome: OutcomeFailed, Reason: capText(reason)}
	case err != nil:
		return &Result{Outcome: OutcomeFailed, Reason: capText(err.Error())}
	}
	return &Result{Outcome: OutcomeDone}
}

// Renew implements Renewer: the run's gateway socket adds the renewed token from now on.
func (pe *processExecution) Renew(capability string) {
	if pe.gw != nil {
		pe.gw.renew(capability)
	}
	if capability != "" {
		pe.mu.Lock()
		pe.capability = capability
		pe.mu.Unlock()
	}
}

// cleanup deletes the run's scratch directory through the path guard.
func (pe *processExecution) cleanup() {
	if pe.cancel != nil {
		pe.cancel()
	}
	if pe.rec != nil {
		pe.rec.close()
	}
	if pe.gw != nil {
		pe.gw.close()
	}
	if err := removeScratch(pe.guard, pe.dir); err != nil {
		pe.log.Warn("runner kept a run's scratch directory", "dir", pe.dir, "err", err)
	}
}

// removeScratch deletes dir, which must resolve to a run's scratch directory: a "run-*"
// directory directly inside one of guard's roots, so never the org's home beside it. It deletes
// the resolved path and does not follow symlinks inside it.
func removeScratch(guard *pathguard.Guard, dir string) error {
	resolved, root, err := guard.Resolve(dir)
	if err != nil {
		return err
	}
	if filepath.Dir(resolved) != root.Path || !strings.HasPrefix(filepath.Base(resolved), "run-") {
		return fmt.Errorf("runner: %s is not a run's scratch directory in %s", resolved, root.Path)
	}
	return guard.RemoveAll(resolved)
}

// prepareOrgHome makes the org's synthetic home, home/ in root, 0700, and returns it. It refuses
// a home that is a symlink or is open to others. The guard's root never is or holds the user's
// home, so neither does a real directory inside it.
func prepareOrgHome(root string) (string, error) {
	dir := filepath.Join(root, "home")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("runner: the org home %s must be a directory only its owner can open, not a symlink (it is %v)", dir, fi.Mode())
	}
	return dir, nil
}

// Poll implements Execution.
func (pe *processExecution) Poll() Update {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	u := Update{Events: pe.lines}
	pe.lines = nil
	if pe.dropped > 0 && len(u.Events) < maxBufferedLines {
		u.Events = append(u.Events, Event{Kind: KindOutput, Text: fmt.Sprintf("lucy: %d lines of output dropped", pe.dropped)})
		pe.dropped = 0
		pe.asked = false
		if pe.conn != nil {
			if q, ok := pe.conn.Asking(); ok {
				u.Events = append(u.Events, harnessEvent(KindAsking, q))
				pe.asked = true
			}
		}
	}
	if pe.result != nil && len(pe.lines) == 0 && pe.dropped == 0 {
		u.Result = pe.result
	}
	return u
}

// Stop implements Execution: it kills the program and every process it started.
func (pe *processExecution) Stop() {
	pe.mu.Lock()
	if pe.result != nil || pe.stopped {
		pe.mu.Unlock()
		return
	}
	pe.stopped = true
	pe.mu.Unlock()
	if pe.cancel != nil {
		pe.cancel() // stops a lucy check in progress
	}
	if pe.proc != nil {
		_ = pe.proc.kill() // an already exited program is fine
	}
}

// permitFor returns the session's Permit: the path the tool names, or dir itself when it names
// none, must resolve inside dir, the run's directory, a write must not reach a protected element
// inside it, and the policy engine must clear the tool under the run's lease with that path.
// Anything that goes wrong refuses the tool.
func permitFor(dir string, protected []string, l Lease, pm Permitter, log *slog.Logger) harness.Permit {
	return func(tool string, access harness.Access, path string) (bool, string) {
		if access == harness.Exec || access == harness.Fetch {
			// A command or a URL is the policy engine's to decide: no path rule applies to it.
			if path == "" || len(path) > MaxPermitResource {
				return false, fmt.Sprintf("the %s names nothing to decide, or more than %d bytes", access, MaxPermitResource)
			}
			return ask(pm, l, log, tool, access, path)
		}
		if harness.VarRef(path) {
			return false, "the path contains a variable reference"
		}
		if path == "" {
			path = dir
		}
		path, ok := insideDir(dir, path)
		if !ok {
			return false, "the path is outside the run's directory"
		}
		if access == harness.Write && holdsAny(strings.TrimPrefix(path, dir), protected) {
			return false, "the path is the harness's own configuration"
		}
		return ask(pm, l, log, tool, access, path)
	}
}

// ask has the policy engine decide one prompted tool under the run's lease. Only a recorded
// cleared decision lets it run.
func ask(pm Permitter, l Lease, log *slog.Logger, tool string, access harness.Access, resource string) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), versionTimeout)
	defer cancel()
	perm, err := pm.Permit(ctx, l.Runner, l.Run, l.Fence, PermitRequest{Tool: tool, Kind: policy.Kind(access), Resource: resource})
	if err != nil {
		log.Warn("runner could not ask the policy engine about a tool", "run", l.Run, "tool", tool, "err", err)
		return false, "lucy could not ask its policy engine"
	}
	if perm.Outcome != policy.Cleared {
		return false, perm.Reason
	}
	return true, ""
}

// holdsAny reports whether an element of path equals one of names, ignoring case.
func holdsAny(path string, names []string) bool {
	for _, e := range strings.Split(path, string(filepath.Separator)) {
		for _, n := range names {
			if strings.EqualFold(e, n) {
				return true
			}
		}
	}
	return false
}

// insideDir resolves path, relative to dir when it is not absolute, through any symlinks in its
// existing part, and reports whether it is dir or inside it. A path that starts with "~" may be
// expanded to the home directory, so it is refused.
func insideDir(dir, path string) (string, bool) {
	if strings.HasPrefix(path, "~") {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	path = filepath.Clean(path)
	existing, rest := path, ""
	for {
		if r, err := filepath.EvalSymlinks(existing); err == nil {
			path = filepath.Join(r, rest)
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", false
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	if path != dir && !strings.HasPrefix(path, dir+string(filepath.Separator)) {
		return "", false
	}
	return path, true
}

// checkWorktree checks the run's worktree, as the daemon named it: an absolute, clean path to a
// directory that is not a symlink, and returns it with its symlinks resolved, so the path its file
// tools are checked against is the one its program runs in.
func checkWorktree(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("runner: the run's worktree %q is not an absolute, clean path", path)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("runner: the run's worktree: %w", err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("runner: the run's worktree %s is not a directory (a symlink is refused)", path)
	}
	return filepath.EvalSymlinks(path)
}

// convergeHome runs conv on the org's home, opened as a Root.
func convergeHome(conv harness.Converger, orgHome, work string) ([]string, error) {
	r, err := os.OpenRoot(orgHome)
	if err != nil {
		return nil, fmt.Errorf("runner: open the org's home: %w", err)
	}
	defer r.Close() //nolint:errcheck // a read-only handle's close error is no news
	changed, err := conv.Converge(r, work)
	if err != nil {
		return nil, fmt.Errorf("runner: re-assert the harness's account state: %w", err)
	}
	return changed, nil
}

// harnessNeeds asks a harness that can tell whether it needs the owner before a spawn.
func harnessNeeds(h harness.Adapter, orgHome string) string {
	pre, ok := h.(harness.Prerequisite)
	if !ok {
		return ""
	}
	r, err := os.OpenRoot(orgHome)
	if err != nil {
		return ""
	}
	defer r.Close() //nolint:errcheck // a read-only handle's close error is no news
	return pre.Needs(r)
}

// needsOwner is the Execution of a run that did not start: its harness needs the owner first.
type needsOwner struct{ need string }

// Poll implements Execution: the run is over at once, held for the owner.
func (n needsOwner) Poll() Update {
	return Update{Result: &Result{Outcome: OutcomeNeedsOwner, Need: n.need}}
}

// Stop implements Execution: nothing runs.
func (needsOwner) Stop() {}

// installSkills installs lucy's bundled skills into dir in the org's home, through a Root on it.
// Unknown entries are removed through guard, whose root holds the org's home (LUCY-SEC-005).
func installSkills(guard *pathguard.Guard, orgHome, dir string) ([]string, error) {
	r, err := os.OpenRoot(orgHome)
	if err != nil {
		return nil, fmt.Errorf("runner: open the org's home: %w", err)
	}
	defer r.Close() //nolint:errcheck // a read-only handle's close error is no news
	changed, err := skills.Install(r, dir, func(rel string) error {
		return guard.RemoveAll(filepath.Join(orgHome, filepath.FromSlash(rel)))
	})
	if err != nil {
		return nil, fmt.Errorf("runner: install lucy's skills: %w", err)
	}
	for i, c := range changed {
		changed[i] = "skill " + c
	}
	return changed, nil
}

// startValidation runs a validation-only run (D15): no program and no Pilot. In the run's slot, at
// its pull request's head, it runs lucy check and asks for the review, with no fix round since no
// session could fix anything, then asks the daemon to prove the head. Nothing is ever pushed.
func (p *ProcessExecutor) startValidation(ctx context.Context, pe *processExecution, l Lease, work string, env []string) (Execution, error) {
	if l.Worktree == "" || p.Checks == nil || p.Prover == nil {
		pe.cleanup()
		return nil, errors.New("runner: a validation run needs its worktree, lucy check and the daemon's proof")
	}
	pe.checks, pe.backoff, pe.org, pe.project, pe.work, pe.env = p.Checks, p.CheckBackoff, l.Org, l.Project, work, slices.Clone(env)
	pe.runner, pe.run, pe.fence, pe.leased = l.Runner, l.Run, l.Fence, true
	pe.reviewer, pe.reviewWait = p.Reviewer, p.ReviewWait
	pe.rounds = MaxFixRounds // a failing stage or a blocking finding ends it: there is no session to fix in
	if err := p.containStages(ctx, pe, l, work, env); err != nil {
		return nil, err
	}
	pe.ctx, pe.cancel = context.WithCancel(context.Background())
	go p.finishStages(pe, l, func() *Result { return pe.validation(l.Head, p.Prover) })
	return pe, nil
}

// finishStages does the work of a run that starts no Pilot. Its result is visible to Poll only once
// the org's container is released, its narrowing lifted, so the org's next run can start there.
func (p *ProcessExecutor) finishStages(pe *processExecution, l Lease, work func() *Result) {
	res := work()
	pe.mu.Lock()
	if pe.stopped {
		res = &Result{Outcome: OutcomeStopped, Reason: "stopped"}
	}
	pe.mu.Unlock()
	pe.cleanup()
	if p.Container != nil {
		p.Container.release(l.Org, l.Run)
	}
	pe.mu.Lock()
	pe.result = res
	pe.mu.Unlock()
}

// Settled implements Settler: no run holds an org's container, or is still lifting its narrowing.
func (p *ProcessExecutor) Settled() bool {
	if p.Container == nil {
		return true
	}
	p.Container.mu.Lock()
	defer p.Container.mu.Unlock()
	return len(p.Container.live) == 0
}

// containStages places the check stages of a run that starts no Pilot in the org's container, when
// the runner places work in containers: the work is a bot's, so its stages run there, in the org's
// container, which holds this run alone while it does. It cleans the run up and returns the error
// when it cannot; otherwise the run releases the container when it ends.
func (p *ProcessExecutor) containStages(ctx context.Context, pe *processExecution, l Lease, work string, env []string) error {
	c := p.Container
	if c == nil {
		return nil
	}
	if !peerns.Supported {
		pe.cleanup()
		return ErrContainerUnsupported
	}
	if !c.valid() {
		pe.cleanup()
		return errNoContainerChecks
	}
	if err := c.claim(l.Org, l.Run); err != nil {
		pe.cleanup()
		return err
	}
	if err := c.register(context.Background(), l); err != nil {
		c.release(l.Org, l.Run)
		pe.cleanup()
		return err
	}
	// Its checks run the work's code there: on the run's egress set, not the org's.
	if note, err := c.narrow(ctx, l); err != nil {
		c.release(l.Org, l.Run)
		pe.cleanup()
		return err
	} else if note != "" {
		pe.note(note)
	}
	pe.contained = true
	pe.stages = &containerChecks{c: c, lease: leaseOf(l), org: l.Org, project: l.Project, run: l.Run, work: work, env: slices.Clone(env), dir: pe.dir, grace: p.StopGrace,
		onRefuse: func(service, why string) {
			pe.note(fmt.Sprintf("lucy: a check's git socket refused %s: %s", cmp.Or(service, "a connection"), why))
		}}
	return nil
}

// validation is a validation run's work: the head checked, reviewed and proven, or why not.
func (pe *processExecution) validation(head string, prover Prover) *Result {
	fail := func(why string) *Result {
		pe.note("lucy: the head is not proven: " + why)
		return &Result{Outcome: OutcomeFailed, Reason: capText(why)}
	}
	reason := func() string {
		pe.mu.Lock()
		defer pe.mu.Unlock()
		return pe.needReason
	}
	if got, err := runGit(pe.ctx, pe.work, pe.env, "rev-parse", "--verify", "HEAD^{commit}"); err != nil || got != head {
		return fail("the slot is not at the head it validates")
	}
	if why := pe.damaged(); why != "" {
		return fail("worktree damaged: " + why)
	}
	if next, _ := pe.checkTurn(); next == "unavailable" && pe.contained {
		return &Result{Outcome: OutcomeNeedsOwner, Need: NeedChecksUnavailable, Reason: capText(reason())}
	} else if next != "done" {
		return fail("lucy check did not pass on the head: " + reason())
	}
	if pe.reviewer != nil {
		if next, _ := pe.reviewTurn(); next != "done" {
			return fail("the review did not pass: " + reason())
		}
	}
	var dec PushDecision
	if err := pe.retry("asking for the proof", func() (err error) {
		dec, err = prover.RequestProof(pe.ctx, pe.runner, pe.run, pe.fence, head)
		return err
	}); err != nil {
		return fail("the proof could not be asked for: " + err.Error())
	}
	if !dec.Cleared {
		for _, f := range dec.Failed {
			pe.note("lucy: proof gate " + f)
		}
		return fail("the proof was not cleared: " + dec.Reason)
	}
	pe.note("lucy: proved " + head + " with no push")
	return &Result{Outcome: OutcomeDone, Commit: head}
}
