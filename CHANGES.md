---
id: changes
title: Changes
status: active
version: 102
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
- Holder flights: `lucy flights adopt <org>/<runway> <pull-request>` adopts, by the owner's word
  only, a pull request a bot opened. The Runway names the bots it allows under its new `bots`
  field; the pull request must be one of theirs, onto the Runway's default branch, held by no
  other flight. The flight, `adopt-<org>-<runway>-<pull-request>`, has no Pilot. The Tower watches the
  pull request as its own, under the Runway's posture and ship Pipeline, and merges it only on a
  cleared decision of its exact head, lucy's proof included: until lucy proves a bot's head, an
  adopted pull request holds on `merge.proof`. Like any dispatch, adoption needs the daemon started
  with `--dispatch` and passes the takeover gate. `lucy flights` lists a holder flight with shape
  `hold`. The OpenRPC schema moves to revision 47: `flights.adopt` and a Flight's `adopted` pull
  request. When an adopted pull request falls behind its base, the Tower updates it with the base,
  at the head it observed, once per head and base: a new forge write, a policy request of kind
  `update_branch` that rule `update_branch.adopted` clears only for the daemon and a holder
  flight's pull request (rule set version 15), recorded as `task.branch_updated`. A ship flight's
  pull request is never updated. The conformance corpus gains three flows: an adopted pull request
  holds without lucy's proof; only an allowed bot's pull request onto the base is adopted, by one
  flight; and an adopted pull request behind its base is updated once, a ship flight's never.
- A holder flight's head that holds only for want of lucy's proof is validated: the Tower starts a
  validation-only run of that head (delivery `validate`: lucy check and the review, then lucy's
  proof when they pass; no Pilot, no push), once per head, recorded as `task.validation_started`
  and `task.validated`. Proven, the merge is decided again under the Runway's posture; refused,
  failed, lost or silent past the Pilot timeout, the merge keeps holding and that head is not tried
  again. Runners do not run validation runs yet, so on a daemon each one is refused and recorded.
  The conformance corpus runs flow-11, a bot's pull request updated, validated and merged.
