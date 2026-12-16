---
id: site-how-to-takeover
title: Work on a real repository
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-RUN-012, LUCY-VAL-008]
---

# Work on a real repository

This is the one way lucy works on a repository on GitHub today, and it is a **migration path**, not
a quick start. You need tasks you already run under another supervisor, and evidence that lucy
decides them as well. Without that, use a [practice repository](../get-started/coding-flight.md).

## Take over and hand back a task class

A **class** is a label for a kind of task, such as `ship-web`. No class is taken over by default. Use `lucy takeover` to give lucy new ship tasks of a class
on specific projects. Use `lucy handback` to return the class to your existing supervisor.

The examples use the Airspace `acme`, task class `ship-web` and Runway `web` with
repository `example-org/web`. Use the same class name in your evidence, your existing supervisor
and the [Flight's `spec.class`](../reference/configuration/flight.md#task-class).

## Prepare the class

1. [Declare the Airspace and Runway](declare-org.md). The Runway must name a repository with a
   resolvable remote. Set up the [GitHub forge route](gateway.md#configure-the-github-forge-route)
   and configure required checks on the Runway's target branch so GitHub reports them to lucy.
2. [Start the org's container runner on Linux](containers.md). The daemon must be able to open the
   org's Sandbox binding. Wait for any live host runs to finish.
3. Use `lucy shadow import` to import your existing supervisor's tasks of the class. In
   `lucy shadow report --org acme`, check that the class has tasks and is clear for
   takeover. A looser decision, missing replay or failed replay blocks it.
4. Configure a Runway with a [`lucy-review` binding](../reference/configuration/adapter-binding.md).
   Use `lucy bench import` to load past validation cases of the class and `lucy bench run` to
   replay them. In `lucy bench report --org acme`, check that the class has cases and its
   gate is open. Replay needs the case commits in lucy's bare clone of the case's Runway.
5. Have your existing supervisor check ownership before it queues new tasks. It reads
   `lucy takeover ls --json`, skips classes marked `held` or `suspended`, and keeps its last
   ownership answer if lucy is unreachable.

Use `owner` posture for the first live class and require GitHub checks to be green before
merging. Check isolation must improve before an autonomous posture or a second class.
[Security](../security.md#what-the-pilots-container-isolates)

## Take over and check ownership

Run both commands from the machine running the daemon.

```sh
lucy takeover acme ship-web --repo web --posture owner --reason "Shadow and benchmark evidence meet the gate"
lucy takeover ls --org acme
```

Pass the **Runway name** to `--repo`. Repeat that option for multiple Runways. Takeover requires
a ship class and a posture as strict as or stricter than each Runway's. A successful takeover
lists the class as `held`. If lucy refuses it, use the `refused` table to fix the failed checks.

Your existing supervisor finishes tasks it already started. With the daemon's `--dispatch`
option, lucy can start Ready ship Flights you configure for the class and the recorded Runways
at their recorded remotes. Push and merge still require the normal checks and approvals.

If shadow or benchmark evidence regresses, the next eligible dispatch suspends the class and
`lucy decisions` shows why. In-flight checkout, push and proof can continue, while new dispatch
and merges stop. Restore the evidence and run `lucy takeover` again, or hand the class back.
Your existing supervisor keeps skipping the class while it is suspended.

## Hand back and pick up the work

```sh
lucy handback acme ship-web
lucy takeover ls --org acme
```

Handback can also run from a paired device with `decide` permission. lucy records
`handed_back`, grounds the class's active Flights, leaves branches in place and leaves existing pull
requests open. Use the hand-off table to find each Flight's branch, last confirmed pushed
commit, pull request and quarantined slots containing unlanded or uncertain work. Use
`--json` for structured output. The existing supervisor can resume queuing tasks in the class.

If a crash interrupts the handback, restart the daemon with its existing state and repeat the
command. lucy resumes any recorded handback and repeated calls return the same saved table.
If lucy cannot recover, leave the daemon stopped and explicitly override its last ownership
answer in the existing supervisor before resuming work there.

For every refusal, the full hand-off procedure and the versioned ownership fields, see the
[takeover and handback runbook](https://github.com/ar4mirez/lucy/blob/main/docs/runbooks/takeover.md).
