---
id: changes
title: Changes
status: active
version: 142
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
- `lucy takeover <org> <class> --repo <runway>... --reason <text>` records that lucy holds one
  ship task class of an org, after the daemon checks its evidence: the shadow class is not blocked,
  the bench gate is open with cases, the org has a Sandbox binding that opens, each Runway names a
  repository whose forge requires checks on its branch, and the posture (`--posture`, `owner` by
  default) is not looser than a Runway's. A refusal lists every failing check and records nothing;
  research and holder classes are refused with the reason. It needs the admin scope, which no
  paired device holds. `lucy takeover ls [--json]` lists the records, held, suspended or handed
  back; `--json` is a versioned contract for the existing supervisor. The API gains
  `takeover.take` and `takeover.list`. The takeover gate does not read the record yet, so no
  Flight is flown on a real repository because of it.

### Changed

- `lucy bench run --class` refuses a value that is not a task class, the empty one included.

- The user documentation site now covers lucy 0.17.1, including its examples, downloads and
  reference links.
