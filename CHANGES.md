---
id: changes
title: Changes
status: active
version: 65
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- lucy merges a pull request only with its signed proof: before a merge, the head must have a
  lucy proof that verifies with a key the org recorded and did not revoke, and the diff it proves
  must touch no blocked path, checked again with today's blocked paths. Otherwise the merge holds,
  in every posture and with any approval, and the reason names the gate (policy rule
  `merge.proof`, rule set version 11). A pull request opened outside lucy's push gate never merges
  through lucy. When the gates cannot be evaluated (a store or git read error) the merge holds as
  "merge gates unavailable", and lucy checks them again on its own with a doubling wait.
- Every push lucy clears has a signed proof: an in-toto statement about the commit, made from
  lucy's own records (the checks a runner recorded, the review, the push decision and its gates),
  signed by the org's gateway with the org's Ed25519 key from its vault, as a Sigstore bundle that
  verifies offline. A new push gate, `proof-signable`, holds the push when no proof can be signed.
  `lucy proof show`, `lucy proof verify`, `lucy proof key ls` and `lucy proof key revoke` show and
  verify proofs and let the owner revoke a key, after which its proofs no longer verify (OpenRPC
  revision 33: `proof.show`, `proof.keys`, `proof.revoke`; policy rule set version 10).
- lucy checks a run's documentation as part of its review. A `lucy-review` binding can declare
  documented surfaces (code globs and the documents that describe them) and a cheaper model; when a
  change touches a surface's code, that model reports documents the change made wrong or
  incomplete. Stale documents are blockers that go back to the Pilot within the same fix rounds,
  or minor findings for a surface marked `enforcement: soft`. The check uses the same gateway,
  sanitized context and daily token budget as the review.
- lucy reviews a run's work before it is pushed. A Runway's reviewer is a `lucy-review` binding: a
  model of another family than the implementer's (or recorded as same-family), reached only through
  the org's gateway, within the org's daily token budget. The daemon builds the review's context
  from the run's commit (the diff, the touched files, the repository's instructions, the goal), with
  secrets redacted and secret-like files left out, and adds a security lens when sensitive paths
  change. Blockers go back to the Pilot's warm session within the same two fix rounds; after them,
  or when the review cannot run, you are asked (`review_failed`) and nothing is pushed. lucy-check
  stages can be tagged `kind: sast` or `kind: dependencies`, always hard, and the push gate needs
  one of each (OpenRPC revision 32: `review.request`, `review.status`).
- A run's work is pushed only through lucy's push gate. A Pilot no longer pushes or opens a pull
  request: it commits, and when its checks pass the runner asks the daemon to clear the commit. The
  daemon checks every gate itself on the run's own worktree: the Runway has checks, the checked tree
  is exactly the commit's, every hard stage passed as the runner recorded it under its lease, nothing
  is uncovered (dirty submodules, nested repositories), the diff touches no blocked path, the branch
  is the run's own (never the base or default branch), the push is a fast-forward, and the takeover
  gate allows the remote. Only then does the runner push, without force, and the Tower open the pull
  request. Otherwise nothing is pushed, and you are asked (`push_held`), with each failing gate in the
  run's events (OpenRPC revision 31: `push.request`, `runner.finish`'s commit and branch,
  `checks.record`'s lease). A pull request a Pilot reports (`lucy:pr=<n>`) is ignored and noted in
  the run's events, and `runner.finish` refuses any `pr`. A run whose worktree's `.git` was damaged
  or deleted is held (`push_held`, "worktree damaged"), never done.
- When a Pilot's session ends a turn well, the runner now runs its Runway's checks (`lucy check`) in
  the run's work tree. Failures go back to the same warm session as a new turn, with each failing
  stage and the end of its output, at most two times. When the checks still fail, nothing is
  pushed: the run ends for you (`needs_owner`, `checks_failed`), the Tower asks what next, and your
  answer starts a new Pilot with two fix rounds of its own. A Runway without checks ends as before.
  When the checks cannot run at all (the daemon unreachable, the tree not hashed), the runner
  retries with a backoff; if they still cannot, the run ends for you as `checks_unavailable`, never
  as failing work. Either way the Tower's question gives the exact command for the run's events.
- `lucy events --run <org>/<run>` (events.list's `run`, OpenRPC revision 30) lists only one run's
  events, for example `lucy events --run acme/f1#2`, each with its kind and text (a failing check
  stage and the end of its output), escaped as untrusted.
- `lucy check <org>/<runway> [<dir>]` runs a Runway's build, test and lint as plain processes in a
  git work tree and shows only the failures: each failing stage, its exit status and the end of its
  output. A Runway's checks are a CodeAnalysis AdapterBinding of type `lucy-check`, each stage an
  argv array with a whole-second timeout and a hard or soft enforcement ([check](docs/tech/check.md));
  `lucy config status` shows each binding's `Checks` condition (Applied, Refused, or Conflict when a
  Runway has more than one, so none is used). Stages get
  a scrubbed environment, with no token or lucy socket. Each stage's result is kept by the work
  tree's hash and the stage's config, so the same stage on the same tree is not run again. A Runway
  without checks says so, and its pull requests wait for you (OpenRPC revision 29).
