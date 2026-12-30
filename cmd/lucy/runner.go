package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/spec"
)

const runnerUsage = `Usage:
  lucy runner --org <org> [--socket <path>] [--id <name>] [--root <dir>]
              [--placement host|container] [--ttl <seconds>] [--gateway-dir <dir>]
              [--recorder-dir <dir>] -- <command> [<args>...]
  lucy runner --org <org> --placement container --harness claude-code --runs-dir <dir>
              [--resources <dir>] [--berth-socket <path>] [--mount-dir <dir>]
              [--container-work <dir>] [--require-egress] [flags as above]
              [-- <harness program in the container> [<args>...]]
  lucy runner [flags as above] --harness claude-code [-- <harness program> [<args>...]]
  lucy runner host-org [--socket <path>] <org>
  lucy runner drain [--org <org>] [--id <name>] [--no-wait]

Runs a runner in the foreground: it leases runs from the daemon over the runner protocol,
runs <command> once per leased run, streams each line of its output into the daemon's event
log, renews the lease at a third of its life and reports the outcome (exit status 0 is done;
a line "lucy:pr=<n>" is ignored and noted because only lucy's push gate delivers work).
Every runner requires --org. A host runner (the default placement) leases that org's local
fixture runs, including validation, as well as runs that have no repository. The daemon serves
one host org because runs on the host share one user ID and can reach each other's sockets.
The first host lease sets the org. A runner for any other org is refused (host_org) and exits.
Use lucy runner host-org <org> to change the host org when no host runs are live.
With --placement container the runner stays on the host and runs each run's Pilot in its
org's berth container: lucy pilot-io there as a supervised process, started through berth's API
with a placement token the daemon verifies (runner.placed) before anything else. The runner opens
berth from the org's Sandbox binding, in the resources the daemon loads (--resources, the default
resources directory when empty); --berth-socket names berth's socket instead, as an explicit
override, and the daemon still verifies placement against the org's binding.
The run's I/O, git and gateway sockets are made in --runs-dir, a host directory the owner mounted
into the org's container at --mount-dir (/run/berth-mounts/lucy by default), and served only to
peers in the Pilot's own mount namespace, the org's container. That keeps out other host
processes that connect by accident or naively; a deliberate process of the daemon's own uid is not
stopped by it, and is inside the trust boundary already. The Pilot works in a checkout under --container-work (/workspace by default) in the
container. The harness there reaches its model only over the run's gateway socket, through the org's
gateway route named models, so the container needs no model key or login.
While a run holds the org's container, the runner narrows the container's network to the run's
egress set, its Runway's spec.egress, with a berth server and image that support held narrowings.
An empty set blocks outbound network access. Mounted sockets keep working. The run's record
reports when an older berth or image leaves the org's firewall as it is, on or off, or when a
Runway supplies no set. --require-egress refuses either case. An unconfirmed narrowing refuses the run.
The run's model calls over the gateway socket are metered, including calls from its shell.
A shell can send data to hosts in the set and to any name under them. Preflight reports holds
that can outlast a run.
The Pilot there gets the run's LUCY_RUN_* variables (below) over the run's I/O socket, not from
berth, so a mediated org's berth never reads a flight's name or goal as a credential. The runner
itself refuses a run whose goal or names have the shape of a token or private key.
lucy is pinned in the container as an org tool, and the harness program there is claude
unless one follows --. It needs --harness and Linux, where a socket peer's mount namespace can be
read; elsewhere it refuses to start. --id defaults to a name built from the org, host name and
process ID. On the host, each run gets a fresh scratch directory under --root
($XDG_DATA_HOME/lucy/runner/<org> by default) as its TMPDIR. A run with a local repository works
in its leased checkout once it is ready. A run without a repository works in its scratch
directory. HOME is the org's home/ under --root (0700 and shared by the org's runs).
The environment contains only PATH, HOME, TMPDIR and
LUCY_RUN, LUCY_RUN_ORG, LUCY_RUN_PROJECT, LUCY_RUN_FLIGHT, LUCY_RUN_GENERATION, LUCY_RUN_GOAL
and LUCY_RUN_BASE. lucy removes the scratch directory when the command exits and keeps the org's
home. A --root is bound to the org of the first runner that uses it (.org in it), and a runner
for another org refuses it. A lease not renewed within --ttl (60 s by default) expires: the run
is lost and the daemon refuses anything sent under its fence afterwards.

SIGTERM drains the runner: it leases nothing more, lets each run it holds carry on to its end
and then exits 0, so a planned restart or upgrade loses no work. lucy runner drain sends that
SIGTERM to every live runner on this machine (only those of --org, or only --id) and waits until
each has exited (--no-wait returns at once); runners register in runners/ in lucy's runtime
directory while they run. Ctrl-C, a second SIGTERM or a closed terminal (SIGHUP) stops the
runner now: it stops its runs and reports them lost, and the Tower replaces each once; a runner
that crashes loses its runs the same way when their leases expire. A runner started under nohup
keeps ignoring SIGHUP and outlives its terminal.

Each leased run carries a capability token for its org's credential gateway. The runner keeps it
in memory and opens the run its own gateway socket, .lucy-gateway.sock in the run's directory and
named in LUCY_RUN_GATEWAY, which forwards to the org's gateway socket in --gateway-dir (gateway/
in lucy's runtime directory by default, where lucy gateway listens) with the token added and any
the run sent dropped. The runner never puts the token itself in the run's environment or files. A Unix socket
path is at most 107 bytes on Linux and 103 on macOS, so the runner refuses to start under a
--root too long for a run's socket, once symlinks in it are resolved, and names the longest it
can take.

Each run has a flight recorder: every line its program writes, its harness's protocol included,
redacted, in recorder/<org>/<run>.jsonl in lucy's state directory (--recorder-dir to choose
another), 0600, at most 16 MiB a run, kept 14 days and never in a backup. lucy replay shows it.

With --harness claude-code the runner drives Claude Code (lucy's bin/claude link when there is
one, else ` + "`claude`" + ` on PATH, unless a program follows --) over its stream-json protocol
instead of streaming lines: the harness must report version
` + claudecode.Pinned + `, the one this lucy supports, or the run fails without starting. Each session gets no
MCP servers, no settings file but lucy's own (so neither the user's nor a repository's committed
.claude settings apply: nothing is pre-allowed, no settings file can add a hook, and skills and
slash commands are off) and no saved transcript. Each lifecycle hook the session fires is recorded
as a hook event and never acted on. lucy reads the run directory's CLAUDE.md (or AGENTS.md) and the files it
imports with @path inside that directory, one level deep and size-capped, and appends them to the
system prompt as repository text, which grants no permission. Only the owner answers a Pilot's
questions through lucy.

The daemon checks and records permission requests for file tools, shell commands and web tools.
In a ready host fixture checkout, the runner can stage one literal file at a time or commit
with a literal message after policy approval. General shell commands, web fetches and web
searches are refused. Every other permission prompt is refused.
`

// runnerSignals delivers the signals a runner acts on to c until the returned stop: SIGINT,
// SIGTERM and, unless the runner was started under nohup, SIGHUP. Swapped in tests.
var runnerSignals = defaultRunnerSignals

func defaultRunnerSignals(c chan<- os.Signal) (stop func()) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	signal.Notify(c, sigs...)
	return func() { signal.Stop(c) }
}

// watchRunnerSignals drains r on the first SIGTERM, and cancels the runner's context (which stops
// it and its runs) on any other signal or a second SIGTERM, until ctx ends.
func watchRunnerSignals(ctx context.Context, r *runner.Runner, cancel context.CancelFunc, log *slog.Logger) (stop func()) {
	c := make(chan os.Signal, 4)
	unnotify := runnerSignals(c)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case sig := <-c:
				if sig == syscall.SIGTERM && !r.Draining() {
					r.Drain()
					log.Info("lucy runner draining: it leases nothing more and exits once its runs end; SIGTERM again or Ctrl-C stops them now")
					continue
				}
				log.Info("lucy runner stopping its runs", "signal", sig.String())
				cancel()
				return
			}
		}
	}()
	return func() {
		unnotify()
		cancel()
		<-done
	}
}

// runnerRegistry is the directory live runners register in: runners/ in lucy's runtime directory.
func runnerRegistry() (string, error) {
	rt, err := daemon.RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(rt, "runners"), nil
}

// defaultRunnerID is a runner id unique to this process: the org, the host name and the pid, each
// reduced to the id alphabet and cut to fit.
func defaultRunnerID(org string) string {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
				return r
			case r >= 'A' && r <= 'Z':
				return r + ('a' - 'A')
			}
			return '-'
		}, s)
	}
	host, _ := os.Hostname()
	id := strings.TrimLeft(clean(org)+"-"+clean(host), "._-")
	if id == "" {
		id = "runner"
	}
	pid := "-" + strconv.Itoa(os.Getpid())
	if len(id) > 63-len(pid) {
		id = id[:63-len(pid)]
	}
	return id + pid
}

func runRunner(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "host-org" {
		return runRunnerHostOrg(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "drain" {
		return runRunnerDrain(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	id := fs.String("id", "", "")
	org := fs.String("org", "", "")
	root := fs.String("root", "", "")
	placement := fs.String("placement", string(runner.PlacementHost), "")
	ttl := fs.Int("ttl", int(runner.DefaultTTL/time.Second), "")
	harnessName := fs.String("harness", "", "")
	gatewayDir := fs.String("gateway-dir", "", "")
	recorderDir := fs.String("recorder-dir", "", "")
	berthSocket := fs.String("berth-socket", "", "")
	resourcesDir := fs.String("resources", "", "")
	runsDir := fs.String("runs-dir", "", "")
	mountDir := fs.String("mount-dir", "/run/berth-mounts/lucy", "")
	containerWork := fs.String("container-work", "/workspace", "")
	requireEgress := fs.Bool("require-egress", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, runnerUsage)
			return 0
		}
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`\n", err)
		return 2
	}
	adapter, command, ok := runnerHarness(*harnessName, fs.Args())
	if !ok {
		fmt.Fprintf(stderr, "error: --harness %q is not a harness lucy supports\nhelp: run `lucy runner --help`; the supported harness is %s\n", *harnessName, claudecode.Name)
		return 2
	}
	if len(command) == 0 {
		fmt.Fprint(stderr, "error: no command to run\nhelp: run `lucy runner --help`; the command follows --\n")
		return 2
	}
	if *id == "" {
		*id = defaultRunnerID(*org)
	}
	if err := runner.CheckRunnerID(*id); err != nil {
		fmt.Fprintf(stderr, "error: --id %q: %v\nhelp: run `lucy runner --help`\n", *id, err)
		return 2
	}
	if !runner.Placement(*placement).Valid() {
		fmt.Fprintf(stderr, "error: --placement must be host or container, not %q\nhelp: run `lucy runner --help`\n", *placement)
		return 2
	}
	contained := runner.Placement(*placement) == runner.PlacementContainer
	if *requireEgress && !contained {
		fmt.Fprint(stderr, "error: --require-egress needs --placement container: only a container's network is narrowed to a run's egress set\nhelp: run `lucy runner --help`\n")
		return 2
	}
	if contained {
		switch {
		case !peerns.Supported:
			fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`; a runner placed on the host serves the host org\n", runner.ErrContainerUnsupported)
			return 2
		case adapter == nil:
			fmt.Fprint(stderr, "error: --placement container needs --harness: a container run's Pilot is a harness's\nhelp: run `lucy runner --help`\n")
			return 2
		case (*berthSocket != "" && !filepath.IsAbs(*berthSocket)) || !filepath.IsAbs(*runsDir) || !path.IsAbs(*mountDir) || !path.IsAbs(*containerWork):
			fmt.Fprint(stderr, "error: --placement container needs --runs-dir, and --mount-dir, --container-work and any --berth-socket, as absolute paths\nhelp: run `lucy runner --help`\n")
			return 2
		}
	}
	if *org == "" {
		fmt.Fprint(stderr, "error: lucy runner needs --org: a runner leases the runs of one org\nhelp: run `lucy runner --help`\n")
		return 2
	}
	if !runner.ValidOrg(*org) {
		fmt.Fprintf(stderr, "error: --org %q is not an org name\nhelp: run `lucy runner --help`\n", *org)
		return 2
	}
	dir := *root
	if dir == "" {
		data, err := eventstore.DataDir()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		dir = filepath.Join(data, "runner", *org)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := runner.CheckRunGatewayRoot(dir); err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`\n", err)
		return 2
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if resolved, err := filepath.EvalSymlinks(dir); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	} else if err := runner.CheckRunGatewayRoot(resolved); err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`\n", err)
		return 2
	}
	if err := runner.ClaimRoot(dir, *org); err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`; a --root holds the runs of one org, and each org's default is its own\n", err)
		return 2
	}
	gwDir := *gatewayDir
	if gwDir == "" {
		rt, err := daemon.RuntimeDir()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		gwDir = filepath.Join(rt, "gateway")
	}
	if gwDir, err = filepath.Abs(gwDir); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	recDir, err := recordingsDir(*recorderDir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	var placed *runner.ContainerPlacement
	if contained {
		bc, err := openContainerProvider(*resourcesDir, *org, *berthSocket)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`; the org needs one Sandbox binding in the daemon's resources, or name berth's socket with --berth-socket\n", err)
			return 2
		}
		if err := os.MkdirAll(*runsDir, 0o700); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		var inContainer []string
		if len(fs.Args()) > 0 {
			inContainer = fs.Args() // the harness program in the container
		}
		placed = &runner.ContainerPlacement{Provider: bc, RunsDir: filepath.Clean(*runsDir), MountDir: path.Clean(*mountDir),
			Work: path.Clean(*containerWork), Command: inContainer, Repository: runwayRepository(*resourcesDir),
			Egress: runwayEgress(*resourcesDir), RequireEgress: *requireEgress}
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	if placed != nil {
		placed.Placer = runner.Remote{Client: c}
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	r, err := runner.New(runner.Config{
		ID: *id, Placement: runner.Placement(*placement), Org: *org, Protocol: runner.Remote{Client: c, PilotRouting: adapter != nil},
		Executor: &runner.ProcessExecutor{Root: dir, Command: command, Harness: adapter, Permitter: runner.Remote{Client: c}, Log: log,
			GatewayDir: gwDir, Checks: apiChecks{c: c}, Pusher: runner.Remote{Client: c}, Prover: runner.Remote{Client: c}, Reviewer: runner.Remote{Client: c},
			RecorderDir: recDir, Container: placed},
		TTL: time.Duration(*ttl) * time.Second, Log: log,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	reg, err := runnerRegistry()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	release, err := runner.Register(reg, *id, *org)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`; --id names one runner\n", err)
		return 1
	}
	defer func() {
		if err := release(); err != nil {
			log.Warn("could not remove the runner's registration", "err", err)
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer watchRunnerSignals(ctx, r, cancel, log)()
	if adapter != nil {
		log.Info("lucy runner drives a harness", "harness", adapter.Name(), "pinned", adapter.Pinned(), "program", command[0])
	}
	log.Info("lucy runner started", "id", *id, "socket", c.Socket(), "root", dir)
	if err := r.Run(ctx, time.Second); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

// runRunnerHostOrg is lucy runner host-org: the owner's command that changes the host org.
func runRunnerHostOrg(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runner host-org", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, runnerUsage, "lucy runner --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "error: lucy runner host-org takes one org\nhelp: run `lucy runner --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	res, err := c.RunnerHostOrg(ctx, api.HostOrgParams{Org: fs.Arg(0)})
	if err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "host org: %s\n", untrusted(res.Org))
	return 0
}

// runRunnerDrain is lucy runner drain: it sends SIGTERM to every live runner on this machine (of
// --org, or --id), which drains it, and waits until each has exited unless --no-wait.
func runRunnerDrain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("runner drain", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	org := fs.String("org", "", "")
	id := fs.String("id", "", "")
	noWait := fs.Bool("no-wait", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, runnerUsage)
			return 0
		}
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy runner --help`\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprint(stderr, "error: lucy runner drain takes no arguments\nhelp: run `lucy runner --help`\n")
		return 2
	}
	reg, err := runnerRegistry()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	live, err := runner.Registered(reg)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	var drained []runner.Registration
	matched := false
	for _, r := range live {
		if (*org != "" && r.Org != *org) || (*id != "" && r.ID != *id) {
			continue
		}
		matched = true
		if err := drainSignal(r.PID); errors.Is(err, syscall.ESRCH) {
			fmt.Fprintf(stdout, "runner %s already exited\n", r.ID)
			continue
		} else if err != nil {
			fmt.Fprintf(stderr, "error: drain runner %s (pid %d): %v\n", r.ID, r.PID, err)
			return 1
		}
		fmt.Fprintf(stdout, "draining runner %s of org %s (pid %d)\n", r.ID, r.Org, r.PID)
		drained = append(drained, r)
	}
	if !matched {
		fmt.Fprint(stderr, "error: no live runner matches\nhelp: lucy runner drain finds the runners running on this machine as this user\n")
		return 1
	}
	if *noWait {
		return 0
	}
	for len(drained) > 0 {
		time.Sleep(drainPoll)
		live, err := runner.Registered(reg)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		var still []runner.Registration
		for _, d := range drained {
			if slices.ContainsFunc(live, func(r runner.Registration) bool { return r.ID == d.ID && r.PID == d.PID }) {
				still = append(still, d)
				continue
			}
			fmt.Fprintf(stdout, "runner %s drained and exited\n", d.ID)
		}
		drained = still
	}
	return 0
}

// drainSignal sends a runner SIGTERM; swapped in tests. drainPoll is how often the drain checks
// whether the runners have exited.
var (
	drainSignal = func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
	drainPoll   = 500 * time.Millisecond
)

// runnerHarness is lucy runner's harness and the command it runs: with claude-code and no command,
// the claude lucy launches (harnessProgram). ok is false for a harness lucy does not support.
func runnerHarness(name string, command []string) (harness.Adapter, []string, bool) {
	switch name {
	case "":
		return nil, command, true
	case claudecode.Name:
		if len(command) == 0 {
			command = []string{harnessProgram("claude")}
		}
		return claudecode.Adapter{}, command, true
	}
	return nil, command, false
}

// harnessProgram is the program lucy launches for a default harness command: lucy's own link in its
// bin directory (lucy preflight), else name, found on PATH as before.
func harnessProgram(name string) string {
	if data, err := eventstore.DataDir(); err == nil && data != "" {
		if p, ok := preflight.SpaceIn(data).Program(name); ok {
			return p
		}
	}
	return name
}

// loadResources reads the resources directory the daemon loads, the default one when dir is empty;
// one that does not exist is empty.
func loadResources(dir string) (spec.Set, error) {
	if dir == "" {
		var err error
		if dir, err = config.ResourcesDir(); err != nil {
			return spec.Set{}, err
		}
	}
	set, err := spec.LoadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return spec.Set{Dir: dir}, nil
	}
	return set, err
}

// runwayRepository gives the repository of an org's Runway from the resources the daemon loads,
// read again for each run, so a Runway added or changed since the runner started is seen.
func runwayRepository(resources string) func(org, project string) (string, error) {
	return func(org, project string) (string, error) {
		r, err := admittedRunway(resources, org, project)
		if err != nil {
			return "", err
		}
		repo, _ := r.Spec["repository"].(string)
		return repo, nil
	}
}

// runwayEgress gives the egress set of org's Runway project, its spec.egress, read from resources
// at each run as runwayRepository reads its repository, and whether the Runway names one: a Runway
// without spec.egress is not narrowed, and `egress: []` reaches no host.
func runwayEgress(resources string) func(org, project string) ([]string, bool, error) {
	return func(org, project string) ([]string, bool, error) {
		r, err := admittedRunway(resources, org, project)
		if err != nil {
			return nil, false, err
		}
		raw, ok := r.Spec["egress"]
		if !ok {
			return nil, false, nil
		}
		items, ok := raw.([]any)
		if !ok {
			return nil, false, fmt.Errorf("Runway %s/%s: spec.egress is not a list", org, project)
		}
		hosts := make([]string, 0, len(items))
		for _, it := range items {
			h, ok := it.(string)
			if !ok {
				return nil, false, fmt.Errorf("Runway %s/%s: spec.egress holds a value that is not a host", org, project)
			}
			hosts = append(hosts, h)
		}
		return hosts, true, nil
	}
}

// admittedRunway is org's admitted Runway project in resources.
func admittedRunway(resources, org, project string) (spec.Resource, error) {
	set, err := loadResources(resources)
	if err != nil {
		return spec.Resource{}, err
	}
	for _, r := range set.Admitted() {
		if r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" && r.Metadata.Namespace == org && r.Metadata.Name == project {
			return r, nil
		}
	}
	return spec.Resource{}, fmt.Errorf("%w: %s holds no admitted Runway %s/%s; name the daemon's resources with --resources", runner.ErrNoRunway, set.Dir, org, project)
}

// openContainerProvider opens berth for a runner placed in org's container: from socket when it
// names one, as an explicit override, and otherwise from the org's Sandbox binding in the resources
// the daemon loads (LUCY-SBX-002). Only an admitted resource counts, as for the daemon.
func openContainerProvider(resources, org, socket string) (runner.ContainerProvider, error) {
	if socket != "" {
		return berth.New(berth.Options{Socket: filepath.Clean(socket)})
	}
	set, err := loadResources(resources)
	if err != nil {
		return nil, err
	}
	prov, _, err := sandbox.Providers{berth.Type: berth.Open}.OpenOrg(set.Admitted(), org)
	if err != nil {
		return nil, err
	}
	cp, ok := prov.(runner.ContainerProvider)
	if !ok {
		return nil, fmt.Errorf("the Sandbox provider of org %q cannot run supervised processes", org)
	}
	return cp, nil
}
