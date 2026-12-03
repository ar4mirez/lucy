---
id: site-how-to-upgrade
title: Upgrade lucy
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Upgrade lucy

With the daemon running and lucy installed through mise, take a database backup and install
the release.

```sh
lucy backup
lucy self-update --to 0.17.0
lucy --version
```

The backup prints `verified: yes`. `lucy self-update` installs through mise. Omit `--to 0.17.0`
to install the latest release. The version command should now print `lucy 0.17.0` for the pinned
example.

Restart the [daemon](../concepts.md#the-terms) under your service manager, or restart a manually
run daemon with these commands. Reuse its previous flags, such as `--dispatch` if you had enabled
dispatch.

```sh
lucy daemon stop
lucy daemon
```

Wait for the old daemon to exit before running the second command. Once the new daemon is serving,
verify from another terminal.

```sh
lucy status
lucy audit verify
```

Expect `daemon: running`, `version: 0.17.0`, and `audit: verified`. Running processes keep their
original binary until restarted. Leave runners working during the daemon restart, then use
`lucy runner drain --org example-org` to let active runs finish before restarting that org's
runner. Update the lucy pin inside any berth container to match its runner, and restart each
[gateway](gateway.md) to load the new binary. For rollback, see the
[upgrade runbook](https://github.com/ar4mirez/lucy/blob/v0.17.0/docs/runbooks/upgrade.md#rollback).
