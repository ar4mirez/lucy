---
id: site-install
title: Install lucy
status: active
version: 3
owner: ar4mirez
requirements: []
---

# Install lucy

## 1. Install the binary

```sh
MISE_GITHUB_GITHUB_ATTESTATIONS=true MISE_GITHUB_SLSA=true \
  mise use -g github:ar4mirez/lucy@{{ lucy_release }}
lucy --version
```

**You see:** `lucy {{ lucy_release }}`. mise checks the download's checksum and GitHub build
attestation.

- **Name the version.** mise holds back very new releases, so `@latest` can install an older lucy
  than these pages describe.
- **`lucy: command not found`** means mise is not set up in your shell. Follow
  [mise's activation steps](https://mise.jdx.dev/getting-started.html), then open a new terminal.

To check the release signature yourself, follow
[verifying a release](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/verify-release.md).

## 2. Install the tools lucy runs

lucy runs specific versions of Claude Code and berth. `lucy preflight` installs them into lucy's
own directory. It never changes your mise config, shell files or `PATH`, and never runs `sudo`.

```sh
lucy preflight
```

It shows its plan and asks before installing. Then check the machine:

```sh
lucy preflight --check
```

**You see** one row for each check, then a summary like
`summary: 23 pass, 1 warn, 0 fail, 8 unknown`.

| Status | Meaning |
|---|---|
| `pass` | Fine |
| `warn` | Worth fixing, not blocking |
| `fail` | Fix it. Each row has a `fix` line saying how |
| `unknown` | Could not be checked. Daemon checks stay `unknown` until the daemon runs |

A `fail` under `host` (disk encryption, firewall) is advice about your machine. It does not stop
the next steps. `lucy preflight --check` exits 1 while anything fails.

## Where lucy keeps things

| What | Linux | macOS |
|---|---|---|
| Your config | `~/.config/lucy/` | `~/Library/Application Support/lucy/` |
| Data, vault, tools | `~/.local/share/lucy/` | `~/Library/Application Support/lucy/` |

`XDG_CONFIG_HOME` and `XDG_DATA_HOME` override these. The commands in this section use two shell
variables for them. Set them in **every terminal** you use:

```sh
LUCY_CONFIG="${XDG_CONFIG_HOME:-$HOME/.config}/lucy"
LUCY_DATA="${XDG_DATA_HOME:-$HOME/.local/share}/lucy"
```

On macOS without those overrides, set both to `"$HOME/Library/Application Support/lucy"`.

Next: [give the Pilot model access](model-access.md).
