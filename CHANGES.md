---
id: changes
title: Changes
status: active
version: 211
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- A run's gateway token now covers only the org's `models` route, and is read-only for every run, ship runs included: it allows reads and the two model calls, and no other write. A Pilot's shell can no longer reach any other ordinary route of its org, such as a forge route, so no forge write is reachable from a run. Its model calls are not refused but are recorded against the run, as the harness's are. An org that gave its runs other routes must move that work to the daemon's own routes ([egress](docs/tech/egress.md)).

### Added

- A Runway's `spec.egress` names the run's egress set: the hosts, such as its package registries, a run in the org's container may reach instead of the org's whole firewall allowlist. `lucy runner --placement container` narrows the container's network to it while a run holds the container, where the org's Sandbox provider can. berth cannot yet, so runs keep the org's allowlist and their record says so; `--require-egress` refuses such runs instead. The berth API lucy needs and the exposure left are in [egress](docs/tech/egress.md).
