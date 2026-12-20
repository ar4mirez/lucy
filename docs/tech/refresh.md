---
id: tech-refresh
title: Refreshing a pull request
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-VAL-005, LUCY-VAL-007, LUCY-VAL-009]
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

## lucy refresh

`lucy refresh <flight>` (`flights.refresh`, the owner, decide scope) acts on a pull request in
review or holding, or on the Tower's question about a refresh. It reads the forge afresh:

- **Behind or conflicting:** a refresh run, whoever pushed the head.
- **Up to date, head unproven:** a validation run of that head, as a
  [holder flight](merge.md#holder-flights) gets: no Pilot and no push; `lucy check` and the review,
  then lucy's proof when they pass. Its diff is taken from the head's merge-base, so
  `blocked-paths` sees every change the pull request makes.
- **Otherwise** it refuses: there is nothing to do.

A holder flight is only re-proved; lucy updates its branch itself.

## A hold no approval clears

`merge.proof` and `blocked-paths` are unchanged and have no waiver. A hold that fails only for want
of a verified proof (`tower.ProofOnlyHold`) is refused by `flights.approve`, which records nothing,
and its decision carries `waiting`: the reason, with `lucy refresh` as its option. A blocked path
in a proved diff is not such a hold.
