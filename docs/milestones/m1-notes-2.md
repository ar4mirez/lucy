---
id: m1-notes-2
title: "m1: notes for slices 11c to 13"
status: active
version: 2
owner: ar4mirez
requirements: []
---

# m1: notes for slices 11c to 13

What slices 11c, 12 and 13 of [m1](m1.md) built and what they still wait on, split out of the
[notes per slice](m1-notes.md) to keep that file under the size cap.

- **11c, the forge client** ([D17](../decisions/D17-takeover-by-task-class.md),
  [D18](../decisions/D18-forge-client.md)). Not started. Today the daemon's forge is a stub that
  opens no pull request and merges nothing, and a cleared push has no credential path to a real
  remote. The slice is the real GitHub client behind the Tower's forge interface, reached through
  the org's gateway with a capability the daemon mints for itself, and that push; its
  [five pull requests](m1.md#slice-11cs-pull-requests) are in the plan. Which credential the forge
  route holds and which account lucy merges as are open, so it is built against the fake forge.
- **12, the validation benchmark (LUCY-VAL-008).** In order: the offline import of past pull
  requests and no-mistakes' catches (built: [bench](../tech/bench.md)); replay through lucy's own
  pipeline (built); matching and the per-class report (built); the takeover gate (built); check
  catches recorded and counted as missed (built); lucy-check stages in a bench run (step 12b).
- **13.** Not started; designed in [D17](../decisions/D17-takeover-by-task-class.md), with its pull
  requests in [the plan](m1.md#step-13s-pull-requests). Its prerequisite,
  [#36](https://github.com/ar4mirez/lucy/issues/36), is met by slice 18. The takeover gate stays
  closed to every real repository until step 13 records a takeover of a class the owner approved.
  Before the first live takeover of `ship-lucy` the owner also gives the Runway its review binding,
  runs `lucy bench run` until its gate opens and starts the org's berth container, which the daemon
  does not do yet.
