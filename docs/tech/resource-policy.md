---
id: tech-resource-policy
title: Daemon resource policy
status: active
version: 5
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
    maxHandoffs: 6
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
no inherited value is unlimited, except that bounded sessions default to 30 seconds for their handoff
and eight handoffs in a row. A machine pacing threshold is a floor because a higher percentage
applies the concurrency reduction sooner.

## Admission and runway

The broker considers the queue from oldest to newest among the runs the requesting runner can
serve. A run held by a budget, pacing or concurrency condition keeps its place. Work for another
Runway can use a slot when an older run cannot use it. Runners poll again automatically.

The daily window opens at 00:00 UTC each day and the weekly window opens at 00:00 UTC Monday.
All Runways in one org use the same recorded org total. A Runway with a token override tests its
dispatches against that threshold. Pilot usage includes input, output, cache reads and cache writes,
read from the event log through an index of its usage records.
A fresh review and each supervisor call contribute their recorded tokens. If an upstream or
harness omits usage, the policy uses the counts that reached the event log. The review and supervisor limits still gate their own calls against their existing shared
org-day model tally, even below the org dispatch allowance. A dispatch at or above either effective allowance is held until that window
resets or the owner changes the allowance. Leased work can spend more before it ends.

lucy projects time to exhaustion from the recorded total and elapsed time in each window. If
exhaustion is projected before reset, Flights wait unless their owner-configured
`metadata.labels.urgency` is `urgent`. If runway falls below `paceThresholdPercent` of the time
to reset (default 50), the broker further caps concurrent leases at `paceConcurrency` (default
one). [Pilot routing](routing.md) resolves settings on the same admission path. Pacing leaves live work
running. Alerts, deferrals and admissions appear as `resource.decision` events with their recorded usage and
applicable limits. Repeated polls
of the same decision add no duplicate resource event.

## Checks and sessions

`checksByClass` controls advisory (`soft`) stages and exact-input review reuse. Full checks include all
configured stages and a fresh complete review. Light checks include all required stages and
can use a verdict already recorded for the exact review input. The review, scans, check and
delivery gates still decide on that run's commit. An explicit full review request has priority.

A run's level is the first of these that applies:

1. A recognized risk label on the Flight: full.
2. No `checksByClass` at any level that applies to the Runway: none. All stages run, and a refresh or
   validation can reuse an exact-input verdict, as without a policy.
3. The entry of the Flight's class.
4. Otherwise, for a Flight with no class or a class with no entry: full.

A risk label has one of two forms: the label `risk` with one risk name as its value
(`risk: security`), or a label key `risk/<name>` with any value (`risk/security: "yes"`). The risk
names, spelled exactly, are `auth`, `billing`, `credential`, `credentials`, `isolation`, `merge`,
`merge-path`, `migration`, `migrations`, `production-deploy`, `production-deploys`, `push`, `push-path`
and `security`. Any other name uses the class default, and `lucy config validate` and `lucy flights`
warn of it.

### Session limits

The lease sets the bounds. The runner watches the harness's main-loop model turns, occupied
context tokens and wall time. Wall time and the handoff interval count only while the Pilot works:
time spent placing the run, in lucy's checks, review and policy decisions, or waiting for the
owner's answer does not count.

- **At a limit** the runner tells a Pilot in the middle of a turn at once. For `handoffSeconds` it
  accepts only what a checkpoint needs, each as one whole Bash command: `git add` with `-A`, `--all` or
  literal paths, `git commit -m` with a literal message, and `git push origin` of `HEAD` to the run's own
  branch. The policy engine decides and records them as at any other time, so a command refused before the
  limit is refused after it. Every other tool request is held.
- **Finished work goes on.** A turn the Pilot ends before it is told of a limit still goes through checks,
  review and delivery. If those need more Pilot work, it goes to the next session.
- **The handoff** is untrusted context, redacted with lucy's existing redactor before it is stored. Once
  the Pilot's program has exited, the runner compares the checkpoint with the Pilot's work. On the
  host the worktree must be clean and on the run's branch. In a container the checkout must be
  clean, at the commit lucy took from the run's Git socket. A new Pilot generation then receives the
  handoff and the [retry checkout](retry.md). A missing handoff, or a checkpoint that does not match,
  holds the Flight for the owner with that reason and starts no successor.
- **A stop wins.** If the owner cancels, or the Pilot timeout ends the run, before its handoff is
  finished, the run ends stopped and no successor starts. Its checkpoint and handoff text are kept.
- **Automatic replacement is bounded.** `maxHandoffs` (default eight once a session limit is set) is how
  many sessions a handoff may start in a row on one Flight. Refresh, validation and review-only runs
  and replacements of lost sessions are not counted. An owner's answer or retry, or a new refresh,
  starts the count again. At the bound lucy starts no session: the Flight waits for the owner with
  `handoff_limit`, its work and last handoff kept, and an answer starts a new session from them.

### Kept container checkouts

The container checkout of a bounded Pilot, or of one on a [cheaper routed setting](routing.md), ends in `-checkpoint`, and the run's events name it from the
start. The shim removes it when the run ends done, or when its state shows lucy has all of the work.
It stays when the run needs the owner (a verified routing retry does not), when it holds work lucy has not taken, when its shim was
killed or lost its runner, and whenever its state cannot be read. The events then say it was kept.
Until it is removed, the org's later runs in that container can read it.

lucy never sweeps a kept checkout. To remove one, find its path with
`lucy events --run '<org>/<run>'`, recover what you need, then delete that one directory from a shell in
the org's container. Leave the container's other `lucy-` directories to lucy.

## Seeing the policy

`lucy status`, the TUI's Resources tab and the phone page's Status view show the effective limits,
recorded usage, runway, queued and leased work, current deferrals and recent decisions. Use `lucy events` for the
complete event history. A run viewer also streams the run’s resource decisions. Use `lucy events --run '<org>/<run>'` for one run's decisions and handoff.
