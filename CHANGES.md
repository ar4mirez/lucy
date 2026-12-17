---
id: changes
title: Changes
status: active
version: 189
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- A queued run that no runner takes no longer grounds its Flight (#250). It used to be stopped
  after the Pilot timeout (30 minutes), and the Flight ended grounded, which is terminal. Now the
  run stays queued, so a runner that appears leases it, and nothing times out for lack of a runner.
  After five minutes without one, `lucy status` (`no_runner[n]`), `lucy flights` (a line under the
  Flight) and the TUI say that no runner is serving the org and how to start one; the notice
  clears when a runner takes the run. A holder Flight's validation run waits the same way.

- A retry or a replacement run of a Flight now continues the earlier run's work instead of
  starting from base (#235). The next run's checkout starts at the last commit of the newest
  earlier run that left unlanded work (marked `refs/lucy/resume/<branch>` in the pool clone), and
  its Pilot's prompt says so, how the earlier run ended, and every answer the owner gave the
  Flight, in their words (in the daemon's memory only; the log still keeps the digest). A run that
  ends because the review could not run (a spent token budget, a failed call) now ends with the
  new need `review_unavailable`, and the owner's retry starts a review-only run: no new Pilot,
  only `lucy check`, the review and the push gate on the work that passed. `review_failed` now
  means blockers after the fix rounds. API schema revision 58: `runner.lease` carries
  `continues` and `guidance`, and `runner.placed` carries `guidance`.

### Fixed

- `lucy check` no longer reuses a failed stage. Only a pass is reused for the same tree and stage
  config; a stage that failed runs again, so a flaky test can pass on the same tree instead of
  failing from the cache until the tree changes (#234). The failure is still recorded.
- A failing stage shows the lines that say what failed before the end of its output: go test's
  `--- FAIL` lines with their messages and `FAIL pkg` lines, panics and other `FAIL` lines, found
  as the output goes by, so a failure above the last 40 lines is not hidden. The Pilot's fix
  prompt and the run's event text carry the same lines first (#234).
- The output of `lucy check` and its event text show a tab as spaces, not as the text `\u0009`.
