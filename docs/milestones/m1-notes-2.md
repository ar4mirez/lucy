---
id: m1-notes-2
title: "m1: notes for slices 11c to 13"
status: active
version: 9
owner: ar4mirez
requirements: []
---

# m1: notes for slices 11c to 13

What slices 11c, 12 and 13 of [m1](m1.md) built and what they still wait on, split out of the
[notes per slice](m1-notes.md) to keep that file under the size cap.

- **11c, the forge client** ([D17](../decisions/D17-takeover-by-task-class.md),
  [D18](../decisions/D18-forge-client.md)). Daemon-only forge routes and decision checks are in
  place. The [GitHub client](../tech/forge.md) implements the Tower's forge interface and runs
  the shared contract against a fake GitHub behind the gateway. The daemon verifies the org's
  App bot identity at start, and the owner has an [opt-in live test](../runbooks/github-forge-live.md).
  The host runner's [cleared push](../tech/gateway.md#cleared-git-pushes) is built.
  The [remaining slice](m1.md#slice-11cs-pull-requests) adds GitHub App authentication.
- **12, the validation benchmark (LUCY-VAL-008).** In order: the offline import of past pull
  requests and no-mistakes' catches (built: [bench](../tech/bench.md)); replay through lucy's own
  pipeline (built); matching and the per-class report (built); the takeover gate (built); check
  catches recorded and counted as missed (built); lucy-check stages in a bench run (step 12b).
- **13.** Designed in [D17](../decisions/D17-takeover-by-task-class.md), with its pull
  requests in [the plan](m1.md#step-13s-pull-requests). 13.1, the Flight's task class, is built
  ([spec](../tech/spec.md)); so is 13.2, the [takeover record](../tech/takeover.md) with
  `lucy takeover` and its evidence checks; and so is 13.3, the [takeover gate](../tech/takeover-gate.md)
  reading the record at every stage, with the remote pinned and a class suspended at dispatch when
  its evidence regressed. Handback is not. Its prerequisite,
  [#36](https://github.com/ar4mirez/lucy/issues/36), is met by slice 18. The takeover gate opens a
  real repository only for a class the owner took over.
  Before the first live takeover of `ship-lucy` the owner also gives the Runway its review binding,
  runs `lucy bench run` until its gate opens and starts the org's berth container, which the daemon
  does not do yet.
