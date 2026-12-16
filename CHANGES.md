---
id: changes
title: Changes
status: active
version: 180
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- **Container runs work under berth's default `REPO_POLICY=enforce`** (#224). berth moved a run's
  checkout and check directories to quarantine mid-run and refused commands in them. lucy now names
  them with one prefix for each Runway and registers it with berth as a managed checkout of the
  Runway's repository before a run uses it; the policy stays as you set it. **Needs berth 0.17.0.**
  Upgrade the `lucy` in each org's container with the runner, run `lucy preflight`, restart
  `berth serve`, recreate each container (`lucy sandbox restart <org>`), and register each
  Runway's repository once (`berth repo add <org> github.com/<owner>/<name> --no-clone`).
  `lucy preflight --check` has a `checkouts` check for each container Runway.
- **A container run's variables come over its socket, so a mediated berth places it** (#223). The
  runner no longer passes `LUCY_RUN_*`, the goal and names among them, as variables of the
  processes berth starts, where mediated credentials refused a long flight name or a goal naming
  `$VAR/path` as a credential. The Pilot's program gets the same variables, once its placement is
  proven. The runner now refuses itself to start a container Pilot when one has the shape of a
  token or private key. **Upgrade the `lucy` in each org's container with the runner**: an older one
  refuses `pilot-io --run-env`.
- lucy pins berth 0.17.0. Run `lucy preflight`.
- Daemon runbook: a vault unlocked from a passphrase file on a test or demo machine holds demo
  credentials only, never a client's.
- A runner placed in a container can no longer record check results for a run, or finish it as
  done, before the run's placement in its org's container is proven: the Pilot's, or a validation
  run's probe. Both are refused as `placement_proof`; every other outcome, `failed` included, is
  still taken.
