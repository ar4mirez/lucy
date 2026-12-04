---
id: changes
title: Changes
status: active
version: 150
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- lucy-review requests schema-constrained findings and retries an invalid answer once when the
  daily token budget permits.
- Benchmark imports can supply or update the original task's goal and acceptance criteria for replay.
- The user documentation site and its CLI reference now follow lucy 0.18.0.
