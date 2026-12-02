---
id: D15
title: "D15: m1 adds scout deliveries and holder flights; measured acceptance moves to m2"
status: accepted
version: 2
owner: ar4mirez
requirements: [LUCY-CORP-003]
decided: 2026-12-02
---

# D15: m1 adds scout deliveries and holder flights; measured acceptance moves to m2

## Context

LUCY-CORP-003 makes the corpus cover every flow the existing supervisor runs for ar4mirez before
ar4mirez moves onto lucy (m1 exit test 3). The corpus's `flows` class flies eight of those flows
end to end. Three cannot be flown yet, because the Tower has no way to do what they need:

- **A scout (investigation)** ends in an answer for the owner, with no branch, pull request or
  merge. The Tower flies pull-request deliveries only (flow-05).
- **A bot-opened pull request** is updated so its CI runs, then merged under a holder task. Every
  flight starts from its own Pilot's work, and lucy pushes only to the branches its runs create
  (flow-11).
- **A performance change with no measured win** is not merged, its result is recorded on its
  issue and its branch is kept. lucy has no acceptance measured against a baseline, and does not
  write to issues (flow-08).

## Decision

m1 gains a slice 17 for the first two:

1. **A scout delivery.** A flight whose delivery is an answer: its Pilot's work ends in a report
   for the owner, recorded by the Tower, with no branch, pull request or merge.
2. **A holder flight.** A flight that adopts an existing pull request a bot opened, updates its
   branch so its CI runs, and merges it under the project's posture, as any flight does.

Every forge write either one adds is decided by the policy engine and covered by the conformance
corpus, as lucy's existing merges and pushes are. flow-05 and flow-11 become executable with them.

Measured acceptance against a baseline, and writing a flight's results on its issue (flow-08),
move to m2.

## Consequences

- m1 exit test 3 is met when slice 17 lands, with flow-08 pending on m2.
- The Tower gains a second delivery path and a way to start a flight from a pull request it did
  not open. The scout delivery writes nothing to the forge: it is a report the Tower records, with
  no branch, pull request or merge. Only the holder flight's update of a branch lucy did not push
  is a new forge write, under its own policy request kind, so it widens nothing an existing flight
  may do.
- m2's scope gains measured acceptance and issue comments, with their own forge writes under
  policy.
