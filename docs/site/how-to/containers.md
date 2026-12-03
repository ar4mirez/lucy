---
id: site-how-to-containers
title: Run Pilots in containers
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Run Pilots in containers

Use a Linux host and a running [berth](https://github.com/ar4mirez/berth) container for the
[Airspace](../concepts.md#the-terms). The host runner needs access to berth's API socket. In the
container, pin the same lucy release as the host runner and the Claude Code version shown by
`lucy runner --help` (2.1.332 for lucy 0.17.0). Set up Claude Code's login inside the org's container.

In berth, mount a dedicated host directory for the org's run sockets at `/run/berth-mounts/lucy`.
Set `berth_socket` to the API socket path and `runs_dir` to the host side of that mount. With the
daemon running, start the runner on the host.

```sh
lucy runner --org example-org --placement container --harness claude-code \
  --berth-socket "$berth_socket" --runs-dir "$runs_dir"
```

Expect `lucy runner started`. When the runner starts a [Pilot](../concepts.md#the-terms), the
daemon verifies its placement before the harness starts. With the run ID from the runner log
or the Runs view in `lucy tui`, check for a `run.placed` event.

```sh
lucy events --run 'example-org/example-flight#1'
```

Each org container handles one live run at a time. lucy serves the run's sockets only to peers in
that container's mount namespace and keeps the daemon socket, host home and vault out of the mounts
it provides. The container boundary depends on the mounts and network access you configure in berth.
The daemon's own user is trusted. Container placement is required for real work, which remains
behind the [takeover gate](gateway.md#configure-the-github-forge-route) in 0.17.0.
