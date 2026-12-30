---
id: tech-sandbox-pilots
title: Pilots in the org's container
status: active
version: 10
owner: ar4mirez
requirements: [LUCY-SBX-001, LUCY-SBX-002]
---

# Pilots in the org's container

How a Pilot runs inside its org's berth container ([D16](../decisions/D16-pilots-in-berth-containers.md),
slice 18), built on the provider seam, the guard and berth's supervised processes of
[sandbox](sandbox.md): the I/O shim, the runner's container path, the run's git and gateway
sockets, managed checkouts, placement proven by the daemon, a contained run's checks and what the
container protects.

- **The I/O shim** (slice 18). A berth supervised process has no stdin, so a run's Pilot process
  in the container is `lucy pilot-io --socket <run's I/O socket> -- <the harness>`. It dials the
  run's I/O socket, mounted from the host, and sends its placement token (the file
  `BERTH_PLACEMENT_FILE` names). It starts the harness only once the runner verified the token, and
  then relays the harness's stdin, stdout and stderr, a stop and its exit code as frames
  (`internal/pilotio`: a kind byte, a 4-byte length, at most 1 MiB). A refused placement starts
  nothing. The runner's side serves one session: the first connection that proves its placement.
  Each connection's handshake runs on its own, so a silent connection holds back no shim; either
  side waits 30s for the handshake. The socket is removed once that session
  holds, and every other connection is closed, so no other connection reaches the run. A program
  killed by a signal exits 128 plus that signal. When the harness exits, the shim kills what is
  left in its process group, tells the runner the harness's exit code, and relays its output to
  the end before the final exit code. If a descendant that left the group holds the output, the
  runner ends the session itself once nothing has arrived for 30s after the harness exited. A
  SIGTERM, SIGINT or SIGHUP to the shim kills the harness's group. A stop sends
  SIGTERM, and 5s later the shim kills the group and hangs up if the run has not ended. Stdin is
  queued, so a harness that does not read it holds up neither a stop nor a hang-up. The
  harness's environment does not carry `BERTH_PLACEMENT_FILE`.

- **The run's variables come over the socket.** A Pilot's `LUCY_RUN`, `LUCY_RUN_ORG`,
  `LUCY_RUN_PROJECT`, `LUCY_RUN_FLIGHT`, `LUCY_RUN_GENERATION`, `LUCY_RUN_GOAL` and `LUCY_RUN_BASE`
  are not variables of the process berth starts. For an org with mediated credentials berth
  classifies those and refuses a value that looks like a credential, which a long flight name, a
  commit id or a goal naming `$VAR/path` can. The runner sends them with its answer to the proven
  placement (`pilotio.Listener.RunEnv`), and the shim adds them to the harness's environment,
  accepting no other name. berth is given only fixed switches and paths lucy builds: the harness
  adapter's, the model route's two and `LUCY_RUN_GATEWAY`. The probe and check processes get no
  variable at all. Since berth no longer reads the run's words, the runner refuses to start a Pilot
  when one of them has the shape of a known token, a private key or a URL's password. It judges by
  shape only, so a secret of no known shape is not caught. The shim's `--run-env` flag marks the
  protocol: a `lucy` in the container older than the runner refuses it, and the probe then fails
  before the goal is handed out, so upgrade the container's `lucy` with the runner.

- **The runner's container path** (slice 18). With `runner.ContainerPlacement` set, the runner, on
  the host, starts a harness run's Pilot in its org's container. It runs `lucy pilot-io --socket
  <mount>/<process>.io -- claude ...` as a supervised process named from the run (`lucy-` and 12 hex
  digits), with a placement token, the harness's own variables and its gateway socket's path. No host path,
  home, `PATH`, scratch directory or host gateway socket reaches it. The runner verifies the shim's token
  with the provider's keys and places it against the org's container as it runs now. Then it drives
  the harness over the run's I/O socket as it does a host child: the protocol, the flight recorder,
  questions and results. A prompted file tool's path is checked lexically under the Pilot's working
  directory in the container. An org's container holds one live run (below). A run with a
  checkout gets it through the run's git socket (below). The process is removed when the run ends.

- **Local fixtures on the host.** Seed a local bare Git repository under lucy's data directory
  or the system temporary directory and set the Runway's `spec.fixtureRemote` to that repository
  as an absolute path or hostless `file://` URL. Use a host runner for the fixture workflow.
  It stages and commits in the leased fixture checkout under recorded policy clearance. The
  existing push gate controls delivery to the fixture's run branch. See the
  [daemon runbook](../runbooks/daemon.md#fly-a-local-fixture) for setup.

- **One live run per org container** (D17). The daemon enforces it at lease, across every runner
  process: while a run of an org leased to a runner placed in a container is live, `runner.lease`
  refuses every runner placed in a container a run of that org (`runner.ErrContainerBusy`, the
  API's `container_busy` error, -32012). The check and the lease are one store transaction. The
  daemon's error names the live run and its runner; the API answers `container_busy` with its
  fixed message. The refusal adds nothing to the log beyond the lease call's own `api.command`
  record, and the runner takes it as lease again later. As for a hold,
  `runner.queued` counts such a runner none of that org's runs while one is live, so a waiting
  runner never leases and adds nothing to the log; the refusal is the backstop for a run leased
  between its poll and its lease. A lease that has run out but is not yet recorded as expired still
  counts. A run frees its org's container when it ends in any way: finished, expired or replaced
  by a newer generation. The live runs are the broker's projection of the log, so a restarted
  daemon keeps the rule. Validation runs count, and host runs do not. The runner's own refusal of a
  second live run in its org's container (`ContainerPlacement`) stays as a second check.

- **The git socket** (slice 18). A container run's checkout is made in the container from the run's
  git socket, never from the real repository. On the host, `gitsock.Prepare` makes the run's two
  repositories. The export repository holds the base commit as the run's branch and only its
  history. Fetching any other commit by id is refused: no SHA-1 in a want, no tip, no filter. The
  quarantine repository borrows the export's objects and checks every object it receives. Its
  pre-receive hook accepts the run's own branch only and never a delete. `gitsock.Serve` takes one
  service per connection: `git-upload-pack` of the export, `git-receive-pack` into the quarantine,
  and nothing else. It bounds what the Pilot can make the host store or run: a push of at most
  256 MiB, a quarantine of at most 1 GiB across pushes, 4 connections at once, and 10 minutes per
  served git. A push stays the pack it came as, never unpacked into loose objects, so the only
  growth past the pack's size is the bases `--fix-thin` appends, which the export's size bounds. No
  gc runs in the quarantine. Every served git runs through the hidden `lucy git-limit`, which execs
  `/bin/sh` to bound its address space to 2 GiB (`ulimit -v`, RLIMIT_AS) and exec git, so a few
  bytes of delta cannot make it take gigabytes. The shell sets the bound, not lucy, whose Go runtime
  could need memory past it before the exec. macOS does not enforce that bound, so there a push is refused. Serve gives every
  refusal to its `OnRefuse` callback, and returns only once its connections have ended.
  `gitsock.CheckSizes` holds every file a push brings since the run's base, in any of its commits,
  to 100 MiB each and 1 GiB in all, from the sizes git records, before the host takes it. In the container, git reaches it through its `ext::` transport,
  `ext::lucy git-relay <socket> %S` with `protocol.ext.allow=always`. A pushed commit becomes the
  run's branch only when lucy's push gate clears it, from the host.

- **Managed checkouts** (berth 0.17.0). Under berth's default `REPO_POLICY=enforce`, a sweep moves
  any workspace folder that is not a registered repository to quarantine, and Claude's hook refuses
  work in it. lucy keeps that policy and registers what it makes. Every directory of a run in the
  container is named `lucy-<12 hex of the Runway>-<12 hex of the run>` (`sandbox.CheckoutPrefix`),
  then `-<generation>` for the Pilot's checkout or `-c<n>` for a check's. Before a Pilot or a
  validation run makes one, the runner registers the Runway's prefix with berth, `PUT
  /v1/orgs/{org}/checkouts/{prefix}`, the API of `berth repo checkouts add`: the Runway's
  `spec.repository`, the container's `lucy` as the relay, and the runner's `--mount-dir` as the
  socket directory. It writes only when the entry is missing or differs, so an upgrade that moves
  the container's `lucy` replaces it at the next run. It registers no repository: berth refuses one
  the org has not registered, and the run fails to start with berth's `repo add` command. The
  repository is read from the runner's `--resources` at each run. A Runway with no repository (a
  local fixture) registers nothing. `lucy preflight` checks each entry
  ([preflight](preflight.md)).

- **A container run's checkout** (slice 18). For a run whose lease names a checkout, the runner
  makes the run's git socket from its work tree on the host, at the base on the run's branch. It
  serves the socket, at `<mount>/<process>.git`, only once the shim proved its placement. The
  shim reserves `<work>/<dir>-<generation>` after placement, `<dir>` being the run's directory
  name above. It refuses an existing entry.
  It starts `lucy pilot-checkout --git <socket> --dir <dir> --prepared -- claude ...`, which clones
  the base into the empty directory and becomes the harness there. The Pilot is told to commit and
  run `git push origin HEAD` before it ends a turn. Before lucy check, the runner takes the commit the
  Pilot last pushed into the work tree on the host. It takes only a commit on the base whose files
  since the base `CheckSizes` allows, checked before anything is fetched, then fetched by its id
  with every object checked. A commit it refuses stops the run for the owner (push held). Review and
  the push gate then run in that work tree as for a run on the host. The repository's instructions
  come from it too. No check stage runs on the host, where it would run the Pilot's code as the
  daemon's user. The run's checks run in the org's container (below). The git socket's refusals are
  the run's events. The socket is closed, and every git it served has ended, before the run's
  scratch directory goes. After the harness exits, the shim removes the checkout it reserved (a
  [retained checkout](resource-policy.md#kept-container-checkouts) only on the runner's word), by
  the same guarded removal as a check's (`pathguard.RemoveCheckout`): only that directory, strictly
  inside the working directory and named for the run and generation, never following a symlink in
  it. Meanwhile it tells the host it is still at it, so the session's idle bound after the
  program's exit does not end the run, and only then reports the exit. A refusal is reported on
  the run's stderr, the run's outcome unchanged. The checkout holds nothing lucy still needs: the
  runner took the Pilot's pushed commit at the end of each turn, before the harness could exit. A
  stopped run's shim stays connected to remove it, unless its program has not exited 30 seconds
  after the stop. A lost run whose shim was killed first leaves its checkout; the org's next Pilot
  run with a checkout sweeps every `lucy-<hex>-<hex>-<n>` directory (or an earlier lucy's
  `lucy-<hex>-<n>`) but its own from the working directory, by the same removal, before it
  reserves its own. A run without a checkout sweeps
  nothing, so until such a run comes a lost run's checkout stays readable to the org's runs
  without one. Only one run lives in an org's container, so none of them is live. The container's lucy must support the checkout flags.

- **Placement, proven by the daemon** (slice 18). A runner placed in a container stays on the host:
  its lease proves nothing, so it carries no capability, goal or worktree slot
  (`Lease.Deferred`). The runner starts a probe (`runner.ProbeName`, `lucy pilot-io -- lucy
  pilot-checkout --relay`, which prints where the container's `lucy` is) in the org's container
  first (`ProcessExecutor.Place`), and the daemon's answer to its
  proven placement carries the goal and the run's slot, reserved then. When a process of the run
  (its probe, its Pilot, or a check process) sends its placement token
  over its I/O socket, the runner, with `ContainerPlacement.Placer` set, asks the daemon with
  `runner.placed` (runner, run, fence, process, token). The daemon verifies the token with the
  org's own Sandbox binding (`berth.Open`, from the config it runs on): the provider's keys, the
  org's container as it runs now, and the process's name, which is the run's Pilot
  (`runner.ProcessName`) or one of its check processes (`-c<n>`). It records `run.placed`, and the
  runner answers Ready only then. The Pilot is placed once per lease, and that answer carries the
  run's gateway capability, so no token of an unplaced container run exists. A refused token is
  `placement_proof`, and an org with no usable Sandbox binding answers unavailable. Without a
  Placer the runner verifies the token itself, for local fixtures and tests.

- **The run's gateway socket, and the peer check** (slice 18). A container run's gateway socket
  is `<runs>/<process>.gw`, named to the Pilot by its path in the container, `LUCY_RUN_GATEWAY`. It
  forwards to the org's gateway socket with the capability the Pilot's placement gave the run,
  renewed by heartbeats, and drops any the Pilot sent, as a host run's does. The harness's model
  calls go over it too ([the model route](gateway.md#the-model-route)), so the container needs no
  model key or login. When the shim's
  placement is proven, the runner reads the shim's mount namespace (`internal/peerns`: the peer's
  pid from `SO_PEERCRED`, then `/proc/<pid>/ns/mnt`; on Linux 6.5 and later the peer's pidfd from
  `SO_PEERPIDFD` must name that pid and still be alive after the read). Only then does it serve the
  run's gateway and git sockets, and every check process's git socket, and only to peers in that
  namespace. A connection from any other namespace is closed and recorded. This keeps out other
  host processes that connect by accident or naively. A process of the daemon's own uid acting
  deliberately is not stopped: it can enter a rootless container's namespaces, ptrace a process in
  it, or, on a kernel without `SO_PEERPIDFD`, race a pid reused in the container; it can already
  open the daemon's socket. Nor does the check guard against the Pilot: every process in the
  container shares the namespace, and the Pilot is contained by what is mounted into it. Only Linux
  reports a peer's process, so container placement is refused elsewhere
  (`runner.ErrContainerUnsupported`), and `lucy runner --placement container` says so at start.
- **`lucy runner --placement container`.** It needs `--harness` and `--runs-dir`, the host
  directory the owner mounted into the org's container at `--mount-dir` (`/run/berth-mounts/lucy`
  by default). It opens berth, for the supervised processes, from the org's Sandbox binding in the
  resources the daemon loads (`--resources`, the default directory when empty; `sandbox.Providers.OpenOrg`),
  and starts only if the org has exactly one that opens. `--berth-socket` names berth's socket
  instead, as an explicit override. The binding is the runner's way in only: the daemon proves each
  process's placement (`runner.placed`) against its own binding, so a runner pointed at another berth
  gets no placement. The Pilot's checkout goes under `--container-work` (`/workspace` by default).
  The harness program in the container is `claude` unless one follows `--`.

- **A contained run's checks** (slice 18). A container run's checks, and a validation run's on a
  runner that places real work in containers (a bot's head), run in the org's container, never on
  the host. `check.Runner` hashes the work tree on the host and asks the daemon's cache, as for a
  run on the host. Only the stages the cache does not answer go to a `check.StageRunner`, the
  runner's `containerChecks`. Each time, it starts a supervised process of its own there, named
  `<process>-c<n>` and placed and verified as the Pilot's is:
  `lucy pilot-io -- lucy pilot-checkout --git <socket> --dir <work>/<dir>-c<n>/src -- lucy check-stages --root <work> --fresh`.
  Its checkout is of the work tree's HEAD on the host. It comes from a git socket of its own
  (`gitsock.PrepareExport`), which serves fetch of that commit only, refuses every push, and is
  served only once the process's placement is proven. `lucy check-stages` makes the check's own
  `home`, `tmp` and `cache` beside `src`, each new and empty, and refuses to run anything when the
  check's directory is not a real directory holding only `src`, a directory, or when one of them is
  already there (`check.ServeCheck`, `check.FreshEnv`). A `lucy` that does not make them takes
  `--root` alone and refuses the call, so its results never come back. It reads the stages as JSON
  on stdin, runs them with a scrubbed environment whose `HOME`, `TMPDIR`, XDG base directories and
  Go, npm and pip caches point into those. It keeps berth's fixed loopback proxy settings for
  package downloads where the image provides them. It writes the results as JSON and removes the
  check's directory `<dir>-c<n>`, checkout and fresh directories with it, only a real directory
  strictly inside `--root` (symlinks resolved), named `lucy-<hex>-<hex>-c<n>` and holding neither / nor
  the home directory, never following a symlink in it, and first giving its owner access to
  directories that lack it, as Go's module cache leaves them; otherwise it keeps it and says why on
  stderr, with the results and exit status unchanged. The runner removes the call's export
  repository on the host once its git socket has ended. From them the runner takes each stage's
  outcome, exit status, output tail and duration only. It keys and keeps them from its own hash of
  the work tree. A result for another stage, or with an unknown outcome, is an error result, and a
  count that does not match fails the check. A validation run holds its org's container while it
  runs, as a Pilot run does.

- **The run's egress** ([egress](egress.md)). While a run holds its org's container, the runner
  narrows the container's network to the Runway's `spec.egress` before a Pilot or check starts
  and lifts it at release. Both the berth server and running image must support held narrowings.
  The run records any compatibility fallback. `--require-egress` requires a confirmed hold.

- **What the container protects** (slice 18). What holds, what is left and what CI's
  `pilot-isolation` job proves are in [SECURITY.md](../../SECURITY.md#pilot-isolation).
