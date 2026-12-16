---
id: site-how-to-declare-org
title: Declare an org
status: active
version: 3
owner: ar4mirez
requirements: []
---

# Declare an org

Save the following as `acme.yaml` in lucy's resources directory. Set
`metadata.namespace` to the same [Airspace](../concepts.md#the-terms) on all three resources.

- If `XDG_CONFIG_HOME` is set, use `$XDG_CONFIG_HOME/lucy/resources/`.
- On Linux otherwise, use `~/.config/lucy/resources/`.
- On macOS otherwise, use `~/Library/Application Support/lucy/resources/`.

Create the directory if needed. lucy reads `.yaml`, `.yml` and `.json` files there, including
subdirectories. If you start the daemon with `--resources <dir>`, use that directory instead.

```yaml
apiVersion: lucy/v1alpha1
kind: Airspace
metadata: {name: acme, namespace: acme}
spec: {displayName: Acme}
---
apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: desk, namespace: acme}
spec: {}
---
apiVersion: ai-sdlc.io/v1alpha1
kind: AgentRole
metadata: {name: worker, namespace: acme}
spec:
  role: Ship worker
  goal: Implement the Flight's requested change
  tools: [read, write]
  constraints:
    blockedPaths: ["**/secrets/**"]
```

This [Runway](../concepts.md#the-terms) is for research without a repository. The AgentRole
schema requires `tools`. In this release, the role's active policy setting is
`constraints.blockedPaths`. For a coding
exercise, use a [practice repository](../get-started/coding-flight.md).

One daemon serves runners on your machine for **one org** at a time. To move to another, stop
its runner and run `lucy runner host-org <org>`.

```sh
lucy config validate
lucy config reload
lucy config status
```

On an otherwise empty setup, validation prints `result: all 3 valid`. Pass your directory to
`lucy config validate <dir>` if you use a custom one. With the daemon running, reload prints
`reload: applied`. If the daemon is stopped, start it with `lucy daemon` instead of reloading.
In `lucy config status`, look for a `Valid,True` condition on each of the three resources.
Restart the daemon to apply changed role blocked paths.
