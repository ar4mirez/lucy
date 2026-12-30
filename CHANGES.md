---
id: changes
title: Changes
status: active
version: 232
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Add per-Runway Pilot routing, recorded settings, and Pilot token usage by class and setting.
  Cheaper settings require qualification. The proof replay workflow will land separately.

- Configure a `ResourcePolicy` to cap concurrent work and Pilot sessions, choose check levels
  by class and risk, and pace dispatch against daily and weekly token budgets. Queued work
  resumes when capacity returns. `lucy config validate` and `lucy flights` warn of an unrecognized
  risk label. Status, the TUI, the phone page and events show resource decisions.

- Recorded lucy's review of the Open Factory Spec and when to revisit adoption.

- `lucy bench run --configs <file>` compares reviewer model families on the same commit-pinned
  cases. The report gives each named configuration's token cost, catch rate and misses. Ordinary
  Runway replays continue to supply the takeover gate's evidence.

- Container Pilots and their checks use their Runway's `spec.egress` with berth servers and
  images that support held narrowings. `lucy preflight --check` reports the holder and set,
  and warns when a container's firewall is off.
  A run that asks for no set records any narrowing another run left in force. Runners wait for a
  run's narrowing to be lifted before they report its result or exit.
  Preflight now installs berth 0.18.0. To enable held egress, run `lucy preflight`, restart
  `berth serve` with the installed binary, and recreate each org with the new image when it has
  no active work. A server still on 0.17.0 or a container on an older image uses its existing
  firewall unless the runner uses `--require-egress`, which refuses the run.
  [Container upgrade](docs/runbooks/containers.md#enable-held-egress)

- Refresh reviews, and their docs checks, focus on changes introduced by the refresh when Lucy's
  review of the starting head passed under the same goal and acceptance. Identical inputs reuse the
  recorded verdict, including blockers. Owners can request a fresh full review with
  `lucy refresh --full-review`; its verdict replaces the recorded one.

- Active runs stop with the recorded reason `access window of 4h reached` when their gateway
  access window ends, also when the work fails on a refused call first. An unacknowledged
  answer is withheld once its window ends. Runs waiting on an owner question can still resume
  with fresh access when the owner answers.
- The worktree pool repairs fetch refspecs on existing base clones so Flights can start from
  the remote branch.

- A container run no longer loses the placement it proved when its process answers and exits
  at once. The runner used to take that for a refusal and wait out the whole placement window.
