---
id: changes
title: Changes
status: active
version: 174
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- A Pilot in its org's container now reaches its model through the run's gateway socket and needs
  no model key or login there. The org's gateway binding needs a `models` route holding the model
  credential, or its container runs fail at their first model call. A research run may call the
  model through it; its other writes stay refused. ([model route](docs/tech/gateway.md#the-model-route))
- `lucy preflight --check` says how to drop berth's own token variables from an org's container
  (`berth env migrate`, then `berth restart`). berth's credential mounts still fail the check.
- lucy pins berth 0.15.0, for the container inspect endpoint. Run `lucy preflight`, and upgrade the
  `berth serve` lucy's bindings reach: with an older one a container is `unknown`.

### Fixed

- A run placed in a container is now leased with no goal and no worktree slot. A runner that
  declared container placement for an org other than the host org was handed that org's run goal
  and a host checkout of its repository before any placement proof. The daemon now hands out both
  only once a process of the run is proven placed in the org's container, as it already did for the
  run's capability. The runner proves a probe process's placement first; a runner built before this
  change cannot start a container run on an upgraded daemon, so upgrade both together.
  ([#206](https://github.com/ar4mirez/lucy/issues/206))

### Added

- `lucy preflight --check` inspects each org container lucy holds a Sandbox binding for and fails on
  a credential in its variables or mounts, or a daemon or engine socket, naming the variable or mount
  and its kind, never a value. A stopped container and anything not seen are `unknown`, never a pass.
  A berth org's own credential mounts are findings. `--resources <dir>` names the daemon's resources.
  (LUCY-CRED-005)
- `lucy sandbox up|restart|down <org>` starts, restarts or stops an org's container through the
  daemon (`sandbox.request`, OpenRPC revision 57, admin scope). The daemon decides each one with
  the policy engine, records the decision before berth is asked, and holds it for you while a
  session is live in the container: `lucy sandbox held` lists it and `lucy sandbox confirm`
  confirms stopping exactly those sessions, after which asking again runs it once. An org whose
  Sandbox binding does not open is never acted on. Held operations, confirmations and which
  containers lucy started survive a daemon restart. See the
  [containers runbook](docs/runbooks/containers.md).
- The daemon stops an org's idle container on a timer: a container lucy started that has had no
  work for 30 minutes, by the same guarded `down`. A container lucy did not start, one restarted
  outside lucy since (berth's `started_at` is later than lucy's last `up` or `restart`), and one
  whose start berth does not report are left alone.
- `TestSandboxLifecycleLive`, an opt-in test of the container operations on a real berth in a
  throwaway org, run by CI's `pilot-isolation` job
  ([runbook](docs/runbooks/sandbox-live.md)).

### Changed

- `lucy runner --placement container` opens berth from the org's Sandbox binding, in the resources
  the daemon loads, so `--berth-socket` is no longer needed. The new `--resources <dir>` names
  another resources directory, and `--berth-socket` stays as an explicit override. A runner for an
  org with no Sandbox binding, or with several, refuses to start and says so.
- `sandbox.confirm` is now unavailable only for an org whose Sandbox binding does not open; before,
  the daemon had no Sandbox, so every confirmation was unavailable, and nothing could wait on you.
