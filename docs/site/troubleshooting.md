---
id: site-troubleshooting
title: Troubleshooting
status: active
version: 4
owner: ar4mirez
requirements: []
---

# Troubleshooting

Start with these four. The daemon, runner and gateway print their logs in their own terminals.

```sh
lucy status
lucy preflight --check
lucy config status
lucy decisions
```

## Install

| Symptom | Fix |
|---|---|
| `lucy: command not found` | [Activate mise](https://mise.jdx.dev/getting-started.html) in your shell and open a new terminal |
| `lucy --version` is older than these pages | mise holds back new releases. Install by number: `lucy self-update --to {{ lucy_release }}` |
| A `fail` row in `lucy preflight --check` | Follow its `fix` line. Rows under `host` are advice and do not block a Flight |

## Daemon

| Symptom | Fix |
|---|---|
| `lucy daemon is not running` | Start `lucy daemon`. Both terminals must have the same `XDG_RUNTIME_DIR` |
| `another lucy daemon is running` | Use it, or stop it with `lucy daemon stop` |
| `insecure runtime directory` | Set the printed directory's mode to `0700` |
| `socket path too long` | Set `XDG_RUNTIME_DIR` to a shorter path |
| `internal error` with a `request_id` | The daemon's terminal has the details under that id |

## Config

| Symptom | Fix |
|---|---|
| A file is refused | `lucy config validate` prints the reason for each document |
| A change does nothing | Run `lucy config reload`. A reload never loosens rules: restart the daemon |
| A new gateway route is missing | Restart both the daemon and the gateway |

## A Flight does not start

`lucy config status` shows a `Dispatched` row for each Flight.

| Reason | Fix |
|---|---|
| `DispatchDisabled` | Start the daemon with `--dispatch` |
| `TakeoverGate` | The Runway names a real repository. See [Work on a real repository](how-to/takeover.md). A practice repository must be under lucy's data directory or the system temporary directory |
| `Finished` | A finished Flight's name is not reused. Give the new task a new name |
| `NameInUse` | Another Flight has that name. Rename yours |

Dispatched but still `queued`? Start a runner for its org. A runner for a second org on the same
machine is refused with `host_org`: stop the first and run `lucy runner host-org <org>`.

## The Pilot or the push is held

Run `lucy questions`: the text says what happened. `lucy events --run '<org>/<flight>#<n>'` has
the detail. After fixing the cause, run `lucy answer <flight> retry`. A retry starts again from
the base branch.

| Message | Fix |
|---|---|
| The org's home has no login | [Log the host Pilot in](get-started/model-access.md#log-the-host-pilot-in) |
| The harness version does not match | Run `lucy preflight` |
| `401 Unauthorized` from the gateway or model | The stored value or the route's auth line is wrong. A subscription token needs `prefix: "Bearer "`, an API key `header: x-api-key`. Store it again, then restart daemon and gateway |
| The review could not run (`review_unavailable`) | Check the gateway is running, and that the daily token budget is not spent, then answer the Flight (`lucy answer`, for example `retry`). lucy keeps the work that passed `lucy check` and runs only the check, the review and the push on it, with no new Pilot |
| The Pilot's tool calls were refused (`tools_refused`) | lucy ended the session after five refusals in a row, or five of one tool, so it stops spending tokens. `lucy events --run '<org>/<flight>#<n>'` names the tool and the rule. Change the policy or goal, then answer `retry`, or end the Flight with `lucy cancel <org>/<flight>` |
| The Pilot's sessions kept handing off (`handoff_limit`) | They handed off as many times in a row as `maxHandoffs` allows. The work and the last handoff are kept. Narrow the goal or raise the session limits, then answer `retry`, which starts the count again |
| A run you want to stop | `lucy cancel <org>/<flight>`. The Flight is grounded as cancelled and its run's Pilot is killed within one runner heartbeat (20 seconds by default) |
| A retry started over | It should not: a retry starts from the earlier run's last commit and tells the new Pilot what you answered. Read the new run's first events (`lucy events`) for `continues an earlier run's work`; if the earlier run left no commits, or they have landed, it starts from the base |
| Scans are not configured | Add check stages of kind `sast` and `dependencies` |
| `lucy check` failed | Its stage output is in the events. lucy caches a result per file tree, so a flaky failure repeats until the files change |

## Still stuck

[Open an issue](https://github.com/ar4mirez/lucy/issues/new) with `lucy --version`, your OS, the
command, what you expected and what happened. Remove credentials and private content first.
For a security problem,
[report it privately](https://github.com/ar4mirez/lucy/security/advisories/new).
