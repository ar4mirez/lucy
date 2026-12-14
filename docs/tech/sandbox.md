---
id: tech-sandbox
title: The org sandbox and the runtime seam
status: active
version: 20
owner: ar4mirez
requirements: [LUCY-SBX-001, LUCY-SBX-002, LUCY-SBX-003, LUCY-SPEC-016]
---

# The org sandbox and the runtime seam

How lucy runs an org's container (TECH.md section 6). The seam is `internal/sandbox`; berth, the
first provider, is `internal/sandbox/berth` ([D3a](../decisions/D3a-berth-sandbox.md)).

- **Provider.** A `sandbox.Provider` runs org containers: it reads an org's container (`Status`)
  and runs an operation on it (`Do`: `up`, `restart` or `down`), without deciding anything itself.
  It is the ai-sdlc `Sandbox` interface (LUCY-SPEC-016): an `AdapterBinding` resource with
  `interface: Sandbox` names the provider's `type`, the major `version` of its contract and its
  `config`, and `sandbox.Providers` opens it. A new runtime, a cloud runner say, is a new provider
  type registered there; nothing in the core changes (LUCY-SBX-002). A binding's config never holds
  a credential.
- **The guard.** Nothing calls a provider's `Do` but `sandbox.Sandbox`, because each operation
  stops the work running in the container. It lists the sessions live in the org's container (the
  runner broker's leased runs placed there, `runner.Broker.LiveInContainer`; a lease that has run
  out but is not yet recorded as expired still counts) and asks the policy engine with the
  `container` action kind and those sessions as facts. The decision is recorded on the `policy`
  stream and a `sandbox.requested` event on `sandbox/<org>` before the provider is called, and
  what the provider did is recorded as `sandbox.acted`. With no live session the operation is
  cleared; with live sessions it is holding, and `Confirm` records the owner's confirmation
  (`sandbox.confirmed`, actor `owner`): an approval bound to that operation on that container and
  to exactly the sessions the owner was shown, so a session that starts or ends since makes it
  lapse, and a cleared request retires every earlier confirmation of that operation, used or not.
  Only the daemon and the owner may ask; an agent's request is denied (LUCY-SBX-003). One operation
  runs at a time.
- **The hold.** A cleared `restart` or `down` first holds the container in the runner broker
  (`runner.Broker.HoldContainer`): one store transaction checks that the container's live sessions
  are still exactly those decided on and records `container.held` on `container/<org>`. If they
  changed, nothing is recorded or done and the requester asks again. While held, the broker leases
  no run of that org to a runner placed in a container: such a runner is given the oldest queued run
  of an org that is not held, and when every queued run's org is held it is refused with a typed
  "sandbox busy" refusal (`runner.ErrSandboxBusy`, the API's `sandbox_busy` error, -32007, on
  `runner.lease`), which the runner takes as lease again later. That refusal is the backstop for a
  hold set between a runner's poll and its lease: `runner.queued`, asked with the runner's
  placement, counts a runner placed in a container none of a held org's runs, so an idle one never
  leases and adds nothing to the log while the hold lasts. Host runners are not held. The Sandbox records `container.released` once the
  provider is done, whether it succeeded or failed. The hold is a projection of the log, so a
  daemon restart rebuilds it, and it expires after `sandbox.HoldTTL` (15 minutes, which also bounds
  the provider's operation), so a daemon that dies mid-operation cannot leave it stuck. `up` needs
  no hold: no runner is inside a stopped container. `sandbox.acted` and the release are recorded
  even when the request's context ended, since the provider may already have acted.
- **berth.** The provider talks to berth only through berth's documented HTTP API v1, on its Unix
  socket (no token: only its owner can open it) or over TLS with a bearer token. It reads
  `GET /v1` (`berth.api/v1`) and an org's sheet `GET /v1/orgs/{org}` (`berth.info/v1`: `running` or
  `stopped`), and runs `POST /v1/orgs/{org}/{up,restart,down}` with berth's own confirmation,
  `confirm` set to the org's name, which it sends only when the guard has cleared the operation.
  Failures are `berth.error/v1` documents, mapped onto the sandbox's errors (404 not found, 401 and
  403 refused, 409 not in a state for this, 5xx unavailable). An answer of another schema version, an unknown state,
  an answer for another org, an error without its document or a body over 1 MiB is refused as a
  contract break, never guessed at. Its binding takes `socket` only, for now.
- **The contract.** `internal/sandbox/berth/testdata/berth-api-v1.json` is an unchanged excerpt of
  berth's OpenAPI document with the operations lucy uses: the org's state and its up, restart and
  down; and, for slice 18 ([D16](../decisions/D16-pilots-in-berth-containers.md)), its supervised
  processes, socket mounts, tool pins and placement keys. The excerpt comes from berth v0.14.0. The
  tests check every request the client sends against its request schemas, and every answer of the
  fake berth server (`berthtest`, which also applies berth's documented rules: unknown arguments, a
  missing `confirm`, a read-only server) against its response schemas. Unit tests use only the fake;
  CI's `pilot-isolation` job runs a real berth 0.14.0.

- **Supervised processes and placement** (slice 18, [D16](../decisions/D16-pilots-in-berth-containers.md)).
  A provider that offers them is a `sandbox.Processes`: it starts, reads and stops a named process in
  an org's running container (berth's never restarts a Pilot's), lists the org's socket mounts and
  pinned tools, and lists the keys that verify its placement tokens. `sandbox.VerifyPlacement` checks
  a token as berth's decision 216 defines it: a compact JWS, alg EdDSA, typ `berth-placement+jwt`,
  signed by a listed key not past its `not_after`, issued by berth, good for at most 15 minutes and
  not expired. `sandbox.CheckPlacement` then places it: the org and process named, and the
  container's `started_at` the org's sheet reports now, so a token from a recreated container does
  not count. The fake berth signs its tokens with a fixed test key.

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

- **The runner's container path** (slice 18). With `runner.ContainerPlacement` set, the runner, on
  the host, starts a harness run's Pilot in its org's container. It runs `lucy pilot-io --socket
  <mount>/<process>.io -- claude ...` as a supervised process named from the run (`lucy-` and 12 hex
  digits), with a placement token and only lucy's run variables and the harness's own. No host path,
  home, `PATH`, scratch directory or gateway socket reaches it. The runner verifies the shim's token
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

- **A container run's checkout** (slice 18). For a run whose lease names a checkout, the runner
  makes the run's git socket from its work tree on the host, at the base on the run's branch. It
  serves the socket, at `<mount>/<process>.git`, only once the shim proved its placement. The
  shim reserves `<work>/<process>-<generation>` after placement. It refuses an existing entry.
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
  scratch directory goes. After the harness exits, the shim removes the checkout it reserved, by
  the same guarded removal as a check's (`pathguard.RemoveCheckout`): only that directory, strictly
  inside the working directory and named for the run and generation, never following a symlink in
  it. Meanwhile it tells the host it is still at it, so the session's idle bound after the
  program's exit does not end the run, and only then reports the exit. A refusal is reported on
  the run's stderr, the run's outcome unchanged. The checkout holds nothing lucy still needs: the
  runner took the Pilot's pushed commit at the end of each turn, before the harness could exit. A
  stopped run's shim stays connected to remove it, unless its program has not exited 30 seconds
  after the stop. A lost run whose shim was killed first leaves its checkout; the org's next Pilot
  run with a checkout sweeps every `lucy-<hex>-<n>` directory but its own from the working
  directory, by the same removal, before it reserves its own. A run without a checkout sweeps
  nothing, so until such a run comes a lost run's checkout stays readable to the org's runs
  without one. Only one run lives in an org's container, so none of them is live. The container's lucy must support the checkout flags.

- **Placement, proven by the daemon** (slice 18). A runner placed in a container stays on the host:
  its lease proves nothing, so it carries no capability, goal or worktree slot
  (`Lease.Deferred`). The runner starts a probe (`runner.ProbeName`, `lucy pilot-io -- lucy
  version`) in the org's container first (`ProcessExecutor.Place`), and the daemon's answer to its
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
  renewed by heartbeats, and drops any the Pilot sent, as a host run's does. When the shim's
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
- **`lucy runner --placement container`.** It needs `--harness`, `--berth-socket` (berth's API, for
  the supervised processes), and `--runs-dir`, the host directory the owner mounted into the org's
  container at `--mount-dir` (`/run/berth-mounts/lucy` by default). The Pilot's checkout goes
  under `--container-work` (`/workspace` by default). The daemon proves each process's placement
  (`runner.placed`). The harness program in the container is `claude` unless one follows `--`.

- **A contained run's checks** (slice 18). A container run's checks, and a validation run's on a
  runner that places real work in containers (a bot's head), run in the org's container, never on
  the host. `check.Runner` hashes the work tree on the host and asks the daemon's cache, as for a
  run on the host. Only the stages the cache does not answer go to a `check.StageRunner`, the
  runner's `containerChecks`. Each time, it starts a supervised process of its own there, named
  `<process>-c<n>` and placed and verified as the Pilot's is:
  `lucy pilot-io -- lucy pilot-checkout --git <socket> --dir <work>/<process>-c<n>/src -- lucy check-stages --root <work> --fresh`.
  Its checkout is of the work tree's HEAD on the host. It comes from a git socket of its own
  (`gitsock.PrepareExport`), which serves fetch of that commit only, refuses every push, and is
  served only once the process's placement is proven. `lucy check-stages` makes the check's own
  `home`, `tmp` and `cache` beside `src`, each new and empty, and refuses to run anything when the
  check's directory is not a real directory holding only `src`, a directory, or when one of them is
  already there (`check.ServeCheck`, `check.FreshEnv`). A `lucy` that does not make them takes
  `--root` alone and refuses the call, so its results never come back. It reads the stages as JSON
  on stdin, runs them with a scrubbed environment whose `HOME`, `TMPDIR`, XDG base directories and
  Go, npm and pip caches point into those, and writes their results as JSON. Then it removes the
  check's directory `<process>-c<n>`, checkout and fresh directories with it, only a real directory
  strictly inside `--root` (symlinks resolved), named `lucy-<hex>-c<n>` and holding neither / nor
  the home directory, never following a symlink in it, and first giving its owner access to
  directories that lack it, as Go's module cache leaves them; otherwise it keeps it and says why on
  stderr, with the results and exit status unchanged. The runner removes the call's export
  repository on the host once its git socket has ended. From them the runner takes each stage's
  outcome, exit status, output tail and duration only. It keys and keeps them from its own hash of
  the work tree. A result for another stage, or with an unknown outcome, is an error result, and a
  count that does not match fails the check. A validation run holds its org's container while it
  runs, as a Pilot run does.

- **What the container protects** (slice 18). What holds, what is left and what CI's
  `pilot-isolation` job proves are in [SECURITY.md](../../SECURITY.md#pilot-isolation).

- **The owner's confirmation.** The `sandbox_held` projection keeps, per org and operation, the
  latest request that waits on the owner: the decision, its outcome (holding, or denied when an
  earlier confirmation lapsed) and the sessions it would stop. `sandbox.held` (scope `read`) lists
  them and `sandbox.confirm` (scope `decide`, a recorded command) confirms one by its decision: a
  decision a newer request has replaced is refused, so the owner confirms only sessions they were
  shown. `lucy sandbox held` and `lucy sandbox confirm <org> <op> <decision>` are the CLI. A
  confirmation does not touch the container; the daemon's next request is cleared on it. The daemon
  does not yet give this guard a Sandbox, so nothing is held and a confirmation is `unavailable`.

- **Idle orgs.** `Sandbox.StopIdle` stops an org's container that is running and has had no
  work for the idle time (30 minutes by default): no run of the org is queued or live in its
  container (`runner.Broker.OrgActivity`; a session on this machine does not count), and the
  latest moment one of its runs did something or ended is that long ago. The stop is the
  daemon's ordinary guarded `down`, so a session that started since the check holds it for the
  owner, and the container is held while it stops. Only a container lucy started is stopped:
  of lucy's operations on it (on `sandbox/<org>`) whose `sandbox.acted` has no error, the latest
  `up` or `down` must be an `up`, and the idle time counts from the later of that `up` and the
  org's last work. A successful `restart` keeps it lucy-started, and a failed operation changes
  nothing, so a failed idle stop is tried again on the next check under the same rules. When
  lucy's latest successful one is a `down`, or there is none, a running container was started by
  someone else and may hold work lucy does not know of: it is left alone and reported as
  `not_started_by_lucy`. A stopped container and a busy one are left alone too, and nothing is
  recorded for any of these. Seeing a restart of a container
  lucy started, made outside lucy, needs when the container started: berth's org state now
  reports `started_at`, which the binding reads into `Status.StartedAt`
  but the idle stop does not use yet. `StopIdleOrgs` checks only the orgs it is given, those whose Sandbox binding lucy
  holds, never another.

## Not built yet

- TODO(LUCY-SBX-001): the daemon opens an org's Sandbox binding only to verify placement
  (`runner.placed`). Its guarded `up`, `restart` and `down` and the idle stop on a timer are not
  wired to it, so the daemon changes no live container. `lucy runner` opens berth from
  `--berth-socket`, not from the binding (LUCY-SBX-002).
- TODO(LUCY-SBX-001): the provider's `up`, `restart` and `down` are proven against the fake only.
  CI's `pilot-isolation` job uses a real berth 0.14.0 for supervised processes, placement keys and
  the container's status.

berth v0.14.0 provides the Sandbox operations lucy's container Pilots use
([D16](../decisions/D16-pilots-in-berth-containers.md)). berth's `GET /v1` document's schema name, `berth.api/v1`, is
served but not written in berth's docs.
