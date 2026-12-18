---
id: changes
title: Changes
status: active
version: 209
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy audit verify` and `lucy preflight --check` no longer time out on a long audit chain:
  `audit.verify` has its own five-minute deadline instead of the ten seconds of an ordinary call, and
  preflight says when a verify timed out. Restart the daemon after updating
  ([#262](https://github.com/ar4mirez/lucy/issues/262)).
- `lucy tui` no longer pages through the whole run history on each refresh: it reads the newest runs
  and the live ones, through `runs.list`'s new `latest` and `live` parameters (OpenRPC revision 61).
  Restart the daemon after updating: an older one refuses them ([#271](https://github.com/ar4mirez/lucy/issues/271)).
