---
id: changes
title: Changes
status: active
version: 221
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- A run parked on an owner question for more than four hours now resumes when the owner answers, instead of failing on its first model call with `403 lucy gateway: the request's capability is refused` (#294). Its token had reached `capability.MaxTTL`, four hours from the lease's first token, while it waited. The heartbeat that carries the owner's answer now carries a fresh capability of the same scope with a four-hour window of its own, the tokens before it are revoked, and a `capability.reissued` event records the swap. `MaxTTL` is unchanged and no token lives past it. If the run's access was revoked while it waited, or its lease is gone, the answer ends the run cleanly instead: its `run.stop_requested` event and the run's own reason say why, and the owner starts a new run with the answer ([capabilities](docs/tech/capability.md#reissue)).

### Changed

- A run's gateway token is now read-only for every run, ship runs included: on its org's ordinary routes it allows reads (GET, HEAD) and the two model calls, and refuses every other write, whatever a route allows. So no forge write is reachable from a run, a Pilot's shell included. Its model calls are not refused but are recorded against the run, as the harness's are. An org whose runs wrote through an ordinary route must move that work to the daemon's own `for: daemon` route ([egress](docs/tech/egress.md)).

### Added

- A Runway's `spec.egress` names the run's egress set: the hosts, such as its package registries, a run in the org's container may reach instead of the org's whole firewall allowlist. `lucy runner --placement container` narrows the container's network to it while a run holds the container, where the org's Sandbox provider can; a Runway without `spec.egress` is not narrowed, and `egress: []` allows no outbound network. berth cannot yet, so runs keep the org's allowlist and their record says so; `--require-egress` refuses such runs instead. A runner that reads no Runway for the run, as one started with `--berth-socket` and no `--resources`, runs it on the org's allowlist and says so rather than refusing it. The berth API lucy needs and the exposure left are in [egress](docs/tech/egress.md).
