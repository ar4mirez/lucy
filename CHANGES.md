---
id: changes
title: Changes
status: active
version: 96
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- A flight recorder for every run: each line the run's program writes, its harness's protocol
  included, redacted before it is written, in `recorder/<org>/<run>.jsonl` in the state directory
  (0600, at most 16 MiB a run, kept 14 days, never in a backup). `lucy replay <org>/<run>` shows a
  recording on this machine, with no daemon, as a timeline; it is not available over `--remote`.
- OpenTelemetry traces, off until `config.toml` has `[telemetry] traces = "on"`: a span per
  flight, Pilot session, run, check stage and review, built from the event log with lucy's own
  exporter, written as OTLP/JSON to `traces/` in the state directory (0600, seven days kept) and,
  with `collector = "<ip:port>"` on a loopback or tailnet address, sent to that collector's
  `/v1/traces`. Spans carry ids, names, timings and states only, never a goal, a Pilot's text, a
  finding or a secret.
- `lucy audit export --org <org> --to <dir>` exports lucy's audit chain off the machine: every
  entry, verified against the events as it is written, in a new 0600 file in a directory you name
  (by `lucy backup --to`'s rules), and beside it a Sigstore bundle of an in-toto statement about
  that file (its SHA-256, entries and head) signed by the org's gateway with its proof key.
  `lucy audit verify --file <export> --bundle <bundle> --key <public-key>` checks both with no
  daemon; the key comes from `lucy proof key ls` (OpenRPC revision 45: `audit.export`).

### Changed

- The conformance corpus gains ar4mirez's flows, each flown end to end: a bug fix, a feature that
  waits for approval, a dependency update held for the owner after its fix rounds, a docs change,
  release notes with the tag left to the owner, the ask-user loop, approvals that cover one pull
  request only, and a transient CI failure re-run once. A scout's answer, a perf change with no
  measured win, and a bot's pull request under a holder task are recorded as pending, each naming
  what it needs.
- The chaos suite runs real processes too: the daemon killed with SIGKILL while a runner streams
  a run's events keeps every event it acknowledged, once each, with the run's lease and its audit
  chain; a Claude Code upgraded mid-flight is refused at the next spawn, leaving nothing behind,
  until it is rolled back to the version lucy runs.
- The conformance corpus gains its chaos suite's simulated faults: the daemon killed mid-merge
  after a lost reply, on a full disk and with the clock set back and ahead, a Pilot killed
  mid-merge, a clock jump past an approval timeout, a kill chain from injected issue text stopped
  at every privileged step, and a run that deletes its HOME (only its org's synthetic home goes).
  Every flight lands once and nothing is lost; the corpus runs 86 of its 91 scenarios.
- Ten more conformance scenarios run, now that what they check is built: a Pipeline's approval
  timeout never approves a merge, a Pilot with no login is held for the owner, skills are verified
  at every spawn, two live runs keep their own scratch directories, the worktree pool keeps
  unlanded work and never hands out a held slot, and review and check failures go to the owner.
  The corpus runs 82 of its 88 scenarios.
