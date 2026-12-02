---
id: tech-recorder
title: "lucy: the flight recorder and lucy replay"
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-OPS-004]
---

# lucy: the flight recorder and lucy replay

Each run a runner starts has a flight recorder (LUCY-OPS-004), so a session can be looked at
afterwards as it happened. The code is `internal/runner/recorder.go` and `cmd/lucy/replay.go`.

## What it keeps

Every line the run's program writes, on standard output or standard error, its harness's
protocol included (Claude Code's stream-json), is recorded as one JSON line with its time and
stream, in `recorder/<org>/<run>.jsonl` in lucy's state directory (`lucy runner --recorder-dir`
to choose another), 0600 in 0700 directories. A harness's standard output is `out` and its
standard error `err`; a program without a harness writes both to one pipe, as it always has, so
its lines are all `out`. A last line without a newline is kept. A run started again on the same
machine appends to its recording within the same 16 MiB.

- **Redacted before it is written.** Each line goes through the same redaction as policy decision
  records (`policy.Redact`): Authorization and Cookie values, URL credentials,
  credential-named query parameters and `NAME=value` assignments, tokens with a known prefix, and
  long random-looking strings. The work never holds a credential to begin with: the runner keeps
  the run's capability token in memory and gives the work only its own gateway socket, and the
  vault never reaches a runner. Redaction is a pattern match, so a secret the work prints in a
  form none of those patterns knows would be kept; the recording is 0600 for that reason.
- **Bounded.** A run's recording stops at 16 MiB, with one `truncated` record at the end.
- **Kept 14 days.** Recordings last written longer ago are removed, through the path guard with
  the recorder directory as its only root, when a run starts.
- **Never backed up.** Backups copy the database only, and the recordings are not in it.
- **Never in the way.** A recording that cannot be opened is logged, and the run goes on.

## lucy replay

```sh
lucy replay acme/f1#2              # the session, line by line
lucy replay acme/f1#2 --json       # the stored lines
```

It reads the recording on this machine only, with no daemon, and changes nothing. Each line shows
the time since the first line, the stream (`out` or `err`) and the text, escaped as all untrusted
text lucy prints, then the number of lines and whether the recording was truncated. It is not one
of the commands `lucy --remote` runs, so a paired device cannot read a recording. What lucy
recorded about the run itself is in `lucy events --run <org>/<run>`.
