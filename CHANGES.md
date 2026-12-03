---
id: changes
title: Changes
status: active
version: 147
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- [Takeover and handback guide](docs/runbooks/takeover.md) and user how-to, including how an
  existing supervisor reads the [versioned ownership list](docs/tech/takeover.md#listing-the-contract)
  before queuing tasks.

- `lucy handback <org> <class> [--json]` returns a held task class, grounds its flights and keeps
  unlanded work in quarantine. The daemon resumes interrupted grounding on restart. Repeating
  the command returns the same hand-off table. A paired device can use it with decide scope.

- A Flight can carry a task class, `spec.class` (`[a-z0-9][a-z0-9-]{0,31}`), and
  `lucy flights adopt --class` gives one to a holder flight. `lucy flights` shows it in a new
  `class` column before `goal`, and `lucy flights --json` as `class`, empty when absent.
- `lucy takeover <org> <class> --repo <runway>... --reason <text>` records that lucy holds one
  ship task class of an org, after the daemon checks its evidence: the shadow class is not blocked,
  the bench gate is open with cases, the org has a Sandbox binding that opens, each Runway names a
  repository whose forge requires checks on its branch, and the posture (`--posture`, `owner` by
  default) is not looser than a Runway's. A refusal lists every failing check and records nothing;
  research and holder classes are refused with the reason. It needs the admin scope, which no
  paired device holds. `lucy takeover ls [--json]` lists the records, held, suspended or handed
  back; `--json` is a versioned contract for the existing supervisor. The API gains
  `takeover.take` and `takeover.list`.
- The takeover gate reads the takeover record. A Flight on a real repository is dispatched,
  checked out, pushed, proven, merged and reached through the forge only in a class lucy holds for
  that Runway, at the remote recorded when the class was taken, under a posture no looser than the
  record's. A suspended class keeps only the checkouts, pushes and proofs of its flights in flight;
  a class handed back, or never taken, nothing. Local fixtures pass as before. A refusal says why:
  the Flight has no class, the class is not held, the Runway's remote changed, or the posture is
  looser.
- A merge needs the new `merge.takeover` policy rule (rule set 18): no merge on a real repository
  without the takeover gate's word, whatever the proof, checks and approvals. Decision records
  carry the gate's answer as the `takeover` fact.
- At every new dispatch of a held class the daemon checks its shadow report and bench gate again.
  When either regressed it records `takeover.suspended` with the failing evidence, refuses the
  dispatch and asks the owner through a new `takeover` decision in `lucy decisions`; taking the
  class over again answers it. A class is never handed back automatically.
- The conformance corpus has a handback scenario, flow-17: a holder's approved merge is withdrawn,
  and its pull request and issue are left as they were. A new CI test kills the daemon before
  each grounding write of `lucy handback` and checks the result after restart. The gate stays
  closed, every flight ends in the expected state and the hand-off table is complete. Unlanded
  slots stay in quarantine, and a second handback changes nothing.

### Changed

- A container run's Pilot checkout is removed from the org's container when the run ends, done,
  failed or stopped. A lost run's is swept by the org's next run with a checkout; until then a
  run of the org without one can read it. A refused removal is reported and leaves the run's
  outcome unchanged.
- `lucy bench run --class` refuses a value that is not a task class, the empty one included.
- `lucy takeover` is refused while a run is live on the host, since a host Pilot runs as the
  daemon's user and could make the call.

- The user documentation site now covers lucy 0.17.1, including its examples, downloads and
  reference links.
