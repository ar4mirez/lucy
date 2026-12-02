---
id: changes
title: Changes
status: active
version: 122
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- A Runway can name a local fixture with `fixtureRemote`. A host Pilot can stage and commit in
  its leased fixture checkout through the runner. The Flight ends at its branch in the local
  fixture after the push gate clears it. Real remotes remain refused.

### Changed

- Gateway bindings support daemon-only forge routes. The daemon issues short-lived forge
  capabilities and checks recorded clearances for pull-request creation, merges, branch updates
  and issue reopening. Run tokens cannot use these routes. The feature is exercised against a
  fake forge.

- [D18](docs/decisions/D18-forge-client.md) specifies GitHub App authentication and bot-attributed
  merges. The slice 11c plan adds gateway authentication against the fake forge and requires
  explicit owner approval for flights that touch `.github/workflows` in every merge posture.

- Each check process in an org's container (`lucy check-stages`) runs with a `HOME`, `TMPDIR`, XDG
  base directories and Go build and module, npm and pip caches of its own, new and empty, so files a
  Pilot left earlier in the container's home, temporary directory or caches cannot change a check's
  result ([D17](docs/decisions/D17-takeover-by-task-class.md)). The runner now makes the check's
  checkout as `src` in the check's own directory, `<process>-c<n>`, and the fresh directories sit
  beside it. A check runs nothing when that directory is not a real directory, or is a symlink, or
  holds anything but its checkout, or when a fresh directory is already there. The check's whole
  directory is removed by the existing guarded removal, which now also removes read-only directories
  such as Go's module cache. The runner starts it as `lucy check-stages --root <dir> --fresh`, which
  an older `lucy` in the container refuses, so the checks fail to run rather than run without fresh
  directories: update the container's `lucy` with the runner's.

- The daemon enforces one live run per org container at lease time, across every runner process
  and daemon restarts ([D17](docs/decisions/D17-takeover-by-task-class.md)). While a run of an org
  leased to a runner with container placement is live, `runner.lease` refuses every such runner a
  run of that org with the new `container_busy` error (API revision 50), whose message is fixed;
  the daemon's own error (`runner.ErrContainerBusy`) names the live run and its runner. Each lease
  call is already recorded as `api.command`. `runner.queued` counts that org's runs for none of
  them. A run that ends in any way frees the container. Validation runs count. The runner's own
  check stays.

- m1's plan gains slice 11c, the real GitHub client behind the daemon's forge, before any
  takeover, and step 13's pull requests, with three that harden Pilot runs
  ([D17](docs/decisions/D17-takeover-by-task-class.md)). m1 is restated at 168-246 PRs. No
  behaviour changes: the takeover gate stays closed to real repositories.

- The security docs say what Pilot isolation holds and what is left
  ([SECURITY.md](SECURITY.md#pilot-isolation), [#36](https://github.com/ar4mirez/lucy/issues/36)):
  m1 slice 18 is done. The takeover gate stays closed to real repositories.

- `lucy runner --placement container` runs each run's Pilot in its org's berth container, on
  Linux: through berth's API on `--berth-socket`, with its sockets in `--runs-dir`, which the
  owner mounts into the container. A container run's gateway socket and git sockets are served
  only once the Pilot's placement is proven, and only to peers in its own mount namespace. That
  keeps out other host processes that connect by accident or naively; it does not stop a process
  of the daemon's uid acting deliberately (entering a rootless container's namespaces, ptrace, or
  pid reuse on kernels before 6.5), nor the Pilot, which is contained by what is mounted.
  Elsewhere than Linux, container placement is refused.
- A run placed in its org's container is placed by the daemon: each of its processes there proves
  its placement with the new `runner.placed`, which the daemon verifies against the org's Sandbox
  binding and records (`run.placed`). The run gets its gateway capability only once its Pilot is
  placed, and a worktree slot as a host run does. The lease-time placement proof is gone:
  `runner.lease` ignores `placement_proof`.
- Host runners lease only local fixture work, Pilot and bot-head validation runs alike; a run
  on a real repository waits for a container runner. The takeover gate stays closed for every
  real repository, whatever Sandbox the org binds: no dispatch, checkout or push. A container
  run's push also needs its Pilot's proven placement.
- `lucy preflight` installs and checks berth 0.14.0. The Sandbox contract excerpt uses the same
  berth release, which includes supervised processes, socket mounts, tool pins and placement keys.

### Added

- Linux CI exercises Pilot isolation in throwaway berth 0.14.0 containers. It checks daemon and
  host data isolation, gateway scope and revocation, Git quarantine, and check stages for Pilot
  commits and bot heads.

- lucy's berth binding speaks berth#216's API: it starts, reads and stops a supervised process in
  an org's container (never restarted), lists the org's socket mounts and pinned tools, and reads
  berth's placement keys. A placement token is verified as berth documents it (an Ed25519-signed
  JWS) and placed against the org's running container, so a token from a recreated container does
  not count. Nothing uses them yet: m1 slice 18 builds the container Pilot on them.
- `lucy pilot-io`, the shim a run's Pilot process will be in its org's container: it proves its
  placement over the run's I/O socket first, starts the harness only once the runner verified it,
  and then relays its stdin, stdout, stderr, a stop and its exit code. The runner's side serves the
  first connection that proves its placement, and no other. Nothing starts it yet.
- The runner can run a harness run's Pilot in its org's container (`ContainerPlacement`): it starts
  `lucy pilot-io` there through berth, verifies its placement token against the org's running
  container before anything else, and drives the harness over the run's I/O socket, with nothing of
  the host in the process's arguments or environment. One run lives in an org's container at a time,
  and a run with a checkout gets it through the run's git socket. `lucy runner` does not use it yet.
- The run's git socket, for a Pilot in its org's container: it serves the run's base and nothing else
  (`git-upload-pack` of an export repository holding only the base), and a push lands in the run's
  quarantine on the run's branch only, never in the real repository (`git-receive-pack`, every
  object checked, no delete). Every other service is refused. A push is bounded to 256 MiB and the
  quarantine to 1 GiB, with 4 connections at once and 10 minutes per service; each served git has a
  2 GiB address space, and every file a push brings since the run's base, in any of its commits, is
  held to 100 MiB and all of them to 1 GiB in all. On
  macOS, where that bound is not enforced, a push is refused. `lucy git-relay` is git's `ext::`
  transport to it in the container.
- A container run with a checkout: the runner serves the run's git socket once the Pilot's process
  proved its placement, and `lucy pilot-checkout` clones the run's base from it in the container
  and starts the harness there. After each turn, the runner takes the commit the Pilot pushed into
  the run's work tree on the host. It takes only a commit on the base within the size bounds;
  anything else stops the run for the owner. Review and the push gate then run there, as for a run
  on the host. The git socket's refusals are the run's events.
- No code a container run's Pilot or a bot wrote runs on the host as the daemon's user. A container
  run's checks run in its org's container, as a placed process of their own (`lucy check-stages`)
  in a fresh checkout of the commit taken, served by a git socket that serves fetch only. lucy on
  the host keys and keeps their results from its own hash of the work tree, and a failure goes
  back to the Pilot as a fix round, as on the host. On a runner that places real work in containers, a
  validation run of a bot's head runs its checks there too, holding the org's container while it
  does. Each check's checkout in the container (`lucy check-stages --root <dir>`) and its export
  on the host are removed once its results are back.
