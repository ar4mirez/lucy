---
id: changes
title: Changes
status: active
version: 169
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- The review rubric now rates a guard that checks the incoming value while the system forwards a
  rewritten, prefixed, joined or route-mapped value (such as a path under a configured upstream base)
  as a blocker, even when reaching it depends on an ordinary supported configuration.
