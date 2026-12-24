---
id: tech-cancel
title: Cancelling a flight and the refusal breaker
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-RUN-004, LUCY-RUN-011, LUCY-RUN-013]
---

# Cancelling a flight and the refusal breaker

Two ways a run stops before it ends on its own (issue 230): the owner cancels it, or lucy ends a
session whose tool calls are all refused. The daemon also stops a run it cannot give a token to
resume with after the owner answers ([capabilities](capability.md#reissue)).

## `lucy cancel`

`lucy cancel <org>/<flight>[#<run>]` is the API method `flights.cancel`, and the MCP tool
`cancel`. It needs `decide` scope, as `lucy answer` and `lucy approve` do, so a device paired
with `read` only is refused before anything runs. Like every mutating call it is recorded as an
`api.command` event under the caller's name.

For a flight with a Pilot working, queued, asking, or about to start, the Tower:

1. asks the runtime to stop the flight's live run. A **queued** run finishes as `stopped` at
   once ("stopped before a runner took it"). A **leased** run is told on its runner's next
   heartbeat (every third of the lease TTL: 20 seconds by default); the runner kills the Pilot and
   everything it started, and finishes the run as `stopped`. Until then the daemon refuses the
   run's pushes, pull requests and answers (it is fenced).
2. records `task.pilot_exited` (`stopped`) and `task.grounded` with reason `cancelled`, in one
   step, as the caller. The log says who (`local/uid/<uid>`, or `https/device/<id>`) and when, and
   the grounding's detail repeats the name. The flight is **grounded**, which is final: no
   replacement Pilot starts, and the decisions it held open (a question, a need) are archived.

The run's worktree slot follows the usual rules when the run finishes: it is released if its work
landed, else **quarantined** with its commits on its branch (`lucy worktree ls`). Nothing is pushed
or merged by a cancel; a pull request the flight opened stays as it is.

What it refuses, with nothing cancelled:

- a flight the org does not have (the org is part of the name);
- `#<run>` that is not the flight's current run;
- a flight that ended (`grounded`, `takeoff`, `reported`, ...), and one whose pull request is in
  `review` or `holding`: it has no run to stop, and its merge stays yours to decide (`lucy merge`,
  `lucy approve`).

A flight that asks you something is cancelled too, including one whose run already ended
needing you (a failed check, a refusal stop): the question closes with the flight. The TUI has
no cancel key; use the command.

## The refusal breaker

A Pilot's prompted tool calls are decided by lucy's policy. A run whose every call is refused
cannot succeed, but the Pilot keeps asking, and each turn costs tokens: one ship run spent about
4.1M tokens (about $2.22) on calls the policy refused every time.

The runner counts the session's refused calls (`runner.RefusalLimit`, **5**). The session ends when

- 5 calls in a row were refused, whatever the tools (any allowed call resets the count), or
- one tool was refused 5 times without being allowed once since its last allowed call, even with
  other tools working in between.

A command the runner handled itself, a second question and a control request lucy does not serve
do not count. The runner then kills the Pilot (as it does a session that failed), and the run ends
`needs_owner` with the need **`tools_refused`**. Its reason, and one `lucy: the refusal breaker
ended the session` event, name the count, the last refused tool and the rule that refused it.
Tokens stop at the kill: nothing the harness had in flight is waited for.

The Tower opens **one** decision, as for any need: *"The Pilot's tool calls kept being refused,
so lucy ended its session..."*, with the run's events to read (`lucy events --run <org>/<run>`).
`lucy answer <flight> retry` (with what the Pilot should do instead) starts the next run from
the last commit the earlier run made, told that its calls were refused and what you said
([a retry continues the work](retry.md)); `lucy cancel` ends the flight. Nothing times the
question out. The count is per session: a retry starts at zero, and a retry that is refused again
stops again after five.

The threshold is a constant of lucy, not config: five refusals in a row is already a loop, and a
per-Runway setting would be a way to switch the breaker off. Change the policy or the goal to
change what the Pilot is refused.
