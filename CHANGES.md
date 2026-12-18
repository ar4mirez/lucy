---
id: changes
title: Changes
status: active
version: 195
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- Run ids are easy to find and type (#229). `lucy flights` shows each flight's newest run and its
  state (`run`, `run_state`; `--json` adds `latestRun` and `runState`), and `flights.list` carries
  `latest_run` and `run_state` (schema revision 60). `lucy attach <org>/<flight>` attaches to the
  flight's live run, else its latest, and follows that run from then on. A run id may be typed
  `<flight>@<n>`, which needs no shell quoting where `<flight>#<n>` does, in `lucy attach`,
  `lucy cancel` and `lucy events --run`. A run that does not exist is refused with the flight's
  runs and what its next run waits on, not a bare `invalid params`.
- `lucy cancel <org>/<flight>[#<run>]` (#230) cancels a Flight as the owner: its live run is
  stopped (a queued run at once, a run a runner holds on that runner's next heartbeat, which
  kills the Pilot) and the Flight is grounded as `cancelled`, so no replacement Pilot starts. The
  audit log records who cancelled it and when. It needs decide scope, as `lucy answer` does, and
  is also the API method `flights.cancel` (schema revision 59) and the MCP tool `cancel`. A Flight
  whose pull request is in review or held has no run to stop and is refused. The TUI has no cancel
  key.
- A refusal breaker (#230): a Pilot whose tool calls are refused five times in a row, or one tool
  five times without being allowed once, has its session ended, so a run that cannot succeed stops
  spending tokens. The run ends `needs_owner` with the new need `tools_refused`, naming the tool
  and the rule that refused it, and the Tower opens one question for the owner. Answering `retry`
  continues from the earlier run's last commit, as for the other needs. The threshold,
  `runner.RefusalLimit`, is not configurable.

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

- `lucy tui`'s header names its own version beside the daemon's, `lucy tui 0.24.5 (daemon 0.24.5)`,
  and warns when they differ (D1). It showed only the daemon's, so a dashboard left open across an
  upgrade, an older program than the daemon, read as current. The tab bar's digits are bracketed
  as keys, with a count after each name: `[1] flights (3)  [2] runs (12)  [3] decisions (0)`; they
  read as counts before (D2).
- A run's stored view and `lucy events --run` say why a run ended (D4). The stored view's event for
  a run that ended shows its need and reason (`needs_owner: need harness_login`, `failed: exit
  status 3`), and `lucy events --run` gives the ending event its outcome as the kind and the need,
  reason and pull request as the text, where it showed nothing; a lease that expired and a run
  replaced by a newer one show as `lost` with the fact.
- A flag after a command's first argument is read, not taken as text or a name (#159). `lucy answer
  <flight> <answer> --socket <path>` sent the answer to the default daemon with `--socket <path>`
  as part of its text; the flag now names the daemon, as one before the flight does. The same holds
  for every command that takes arguments (`cancel`, `attach`, `flights report`, `capability
  revoke` and the rest): a flag the command defines is read wherever it stands, one that needs a
  value and has none is refused, and a `--` still ends the flags.
- The CLI finds a daemon started under a systemd user unit from a shell without `XDG_RUNTIME_DIR`
  (#221): on Linux it also looks at `/run/user/<uid>/lucy/lucy.sock`, in a directory it checks the
  way the daemon checks its own, and uses it when the temp-dir socket has none. When no daemon
  answers, the error names every path it looked at and says to set `XDG_RUNTIME_DIR` or pass
  `--socket`.
- A base clone that has its origin but no fetch refspec (#223) is given the refspec the next time
  the pool uses it, instead of being accepted as it was, so a fetch updates `refs/remotes/origin`.
- `lucy check` no longer reuses a failed stage. Only a pass is reused for the same tree and stage
  config; a stage that failed runs again, so a flaky test can pass on the same tree instead of
  failing from the cache until the tree changes (#234). The failure is still recorded.
- A failing stage shows the lines that say what failed before the end of its output: go test's
  `--- FAIL` lines with their messages and `FAIL pkg` lines, panics and other `FAIL` lines, found
  as the output goes by, so a failure above the last 40 lines is not hidden. The Pilot's fix
  prompt and the run's event text carry the same lines first (#234).
- The output of `lucy check` and its event text show a tab as spaces, not as the text `\u0009`.
