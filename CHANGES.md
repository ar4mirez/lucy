---
id: changes
title: Changes
status: active
version: 99
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- Research Flights (scouts) are flown. A Flight with shape `research` and delivery `report` is
  Ready like a ship one; its Pilot runs as a researcher, with the researcher's instructions, and its
  final text is its report. The flight ends `reported` (`task.reported`): no branch, pull request or
  merge. Its runs are never checked, reviewed or pushed, and the policy engine refuses any push of
  theirs (rule `push.delivery`, rule set version 14). The report is untrusted text, kept up to
  16 KiB; `lucy flights report <org>/<flight>` prints it with every control character escaped, and
  it is never given to another Pilot. A research run's gateway capability is read-only: the
  gateway refuses it, and records the refusal, for any method but GET or HEAD, whatever the org's
  routes allow; a ship run's is unchanged. The OpenRPC schema moves to revision 46: a run lease's
  `delivery`, `runner.finish`'s `report` and a Flight's `report`. The conformance corpus's scout
  flow runs, with two more: a scout whose Pilot pushes is grounded, and a scout's run is never
  cleared to push.
