---
id: m1-notes-2
title: "m1: notes for slices 11c to 13"
status: active
version: 10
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
  GitHub App authentication is built ([gateway](../tech/gateway.md#github-app-authentication)).
- **12, the validation benchmark (LUCY-VAL-008).** In order: the offline import of past pull
  requests and no-mistakes' catches (built: [bench](../tech/bench.md)); replay through lucy's own
  pipeline (built); matching and the per-class report (built); the takeover gate (built); check
  catches recorded and counted as missed (built); lucy-check stages in a bench run (step 12b).
- **13, takeover and handback (LUCY-RUN-012).** The Flight class, takeover record and gate
  (13.1–13.3) are built. The gate pins the remote and suspends a class if evidence regresses at
  dispatch. Handback, replay of interrupted grounding, the corpus and the crash test (13.4–13.5)
  are built. The [runbook](../runbooks/takeover.md) and
  [ownership contract](../tech/takeover.md#listing-the-contract) complete 13.6. One live run per
  org container and fresh check directories (P1 and P2) are built. Pilot checkout cleanup (P3,
  [#129](https://github.com/ar4mirez/lucy/issues/129)) remains open.
  No class is taken over by default. A live takeover still needs the owner's request, the
  shadow and bench evidence, a Runway review binding for bench replay, a Sandbox binding that
  opens, a running org container for live work and required checks reported by the forge.
  The existing supervisor must integrate the ownership read on its side.
