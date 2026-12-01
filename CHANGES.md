---
id: changes
title: Changes
status: active
version: 74
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- A benchmark catch can be marked `"check": true` when no-mistakes found it by running the code (a
  failing build, test or lint). Such a catch is recorded, and until a bench run runs check stages,
  a blocking one counts as missed and closes its class's takeover gate; `lucy bench report` lists
  it as not measurable and counts it (`unmeasurable`, OpenRPC revision 40).
- The validation benchmark's takeover gate: a task class may be taken over only when every case
  replayed, at least the gate's share of its blocking catches was caught (100% by default) and at
  least its minimum was (3 by default). An org sets its gate in its Airspace (`spec.bench`:
  `caughtPercent`, `minCaught`); each change is recorded, and `lucy bench report` shows each org's
  gate and, per class, whether it is open and why not (OpenRPC revision 39).
- `lucy bench report` matches each replayed benchmark case's blocking catches with lucy's blockers
  (same file, within 10 lines, or anywhere in it when either names no line) and reports per org and
  task class: caught, each miss, each of lucy's extra blockers (listed and counted), failed and
  pending cases, and whether the class matches, every case replayed, some blocking catch to
  measure, and every one caught (OpenRPC revision 38: `bench.report`).
- `lucy bench run` replays the validation benchmark's cases through lucy's own pipeline, in the
  daemon's background: the Runway's reviewer (with the docs check) through the org's gateway within
  its daily budget, and the public-text lint of the case's commit messages, on lucy's own clone at
  the case's commits; nothing is fetched, pushed or opened. Each replay is recorded once; one that
  cannot run is recorded as failed, so its case is not comparable: a transient failure (a spent
  budget, an unavailable gateway or model, a clone not ready yet) is replayed by the next run, a
  deterministic one only by `lucy bench run --retry-failed`. A case already queued or under replay
  is not queued again. `lucy bench ls` shows each case's replay, with a failure's kind (OpenRPC
  revision 37: `bench.run`).
- `lucy bench import <file>` and `lucy bench ls` start the validation benchmark: past pull requests,
  with the findings no-mistakes made on them and whether each blocked, imported from an offline
  file you produce (docs/tech/bench.md). lucy fetches nothing for it, pushes nothing and touches no
  working copy: a case is recorded only when lucy's own clone of the Runway's repository holds its
  commits (OpenRPC revision 36: `bench.import`, `bench.list`).
- Every merge goes through one merge function. The forge merges only on the Tower's order from a
  recorded cleared decision, and refuses any other. `lucy merge <flight>` asks for a flight's merge
  to be decided now, on fresh facts and through every gate, so it never merges what lucy would
  otherwise refuse. The org's gateway refuses every way a worker could ask the forge to merge:
  the REST pull request and branch merges, auto-merge, and the GraphQL merge mutations, judged on
  the path it forwards and the decoded body; reading whether a pull request merged still passes
  (OpenRPC revision 35: `flights.merge`).
- A merge closes only the issues its flight names. A Flight names them in `spec.closes`; lucy writes
  `Closes #<n>` for each in the pull request's body. Before a merge, lucy reads every closing
  keyword in the body and every commit, quoted prose included, and a pull request that would close
  any other issue never merges (`merge.closing-refs`, naming the issues). After a merge, an issue
  the merge closed anyway (for example one linked on the forge) is reopened through the policy
  engine (`reopen.daemon`) and reported in `lucy decisions`; `lucy decisions ack <id>` records your
  acknowledgement and changes nothing else (OpenRPC revision 34: `decisions.ack`; policy rule set
  version 13).
- lucy lints what it publishes before any push: every commit message of the run and the pull
  request's title and body. A local path, a bare `@handle` outside code, anything that looks like a
  secret, an internal note, another org's name, or one of the org's own deny terms (`spec.public.deny`
  in its Airspace, with an owner-quote marker beside one named as such) holds the push with the new
  push gate `public-text`, naming where and the rule but never the text. Findings in the run's own
  commit messages go back to the Pilot within the same fix rounds. lucy now writes the pull
  request's body itself, from the flight's goal and acceptance test (policy rule set version 12).

### Fixed

- Unlocking a vault from several processes or goroutines at once no longer fails now and then on
  macOS with "openat keys/.lock: no such file or directory": the vault makes its lock file when it
  is opened, and a create of it that races another is tried again.
