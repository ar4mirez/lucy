---
id: changes
title: Changes
status: active
version: 215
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

- A Runway's `spec.egress` names the run's egress set: the hosts, such as its package registries, a run in the org's container may reach instead of the org's whole firewall allowlist. `lucy runner --placement container` narrows the container's network to it while a run holds the container, where the org's Sandbox provider can; a Runway without `spec.egress` is not narrowed, and `egress: []` allows no outbound network. berth cannot yet, so runs keep the org's allowlist and their record says so; `--require-egress` refuses such runs instead. The berth API lucy needs and the exposure left are in [egress](docs/tech/egress.md).

### Fixed

- **A stale approval holds the merge for you; it no longer denies it**
  ([#287](https://github.com/ar4mirez/lucy/issues/287)). When a Flight's pull request head or base
  changes after you approved it (a `lucy refresh` run, for one), the merge held no decision and
  stayed `denied: merge.posture` for ever, and `lucy approve` was refused. It now holds, with an
  open decision in `lucy decisions` and the TUI whose reason names the older head or base, and one
  `lucy approve` clears it. A Flight an earlier version left in review on that denial is decided
  again on its own after the upgrade. A stale approval never merges anything by itself; real
  refusals stay denials; `merge.proof`, the blocked paths and the push gate are unchanged.
