---
id: site-limitations
title: Limitations
status: active
version: 5
owner: ar4mirez
requirements: [LUCY-RUN-002, LUCY-RUN-003, LUCY-RUN-012, LUCY-SBX-001, LUCY-VAL-008]
---

# Limitations

What lucy {{ lucy_release }} does not do. Read this before you plan around it. The changes in this
release are in the
[release notes](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/changes/{{ lucy_release }}.md).

## Repositories and Flights

- **No quick way onto a real repository.** It takes a [takeover](how-to/takeover.md) of a task
  class, with shadow and benchmark evidence from tasks you already run elsewhere. Otherwise lucy
  changes only practice repositories on your disk.
- **A practice Flight has a narrow Git workflow.** A Pilot on your machine has no shell. It can
  have one literal file staged at a time and commit with a literal message.
- **A retry starts over** from the base branch. It does not resume the last passing work.

## Platforms and containers

- **macOS steps are unverified.** lucy ships and tests macOS binaries, but the steps on this site
  were run on Linux x86_64. Container placement requires Linux.
- **A host Pilot is not isolated.** It runs as your user, with access to your files, your
  credentials and lucy's API.
- **A container is only as tight as you make it.** lucy relies on berth's mounts and network
  settings. There is no per-run network control: a Pilot's shell reaches what the container
  reaches. Checks run in the same container as the Pilot, which could interfere with them.
  [Security](security.md#what-the-pilots-container-isolates)
- **One live run per org container**, and one org at a time for runners on your machine.

## Agents and validation

- **Claude Code is the only Pilot agent**, at the version lucy pins. lucy disables skills, slash
  commands and user and project settings in its sessions, and refuses web fetches. Shell commands
  are allowed only to a ship Pilot in its container.
- **CI calls no real models.** lucy's tests use fakes for Claude.
- **Benchmark replay does not run check stages**, so it cannot credit a check for catching a
  finding.
- **A runner crash loses the live run.** The daemon can replace a lost run once.

## Credentials and external changes

- **Vault passphrase changes and recovery are unavailable.** Keep the passphrase and a vault
  backup separately.
- **A compromised gateway** can read its unlocked vault and mint tokens for repositories where
  its GitHub App is installed. [Vault security](security.md#where-credentials-live)
- **An authorized transfer can finish after revocation.** A lost push reply can leave the result
  unknown. [Gateway security](security.md#what-the-gateway-authorizes)
- **Gateway health probes and automatic restarts** are not built.

The underlying trust assumptions are in
[SECURITY.md](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/SECURITY.md#pilot-isolation).
