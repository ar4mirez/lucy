---
id: tech-takeover-gate
title: The takeover gate
status: active
version: 3
owner: ar4mirez
requirements: [LUCY-RUN-012, LUCY-VAL-009]
---

# The takeover gate

The takeover gate decides whether lucy may work on a Runway's repository for a Flight
([D17](../decisions/D17-takeover-by-task-class.md), LUCY-RUN-012, second half). It reads the
[takeover record](takeover.md). The code is `takeover.Gate` in `internal/takeover`, and the
daemon's wiring is in `internal/daemon/takeover.go`.

## One function, every stage

The gate is one function, `Gate.Check`. It is asked by org, Runway and class, with the Runway's
remote as it resolves now, at every stage that can reach a real repository:

| Stage | Asked by | Refusal |
|---|---|---|
| `dispatch` | the Tower's dispatch of a new Flight, and `flights.adopt` | the Flight is not dispatched: its `Dispatched` condition is `False` with reason `TakeoverGate`; adopt fails with `daemon.ErrTakeoverGate` |
| `checkout` | the re-dispatch of a flight already in the log, and the worktree source before it clones or fetches a run's checkout | the flight is not flown again; the run gets no checkout |
| `push` | the push gate's `takeover-gate` check ([check](check.md#push)) | the push is refused |
| `proof` | the same check for a validation run, which proves a pull request's head | no proof is signed |
| `merge` | the Tower's merge decision, as the `merge.takeover` fact ([merge](merge.md)) | the merge is denied |
| `forge` | every forge client the daemon builds for a Runway | the forge is not reached |

The preliminary forge read of required checks supplies takeover evidence before the gate opens.
A Runway that names no repository, or whose remote is a local fixture under lucy's data directory or the system temporary directory, passes as it always has,
and no record is read. Host placement stays for fixtures only
([D16](../decisions/D16-pilots-in-berth-containers.md)).

## What passes

A real remote passes only when all of these hold:

- The Flight has a class (`spec.class`). A Flight with none is not flown on a real repository.
  For a flight already in flight, the class is the one its `task.dispatched` event recorded.
- lucy holds that class of the org: a record exists for it.
- The record's state allows the stage (the table below).
- The record covers the Runway, and the Runway's remote now is the one recorded when the class
  was taken. A config change does not carry a class to another repository: a Runway whose
  remote changes is refused. If the class is still held, hand it back before taking it over
  with the new remote.
- At dispatch, the Flight's shape is the record's (`ship`; an adopted holder flight is `hold`).
- At dispatch and merge, the Flight's posture is no looser than the record's ceiling. It may be
  stricter.

| State | New dispatch | Checkout, push and proof of a flight in flight | Merge |
|---|---|---|---|
| `held` | yes | yes | under the posture |
| `suspended` | no | yes | no |
| `handed_back`, or no record | no | no | no |

The `forge` stage asks for a Runway, not a flight: it passes when any class of the org, held or
suspended, covers the Runway at that remote, so a suspended class's flights can still be watched.
Every merge is still decided for its own class.

## The merge fact

The Tower asks the gate for each merge decision and gives its answer to the policy engine as the
`takeover` fact (`policy.Facts.Takeover`, gate name `takeover`, recorded in the decision's facts).
Rule `merge.takeover` denies a merge whose fact is missing or refused, whatever the proof, the
checks and the owner's approvals. A merge cleared before a handback is not carried over: the Tower
asks again before it retries a merge, and decides again when a denied class is held again.

## Suspension at dispatch

At every new dispatch of a held class the gate checks the class's evidence again, as a takeover
would: the shadow report is not blocked and the bench gate is open with cases. When either has
regressed, it records `takeover.suspended` with why and the evidence as it stands, refuses the
dispatch, and the decision catalog opens a `takeover` decision for the owner (scope
`takeover:<org>/<class>`). Work in flight goes on: its checkouts, pushes and proofs pass, but none of
its merges.

The gate never hands a class back. The owner answers the decision by taking the class over again
(`lucy takeover`, option `retake`), which checks the evidence afresh, or by handing it back
([`lucy handback`](takeover.md#handing-a-class-back), option `handback`). An unused GitHub push
capability checks the class again when it is consumed. A push already forwarded to GitHub can
finish there. See the [runbook](../runbooks/takeover.md#recover-an-interrupted-handback)
for recovery if grounding is interrupted.
