---
id: changes
title: Changes
status: active
version: 220
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- A run's gateway token is now read-only for every run, ship runs included: on its org's ordinary routes it allows reads (GET, HEAD) and the two model calls, and refuses every other write, whatever a route allows. So no forge write is reachable from a run, a Pilot's shell included. Its model calls are not refused but are recorded against the run, as the harness's are. An org whose runs wrote through an ordinary route must move that work to the daemon's own `for: daemon` route ([egress](docs/tech/egress.md)).

### Added

- A Runway's `spec.egress` names the run's egress set: the hosts, such as its package registries, a run in the org's container may reach instead of the org's whole firewall allowlist. `lucy runner --placement container` narrows the container's network to it while a run holds the container, where the org's Sandbox provider can; a Runway without `spec.egress` is not narrowed, and `egress: []` allows no outbound network. berth cannot yet, so runs keep the org's allowlist and their record says so; `--require-egress` refuses such runs instead. A runner that reads no Runway for the run, as one started with `--berth-socket` and no `--resources`, runs it on the org's allowlist and says so rather than refusing it. The berth API lucy needs and the exposure left are in [egress](docs/tech/egress.md).
