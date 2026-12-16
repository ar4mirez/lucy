---
id: site-how-to-upgrade
title: Upgrade and uninstall
status: active
version: 3
owner: ar4mirez
requirements: []
---

# Upgrade and uninstall

## Upgrade

With the daemon running and lucy installed through mise, take a database backup and install
the release.

```sh
lucy backup
lucy self-update --to {{ lucy_release }}
lucy --version
```

The backup prints `verified: yes`, and the version command `lucy {{ lucy_release }}`. Always name
the version with `--to`: mise holds back very new releases, so a bare `lucy self-update` can
pick an older one.

Then run `lucy preflight` to install the tool versions the new release pins.

Restart the [daemon](../concepts.md#the-terms) under your service manager. For a manually run
daemon, stop it and wait for it to exit.

```sh
lucy daemon stop
```

Run your original startup command again, including any flags such as `--dispatch` or
`--supervise`. Once the new daemon is serving, verify from another terminal.

```sh
lucy status
lucy audit verify
```

Expect `daemon: running`, `version: {{ lucy_release }}`, and `audit: verified`. Running processes keep their
original binary until restarted. Leave runners working during the daemon restart, then use
`lucy runner drain --org acme` to let active runs finish before restarting that org's
runner. Update the lucy pin inside any berth container to match its runner, and restart each
[gateway](gateway.md) to load the new binary. To roll back, stop lucy and restore the
pre-upgrade database backup before starting the older binary. See the [upgrade runbook](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/upgrade.md#rollback).

## Uninstall

1. Stop runners with `lucy runner drain --org acme`, press `Ctrl-C` on gateways, then run
   `lucy daemon stop`.
2. Remove the binary with `mise unuse -g github:ar4mirez/lucy`.
3. Back up anything you want, then delete lucy's directories: `~/.config/lucy`,
   `~/.local/share/lucy` and `~/.local/state/lucy` on Linux, or
   `~/Library/Application Support/lucy` on macOS. This deletes the vault and the audit log.
4. If you made them, delete `~/.lucy-vault-passphrase` and `~/.lucy-runs`, and remove berth
   orgs with berth's own commands.
