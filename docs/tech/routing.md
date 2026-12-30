---
id: tech-routing
title: Pilot routing
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-ORG-009]
---

# Pilot routing

The owner may put a routing table in a Runway in Lucy's resource directory. Use
`lucy config validate` to check it and `lucy config reload` to apply it. With no table, the Pilot
takes its usual runner and harness defaults. This example declares two settings and maps a
routine class. It grants no qualification.

```yaml
apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: web, namespace: demo}
spec:
  repository: demo/web
  routing:
    default: strongest
    settings:
      - {name: strongest, harness: claude-code, model: claude-opus-4-6, effort: high}
      - {name: routine, harness: claude-code, model: claude-sonnet-4-6, effort: low}
    classes:
      docs: {setting: routine, revision: v1}
    raiseOnLabels: [routing/wide-change]
```

List settings in strongest-first order. `default` names the first item. `version` can be omitted
to use the adapter's pin. Aliases and unsupported harness, model and effort combinations are
refused. Runners must support explicit routing and use the named harness at its pin. Configured
model, effort or fallback flags in the runner command are refused on a routed lease.

The Flight uses its owner-declared and recorded class. A protected label, design or architecture
class, ambiguous classification, refresh, or a matching difficulty label uses the strongest
setting. The existence of a difficulty label suffices. The labels `routing/design` and
`routing/ambiguous` always raise a Flight; `raiseOnLabels` adds the owner's own. The owner can
use these labels for a touchy path or large expected diff when writing the Flight. A Runway's
budget and pacing rules still decide when it can lease. Each lease fixes the choice for that run.

## Qualification and retry

[D20](../decisions/D20-flight-routing.md) describes qualification, which requires paired task
replays, the existing bench gate and the conformance corpus. There is no proof producer in
this release. A lower setting in the table stays ineligible and an otherwise eligible Flight
records `proof_missing` when no proof exists. A changed class definition needs a new revision
and proof. A changed bench set, results or corpus also requires a new proof. Evidence found red
in the recorded results latches a regression until a new passing proof is recorded.

A cheaper Pilot that exhausts its existing fix rounds after repeated definitive review or check
failures can retry once on the strongest setting after its checkpoint is verified. A check that
cannot run, a timed-out or interrupted check, a temporary failure (exit 75), and a review that
cannot complete contribute no quality failure. If Lucy cannot verify the complete checkpoint,
it keeps the work for the owner. A later Pilot on the same Flight keeps the strongest setting
after escalation. Automatic escalation and regression from a qualified setting require the
forthcoming proof producer.

## Reading results

`lucy flights show <org>/<flight>` shows every run's recorded setting, decision reason and
whether it escalated. The attach stream and traces carry routed settings. `lucy status` reports
Pilot tokens per merged pull request by Runway, class and setting, including cache tokens.
A merged pull request appears once in each setting it used. An escalated Flight therefore
contributes its original and retry usage to the respective rows. Reviews and supervisor calls
use independent settings and are outside this Pilot usage calculation. Each row counts pull
requests with and without recorded usage. The average uses the ones with complete usage.

Historical runs and runs with no explicit selection have an unknown setting. An absent token
report is unknown usage. A missing selection on an unleased run means the broker has yet to
choose one. Validation and review-only runs have no Pilot.
