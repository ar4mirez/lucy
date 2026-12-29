---
id: tech-refresh
title: Refreshing a pull request
status: active
version: 3
owner: ar4mirez
requirements: [LUCY-VAL-003, LUCY-VAL-005, LUCY-VAL-007, LUCY-VAL-009, LUCY-SEC-008]
---

# Refreshing a pull request

A flight's open pull request can fall behind its base, or conflict with it, and someone can push to
its branch outside lucy. Neither leaves lucy waiting silently (issues 283 and 284).

## A run that merges the base

When the forge reports a Pilot flight's open pull request as behind or conflicting, the Tower
records `task.refresh_requested` and starts the flight's next Pilot generation on the same branch:

- Its slot is checked out at the pull request's head, which the remote's `refs/pull/<n>/head` must
  name. The slot's base commit is the base's tip, and `refs/lucy/base/<branch>` names it (a
  container checkout gets it as `origin/lucy/base`).
- Its Pilot is told to merge that commit with a merge commit, resolve the conflicts and ask when it
  cannot. It may not rebase or force.
- Its commit goes through the push gate as any other: `lucy check`, the review, `blocked-paths`
  over the diff against the base, `public-text` and a fast-forward of the pull request's branch.
  The push is to that branch; no pull request is opened.

The Tower records one refresh per head and base, so it cannot loop. A base that moves again is a
new pair. On its own it refreshes only a head lucy pushed or proved: merging the base into a head
pushed outside lucy would prove that push without anyone's word. Such a head that conflicts gets no
checks, so the Tower asks the owner instead.

A run that does not push a new head (it failed, was held, or was lost) leaves the pull request as
it was, and the Tower asks the owner, naming the pull request, its head and whether it conflicts or
is behind. An answer starts another run; `lucy cancel` ends the flight and leaves the pull request.
A flight refreshing its branch is `dispatched`, `flying` or `asking`, so it merges nothing then.

## What the model reviews

A refresh gets a narrower review when Lucy's latest review of its exact starting head for this Flight
passed, and the goal and acceptance have stayed the same. The reviewer uses those criteria as context
and looks for regressions caused by the refresh. A missing, incomplete or blocking prior verdict, one
that did not record its goal and acceptance, a respecified Flight, or a validation-only run gets a
full review. So does a head pushed outside Lucy, until a Lucy review of it has passed.

The pack compares the candidate to both the prior PR head and the incoming base. These comparisons
show lost changes from either side, conflict resolutions, edits in the merge and follow-up fixes.
Diffs from the common ancestor show what each side intended and let the reviewer check interactions
across files. A one-sided base change taken as-is appears only in the base context. If there is no
single common ancestor, the candidate does not descend from both inputs, or the refresh's own changes
do not fit the context cap, the model sees the full PR. The context diffs get the room those changes
leave; the pack names the ones it trims. The security lens still applies when any path
in the full PR is security-sensitive.

The [docs check](check.md#docs-check) has the same scope as the review. For a narrower review it covers
only the documented surfaces whose code or documents the refresh itself changed, including a change it
lost from either side, and it sees the same comparisons. A full review checks the full PR diff.

Every completed review records its verdict for its input. A refresh or validation-only run with an
identical input reuses that verdict, including any blockers. A full review the owner requested always
runs afresh, and its verdict, pass or block, replaces the recorded one. No other review replaces a
recorded verdict. A [check level](resource-policy.md#checks-and-sessions) can change when one is reused. A verdict on the full PR also stands for a later refresh with the same code that
would otherwise get the narrower review.

The identity includes the candidate tree, base and starting head, Flight goal and acceptance, review
mode, reviewer settings and prompt, but not the daily token budget. An attempt that could not complete
can run again in a later refresh. Review results record their mode and the event sequence of any
reused verdict. Read these with `lucy events --run '<org>/<run>'`.

## lucy refresh

`lucy refresh <flight>` (`flights.refresh`, the owner, decide scope) acts on a pull request in
review or holding, or on the Tower's question about a refresh. It reads the forge afresh:

- **Behind or conflicting:** a refresh run, whoever pushed the head.
- **Up to date, head unproven:** a validation run of that head, as a
  [holder flight](merge.md#holder-flights) gets: no Pilot and no push; `lucy check` and the review,
  then lucy's proof when they pass. Its diff is taken from the head's merge-base, so
  `blocked-paths` sees every change the pull request makes.
- **Otherwise** it refuses: there is nothing to do.

Use `lucy refresh --full-review <flight>` to request a fresh model review of the entire pull request
without reusing a verdict; later runs with the same input reuse its verdict. An up-to-date head gets a
validation run even when its proof verifies. A blocker found then is recorded, but does not withdraw
the head's existing proof or change the merge decision. A holder flight is only re-proved. Lucy
updates its branch itself.

## A hold no approval clears

`merge.proof` and `blocked-paths` are unchanged and have no waiver. A hold that fails only for want
of a verified proof (`tower.ProofOnlyHold`) is refused by `flights.approve`, which records nothing,
and its decision carries `waiting`: the reason, with `lucy refresh` as its option. A blocked path
in a proved diff is not such a hold.
