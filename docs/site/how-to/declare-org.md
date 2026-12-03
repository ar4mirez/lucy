---
id: site-how-to-declare-org
title: Declare an org
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Declare an org

Save the following as `example-org.yaml` in lucy's resources directory. Set
`metadata.namespace` to the same [Airspace](../concepts.md#the-terms) on all three resources.

- If `XDG_CONFIG_HOME` is set, use `$XDG_CONFIG_HOME/lucy/resources/`.
- On Linux otherwise, use `~/.config/lucy/resources/`.
- On macOS otherwise, use `~/Library/Application Support/lucy/resources/`.

Create the directory if needed. lucy reads `.yaml`, `.yml` and `.json` files there, including
subdirectories. If you start the daemon with `--resources <dir>`, use that directory instead.

```yaml
apiVersion: lucy/v1alpha1
kind: Airspace
metadata: {name: example-org, namespace: example-org}
spec: {displayName: Example Org}
---
apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: desk, namespace: example-org}
spec: {}
---
apiVersion: ai-sdlc.io/v1alpha1
kind: AgentRole
metadata: {name: worker, namespace: example-org}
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
exercise, use a [local fixture](../get-started/fixture-flight.md).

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
