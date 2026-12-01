---
id: runbook-shadow
title: Shadow mode
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-RUN-012]
---

# Shadow mode

**When:** giving lucy the existing supervisor's tasks to compare its own decisions with, before it
takes a task class over.

**Needs:** a running daemon whose config admits the org's Airspace, and an import file in the
[format](../tech/shadow.md). Producing the file is outside lucy.

1. Check the file and import it: `lucy shadow import tasks.jsonl`. It prints how many tasks were
   imported and how many were unchanged. A refused file names the line and imports nothing. A task
   the daemon refuses (an org with no admitted Airspace, or a task id reused with other contents)
   stops the import there: it names the task, and the tasks before it stay recorded. Fix the file
   and import it again; a task already imported is left as it is.
   Each new task is replayed in simulation as it is recorded, and the import prints the verdicts.
   A task not replayed is listed under `not_replayed` with its reason: one recorded as failed is
   tried again only by `lucy shadow replay --retry-failed`, any other by `lucy shadow replay`.
2. List what is imported: `lucy shadow ls [--org <org>]`.
3. Compare: `lucy shadow report [--org <org>] [--tasks]`. Each class shows its tasks by verdict
   (matching, stricter, different, looser), its verdict and `takeover_blocked`; `--tasks` shows
   each task's questions and end, side by side ([how they compare](../tech/shadow.md#compare)).
4. If a task is not replayed (an import that reported a replay error, or tasks imported by an
   older lucy): `lucy shadow replay [--org <org>]`. It replays in batches until none remain; if it
   stops on an error, the tasks already replayed are kept, and running it again with the same flags
   continues. A task whose replay fails is named, recorded as failed and skipped, and the command
   exits 1; its class shows it under `failed` and stays blocked. After fixing the cause, `lucy shadow replay
   --retry-failed` tries the failed tasks again.

**Check:** `lucy events` shows a `shadow.task_imported` per new task and a `shadow.task_replayed`
(or `shadow.task_replay_failed`) per replay on `shadow/<org>`. A class with a looser task stays blocked: lucy would have merged
where the existing supervisor did not.
