---
id: site-how-to-containers
title: Run Pilots in containers
status: active
version: 5
owner: ar4mirez
requirements: []
---

# Run Pilots in containers

Use a Linux host and a running [berth](https://github.com/ar4mirez/berth) container for the
[Airspace](../concepts.md#the-terms). The host runner needs access to berth's API socket. In the
container, pin the same lucy release as the host runner and the Claude Code version shown by
`lucy runner --help` (2.1.332 for lucy {{ lucy_release }}).

The container needs no Claude Code login and no model key. The harness reaches its model only
through the org's [gateway](gateway.md), so give the gateway binding a route named `models` that
holds the model credential, and keep `lucy gateway --org example-org` running.

```yaml
- name: models
  upstream: https://api.anthropic.com
  credential: anthropic
  header: x-api-key
  allow: [{methods: [POST], path: /v1/messages}]
```

For a subscription token from `claude setup-token`, leave out `header` and set
`prefix: "Bearer "`.

berth gives each new org `GH_TOKEN` and `CLAUDE_CODE_OAUTH_TOKEN` variables, which a lucy org does
not use. Leave their values empty, then drop them from the container:

```sh
berth env migrate example-org
berth restart example-org
```

`lucy preflight --check` still fails on berth's own credential mounts; berth has no setting that
removes them.

Save one Sandbox `AdapterBinding` in the [resources directory](declare-org.md). In the
example, replace the namespace with your Airspace and point `config.socket` at your berth
API socket.

```yaml
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: sandbox, namespace: example-org}
spec:
  interface: Sandbox
  type: berth
  version: 1.0.0
  config: {socket: /path/to/berth.sock}
```

In berth, mount a dedicated host directory for the org's run sockets at `/run/berth-mounts/lucy`.
Set `runs_dir` to the absolute host path of that mount. Start the daemon or apply the binding
with `lucy config reload`, then start the runner on the host. It opens berth from the org's
binding, so no socket is passed.

```sh
lucy runner --org example-org --placement container --harness claude-code \
  --runs-dir "$runs_dir"
```

The runner reads the binding from the default resources directory. If the daemon runs on another,
pass it with `--resources`.

Expect `lucy runner started`. When the runner starts a [Pilot](../concepts.md#the-terms), the
daemon verifies its placement before the harness starts. With the run ID from the runner log
or the Runs view in `lucy tui`, check for a `run.placed` event.

```sh
lucy events --run 'example-org/example-flight#1'
```

Each org container handles one live run at a time. lucy serves the run's sockets only to peers in
that container's mount namespace and keeps the daemon socket, host home and vault out of the mounts
it provides. The container boundary depends on the mounts and network access you configure in berth.
The daemon's own user is trusted. For Flights on real repositories, the owner must also
[take over the task class](takeover.md).
