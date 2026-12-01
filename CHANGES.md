---
id: changes
title: Changes
status: active
version: 59
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- `lucy check <org>/<runway> [<dir>]` runs a Runway's build, test and lint as plain processes in a
  git work tree and shows only the failures: each failing stage, its exit status and the end of its
  output. A Runway's checks are a CodeAnalysis AdapterBinding of type `lucy-check`, each stage an
  argv array with a whole-second timeout and a hard or soft enforcement ([check](docs/tech/check.md));
  `lucy config status` shows each binding's `Checks` condition (Applied, Refused, or Conflict when a
  Runway has more than one, so none is used). Stages get
  a scrubbed environment, with no token or lucy socket. Each stage's result is kept by the work
  tree's hash and the stage's config, so the same stage on the same tree is not run again. A Runway
  without checks says so, and its pull requests wait for you (OpenRPC revision 29).
