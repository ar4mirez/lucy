---
id: changes
title: Changes
status: active
version: 171
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- A run placed in a container is now leased with no goal and no worktree slot. A runner that
  declared container placement for an org other than the host org was handed that org's run goal
  and a host checkout of its repository before any placement proof. The daemon now hands out both
  only once a process of the run is proven placed in the org's container, as it already did for the
  run's capability. The runner proves a probe process's placement first; a runner built before this
  change cannot start a container run on an upgraded daemon, so upgrade both together.
  ([#206](https://github.com/ar4mirez/lucy/issues/206))

### Changed
