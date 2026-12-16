---
id: site-start-here
title: Start here
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Start here

The short path from nothing to a first Flight. lucy runs on **one machine**: the one hosting its
daemon, runner and gateway. Type every command below on that machine
([or reach it remotely](#use-lucy-remotely)).

This page needs lucy 0.24 or newer. The rest of this site, including the CLI reference, was
captured from lucy {{ lucy_release }}, so check `lucy <command> --help` where they differ. To
practise in a throwaway space first, follow the [walkthrough](index.md).

## 1. Install

You need Linux (macOS is unverified), [mise](https://mise.jdx.dev) 2026.10.19 or newer and `git`.

```sh
MISE_GITHUB_GITHUB_ATTESTATIONS=true MISE_GITHUB_SLSA=true \
  mise use -g github:ar4mirez/lucy@latest
lucy preflight          # installs the pinned berth and Claude Code into lucy's own space
lucy preflight --check  # reads only; says what is still missing
```

**Container Pilots only** (they run in a [berth](https://github.com/ar4mirez/berth) container):
serve berth 0.17 or newer, and pin in the org's container the **same lucy release** that
`lucy --version` prints on the host, and Claude Code 2.1.332:

```sh
berth tool set example-org lucy github:ar4mirez/lucy <release>
berth restart example-org
```

## 2. Choose model access

A Claude subscription and an Anthropic API key both work. Where the Pilot runs decides how:

| | Pilot on the host (the default) | Pilot in a berth container |
|---|---|---|
| Subscription | Claude Code login in the org's home | `claude setup-token` token in the vault, `models` route |
| API key | Console login in the org's home (API billing). A pasted key is not used | Key in the vault, `models` route |
| Which is in use | `claude auth status` in the org's home | The `models` route's `header` or `prefix` line |

The runner you start tells you the column: `--placement container`, or not.

### Host Pilot: log in

The org's home is separate from yours; your own login and `ANTHROPIC_API_KEY` are not passed to
the Pilot. The runner creates that home on its first run, so log in when [step 3](#3-first-run)
asks for it. For an org called `demo`:

```sh
H="${XDG_DATA_HOME:-$HOME/.local/share}/lucy/runner/demo/home"
C="${XDG_DATA_HOME:-$HOME/.local/share}/lucy/bin/claude"
org_claude() { env -u CLAUDE_CONFIG_DIR -u ANTHROPIC_API_KEY -u CLAUDE_CODE_OAUTH_TOKEN HOME="$H" "$C" "$@"; }

org_claude auth login --claudeai   # subscription
org_claude auth login --console    # or: Anthropic Console, billed as API usage
org_claude auth status             # which one is in use
```

Run one of the two `login` lines. To **switch**, run `org_claude auth logout`, then the other.

### Container Pilot: vault and gateway route

The container holds no login and no key. The org's gateway adds the credential, under the route
named `models`. Save this beside your [org file](#3-first-run), with **one** of the two marked
lines:

```yaml
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: gateway, namespace: demo}
spec:
  interface: SecretStore
  type: lucy-gateway
  version: 1.0.0
  config:
    routes:
      - name: models
        upstream: https://api.anthropic.com
        credential: anthropic        # the vault entry
        header: x-api-key            # API key
        # prefix: "Bearer "          # subscription token: use this INSTEAD of header
        allow: [{methods: [POST], path: /v1/messages}]
```

Get the value: an API key from the Anthropic Console, or `claude setup-token` for a subscription
token. Put it in a private file, or pipe it from your password manager. With the daemon running
([step 3](#3-first-run)):

```sh
lucy vault set --org demo --passphrase-file "$pass_file" anthropic < "$secret_file"
lucy gateway --org demo --passphrase-file "$pass_file"   # leave running
```

`$pass_file` holds your vault passphrase, mode `0400` ([vault](../how-to/vault.md)). To
**switch**, change the marked line, store the new value the same way, then restart the daemon and
the gateway. [Gateway](../how-to/gateway.md)

## 3. First run

This is a host Pilot and a research Flight, which needs no repository and no gateway. Save it as
`~/.config/lucy/resources/demo.yaml` ([other locations](../how-to/declare-org.md)):

```yaml
apiVersion: lucy/v1alpha1
kind: Airspace
metadata: {name: demo, namespace: demo}
spec: {displayName: Demo}
---
apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: desk, namespace: demo}
spec: {}
---
apiVersion: lucy/v1alpha1
kind: Flight
metadata: {name: hello, namespace: demo}
spec:
  shape: research
  runway: desk
  delivery: report
  autonomy: owner
  goal: Ask the owner who to greet, then report a two-line greeting.
  acceptance: The report is a two-line greeting.
```

```sh
lucy config validate
lucy daemon --dispatch                             # terminal 1; without --dispatch nothing starts
lucy runner --org demo --harness claude-code       # terminal 2
lucy flights                                       # terminal 3: watch
lucy decisions                                     # what waits on you
```

One daemon serves host Pilots for one org only
(`lucy runner host-org <org>` changes it). The first decision asks for the login:
log in [as above](#host-pilot-log-in), then `lucy answer hello done`. When the Pilot asks its question:

```sh
lucy questions
lucy answer hello "the team"
lucy events --run 'demo/hello#1'                   # '#2' if the login decision came first
lucy flights report demo/hello                     # when the run has ended
```

**For a container Pilot**, add a `Sandbox` binding and the gateway above, and start the runner
with `--placement container --runs-dir <dir>`: [Run Pilots in containers](../how-to/containers.md).
After config changes, `lucy config reload`; after route changes, restart daemon and gateway.

## TUI basics

```sh
lucy tui
```

| Key | Does |
|---|---|
| `1`-`4` or `Tab` | Views: flights, runs, decisions, events |
| `j`/`k` or arrows | Move |
| `Enter` | On the runs view, open a run |
| `q` or `Esc` | Quit; in a finished run, go back |
| `r` | Refresh |

`Enter` on a live run attaches, view-only; `Ctrl-C` returns. On a finished run it shows what was
stored; if it drops straight back to the list, use `lucy events --run`.

The TUI only reads. To answer a decision, note the Flight on view 3, quit (or use another
terminal) and run `lucy answer <flight> <answer>`, or `lucy approve <flight>` for a held merge.
[Decisions](../how-to/decisions.md)

## Use lucy remotely

| From | Works? |
|---|---|
| A terminal on the machine, directly or over SSH | Everything, including `lucy tui` |
| A Claude Code Remote Control session **started on that machine** (`claude remote-control`) | Ask it to run `lucy status`, `flights`, `decisions` or `answer`; give it your exact answer. The TUI needs a real terminal |
| A cloud coding session | **No.** It runs elsewhere and cannot reach your daemon |

Keep the daemon, runner and gateway running where they will outlive your connection, such as in
tmux or under a service manager. A second machine of yours on the same tailnet can also be
[paired](../reference/cli/clients.md) with `lucy devices pair` and `lucy remote add`, then use
`lucy --remote <name> status`.
