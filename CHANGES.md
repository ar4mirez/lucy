---
id: changes
title: Changes
status: active
version: 213
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- The daemon no longer polls GitHub for an open pull request about every two seconds
  ([#279](https://github.com/ar4mirez/lucy/issues/279)). It reads one 30s after it changes, then
  backs off to 60s while checks run and 5m otherwise, stops once it is merged, waits out rate
  limits and slows down near them. A repeated poll that finds nothing new adds no audit events;
  writes, refusals and everything a run sends are recorded as before
  ([gateway](docs/tech/gateway.md), LUCY-CRED-004).
