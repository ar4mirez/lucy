---
id: site-limitations
title: Limitations
status: active
version: 3
owner: ar4mirez
requirements: [LUCY-RUN-002, LUCY-RUN-003, LUCY-RUN-012, LUCY-SBX-001, LUCY-VAL-008]
---

# Limitations

These limits apply to lucy {{ lucy_release }}. The shipped changes are listed in the
[{{ lucy_release }} release notes](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/changes/{{ lucy_release }}.md).

## Repositories and Flights

- **Real repository takeover is unavailable.** lucy blocks dispatch, checkout and push for real
  repositories. Its daemon cannot use the forge to open, update or merge pull requests there.
  Takeover by task class and handback are still pending. Shadow mode imports and replays tasks in
  simulation without running a Pilot.
- **Fixture Flights have a narrow Git workflow.** A Pilot can stage one literal file at a time
  and commit with a literal message. The Flight ends at the pushed local branch. Try this in the
  [fixture walkthrough](get-started/fixture-flight.md).
- **GitHub App verification is available.** An org with a forge route can reach GitHub for the
  bot identity check. CI tests the forge and cleared push against fakes. An opt-in live test on
  a throwaway repository exercises App sign-in and a cleared merge. Its pushes use a separate Git
  credential. [Live forge test](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/github-forge-live.md)

## Platforms and containers

- **Linux supports verified container placement.** Host runners accept local fixtures and
  research without a repository. Host Pilots share the
  daemon user's authority, including access to the local API and host credentials.
- **Bring and manage your own container.** The daemon does not start, restart or stop real
  containers in {{ lucy_release }}. Each org container handles one live run at a time, including validation.
  A Pilot's checkout remains in the container after its run.
- **The container runtime is the security boundary.** lucy relies on your mounts and network
  configuration. A container escape can compromise the host account, and the daemon's own user
  can already access the daemon. Checks use fresh directories but share the container with the
  Pilot, which can interfere with their results. [Security](security.md#what-the-pilots-container-isolates)
- **macOS walkthrough steps are unverified.** lucy ships and tests macOS binaries, but the published
  walkthrough was exercised on Linux x86_64. Container placement requires Linux.
  [Supported walkthrough platform](get-started/index.md#linux-and-macos)

## Agents and validation

- **Claude Code is the only integrated Pilot harness.** lucy {{ lucy_release }} requires version 2.1.332. The
  runner disables skills, slash commands, user settings and project settings for managed sessions.
  Policy refuses general shell commands and web fetches. lucy's CI calls no real models, and the
  harness contract suite still needs transcripts captured from live sessions.
- **Fixture review uses a stand-in in the walkthrough.** The push gate requires a
  `lucy-review` binding. The walkthrough exercises the review request without calling a
  review model.
- **Benchmark replay cannot run check stages yet.** Check findings can be recorded in imported
  cases, but benchmark replay cannot earn credit for catching them until it runs those stages.
- **A runner crash loses the live run.** The daemon can replace a lost run once. A daemon restart
  can preserve runs held by live runners, and a planned runner drain lets those runs finish.

## Credentials and external changes

- **The gateway does not manage the Pilot's tools.** It scopes run access to configured routes.
  Automatic tool configuration and per-task action lists are pending, as are gateway health
  probes and automatic restarts.
- **Vault passphrase changes and recovery are unavailable.** Keep the passphrase and vault backup
  separately. A compromised gateway can read its unlocked vault and mint tokens for repositories
  where its GitHub App is installed. [Vault security](security.md#where-credentials-live)
- **An authorized transfer can finish after revocation.** A lost push reply can leave the
  result unknown. lucy checks the head when creating a pull request, but GitHub receives a branch
  reference that can move after the check. [Gateway security](security.md#what-the-gateway-authorizes)

See the [milestone status](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/milestones/m1-status.md)
for the full implementation status and [residual security risks](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/SECURITY.md#pilot-isolation)
for the underlying trust assumptions.
