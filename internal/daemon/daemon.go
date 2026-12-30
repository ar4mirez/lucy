// Package daemon runs `lucy daemon`: it opens the event store, serves the API on a unix socket in
// lucy's runtime directory and stops cleanly on a signal or a daemon.shutdown call.
//
// The socket is the only listener. It lives in a 0700 runtime directory, is itself 0600, and admits
// only connections whose kernel-reported peer runs as this user (LUCY-API-003). No network listener
// exists; the HTTPS transport for remote surfaces lands in m1 with device pairing and TLS
// (LUCY-VIEW-006).
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/decision"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/pipeline"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/proof"
	"github.com/ar4mirez/lucy/internal/publictext"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/role"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/server"
	"github.com/ar4mirez/lucy/internal/shadow"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/supervise"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/telemetry"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/vault"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// DaemonStream is the event stream daemon lifecycle events are appended to.
const DaemonStream = "daemon"

// Started is appended when the daemon starts serving.
type Started struct {
	Version    string `json:"version"`
	APIVersion int    `json:"api_version"`
	PID        int    `json:"pid"`
}

// EventType implements eventstore.Payload.
func (Started) EventType() string { return "daemon.started" }

// EventVersion implements eventstore.Payload.
func (Started) EventVersion() int { return 1 }

// Stopped is appended when the daemon stops serving.
type Stopped struct {
	PID    int    `json:"pid"`
	Reason string `json:"reason"` // "signal", "api" or "error"
}

// EventType implements eventstore.Payload.
func (Stopped) EventType() string { return "daemon.stopped" }

// EventVersion implements eventstore.Payload.
func (Stopped) EventVersion() int { return 1 }

// ConfigReloadFailed is appended when a reload cannot read the config directory: the daemon keeps
// its last good config whole (LUCY-POL-005).
type ConfigReloadFailed struct {
	Dir    string `json:"dir"`
	Reason string `json:"reason"`
}

// EventType implements eventstore.Payload.
func (ConfigReloadFailed) EventType() string { return "daemon.config_reload_failed" }

// EventVersion implements eventstore.Payload.
func (ConfigReloadFailed) EventVersion() int { return 1 }

// Registry returns the event registry the daemon opens the store with.
func Registry() (*eventstore.Registry, error) {
	payloads := append(spec.Payloads(), Started{}, Stopped{}, ConfigReloadFailed{}, FlightCreated{}, server.CommandEvent{}, policy.DecisionRecord{})
	payloads = append(append(append(payloads, runner.Payloads()...), sandbox.Payloads()...), gateway.Payloads()...)
	payloads = append(append(append(payloads, capability.Payloads()...), vault.Payloads()...), worktree.Payloads()...)
	payloads = append(append(append(append(payloads, tower.Payloads()...), supervise.Payloads()...), shadow.Payloads()...), bench.Payloads()...)
	payloads = append(append(append(append(payloads, check.Payloads()...), review.Payloads()...), proof.Payloads()...), remote.Payloads()...)
	payloads = append(append(append(payloads, backup.Payloads()...), audit.Payloads()...), takeover.Payloads()...)
	return eventstore.NewRegistry(payloads...)
}

// Projectors returns the projections the daemon's store maintains: resource status, the runner
// protocol's runs and leases, the container operations that wait on the owner, capability tokens,
// the worktree pool's slots, and the audit hash chain, which every event extends in its own append
// transaction.
func Projectors() []eventstore.Projector {
	return []eventstore.Projector{spec.StatusProjector{}, runner.Projector{}, sandbox.Projector{}, capability.Projector{}, worktree.Projector{},
		decision.Projector{}, audit.Projector{}, supervise.Projector{}, shadow.Projector{}, check.Projector{}, review.Projector{}, proof.Projector{}, bench.Projector{},
		remote.Projector{}, takeover.Projector{}}
}

// ExpiryInterval is how often the daemon expires runner leases that were not renewed in time.
const ExpiryInterval = 5 * time.Second

// Options configures Run.
type Options struct {
	SocketPath  string // DefaultSocketPath when empty
	DBPath      string // eventstore.DefaultPath when empty
	SnapshotDir string // the store's pre-migration snapshot dir; its default when empty
	// ResourcesDir holds the spec resources the daemon loads at start; config.ResourcesDir when
	// empty. A missing directory means no resources.
	ResourcesDir string
	// WorktreeRoot holds the worktree pool's clones and slots; worktrees/ in lucy's data directory
	// when empty. WorktreeRemote names a Runway repository's remote (tests point it at local
	// repositories); https://github.com/<owner>/<name>.git when nil.
	WorktreeRoot   string
	WorktreeRemote func(repository string) string
	// WorktreePrepareTimeout bounds one background preparation or release of a run's slot, apart
	// from any API call's deadline; worktree.DefaultPrepareTimeout (30 minutes) when zero. They
	// stop only when this does, or the daemon stops.
	WorktreePrepareTimeout time.Duration
	// WorktreeGit is the git program the pool runs; "git" on PATH when empty (tests wrap it).
	WorktreeGit string
	// RemoteListen turns the remote transport on (LUCY-VIEW-006): the loopback or tailnet ip:port
	// addresses it listens on, from config.toml's [remote] listen; off when empty. Any other
	// address refuses the start. RemoteDir keeps its certificate; remote/ in lucy's data directory
	// when empty.
	RemoteListen []string
	RemoteDir    string
	// BackupDir keeps the daily database backups (LUCY-OPS-003); when empty, backups/ beside the
	// pre-migration snapshots: in SnapshotDir when set, else in lucy's state directory.
	BackupDir string
	// Traces turns on lucy's OpenTelemetry traces (LUCY-OPS-004): OTLP/JSON files in TraceDir and,
	// when TraceCollector names a loopback or tailnet ip:port, the same sent to its /v1/traces. A
	// collector at any other address refuses the daemon's start.
	Traces         bool
	TraceCollector string
	// TraceDir holds the trace files; when empty, traces/ beside the backups directory.
	TraceDir string
	// BackupDelay is how long after start the daemon first checks whether a backup is due;
	// DefaultBackupDelay when zero, and at once when negative. Later checks are hourly.
	BackupDelay time.Duration
	// IdleEvery is how often the daemon looks for an org's container with no work to stop
	// (LUCY-SBX-001); DefaultIdleEvery when zero. IdleAfter is how long a container may sit with
	// no work first; DefaultIdleAfter when zero. Only orgs whose Sandbox binding the daemon holds
	// are looked at, and only a container lucy started is stopped.
	IdleEvery, IdleAfter time.Duration
	// CallTimeout bounds one API call; server.DefaultCallTimeout when zero.
	CallTimeout time.Duration
	// Dispatch lets the hosted Tower dispatch the Ready Flights it loads; off by default, so the
	// daemon only flies the flights already in its log. Even on, a Flight whose Runway names a
	// repository with a real remote is refused (ErrTakeoverGate) unless lucy holds its class there
	// (D17).
	Dispatch bool
	// Supervise arms the model-backed supervisor (LUCY-RUN-010) for the orgs whose Airspace opts in
	// with spec.supervisor; off by default, and an org that did not opt in is never supervised by a
	// model. It only proposes answers to Pilots' questions, which only the owner answers.
	Supervise bool
	// GatewayDir holds each org's credential gateway socket, <org>.sock, which the supervisor's
	// model calls go through; gateway/ in lucy's runtime directory when empty.
	GatewayDir string
	// ReviewTransport replaces the transport reviews reach the org's gateway by. Only tests set it,
	// pointing it at a fake model server; the daemon never calls a model except through the gateway.
	ReviewTransport func(org string) http.RoundTripper
	// onProofs, in tests, is given the daemon's proof checker once it is made.
	onProofs func(*proofs)
	// onBenches, in tests, is given the daemon's benchmark replays once they are made.
	onBenches func(*benches)
	// onTakeoverGate, in tests, is given the daemon's takeover gate once it is made.
	onTakeoverGate func(*takeover.Gate)
	// TowerPollInterval is the longest the hosted Tower goes between steps while a flight is active
	// (a change to the log steps it sooner); tower.DefaultPollInterval when zero.
	TowerPollInterval time.Duration
	Version           string       // lucy's version
	Log               *slog.Logger // slog.Default when nil
	// OnReady is called once the socket accepts connections.
	OnReady func(socketPath string)
}

// traceInterval is how often the daemon exports the traces the log has gained.
const traceInterval = 10 * time.Second

// Run serves the API until ctx is cancelled or a daemon.shutdown call, then stops gracefully.
func Run(ctx context.Context, opts Options) error {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	if opts.Traces {
		if err := telemetry.CheckCollector(opts.TraceCollector); err != nil {
			return fmt.Errorf("daemon: [telemetry] %w", err)
		}
	}
	sock := opts.SocketPath
	if sock == "" {
		var err error
		if sock, err = DefaultSocketPath(); err != nil {
			return err
		}
	}
	sock, err := filepath.Abs(sock)
	if err != nil {
		return err
	}
	if len(sock) > maxSocketPath() {
		return fmt.Errorf("%w: %s is %d bytes, the OS allows %d; set XDG_RUNTIME_DIR or --socket to a shorter path",
			ErrSocketPathTooLong, sock, len(sock), maxSocketPath())
	}
	dir := filepath.Dir(sock)
	if err := prepareRuntimeDir(dir); err != nil {
		return err
	}
	lk, err := lock(dir)
	if err != nil {
		return err
	}
	defer lk.Close() //nolint:errcheck // closing releases the lock

	store, err := openStore(ctx, opts)
	if err != nil {
		return err
	}
	defer store.Close() //nolint:errcheck // reported through the log by the store's callers
	stoppedAt, err := lastEvent(ctx, store)
	if err != nil {
		return err
	}

	set, err := loadResources(opts.ResourcesDir)
	if err != nil {
		return err
	}
	resources, err := resourcepolicy.Load(set)
	if err != nil {
		return err
	}
	gateways, gatewayBindings, err := gatewayRoutes(store, set, log)
	if err != nil {
		return err
	}

	if err := removeStaleSocket(sock); err != nil {
		return err
	}
	ln, err := listen(sock)
	if err != nil {
		return err
	}
	defer os.Remove(sock) //nolint:errcheck // best effort; a stale socket is removed at next start

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	errAPIStop := errors.New("stopped through the API")
	pl := server.NewPeerListener(ln, os.Geteuid(), server.DefaultMaxConns)
	pl.OnRefuse = func(cred server.PeerCred, err error) {
		log.Warn("socket connection refused", "uid", cred.UID, "pid", cred.PID, "err", err)
	}
	broker := runner.NewBroker(store, nil)
	broker.SetResourcePolicy(resources)
	broker.RoutingBench = routingBenchEvidence
	// Runners kept working while the daemon was down; before anything is expired, every held
	// lease is moved later by the outage so its runner reconnects under its fence (LUCY-OPS-005,
	// LUCY-RUN-005).
	if n, err := broker.Resume(ctx, stoppedAt); err != nil {
		return fmt.Errorf("daemon: resume runner leases: %w", err)
	} else if n > 0 {
		log.Info("runner leases resumed after a restart", "runs", n, "down", time.Since(stoppedAt).Round(time.Millisecond))
	}
	caps := &capability.Issuer{Store: store, Leases: broker}
	wtRoot := opts.WorktreeRoot
	if wtRoot == "" {
		data, err := eventstore.DataDir()
		if err != nil {
			return err
		}
		wtRoot = filepath.Join(data, "worktrees")
	}
	if wtRoot, err = filepath.Abs(wtRoot); err != nil {
		return err
	}
	worktrees := &worktree.Source{Pool: &worktree.Pool{Store: store, Root: wtRoot, Git: opts.WorktreeGit, Earlier: runner.EarlierRuns}, Remote: opts.WorktreeRemote,
		ResolveFixture: fixturePath, Context: ctx, Timeout: opts.WorktreePrepareTimeout, Log: log}
	// The takeover gate (D17): every path to a real remote asks it.
	gates := newTakeoverGates(store, worktrees)
	broker.Handback = handbackRun
	caps.Handback = handbackRun
	worktrees.Pool.Handback = func(ctx context.Context, tx *eventstore.Tx, run string, reserving bool) (bool, error) {
		ri, err := runner.ReadRun(ctx, tx, run)
		if errors.Is(err, runner.ErrNoRun) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if reserving && (ri.Stop || ri.State.Final()) {
			return true, nil
		}
		return handbackRun(ctx, tx, ri)
	}
	if opts.onTakeoverGate != nil {
		opts.onTakeoverGate(gates.gate)
	}
	worktrees.Gate = gates.checkout(broker)
	worktrees.SetRunways(set.Admitted())
	// Host placement stays for fixtures only (D16): a run on a real repository, even of a class
	// lucy holds, runs in its org's container.
	broker.HostPlacementWith(func(org, project string) bool {
		remote, ok, err := worktrees.RemoteOf(org, project)
		return err == nil && (!ok || fixtureGate(remote) == nil)
	})
	pipelines, err := pipeline.NewCatalog(set.Results)
	if err != nil {
		return fmt.Errorf("daemon: load the pipelines: %w", err)
	}
	// An org Pipeline lucy cannot fly holds that org's Flights of its shape; it never stops the
	// daemon, and the built-in Pipeline never stands in for it (LUCY-SPEC-014).
	for _, err := range pipelines.Invalid() {
		log.Warn("pipeline not flown: its org's Flights of its shape are held", "err", err)
	}
	for org, err := range worktree.PoolErrors(set.Results) {
		log.Warn("worktree pool refused: its org's Flights are held", "org", org, "err", err)
	}
	roles, err := role.NewCatalog(set.Admitted())
	if err != nil {
		return fmt.Errorf("daemon: load the roles: %w", err)
	}
	// A Pilot's prompted tool is decided with its role's blocked paths (a ship worker's, or a
	// researcher's for a research run), relative to its checkout (LUCY-SPEC-015).
	broker.PermitFactsWith(func(ctx context.Context, ri runner.RunInfo) policy.Facts {
		f := policy.Facts{BlockedPaths: roles.BlockedPaths(ri.Org, string(ri.Role()))}
		if slot, _, _, fixture, ok := worktrees.SlotRemote(ctx, ri.Org, ri.Project, ri.Run); ok {
			f.WorkRoot, _ = filepath.EvalSymlinks(slot.Path)
			f.FixtureGit = fixture && slot.Prep == worktree.PrepReady && ri.Placement == runner.PlacementHost && !ri.Validation()
		}
		return f
	})
	defer func() { stop(nil); worktrees.Wait() }()
	gateways.Capabilities = caps
	gateways.ForgeRepository = worktrees.RepositoryOf
	poll := opts.TowerPollInterval
	if poll <= 0 {
		poll = tower.DefaultPollInterval
	}
	gate := gates.check
	// The supervisor's rules apply to each org that opts in through its Airspace; its models only
	// when the daemon is also armed with --supervise (LUCY-RUN-010).
	sup := &supervise.Supervisor{Store: store, Issuer: caps, Models: opts.Supervise}
	if opts.Supervise {
		dir := opts.GatewayDir
		if dir == "" {
			rt, err := RuntimeDir()
			if err != nil {
				return err
			}
			dir = filepath.Join(rt, "gateway")
		}
		sup.Transport = supervise.GatewayTransport(dir)
	}
	sup.SetOrgs(supervise.Configs(set.Admitted()))
	checks := &checkSet{log: log}
	checks.set(set)
	placements := &placementSet{log: log}
	placements.set(set.Admitted())
	gwDir := opts.GatewayDir
	if gwDir == "" {
		rt, err := RuntimeDir()
		if err != nil {
			return err
		}
		gwDir = filepath.Join(rt, "gateway")
	}
	revTransport := sup.Transport
	if revTransport == nil {
		revTransport = supervise.GatewayTransport(gwDir)
	}
	prfs := &proofs{store: store, issuer: caps, transport: supervise.GatewayTransport(gwDir), worktrees: worktrees, checks: checks,
		blocked: func(org string) []string { return roles.BlockedPaths(org, string(policy.RoleWorker)) }}
	if opts.onProofs != nil {
		opts.onProofs(prfs)
	}
	revs := &reviews{ctx: ctx, log: log, worktrees: worktrees,
		reviewer: &review.Reviewer{Store: store, Issuer: caps, Transport: revTransport}}
	if opts.ReviewTransport != nil {
		revs.reviewer.Transport = opts.ReviewTransport
	}
	revs.set(set.Admitted())
	public := &publicOrgs{}
	public.set(set.Admitted())
	// The takeover gate each org's Airspace sets is recorded whenever it changes (LUCY-VAL-008).
	if _, err := bench.RecordGates(ctx, store, "daemon", bench.Gates(set.Admitted())); err != nil {
		return err
	}
	benchRuns := &benches{ctx: ctx, store: store, worktrees: worktrees, reviews: revs, public: public.get, log: log}
	if opts.onBenches != nil {
		opts.onBenches(benchRuns)
	}
	forge := newHostedForge(gatewayBindings, worktrees, gates.forge, caps, supervise.GatewayTransport(gwDir), poll, log)
	defer forge.client.Close()
	hosted, err := startTower(ctx, store, broker, &set, pipelines, poll, log, opts.Dispatch, gate, sup, prfs, forge, worktrees, gates)
	if err == nil {
		revs.flightSpec = func(flight string) (tower.Status, bool) {
			hosted.mu.Lock()
			defer hosted.mu.Unlock()
			return hosted.tw.Flight(flight)
		}
	}
	// refresh brings what the daemon built from the config at start up to an applied reload: the
	// Pipelines and the worktree pool's Runways. TODO(LUCY-POL-005): the roles' blocked paths and the
	// gateway's routes and forge identity still take a restart.
	refresh := func(next spec.Set) error {
		resources, err := resourcepolicy.Load(next)
		if err != nil {
			return err
		}
		p, err := pipeline.NewCatalog(next.Results)
		if err != nil {
			return fmt.Errorf("daemon: reload the pipelines: %w", err)
		}
		for org, err := range worktree.PoolErrors(next.Results) {
			log.Warn("an org's WorktreePool is refused: its Flights are held", "org", org, "err", err)
		}
		if _, err := bench.RecordGates(ctx, store, "daemon", bench.Gates(next.Admitted())); err != nil {
			return fmt.Errorf("daemon: record the takeover gates: %w", err)
		}
		hosted.mu.Lock()
		hosted.pipelines = p
		worktrees.SetRunways(next.Admitted())
		hosted.mu.Unlock()
		checks.set(next)
		placements.set(next.Admitted())
		revs.set(next.Admitted())
		public.set(next.Admitted())
		sup.SetOrgs(supervise.Configs(next.Admitted()))
		broker.SetResourcePolicy(resources)
		hosted.mu.Lock()
		hosted.supervision = supervise.Configs(next.Admitted())
		hosted.mu.Unlock()
		return nil
	}
	if err != nil {
		return fmt.Errorf("daemon: start the tower: %w", err)
	}
	// A preparation or release a stop cut short is settled before anything is leased: a slot left
	// preparing is recorded as stopped, so its run fails and a retry gets a fresh one, and a
	// finished run's slot is released (LUCY-RUN-007).
	if err := worktrees.Recover(ctx, func(ctx context.Context, run string) (bool, error) {
		ri, err := broker.Run(ctx, run)
		if errors.Is(err, runner.ErrNoRun) {
			return true, nil
		}
		return err == nil && ri.State.Final(), err
	}); err != nil {
		return fmt.Errorf("daemon: recover the worktree pool: %w", err)
	}
	if err := recordResources(ctx, store, set, log); err != nil {
		return err
	}
	backupDir := opts.BackupDir
	switch {
	case backupDir != "":
	case opts.SnapshotDir != "":
		backupDir = filepath.Join(opts.SnapshotDir, "backups") // beside the pre-migration snapshots
	default:
		if backupDir, err = backup.Dir(); err != nil {
			return err
		}
	}
	backupRuns := &backups{store: store, dir: backupDir, own: ownDirs(sock, store.Path(), backupDir), log: log, now: time.Now}
	remoteLns, remoteInfo, err := openRemote(opts, log)
	if err != nil {
		return err
	}
	defer func() {
		for _, rl := range remoteLns {
			_ = rl.Close() // closed by the shutdown already, or never served
		}
	}()
	containers := newContainerSet(store, broker, placements, log)
	srv, err := server.New(server.Options{
		Remote:       func() *api.RemoteInfo { return remoteInfo },
		Backups:      backupRuns,
		Audit:        &auditExports{store: store, own: ownDirs(sock, store.Path(), backupDir), proofs: prfs, now: time.Now},
		Store:        store,
		Version:      opts.Version,
		Log:          log,
		OnShutdown:   func() { stop(errAPIStop) },
		Refused:      pl.Refused,
		Runs:         broker,
		Gateways:     gateways,
		Capabilities: caps,
		Checks:       checks.get,
		Placements:   placements.get,
		Containers:   containers,
		Reviews:      revs,
		Proofs:       prfs,
		PushFacts: (&pushGate{public: public.get, prText: func(ri runner.RunInfo, commit string) (string, string) {
			hosted.mu.Lock()
			st, _ := hosted.tw.Flight(ri.Flight)
			hosted.mu.Unlock()
			return tower.PullRequestText(ri.Goal, st.Acceptance, commit, st.Closes)
		}, proofs: prfs, reviews: revs, store: store, worktrees: worktrees, checks: checks, gates: gates,
			blocked: func(org string) []string { return roles.BlockedPaths(org, string(policy.RoleWorker)) }}).Facts,
		Shadow:      shadowRecorder(store, opts.DBPath, hosted.admitsOrg, log),
		Bench:       &bench.Recorder{Store: store, Known: hosted.admitsOrg, Commits: benchCommits(worktrees)},
		BenchRun:    benchRuns,
		Worktrees:   worktrees,
		CallTimeout: opts.CallTimeout,
		Questions:   server.TowerQuestions{Tower: hosted.tw, Lock: &hosted.mu},
		Approvals:   server.TowerQuestions{Tower: hosted.tw, Lock: &hosted.mu},
		Flights:     hosted.flights,
		Adopt:       hosted.Adopt,
		Respec:      hosted.respec,
		Reload: func(ctx context.Context) (api.ReloadResult, error) {
			return hosted.reload(context.WithoutCancel(ctx), store, opts.ResourcesDir, opts.Dispatch, gate, refresh)
		},
		LastReload: hosted.lastReloadOutcome,
		NewFlight: func(ctx context.Context, p api.FlightNewParams, by string) (api.FlightNewResult, error) {
			return hosted.newFlight(ctx, store, opts.ResourcesDir, p, by, forge.readIssue, opts.Dispatch, gate, refresh)
		},
		Supervisors: func(ctx context.Context) ([]api.SupervisorUsage, error) {
			return hosted.supervisorUsage(ctx, store, opts.Supervise)
		},
		Takeovers: &takeover.Sources{Store: store, Known: hosted.admitsOrg, Runway: hosted.takeoverRunway(worktrees),
			Sandbox: placements.sandbox, RequiredChecks: forge.requiredChecks, HostRuns: broker.LiveOnHost},
		Handback: hosted.handback,
	})
	if err != nil {
		return err
	}
	if _, err := store.Append(ctx, DaemonStream, eventstore.AnyVersion, "daemon",
		Started{Version: opts.Version, APIVersion: api.Version, PID: os.Getpid()}); err != nil {
		return err
	}
	hs := srv.HTTPServer()
	served := make(chan error, 1)
	go func() { served <- hs.Serve(pl) }()
	forgeStarted := make(chan struct{})
	go func() {
		defer close(forgeStarted)
		forge.verify(ctx)
	}()
	var remotes []*http.Server
	for _, rl := range remoteLns {
		rs := srv.HTTPServer()
		remotes = append(remotes, rs)
		go func() {
			if err := rs.Serve(rl); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("the remote transport stopped serving", "addr", rl.Addr().String(), "err", err)
			}
		}()
	}
	// SIGHUP reloads the config, as lucy config reload does (LUCY-POL-005).
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	reloading := make(chan struct{})
	go func() {
		defer close(reloading)
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				r, err := hosted.reload(ctx, store, opts.ResourcesDir, opts.Dispatch, gate, refresh)
				switch {
				case err != nil:
					log.Warn("config reload on SIGHUP failed", "err", err)
				case r.Failed != "":
					log.Warn("config reload on SIGHUP failed: the last good config stays whole", "reason", r.Failed)
				default:
					log.Info("config reloaded on SIGHUP", "applied", r.Applied, "refused", len(r.Refused), "tightened", r.Tightened)
				}
			}
		}
	}()
	expiring := make(chan struct{})
	go func() {
		defer close(expiring)
		expireLeases(ctx, store, broker, caps, log)
	}()
	idling := make(chan struct{})
	go func() {
		defer close(idling)
		containers.runIdle(ctx, opts.IdleEvery, opts.IdleAfter)
	}()
	towering := make(chan struct{})
	go func() {
		defer close(towering)
		hosted.run(ctx, store, poll)
	}()
	backingUp := make(chan struct{})
	go func() {
		defer close(backingUp)
		backupRuns.run(ctx, backupDelay(opts.BackupDelay))
	}()
	tracing := make(chan struct{})
	go func() {
		defer close(tracing)
		if !opts.Traces {
			return
		}
		dir := opts.TraceDir
		if dir == "" {
			dir = filepath.Join(filepath.Dir(backupDir), "traces")
		}
		x := &telemetry.Exporter{Store: store, Dir: dir, Collector: opts.TraceCollector, Version: opts.Version, Log: log}
		if err := x.Run(ctx, traceInterval); err != nil {
			log.Error("telemetry: traces stopped", "err", err)
		}
	}()
	log.Info("lucy daemon serving", "socket", sock, "api", api.Path, "version", opts.Version)
	if opts.OnReady != nil {
		opts.OnReady(sock)
	}

	reason := "signal"
	var serveErr error
	select {
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), errAPIStop) {
			reason = "api"
		}
	case serveErr = <-served:
		reason = "error"
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, rs := range remotes {
		_ = rs.Shutdown(shutdownCtx) // the socket's shutdown below reports a timeout
	}
	if err := hs.Shutdown(shutdownCtx); err != nil {
		log.Warn("graceful shutdown timed out", "err", err)
	}
	stop(nil)
	<-expiring
	<-idling
	<-backingUp
	<-tracing
	<-towering
	<-forgeStarted
	<-reloading
	worktrees.Wait()
	hosted.waitSupervisor()
	revs.wait()
	benchRuns.wait()
	if _, err := store.Append(shutdownCtx, DaemonStream, eventstore.AnyVersion, "daemon",
		Stopped{PID: os.Getpid(), Reason: reason}); err != nil {
		log.Warn("could not record daemon.stopped", "err", err)
	}
	log.Info("lucy daemon stopped", "reason", reason)
	if serveErr != nil && !errors.Is(serveErr, net.ErrClosed) {
		return serveErr
	}
	return nil
}

// expireLeases runs the lease converge loop until ctx ends (LUCY-SPEC-008): it expires runner
// leases that were not renewed in time, at least every ExpiryInterval, so a run whose runner went
// silent is lost and its fence refused (LUCY-RUN-001), and it revokes the capability tokens of every
// run no longer leased under them (LUCY-CRED-003). A change to the log wakes it too, so a finished
// run's token is revoked when its end is recorded, not on the next sweep.
func expireLeases(ctx context.Context, store *eventstore.Store, b *runner.Broker, caps *capability.Issuer, log *slog.Logger) {
	converge.Run(ctx, leaseLoop{b: b, caps: caps, log: log}, store, converge.Options{Resync: ExpiryInterval, MinInterval: time.Second,
		MaxBackoff: ExpiryInterval, Log: log})
}

// leaseLoop is the lease converge loop's body: idempotent, since an expired lease or a revoked token
// is not expired or revoked again. Its two sweeps are independent: a failed expiry still revokes
// ended runs' tokens, and a failure never pushes the next sweep past ExpiryInterval.
type leaseLoop struct {
	b    *runner.Broker
	caps *capability.Issuer
	log  *slog.Logger
}

func (leaseLoop) Name() string { return "leases" }

func (l leaseLoop) Reconcile(ctx context.Context) (time.Time, error) {
	var errs []error
	if n, err := l.b.Expire(ctx); err != nil {
		errs = append(errs, fmt.Errorf("expire runner leases: %w", err))
	} else if n > 0 {
		l.log.Info("runner leases expired", "runs", n)
	}
	if n, err := l.caps.RevokeEnded(ctx); err != nil {
		errs = append(errs, fmt.Errorf("revoke ended runs' capabilities: %w", err))
	} else if n > 0 {
		l.log.Info("capabilities of ended runs revoked", "capabilities", n)
	}
	if err := l.b.ReconcileResourcePacing(ctx); err != nil {
		errs = append(errs, fmt.Errorf("record resource pacing: %w", err))
	}
	return time.Now().Add(ExpiryInterval), errors.Join(errs...)
}

// lastEvent returns the time of the newest event in the log, before this start appends any: when
// the last daemon stopped, recording daemon.stopped, or, had it crashed, no earlier than its last
// record, which a live lease's heartbeats keep recent. It is zero for an empty log.
func lastEvent(ctx context.Context, store *eventstore.Store) (time.Time, error) {
	head, err := store.Head(ctx)
	if err != nil || head == 0 {
		return time.Time{}, err
	}
	evs, err := store.ReadAfter(ctx, head-1, 1)
	if err != nil || len(evs) == 0 {
		return time.Time{}, err
	}
	return evs[0].Time, nil
}

func openStore(ctx context.Context, opts Options) (*eventstore.Store, error) {
	path := opts.DBPath
	if path == "" {
		var err error
		if path, err = eventstore.DefaultPath(); err != nil {
			return nil, err
		}
	}
	reg, err := Registry()
	if err != nil {
		return nil, err
	}
	return eventstore.Open(ctx, path, eventstore.Options{Registry: reg, Projectors: Projectors(), SnapshotDir: opts.SnapshotDir})
}

// loadResources loads the config directory through the same path as `lucy config validate`
// (spec.LoadDir). Refused resources do not stop the daemon: recordResources records them as
// Valid=False and they are not admitted. A directory that cannot be read at all is an error.
func loadResources(dir string) (spec.Set, error) {
	set, dir, err := readResources(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		set = spec.Set{Dir: dir}
	case err != nil:
		return spec.Set{}, fmt.Errorf("daemon: %w", err)
	}
	return set, nil
}

// readResources loads the config directory, the default one when dir is empty, and returns the
// directory it read.
func readResources(dir string) (spec.Set, string, error) {
	if dir == "" {
		var err error
		if dir, err = config.ResourcesDir(); err != nil {
			return spec.Set{}, dir, err
		}
	}
	set, err := spec.LoadDir(dir)
	return set, dir, err
}

// recordResources records each loaded resource's status in the event store, never in the files
// (LUCY-SPEC-003), once the hosted Tower has added each Ready Flight's Dispatched condition. Only
// a changed status is appended.
func recordResources(ctx context.Context, store *eventstore.Store, set spec.Set, log *slog.Logger) error {
	sum, err := spec.Record(ctx, store, "daemon", set)
	if err != nil {
		return fmt.Errorf("daemon: record config status: %w", err)
	}
	level := slog.LevelInfo
	if set.Invalid() > 0 {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, "config loaded", "dir", set.Dir, "resources", len(set.Results), "refused", set.Invalid(),
		"changed", sum.Changed, "removed", sum.Removed)
	for _, r := range set.Results {
		if c, ok := r.Condition(spec.ConditionOverride); ok {
			log.Warn("a QualityGate names an override role other than the owner: lucy lets only the owner override it",
				"resource", r.Namespace+"/"+r.Kind+"/"+r.Name, "detail", c.Message)
		}
	}
	return nil
}

// gatewayRoutes reads each org's credential gateway routes from its SecretStore binding. A binding
// that does not read is logged and left out whole, so that org's gateway forwards nothing.
func gatewayRoutes(store *eventstore.Store, set spec.Set, log *slog.Logger) (*gateway.StoreRecorder, map[string]gateway.Binding, error) {
	byOrg, errs := gateway.Bindings(set.Admitted())
	for _, err := range errs {
		log.Warn("gateway binding refused", "error", err)
	}
	routes := make(map[string][]gateway.Route, len(byOrg))
	for org, binding := range byOrg {
		routes[org] = binding.Routes
	}
	rec := &gateway.StoreRecorder{Store: store}
	if err := rec.SetRoutes(routes); err != nil {
		return nil, nil, fmt.Errorf("daemon: %w", err)
	}
	return rec, byOrg, nil
}

// listen creates the socket and makes it 0600. The runtime dir is 0700, so nobody else can reach
// the socket even in the moment before the chmod.
func listen(path string) (net.Listener, error) {
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("daemon: listen on %s: %w", path, err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false) // Run removes the socket itself, after shutdown
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close() // the chmod error is what matters
		return nil, fmt.Errorf("daemon: chmod %s: %w", path, err)
	}
	return ln, nil
}

// shadowRecorder records shadow mode's imports and replays them (LUCY-RUN-012). Each replay's
// simulated world lives in shadow-replay/, next to the event store and so outside any git work
// tree, and is removed through the path guard afterwards; replays a crash left are removed at
// start. When that directory cannot be set up, imports are still recorded and replays are off.
func shadowRecorder(store *eventstore.Store, dbPath string, known func(string) bool, log *slog.Logger) *shadow.Recorder {
	rec := &shadow.Recorder{Store: store, Known: known}
	if dbPath == "" {
		p, err := eventstore.DefaultPath()
		if err != nil {
			log.Warn("shadow replays are off: no data directory", "err", err)
			return rec
		}
		dbPath = p
	}
	dir, err := filepath.Abs(filepath.Join(filepath.Dir(dbPath), "shadow-replay"))
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	var guard *pathguard.Guard
	if err == nil {
		var home string
		if home, err = os.UserHomeDir(); err == nil {
			guard, err = pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: dir})
		}
	}
	if err != nil {
		log.Warn("shadow replays are off: their directory cannot be set up", "err", err)
		return rec
	}
	dir = guard.Roots()[0].Path // resolved, as the guard checks what it removes against it
	if left, err := filepath.Glob(filepath.Join(dir, "replay-*")); err == nil {
		for _, p := range left {
			if err := guard.RemoveAll(p); err != nil {
				log.Warn("a leftover shadow replay could not be removed", "path", p, "err", err)
			}
		}
	}
	rec.ReplayDir, rec.Guard = dir, guard
	return rec
}

// checkSet holds each Runway's lucy check stages, from the config the daemon runs on
// (LUCY-VAL-001); a refused binding, or one of several for a Runway, is logged and not used.
type checkSet struct {
	log *slog.Logger
	mu  sync.Mutex
	by  map[string]check.Config
}

// set reads each Runway's checks from set's admitted resources and adds each lucy-check binding's
// Checks condition to set, which the daemon then records.
func (c *checkSet) set(set spec.Set) {
	by, conds := check.Bindings(set.Admitted())
	for i, res := range set.Results {
		if res.Resource == nil {
			continue
		}
		cond, ok := conds[res.Resource.ID()]
		if !ok {
			continue
		}
		set.Results[i].Conditions = append(set.Results[i].Conditions, cond)
		if cond.Status != spec.True {
			c.log.Warn("lucy-check binding not used: its Runway has no checks, and its pull requests wait for the owner",
				"binding", res.Resource.ID(), "reason", cond.Reason, "detail", cond.Message)
		}
	}
	c.mu.Lock()
	c.by = by
	c.mu.Unlock()
}

func (c *checkSet) get(org, runway string) (check.Config, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg, ok := c.by[org+"/"+runway]
	return cfg, ok
}

// publicOrgs holds each org's public-text lint config, from the admitted Airspaces (LUCY-VAL-011).
type publicOrgs struct {
	mu   sync.RWMutex
	orgs map[string]publictext.Org
}

func (p *publicOrgs) set(rs []spec.Resource) {
	orgs := publictext.Orgs(rs)
	p.mu.Lock()
	p.orgs = orgs
	p.mu.Unlock()
}

func (p *publicOrgs) get(org string) publictext.Org {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.orgs[org]
}

// benchCommits says whether lucy's own bare clone of a Runway's repository holds a commit, for the
// validation benchmark (LUCY-VAL-008): it reads only that clone, and never fetches, pushes or
// touches a working copy.
func benchCommits(worktrees *worktree.Source) bench.Commits {
	return func(ctx context.Context, org, runway, c string) error {
		if !worktrees.Runway(org, runway) {
			return bench.ErrUnknownRunway
		}
		dir, ok := worktrees.GitDir(org, runway)
		if !ok {
			return fmt.Errorf("the Runway %s/%s has no clone of its repository yet", org, runway)
		}
		if !fullSHA.MatchString(c) {
			return fmt.Errorf("%q is not a full commit id", c)
		}
		if _, err := gitOut(ctx, dir, "cat-file", "-e", "--end-of-options", c+"^{commit}"); err != nil {
			return fmt.Errorf("the clone has no commit %s", c[:12])
		}
		return nil
	}
}

// openRemote opens the remote transport's listeners when the owner named addresses (LUCY-VIEW-006):
// each must be loopback or a tailnet address, and the daemon's certificate is made once and kept.
// It returns none, and no info, when the transport is off.
func openRemote(opts Options, log *slog.Logger) ([]*server.RemoteListener, *api.RemoteInfo, error) {
	if len(opts.RemoteListen) == 0 {
		return nil, nil, nil
	}
	binds, err := remote.Binds(opts.RemoteListen)
	if err != nil {
		return nil, nil, fmt.Errorf("daemon: config.toml [remote] listen: %w", err)
	}
	dir := opts.RemoteDir
	if dir == "" {
		data, err := eventstore.DataDir()
		if err != nil {
			return nil, nil, err
		}
		dir = filepath.Join(data, "remote")
	}
	var ips []netip.Addr
	for _, b := range binds {
		ips = append(ips, b.Addr())
	}
	cert, err := remote.LoadOrCreate(dir, ips, time.Now())
	if err != nil {
		return nil, nil, fmt.Errorf("daemon: the remote transport's certificate: %w", err)
	}
	info := &api.RemoteInfo{Fingerprint: cert.Fingerprint, NotAfter: cert.NotAfter.UTC(), Listen: []string{}}
	var lns []*server.RemoteListener
	for _, b := range binds {
		ln, err := net.Listen("tcp", b.String())
		if err != nil {
			for _, l := range lns {
				_ = l.Close() // the start failed; nothing was served
			}
			return nil, nil, fmt.Errorf("daemon: the remote transport cannot listen on %s: %w", b, err)
		}
		lns = append(lns, server.NewRemoteListener(ln, cert.TLS, server.DefaultMaxConns))
		info.Listen = append(info.Listen, ln.Addr().String())
	}
	log.Info("remote transport listening", "addresses", info.Listen, "fingerprint", cert.Fingerprint)
	return lns, info, nil
}
