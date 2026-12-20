---
id: security
title: "lucy: security policy and model"
status: active
version: 48
owner: ar4mirez
requirements: [LUCY-SEC-004, LUCY-SEC-003, LUCY-SEC-002, LUCY-REPO-008, LUCY-POL-001, LUCY-CRED-005, LUCY-SBX-001]
---

# lucy: security policy and model

## Reporting a vulnerability

Please report vulnerabilities privately: open the repository's **Security** tab and choose **Report a vulnerability**
(https://github.com/ar4mirez/lucy/security/advisories/new). Do not open a public issue, PR or
discussion for a suspected vulnerability.

Include what you found, how to reproduce it, the version or commit, and the impact you expect. You
will get an acknowledgement, a fix or mitigation plan, and credit in the advisory if you want it.
lucy is pre-release (0.x): only `main` is supported.

## Model

lucy runs untrusted agents on behalf of one owner across several isolated orgs. Its design follows
from a STRIDE threat model over eight trust boundaries, recorded as decision
[D12](docs/decisions/D12-threat-model.md):

1. Owner surfaces to the daemon (CLI, TUI, dashboard, MCP, paired devices)
2. The daemon (API, policy engine, event store)
3. Runners and berth containers
4. The per-org credential gateway
5. Agents (harness sessions)
6. The forge (GitHub)
7. Client content (repos, issues, PR comments, emails, dependencies)
8. lucy's own build and release pipeline (repository, CI, dependencies, releases)

The controls that answer most of those threats:

- **LLM proposes, policy disposes.** Deterministic policy authorizes every privileged action; agent
  text never does (LUCY-POL-001).
- **Credential-free agents.** Tokens live in a per-org gateway outside the agents' container; no
  token is ever inside a container (LUCY-CRED-005). The gateway adds a token only to an allowlisted
  method and path on an `https://` upstream, refuses private, link-local and metadata addresses,
  never follows a redirect, scrubs an echoed token from the answer (asking only for unencoded,
  whole answers and refusing an encoded one) and fails closed. It runs as its own process and
  records every request through the daemon, which decides each credential use from its own routes.
  The one exception is the daemon's own unchanged pull request polls, recorded on change
  ([gateway](docs/tech/gateway.md)).
- **A container per org** for real work ([Pilot isolation](#pilot-isolation)), delete guards, a
  synthetic HOME per org on the host.
- **Tamper-evident audit:** a hash chain (RFC 8785 + SHA-256) of every privileged action, naming the
  rule, actor and decision.
- **Nothing public by default:** loopback and tailnet only, TLS, paired devices with hashed, scoped,
  revocable credentials.
- **Supply chain:** signed releases (keyless cosign) with build provenance verified by mise and an
  SBOM per archive, pinned tools, CI actions pinned by SHA with a read-only token (LUCY-REPO-008);
  [verifying a release](docs/runbooks/verify-release.md).
- **lucy's own scans:** govulncheck, gosec with a reviewed baseline, gitleaks and dependency review
  fail CI on a finding; OpenSSF Scorecard reports to code scanning (LUCY-SEC-002,
  [security scans](docs/runbooks/security-scans.md)).

## Credential keys at rest

Each org's vault is sealed under its own key, and the keys under the owner's passphrase:
[keys at rest](docs/security/keys-at-rest.md).

## Capability tokens

A run proves to its org's gateway that it may use a route with a capability token
([capabilities](docs/tech/capability.md), LUCY-CRED-003): 32 random bytes, issued by the daemon on
the run's lease and given only to its runner, scoped to the org, the run under that lease, the
org's ordinary routes, and five minutes; every run's token uses it only to read (GET, HEAD)
and call the model, so no run reaches a forge write ([egress](docs/tech/egress.md)). Each heartbeat of the live lease renews it with a fresh token and
revokes the one before, never past four hours from the lease's start; finishing or stopping the
run, or its lease running out, revokes its tokens. The daemon stores only the token's SHA-256 and
compares it in constant time; a token is refused once revoked, past its expiry, for another org or
route, for a write when it is read-only, or once its run's lease has ended or been replaced. The daemon checks it before the gateway
reads any credential or resolves any upstream, and again when deciding. The gateway never
forwards it. A Pilot reaches the gateway through a socket its runner fronts, which adds the token on the
Pilot's behalf, so the runner never puts a token in a Pilot's process, environment or files
([D13](docs/decisions/D13-run-gateway-socket.md)). A run placed in a container has no token until
its Pilot is placed there. Any process of the run can still act with its token, through that
socket, for the run's life and within its org, routes and lease. A Pilot's token cannot use a
push-only route.

### Forge access

A route marked `for: daemon` is omitted from run capabilities. The daemon's gateway checks
require an org-scoped `forge/<org>` capability on that route, even if an existing run token
lists it. The daemon mints the token in-process for two minutes. A forge write requires a
recorded clearance with the same org, Runway repository, operation and target. The decision
check also binds merge and branch updates to the expected head. The gateway only allows
this decision-bound REST merge, and GraphQL accepts queries only.

GitHub App authentication keeps the private key encrypted at rest in lucy's vault. The gateway
uses it to sign a short-lived JWT and exchanges that JWT for an installation token scoped to
one repository and the [D18 permissions](docs/decisions/D18-forge-client.md#github-app-authentication-11c6).
Tokens live for at most one hour. The gateway keeps them in memory and stops reusing them five
minutes before expiry, allowing for up to one minute of clock skew from GitHub. Logs, run tokens and Pilot processes carry no App credential.

The gateway process and GitHub are trusted to handle these credentials. A gateway compromise
can read the unlocked vault and mint tokens for repositories where the App is installed. A
copied installation token can exercise its GitHub permissions until expiry or revocation.
Install the App only where lucy serves repositories and keep its permissions at the D18 set.

A compromised daemon can mint a forge capability. Its writes are constrained by the recorded
clearances while the policy stream remains trusted. At merge, GitHub enforces its ruleset again
for an App without bypass permission. Pull-request creation checks the daemon's observed head and
sends a branch ref to the upstream, so the branch can move after the observation.

### Cleared Git pushes

The host runner's single-use push capability expires within two minutes and can be revoked before
use. It is tied to the current clearance and a placed run's live lease. Only the cleared
repository, ref and object IDs can pass the gateway. The gateway uses the same repository
scope when obtaining an App token for Git HTTPS. The runner keeps the push capability out of
Git's arguments, configuration and environment and out of the Pilot's container. See
[cleared Git pushes](docs/tech/gateway.md#cleared-git-pushes).

A process that controls the host runner is inside the host trust boundary. The runner exposes a
loopback HTTP listener for the duration of the push and guards its path with a random per-push
value held by the runner and its Git process. The gateway checks the update command and leaves
pack validation and the atomic old-tip check to GitHub. Revocation cannot recall an already
authorized transfer, and a lost response can leave the runner uncertain whether GitHub updated
the branch. The spent token cannot repeat the request.

A [refresh run](docs/tech/refresh.md) pushes to its Flight's pull request branch, a `lucy/` branch
the daemon recorded, through the same gates. lucy starts one on its own only for a head it pushed
or proved; an outside head needs the owner's word. No approval clears a missing proof.

## Pilot isolation

A Pilot on the host runs as the daemon's uid, which the daemon's socket grants every scope. It can
call the whole API, `runner.lease` and the token it returns included, and read lucy's database and
that user's git and SSH credentials. So a Pilot runs real work only in its org's berth container,
with the runner on the host ([D16](docs/decisions/D16-pilots-in-berth-containers.md),
[#36](https://github.com/ar4mirez/lucy/issues/36), LUCY-SBX-001; how, in
[sandbox](docs/tech/sandbox.md)).

### What holds

- **Host runs are fixtures.** A runner on the host leases only runs, validation runs included,
  whose Runway names no repository or explicitly names a local fixture under lucy's data directory
  or the system temporary directory. A real repository is reached only in a container, and only
  through the takeover gate.
- **The takeover gate is one function at every stage.** `takeover.Gate.Check` is asked at a
  Flight's dispatch and adoption (`daemon.ErrTakeoverGate`), a run's checkout, its push and a
  validation run's proof (`takeover-gate`), each merge (rule `merge.takeover`) and every forge call
  ([takeover gate](docs/tech/takeover-gate.md)). A real remote passes only for a Flight whose class
  lucy holds on that Runway, at the remote recorded when the class was taken, under a posture no
  looser than the record's; a Flight with no class is not flown there. A suspended class keeps
  only its in-flight checkouts, pushes and proofs; a class handed back, or never taken, nothing.
  `merge.takeover` refuses a merge without the gate's word whatever the proof, checks and
  approvals, and the Tower asks again before it retries a cleared merge, so a clearance does not
  outlast a handback. A container run's push also needs its Pilot's proven placement.
- **Regressed evidence suspends, never hands back.** At every new dispatch of a held class the gate
  checks the shadow report and the bench gate again. A regression records `takeover.suspended`
  with the failing evidence and asks the owner; only the owner takes the class again or hands it
  back.
- **Takeover is opt-in.** The daemon checks evidence before recording ownership of a ship
  class. `lucy takeover` needs admin scope, unavailable to paired devices
  ([takeover](docs/tech/takeover.md)). A host Pilot holds every scope through the socket, so
  `takeover.take` is refused while any run is live on the host (check `host`). A host Pilot runs as
  the daemon's user and could still write lucy's database directly; that is the standing risk of
  host placement, which already reaches the daemon user's Git and SSH credentials (above), not a new one.
- **Handback narrows authority.** Decide or admin scope can hand back a class. The gate closes
  before grounding. Unused push capabilities check it at consumption. Restart resumes grounding
  and retains unlanded slots in quarantine ([runbook](docs/runbooks/takeover.md#hand-back)).
- **Fixture Git operations are mediated.** With an active host lease and a ready fixture checkout,
  a worker can request a literal file stage or commit. The runner records policy clearance before it
  performs the operation with fixed Git arguments, a separate configuration for staging and creating
  the commit, and hooks, fsmonitor and signing disabled. Staging checks every component of the path
  inside the checkout, and the Git metadata is protected from Pilot file tools. Arbitrary shell
  remains denied on the host. The push gate separately clears the exact commit and the run branch. The runner
  uses the gate's resolved local destination over Git's file transport with receive hooks disabled.
  Fixture Flights finish at the pushed branch without calling a forge.
- **Shell commands only in the org's own container.** The policy engine clears a Pilot's shell
  command (rule `exec.own-container`) only for the worker of a ship run whose Pilot the daemon
  proved placed in that org's container under the current lease (placement first, below), on facts
  the broker takes from the run's own record. A run on the host or not yet proven, a research or
  validation run and every other actor fall to the default deny, and the fetch tools stay denied
  to all. A command may hold newlines and tabs; any other control or invisible character refuses
  it. What such a shell reaches is in [what is left](#what-is-left).
- **Only the run's sockets cross.** The owner mounts one directory per org into its container
  (`lucy runner --runs-dir`, `--mount-dir`). lucy makes the run's I/O, gateway and git sockets
  there, and an I/O and a git socket for each check process. It mounts no daemon socket, state
  directory, database or host home, and a process it starts there gets no host path in its
  arguments or environment. The run's work tree stays on the host: its base reaches the container
  as a clone from the git socket, which serves that base alone and takes a push of the run's
  branch into a quarantine. The host takes the pushed commit only within size bounds, and only
  lucy's push gate delivers it. A check process's git socket serves fetch only.
- **Placement first.** The Pilot and every check process send berth's signed placement token over
  their I/O socket. The daemon verifies it (`runner.placed`) against the org's Sandbox binding:
  berth's keys, its issuer and lifetime, the org, the process's name and the container's
  start time now. It records `run.placed`. Until then the runner relays none of the process's I/O
  and serves it no git or gateway socket, and the run has no capability. A lease proves
  nothing: no goal or slot until probed, no check results or `done` before the Pilot
  (else the probe) is.
- **The peer check.** The gateway and git sockets are then served only to peers in the mount
  namespace of the process that proved its placement, which only Linux reports
  (`internal/peerns`). macOS refuses container placement.
- **One live run per org container.** The daemon leases a run of an org to a runner placed in a
  container only while no run of that org leased to any such runner is live, in the transaction
  that leases it; a refusal is answered `container_busy`, and the lease call is recorded as
  `api.command` like any other. It holds across runner processes and daemon restarts, since the
  live runs are rebuilt from the log, and a run that ends in any way frees the container.
  Validation runs count. Each runner also refuses a second live run itself. So a Pilot finds no
  other run's socket in its namespace.
- **Fresh directories for each check.** Each check process in the container gets a home, a
  temporary directory and caches of its own, new and empty, in its own directory beside its
  checkout: `HOME`, `TMPDIR`, the XDG base directories and the Go build and module, npm and pip
  caches point there, never at the container's. The check's directory must be a real directory,
  not a symlink, holding only its checkout, and one of them already there is refused: otherwise
  nothing runs. So a Pilot that ran earlier in the container cannot change a check's result
  through files it left in its home, its temporary directory or those caches. They are removed
  with the checkout, by the same guarded removal.
- **Pilot checkout cleanup.** The shim makes the run's own directory after placement, refusing an
  existing one, and removes it by the guarded removal after the program exits; a refusal leaves
  the outcome unchanged. A killed shim's checkout stays, readable to the org's later runs without
  a checkout, until its next run with one sweeps it.
- **Container operations are guarded.** The daemon starts, restarts or stops an org's container
  only through that org's Sandbox binding, and only on a recorded policy clearance (the
  `container` action kind): `lucy sandbox up|restart|down` (`sandbox.request`, admin scope, which
  no paired device holds) or its own idle stop of a container it started. With sessions live in the
  container the operation holds until the owner confirms exactly those sessions; a confirmation
  lapses when they change and clears one request. An agent's request is denied, an org with no
  binding that opens is never acted on, and while a restart or down runs no new session is placed
  in the container. The log holds the rules, so a restart keeps them ([sandbox](docs/tech/sandbox.md)).
- **One org on the host.** The first run leased to a runner on the host sets the host org,
  recorded as `runner.host_org_set`; a host lease for any other org is refused (`host_org`). Only
  the owner changes it (`lucy runner host-org <org>`, recorded), and not while any host run is
  live. Every runner names its org (`--org`), and its root defaults to that org's own.

### What is left

- **The daemon's uid is inside the trust boundary.** The peer check keeps out other host processes
  that connect to a run's sockets by accident or naively. It does not stop a process of the
  daemon's own uid that acts deliberately: one that enters the container's namespaces, as a
  rootless container's user namespace allows, ptraces a process in the container, or, on a kernel
  without `SO_PEERPIDFD` (older than 6.5), wins a race to have its pid reused by a process in the
  container. Such a process can already open the daemon's socket.
- **The runtime is the boundary.** With rootless containers the container's user maps to the
  daemon's uid on the host, so a container escape is a full compromise. That is why only the run's
  sockets cross.
- **The container is the org's setup.** `lucy preflight --check` fails on what berth shows of
  credentials and engine sockets ([limits](docs/tech/preflight.md#containers)), not on network
  reach. A Pilot needs no login or token there: mediated credentials
  leave them out, berth's mounts included.
- **Inside the container nothing separates processes of a run.** Every one shares the mount
  namespace, so the peer check does not guard against the Pilot. Checks run in the same container,
  as its user, while the Pilot's session can still be live. Their fresh directories close the
  home, temporary and cache paths only: a Pilot can still tamper with the container elsewhere, such
  as a tool on `PATH`, a file a stage reads outside its checkout, a check's own directory while
  it runs, or a folder named to pass berth's repo policy as lucy's checkout. So their results are
  not proof against a Pilot that tampers with its container. This is
  accepted only for the first task class lucy takes over, under the `owner` posture, with the
  forge's required checks green as well. It must be fixed, by running checks in a fresh container
  or only after the Pilot's processes have ended, before an autonomous posture or a second class
  ([D17](docs/decisions/D17-takeover-by-task-class.md)).
- **A Pilot's shell reaches more than git.** A commit is delivered only through the git socket and
  the push gate. The shell can also use what any process of the run can. The run's gateway socket
  carries a token for the org's ordinary routes, read-only but for model calls, so no forge write
  is reachable, though what those routes allow a run to read the shell reads too; the shell's model calls are not refused but metered against the run. The network is
  the run's egress set (its Runway's `spec.egress`) only where the provider narrows it, which berth
  does not yet: until then it is the org's whole allowlist, as the run's record says, and denying
  the fetch tools does not stop a command such as `curl` ([egress](docs/tech/egress.md)). Nor does
  `role.blocked-paths` check what a command writes; the push gate checks the final diff.
- **Host placement is no boundary.** Socket modes keep out other users only. The fixture rule and
  the one host org are what limit it. A host Pilot holds every scope, `sandbox.request` and
  `sandbox.confirm` too, so it could stop a container and confirm it; a container Pilot has no daemon socket.

### Proof

CI's `pilot-isolation` job probes throwaway containers on a real berth, with fixture data and
credentials only: [what it proves](docs/security/pilot-isolation-proof.md).

## Deletes

Every delete lucy makes refuses `/`, `$HOME` and anything outside lucy's managed roots
(LUCY-SEC-005, incident 1). For a host recursive delete, `pathguard.Guard.RemoveAll` checks that both
the requested path and the path with its parent resolved are strictly inside a declared root. It
deletes through an `os.Root` on that root, removing symlinks as links. The runner removes a run's
scratch directory, named `run-*` directly in the runner's root. The pool can remove a quarantined
or broken slot that the owner discards (`lucy worktree discard`,
the admin-scoped `worktree.discard`, refused unless the confirmation repeats the slot exactly and
for a free or leased slot): the discard is recorded first (`worktree.discarded`: by whom, the slot,
its run, branch and head), then the slot's directory is removed through the guard with the pool's
root as the one root, and the run's branch stays in the clone. Before a spawn, the runner can
remove an entry of the harness's skills directory that is not one of lucy's bundled skills
(LUCY-RUN-009), through the guard on the org's synthetic home. A guard given a role's blocked paths
(`Guard.WithBlocked`, LUCY-SPEC-015) also refuses, before removing anything, a target that matches
one, ignoring case, or a directory holding an entry that does. Pilot and check checkouts go by the
path guard's checkout removal: it checks the root and resolved parent, refuses the home or any of
its ancestors, and deletes through an open `os.Root`. Other deletes remove one file
lucy made and names: a stale socket of its own (checked to be a socket first), a runner's registry
entry, a temporary file it created (a harness converge's, removed through an `os.Root` on the
org's home), or a vault file through the vault's own `os.Root`. Otherwise the worktree pool
deletes nothing itself: resetting a free slot, whose work has landed or never started, lets git
remove that slot's changes and untracked files, and `git worktree prune` removes only base.git's
stale registrations.

## Config writes

lucy only reads the config directory, with one exception: `flights.new` (`lucy flight new`, the MCP tool `flight_new`) adds one new Flight file to it and reloads.

- **Scope.** It needs `decide` scope, so a `read`-only device or MCP client is refused before anything runs.
- **Confinement.** It writes only `<org>/flights/<name>.yaml`, through an `os.Root` on the directory, linked into place and never over an existing file.
- **Checks.** It writes only after the directory, with the file added, loads with nothing refused. The Flight must also be Ready, its name unused, and its autonomy not looser than its Runway's.
- **Record.** It records `config.flight_created` under the caller.
- **Untrusted input.** With `from_issue`, the issue's text, which is untrusted, becomes the Pilot's goal; the owner reviews it with a dry run.

[Config writes from the API](docs/security/config-writes.md) has the details.

## Audit and log data

Decision records and the audit trail hold names and references, never secrets or input text. A
Pilot's shell command, URL or search (an `exec` or `fetch` request) is untrusted text that can
carry secrets, so the policy engine decides on it as written, in memory, and the record and
`policy.decisions` hold only `policy.RecordedResource`: the text with Authorization and Cookie
values, URL credentials, credential-named query parameters and `NAME=value` assignments, known
token prefixes (GitHub, OpenAI, Slack, AWS, GitLab) and long high-entropy strings replaced by
`<redacted>`, capped at 512 bytes, then `sha256:` and the digest of the original, so one command
can be matched across records without being stored. `runner.permit`'s `api.command` record holds
only a digest of its parameters. The gateway's records (`gateway.forwarded`, `gateway.denied`,
`gateway.completed`) hold the route, method, redacted path, upstream host, status, the policy
decision, and the run and capability id, never a credential, a capability token, a query string or
a body. A vault change (`vault.changed`) is recorded before and after it is made, by org, name and
operation only; none is made unrecorded.

The owner's security checklist is mapped to milestones and requirements in the
[checklist map](docs/security/checklist.md). The threat model is re-checked at every milestone exit and each
check is recorded in D12 (LUCY-SEC-003).
