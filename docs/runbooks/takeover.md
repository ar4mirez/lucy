---
id: runbook-takeover
title: Take over and hand back a task class
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-RUN-012, LUCY-VAL-008]
---

# Take over and hand back a task class

No class is taken over by default. Use this runbook to move one ship task class from an existing
supervisor to lucy, then return it when needed. The examples use org `example-org`, class
`ship-web`, and Runway `web`, which names the repository `example-org/web`.

## Prepare

1. Start the daemon and admit the org's Airspace and Runways. For live work, start the org's Linux
   container and container runner, and configure a [Sandbox binding](../tech/sandbox.md) that the
   daemon can open. Wait for all host runs across all orgs to finish before requesting takeover.
2. Configure the [GitHub forge](../tech/forge.md) through the org's gateway. Give each Runway a
   repository whose remote resolves and a target branch with required checks that GitHub reports.
   The takeover reads the names of these checks. At merge, the required checks must be reported
   green for the head being merged.
3. [Import and replay shadow tasks](shadow.md) for the class. In
   `lucy shadow report --org example-org`, the class must have tasks and must show
   `takeover_blocked` as false. Looser decisions, missing replays and failed replays block it.
4. Configure a [`lucy-review` binding](../tech/check.md#review) for each Runway used in replay.
   Before importing, make the case commits available in that Runway's
   [bare pool clone](../tech/worktree.md), since bench uses only commits already present there.
   Import historical validation cases with
   `lucy bench import cases.jsonl` and replay them with
   `lucy bench run --org example-org --class ship-web`. Check
   `lucy bench report --org example-org` after replay. The class must have cases and show `gate_open` as true.
   Every case must replay, the caught share and minimum count must meet the Airspace thresholds,
   and a correctness blocker that requires running check stages keeps the gate shut in this release.
   See [benchmark setup and results](../tech/bench.md).
5. Have the existing supervisor read the [ownership contract](../tech/takeover.md#listing-the-contract)
   before queuing work. Use the same class name in both supervisors, in shadow and bench evidence,
   and in the Flight's `spec.class`. Under [D17](../decisions/D17-takeover-by-task-class.md), the
   first live class uses `owner` posture with green required forge checks. Check isolation must
   improve before an autonomous posture or a second class.

## Take over

Run locally as the owner. The command needs `admin` scope. Repeat `--repo` for each Runway name
you want covered. The command records the reason. The posture defaults to `owner` and the shape
defaults to `ship`.

```sh
lucy takeover example-org ship-web --repo web --reason "Shadow and benchmark evidence meet the gate"
```

On success, expect output like this.

```text
taken: example-org/ship-web
state: held
shape: ship
posture: owner
taken_by: local/uid/1000
taken_at: 2026-12-03T10:04:05Z
runways[1]{name,repository,remote,branch,posture,required_checks}:
  web,example-org/web,https://github.com/example-org/web.git,main,owner,ci
```

A failed evidence check prints `taken: false` and a `refused` table with `check`, `runway` and
`why`. The command exits 1 and records no takeover. Fix each listed failure and retry.

| Check | What causes refusal |
|---|---|
| `host` | Any org has a live host run. |
| `org` | The daemon has admitted no Airspace for the org. |
| `shape` | The shape is `research` or `hold` (a holder class for bot pull requests). |
| `held` | lucy already holds the class, or its handback is still being completed. |
| `shadow` | The class has no imported shadow tasks, or at least one task is looser, unreplayed or failed to replay. |
| `bench` | The class has no benchmark cases or its bench gate is shut. Check replay results and the Runway's review binding. |
| `sandbox` | The org has no Sandbox binding that opens. |
| `runway` | The named Runway is missing from the org's admitted config. |
| `repository` | The Runway names no repository, or its remote cannot be resolved. |
| `posture` | The Runway's posture cannot be read, or the requested posture is looser than the Runway's. From loosest to strictest the order is `green`, `owner`, `client`. |
| `required_checks` | The forge read fails or returns no required checks for the branch. Check the route, the verified forge identity and the branch rules. |

The CLI or API also rejects missing or invalid arguments. Supply an org, a class matching
`[a-z0-9][a-z0-9-]{0,31}`, one to sixteen distinct Runway names of 1–200 bytes each, and a
nonblank reason of at most 512 bytes that does not look like a credential. If you specify
`--posture`, use `owner`, `green` or `client`. Use `ship` if you specify `--shape`. A caller needs the right scope, and the
daemon must be reachable. If the record changes while the daemon checks the evidence, inspect
the current state and retry if appropriate.

## Check ownership and dispatch

```sh
lucy takeover ls --org example-org
lucy takeover ls --org example-org --json
```

Check for the `held` row and the intended Runways and posture. The plain list prints
`takeovers[0]: none` when there are no records in scope. The existing supervisor skips new tasks
of a `held` or `suspended` class. Its work already in flight finishes there, and other classes stay
with their existing supervisor.

When you run the daemon with `--dispatch`, it can dispatch Ready ship Flights you configure for
that class. A Flight on a real remote must use a covered Runway at its recorded remote and a
posture no looser than the takeover's. With `owner` posture you still approve each merge, and
the normal push, proof and merge policies apply.

The gate checks the shadow report and bench gate again at each otherwise eligible new dispatch.
If either regresses, lucy records `suspended` with the reason and asks the owner in
`lucy decisions`. Suspension blocks new dispatch and merges. In-flight checkout, push and proof
can continue if their other gates pass. The existing supervisor still skips the class. Fix the
evidence and run `lucy takeover` again, or hand the class back.

## Hand back

```sh
lucy handback example-org ship-web
```

Use `--json` for the same hand-off data as JSON. Handback accepts `decide` or `admin` scope.
From a paired device with `decide`, use `lucy --remote example-device handback example-org ship-web`.

The gate closes when `handed_back` is recorded. lucy grounds active Flights, stops queued runs
and tells live runs to stop on their next heartbeat. It withholds undispatched Ready Flights,
withdraws pending merge and push decisions or clearances, and leaves pull requests and branches
on the forge. Any transfer already forwarded to GitHub can still finish.

The output starts with `handed_back: example-org/ship-web` and a hand-off table ordered by Flight
name. If the class has no Flights, it prints `flights[0]: none`.

| Column | Use at hand-off |
|---|---|
| `flight`, `state` | Identify the Flight and its state. Active Flights are `grounded`, undispatched Ready Flights are `ready`, and terminal Flights keep their state. |
| `branch`, `pushed_head` | Find the known branch and last confirmed pushed commit. Inspect the forge for any transfer that finished after handback. |
| `pull_request` | Find the existing pull request, if known. |
| `unpushed_slots` | Find quarantined worktree slots by repository and slot number. Inspect or recover unlanded work before discarding a slot. |

Unknown branch, pushed head and pull request values are empty. Confirm `handed_back` with
`lucy takeover ls`. The existing supervisor can now queue the class again, using the table to
pick up work. Repeating handback returns the saved table, including after a listed slot was
discarded. A class lucy never held returns an error.

## Recover an interrupted handback

Restart lucy with its existing state. If the handback was recorded, the daemon finishes
grounding from the event log before resuming scheduling. Run `lucy handback` again to retrieve
the table, or to make the request again if the interruption happened before the record was written.

If the daemon cannot recover, leave it stopped. Use [the daemon stop procedure](daemon.md) if it
is still running and prevent automatic restarts. The existing supervisor retains its last
ownership answer during an outage. Once you have verified lucy is stopped, explicitly override
that answer in the existing supervisor to resume the class. Reconcile ownership before
restarting lucy because stopping it leaves the takeover record intact.
