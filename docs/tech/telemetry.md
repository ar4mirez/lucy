---
id: tech-telemetry
title: "lucy: traces"
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-OPS-004]
---

# lucy: traces

lucy writes OpenTelemetry traces of its work (LUCY-OPS-004), with its own exporter and the
standard library only. They are off until `config.toml` turns them on. The code is
`internal/telemetry`.

```toml
[telemetry]
traces = "on"                   # "off", or no section: no traces
collector = "127.0.0.1:4318"    # optional: also send them here
```

## What a trace holds

Each flight is a trace, and each span is made from the event log when what it covers ends, from
that event and the start its stream already recorded. So the traces keep no state of their own,
and a daemon restart loses none.

| Span | From | Until | Attributes |
|---|---|---|---|
| `flight` (the root) | `task.dispatched` | `task.takeoff`, `task.reported`, `task.grounded` or `task.merged_outside` | org, flight, outcome, the Tower's fixed grounding reason |
| `pilot session` | `task.pilot_started` | `task.pilot_exited` | session, generation, exit |
| `run` | `run.queued` | `run.finished` | run, generation, outcome, pushed |
| `Pilot setting` | `run.leased` (an instant) | | class, harness, version, model, effort, routing reason |
| `check <stage>` | its recorded duration | `check.stage_ran` | runway, stage, enforcement, outcome |
| `review` | `review.completed` (an instant) | | run, blockers, tokens, same-family, security lens, failure kind |

A span carries ids, names, timings, states and counts only. It never holds a goal, a question or
an answer, a reason a Pilot or a run wrote, a finding, a check's output, code, or a secret. A span
whose work failed has OTLP's error status. Trace and span ids are derived from lucy's own ids, so
the same flight is always the same trace. Check stages are traced per tree, since their events do
not name a run.

## Where traces go

The daemon reads the log as the `telemetry` consumer every 10 seconds. It writes each batch as
one OTLP/JSON `ExportTraceServiceRequest` line to `traces/traces-<UTC day>.jsonl` in lucy's state
directory (0600 files in a 0700 directory), keeps seven days, and on every step, with or without
new events, removes older files through the path guard. It acknowledges a batch once its spans
are in the file; a daemon stopped between the two writes that batch again.

With `collector` set, it also POSTs each batch to `http://<collector>/v1/traces`, OTLP/HTTP with
JSON, without TLS (the [security checklist](../security/checklist.md)'s one exception to 1.1).
The collector must be a literal loopback or tailnet `ip:port`, as the remote transport's addresses
are; any other, and any hostname (even `localhost`), refuses the daemon's start, so no DNS lookup
can point it elsewhere. The POST goes to that address only: no proxy from the
environment, and a redirect is not followed. A collector that does not answer is logged, and the
file still holds the spans. Nothing leaves the machine unless a collector is named. Turning traces
on, or changing the collector, takes a daemon restart.

A session's own lines are kept by the flight recorder, not in traces: see [recorder](recorder.md).
