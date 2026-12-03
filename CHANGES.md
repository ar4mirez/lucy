---
id: changes
title: Changes
status: active
version: 141
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- A Flight can carry a task class, `spec.class` (`[a-z0-9][a-z0-9-]{0,31}`), and
  `lucy flights adopt --class` gives one to a holder flight. `lucy flights` shows it in a new
  `class` column before `goal`, and `lucy flights --json` as `class`, empty when absent. A class
  changes nothing about dispatch yet.

### Changed

- `lucy bench run --class` refuses a value that is not a task class, the empty one included.

- The user documentation site now covers lucy 0.17.1, including its examples, downloads and
  reference links.
