---
id: runbooks
title: Runbooks
status: active
version: 13
owner: ar4mirez
requirements: []
---

# Runbooks

Step-by-step operations. Each runbook says when to use it, what it needs, the steps, and how to check
the result.

| Runbook | When |
|---|---|
| [release.md](release.md) | Cutting a lucy release |
| [github-forge-live.md](github-forge-live.md) | Exercising the GitHub forge on a throwaway repository |
| [verify-release.md](verify-release.md) | Verifying a release's signature, checksums and attestation |
| [repository-settings.md](repository-settings.md) | Setting up or auditing the GitHub repository's settings |
| [security-scans.md](security-scans.md) | A red security check, a new suppression, or a scanner bump |
| [daemon.md](daemon.md) | Running, checking or stopping the daemon; adding an API method |
| [containers.md](containers.md) | Starting, restarting or stopping an org's container; why lucy stopped one |
| [sandbox-live.md](sandbox-live.md) | Exercising those operations on a real berth with a throwaway org |
| [takeover.md](takeover.md) | Taking over or handing back a ship task class |
| [shadow.md](shadow.md) | Importing the existing supervisor's tasks for shadow mode |
| [supervisor.md](supervisor.md) | Turning on suggestions for Pilots' questions: rules, models, budgets |
| [database.md](database.md) | Adding an event type or migration; upgrading, rolling back or inspecting the database |
| [upgrade.md](upgrade.md) | Upgrading lucy in place while runs are live |
| [backup.md](backup.md) | Checking, copying or restoring lucy's database backups; backing up the vault |
| [audit.md](audit.md) | Exporting the audit chain, signed, and verifying an export with no daemon |
