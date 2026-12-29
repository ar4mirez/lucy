---
id: tech-resource-policy
title: Daemon resource policy
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-ORG-008]
---

# Daemon resource policy

Configure the optional policy in `resource-policy.yaml` at the root of the daemon's resource
directory. Validate it with `lucy config validate` and apply it with `lucy config reload`. The
file holds one resource. A refused reload keeps the previous policy. An invalid policy file
refuses startup.

```yaml
apiVersion: lucy/v1alpha1
kind: ResourcePolicy
metadata: { name: policy, namespace: machine }
spec:
  machine:
    concurrency: 8
    maxWallSeconds: 3600
  defaults:
    concurrency: 3
    maxTurns: 100
    maxContextTokens: 120000
    maxWallSeconds: 1800
    maxSessions: 6
    handoffSeconds: 30
    dailyTokens: 1000000
    weeklyTokens: 4000000
    paceThresholdPercent: 50
    paceConcurrency: 1
    checksByClass:
      docs: light
  orgs:
    demo:
      limits:
        dailyTokens: 2000000
      projects:
        web:
          concurrency: 1
          maxWallSeconds: 2400
          checksByClass:
            docs: full
```

The machine counts all active leases. Each org counts its own, and each Runway counts leases of
its org and Runway. An org's `concurrency` is also the inherited per-project value. A project can
replace its own value and still has to fit in the aggregate org and machine slots. Reloaded values
apply to new leases. Running leases retain their session and check settings and continue to
occupy capacity until they end or the daemon expires their fences. The existing one-live-run
limit for a container still applies.

Scalar fields inherit independently. Class entries merge by key. Machine bounds cap the same
resource values downstream, and `full` on a machine class is a floor. An omitted setting with
no inherited value is unlimited, except that bounded sessions default to eight per Flight and
30 seconds for their handoff. A machine pacing threshold is a floor because a higher percentage
applies the concurrency reduction sooner.

## Admission and runway

The broker considers the queue from oldest to newest among the runs the requesting runner can
serve. A run held by a budget, pacing or concurrency condition keeps its place. Work for another
Runway can use a slot when an older run cannot use it. Runners poll again automatically.

The daily window opens at 00:00 UTC each day and the weekly window opens at 00:00 UTC Monday.
All Runways in one org use the same recorded org total. A Runway with a token override tests its
dispatches against that threshold. Pilot usage includes input, output, cache reads and cache writes.
A fresh review and each supervisor call contribute their recorded tokens. If an upstream or
harness omits usage, the policy uses the counts that reached the event log. The review and supervisor limits still gate their own calls against their existing shared
org-day model tally, even below the org dispatch allowance. A dispatch at or above either effective allowance is held until that window
resets or the owner changes the allowance. Leased work can spend more before it ends.

lucy projects time to exhaustion from the recorded total and elapsed time in each window. If
exhaustion is projected before reset, Flights wait unless their owner-configured
`metadata.labels.urgency` is `urgent`. If runway falls below `paceThresholdPercent` of the time
to reset (default 50), the broker further caps concurrent leases at `paceConcurrency` (default
one). It records that no class is eligible for less expensive routing. Pacing leaves live work
running. Alerts, deferrals and admissions appear as `resource.decision` events with their recorded usage and
applicable limits. Repeated polls
of the same decision add no duplicate resource event.

## Checks and sessions

`checksByClass` controls advisory stages and exact-input review reuse. Full checks include all
configured stages and a fresh complete review. Light checks include all required stages and
can use a verdict already recorded for the exact review input. The review, scans, check and
delivery gates still decide on that run's commit. An explicit full review request has priority.

Risk labels raise a Flight to full. Set `metadata.labels.risk` to a risk name, or use a label key
such as `risk/security`. The recognized risks include security, credentials, isolation, merge,
push, migration, billing, auth and production-deploy. Unrecognized values use the class default.
A Flight with no class or class default receives full checks.

The lease sets the bounds. The runner watches the harness's main-loop model turns, occupied
context tokens and elapsed wall time. On a limit the runner refuses new tool requests and gives
the Pilot a bounded interval to return a text handoff. The Pilot is prompted to checkpoint as it
works. A container Pilot's checkpoint is taken over the existing Git socket. A host checkout must
have no uncommitted work for automated continuation. A handoff is untrusted context, redacted
with lucy's existing redactor before it is stored. A new Pilot generation receives the handoff
plus the existing [retry checkout](retry.md). A missing handoff or unverifiable checkpoint holds
the Flight for the owner. Bounded container checkouts are retained for recovery and ordinary
checkout sweeps skip them. The last allowed session's work remains available if the session cap
ends the Flight.

## Seeing the policy

`lucy status`, the TUI's Resources tab and the phone page's Status view show the effective limits,
recorded usage, runway, queued and leased work, current deferrals and recent decisions. Use `lucy events` for the
complete event history. A run viewer also streams the run’s resource decisions. Use `lucy events --run '<org>/<run>'` for one run's decisions and handoff.
