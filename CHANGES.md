---
id: changes
title: Changes
status: active
version: 60
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- When a Pilot's session ends a turn well, the runner now runs its Runway's checks (`lucy check`) in
  the run's work tree. Failures go back to the same warm session as a new turn, with each failing
  stage and the end of its output, at most two times. When the checks still fail, nothing is
  pushed: the run ends for you (`needs_owner`, `checks_failed`), the Tower asks what next, and your
  answer starts a new Pilot with two fix rounds of its own. A Runway without checks ends as before.
  When the checks cannot run at all (the daemon unreachable, the tree not hashed), the runner
  retries with a backoff; if they still cannot, the run ends for you as `checks_unavailable`, never
  as failing work. Either way the Tower's question gives the exact command for the run's events.
- `lucy events --run <org>/<run>` (events.list's `run`, OpenRPC revision 30) lists only one run's
  events, for example `lucy events --run acme/f1#2`, each with its kind and text (a failing check
  stage and the end of its output), escaped as untrusted.
- `lucy check <org>/<runway> [<dir>]` runs a Runway's build, test and lint as plain processes in a
  git work tree and shows only the failures: each failing stage, its exit status and the end of its
  output. A Runway's checks are a CodeAnalysis AdapterBinding of type `lucy-check`, each stage an
  argv array with a whole-second timeout and a hard or soft enforcement ([check](docs/tech/check.md));
  `lucy config status` shows each binding's `Checks` condition (Applied, Refused, or Conflict when a
  Runway has more than one, so none is used). Stages get
  a scrubbed environment, with no token or lucy socket. Each stage's result is kept by the work
  tree's hash and the stage's config, so the same stage on the same tree is not run again. A Runway
  without checks says so, and its pull requests wait for you (OpenRPC revision 29).
