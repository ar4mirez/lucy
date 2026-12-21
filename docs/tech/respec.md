---
id: tech-respec
title: Re-specifying a flight in flight
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-SPEC-012, LUCY-VAL-003, LUCY-POL-005]
---

# Re-specifying a flight in flight

The Tower fixes a flight's goal and acceptance test from its `task.dispatched` event. Editing the
Flight file and running `lucy config reload` validates and applies the file, but a flight already
flying keeps what it was dispatched with, and so does its review. When the owner settles the scope
during a run (issue 290), `lucy respec` is how the flight learns of it.

## `lucy respec <org>/<flight>`

It is the API method `flights.respec` and needs `decide` scope, as `lucy answer`, `lucy approve` and
`lucy cancel` do: a device paired with `read` only is refused before anything runs. Like every
mutating call it is recorded as an `api.command` event under the caller's name. There is no MCP
tool and no automatic path: a reload never re-specifies a flight by itself.

1. Edit the Flight file, then run `lucy config reload`. The daemon validates the directory and, if
   nothing is refused, runs on it.
2. Run `lucy respec <org>/<flight>`. The daemon reads the flight's Flight resource **in the config it
   runs on**, not the file on disk, so an edit that was never reloaded, or that a reload refused,
   changes nothing.
3. The Tower records `task.respecified`: the new `goal`, the new `acceptance` (capped like a dispatch
   caps it, 1 KiB), and `by`, the caller. The event's actor is the caller too, so the log says who and
   when.

A flight that already has the file's goal and acceptance records nothing and says so (`unchanged`).

## What changes, and from when

The Tower's state is a projection of the flight's events, so the new goal and acceptance survive a
restart: replay applies `task.respecified` in order, as it applies a posture tightening.

| Read from | Gets the new spec |
|---|---|
| The next Pilot run (a retry, a replacement, a `lucy refresh` run) | Its goal, when the run is started |
| The review of what a run pushes (LUCY-VAL-003) | The acceptance, when the review starts |
| The pull request lucy opens for a push | The goal and acceptance, when it is opened |
| `lucy flights` and `flights.list` | `goal` and `acceptance` in force, `respecified_by` and `respecified_at` |

A Pilot that is working keeps the goal it was started with; nothing is stopped or restarted. A pull
request that is already open keeps its text.

## What never changes

Only the goal and the acceptance change. The daemon compares the rest of the Flight resource with the
flight and **refuses, naming each difference and recording nothing**, when its runway, class,
closes, delivery, autonomy or shape is not the flight's. The autonomy comparison is of the posture the
file resolves to (its Runway's, tightened by its own) with the posture the flight flies under, so a
file that asks for a looser posture, or a promotion that does not apply in flight (LUCY-POL-005), is
refused; the flight's posture, exceptions, pipeline and merge decision are never touched. No merge
gate, proof gate or posture is loosened: a held merge still holds, lucy's proof of a head is still
required, and a re-specified acceptance only changes what the next review checks the diff against.

It is also refused for a flight that ended, a holder flight (it has no Flight resource), a Flight
resource that is not admitted and Ready in the running config, an empty goal or an empty acceptance.
