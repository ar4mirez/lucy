---
id: tech-retry
title: A retry continues the work
status: active
version: 5
owner: ar4mirez
requirements: [LUCY-VAL-002, LUCY-VAL-003, LUCY-RUN-007]
---

# A retry continues the work

A run that ends `needs_owner` leaves its work in its branch of the pool clone (the run is
quarantined, [the worktree pool](worktree.md)). The owner's answer starts the flight's next run,
and that run continues the work instead of rebuilding it (issue 235):

- **The checkout.** The next run's slot starts at the last commit of the newest earlier run that
  left work, not at the base ([a retry's slot](worktree.md)). A replacement of a run whose
  session was lost continues the same way.
- **The Pilot is told.** Its prompt is the goal plus a note from lucy that an earlier Pilot left
  its work in the checkout (and the commit it ends at), how that run ended (`checks_failed`,
  `review_failed`, `push_held`, `tools_refused`, lost), and every answer the owner has given the flight, in the
  owner's words and oldest first, with the Pilot's own question beside an answer to one. The
  owner's words live in the daemon's memory, and are never logged, as the log keeps an answer's
  digest only (an answer to a harness login is not kept at all): a daemon restart between the
  answer and the Pilot's lease means the Pilot gets the work but not the words. At most 16 KiB of
  the newest answers are kept.
- **A review that could not run.** After `review_unavailable` the next run is a *review-only
  run*: it starts no Pilot and gets no gateway capability. In the slot at the work that passed
  `lucy check` it runs `lucy check` again (the kept passes of its tree answer every stage whose
  config is unchanged), asks the daemon for the review, then the push gate, and pushes the
  commit they clear. With no session to fix anything in, a failing stage ends it `checks_failed`,
  blockers `review_failed`, a review that could not run again `review_unavailable`, a held push
  `push_held`, all `needs_owner`. A review-only run in a container is placed by its probe, as a
  validation run is. If the slot does not hold the work that was reviewed (its
  `refs/lucy/resume/<branch>` marker missing, or HEAD elsewhere) the run fails to start.

A [bounded session](resource-policy.md) can end with a handoff and queue the next generation,
which reads the handoff and continues from the checkpoint through this same path. So does the stronger Pilot of a
[routing retry](routing.md#qualification-and-retry), without waiting for the owner.

A run the refusal breaker ended (`tools_refused`) is continued the same way; see
[cancelling a flight and the refusal breaker](cancel.md), which also covers `lucy cancel`.

A run that brings an open pull request up to date with its base is a different thing: see
[refreshing a pull request](refresh.md).
