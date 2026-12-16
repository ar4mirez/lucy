---
id: site-start-here
title: Start here
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Start here

This section takes you from nothing to a finished task on your own machine. Follow the pages in
order.

| Step | You end up with |
|---|---|
| 1. [Install](install.md) | lucy and the pinned tools it runs |
| 2. [Give the Pilot model access](model-access.md) | A Pilot that can reach Claude |
| 3. [Run your first Flight](first-flight.md) | A research report, after answering the Pilot's question |
| 4. [Run a coding Flight](coding-flight.md) | A reviewed commit on a branch of a practice repository |

## What you need

- **One machine** that stays on while tasks run. lucy's daemon, runner and gateway all run there.
- **Linux** (amd64 or arm64). macOS builds are released and tested in CI, but the steps here
  have not been run on a Mac.
- [mise](https://mise.jdx.dev) 2026.10.19 or newer, and `git`.
- **Model access**, one of: a Claude subscription, or an Anthropic API key.
- About 1 GB of free disk.
- A home directory that is not itself a git work tree. lucy refuses to keep its database in one.

## Do you need berth?

[berth](https://github.com/ar4mirez/berth) runs one container per organisation. lucy can run a
Pilot inside it, which isolates the Pilot from your machine.

| | Pilot on your machine (default) | Pilot in a berth container |
|---|---|---|
| Needed for steps 1 to 4 | **Yes, this is what they use** | No |
| Shell commands | No. On a practice repository lucy stages and commits for it | Only on Flights that change code |
| Isolation from your files | None: it runs as your user | The container |
| Real repositories | No | Yes, after a [takeover](../how-to/takeover.md) |

To set berth up you also need Docker and Linux. Do the four steps first, then follow
[Run Pilots in containers](../how-to/containers.md).

!!! warning "Only run tasks you wrote"

    A Pilot on your machine has your user's access to files and to lucy itself. Treat a Flight
    like a script you are about to run.
