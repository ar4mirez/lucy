---
id: changes
title: Changes
status: active
version: 179
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Daemon runbook: a vault unlocked from a passphrase file on a test or demo machine holds demo
  credentials only, never a client's.
- A runner placed in a container can no longer record check results for a run, or finish it as
  done, before the run's placement in its org's container is proven: the Pilot's, or a validation
  run's probe. Both are refused as `placement_proof`; every other outcome, `failed` included, is
  still taken.
