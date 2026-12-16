---
id: site-using-tui
title: The dashboard
status: active
version: 1
owner: ar4mirez
requirements: []
---

# The dashboard

```sh
lucy tui
```

It needs the daemon running. The dashboard only reads: you answer and approve from the CLI, so
keep a second terminal open.

## Views

| Key | View | Shows |
|---|---|---|
| `1` | Flights | Each task, its state and cost |
| `2` | Runs | Each attempt at a task |
| `3` | Decisions | What waits on you, and the command that settles it |
| `4` | Events | The log as it happens |

## Keys

| Key | Does |
|---|---|
| `1` to `4`, `Tab`, `Shift+Tab`, `←` `→`, `h` `l` | Switch view |
| `↑` `↓`, `j` `k` | Move the selection |
| `r` | Refresh now |
| `Enter` | Open the selected run |
| `q`, `Esc`, `Ctrl-C` | Back, or quit |

## Opening a run

- A **live** run (queued or running) opens `lucy attach`, view only. Leave with `q`, `Esc` or
  `Ctrl-C`. The run is not affected.
- A **finished** run opens its stored output. Scroll with `j` `k`, `PgUp` `PgDn`, `g` and `G`;
  `r` reloads.

To type into a live run, use `lucy attach --input 'acme/greeting#1'`.
