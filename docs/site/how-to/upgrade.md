---
id: site-how-to-upgrade
title: Upgrade lucy
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Upgrade lucy

With the daemon running and lucy installed through mise, take a database backup and install
the release.

```sh
lucy backup
lucy self-update --to {{ lucy_release }}
lucy --version
```

The backup prints `verified: yes`. `lucy self-update` installs through mise. Omit `--to {{ lucy_release }}`
to install the latest release. The version command should now print `lucy {{ lucy_release }}` for the pinned
example.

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
`lucy runner drain --org example-org` to let active runs finish before restarting that org's
runner. Update the lucy pin inside any berth container to match its runner, and restart each
[gateway](gateway.md) to load the new binary. To roll back, stop lucy and restore the
pre-upgrade database backup before starting the older binary. See the [upgrade runbook](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/upgrade.md#rollback).
