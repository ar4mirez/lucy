---
id: site-how-to-gateway
title: Run an org gateway
status: active
version: 4
owner: ar4mirez
requirements: []
---

# Run an org gateway

The gateway holds an org's credentials and adds them to requests, so agents never see them. It
is configured by one `SecretStore` `AdapterBinding` per org, in the
[resources directory](declare-org.md). If you did the
[coding Flight](../get-started/coding-flight.md), you have one: add routes to it.
For a regular route, name an HTTPS upstream, the vault entry to use, and the methods and paths
to allow. This example permits GET requests under `/v1`. Replace the example upstream with your
service and [store its credential](vault.md) under `service-token`.

```yaml
apiVersion: ai-sdlc.io/v1alpha1
kind: AdapterBinding
metadata: {name: gateway, namespace: acme}
spec:
  interface: SecretStore
  type: lucy-gateway
  version: 1.0.0
  config:
    routes:
      - name: service
        upstream: https://api.example.com
        credential: service-token
        allow: [{methods: [GET], path: /v1}]
```

```sh
lucy config validate
lucy daemon
```

If the daemon is already running, run `lucy daemon stop` and wait for it to exit before starting
it again with its previous flags. Restart both the daemon and the gateway after route changes.
Once the daemon is serving, start the gateway in a separate terminal with the same passphrase
file used for the vault.

```sh
lucy gateway --org acme --passphrase-file "$pass_file"
```

Expect `lucy gateway started` with `routes=1` for this binding. The gateway serves a private Unix
socket and adds the credential after the daemon grants [Clearance](../concepts.md#clearance-and-holding).

## Configure the GitHub forge route

Startup can verify the App's bot identity. Live forge work for Flights depends on a class
covering the Runway and its recorded remote.
[Take over and hand back a task class](takeover.md)

Install a GitHub App on a throwaway repository using the permissions in the live test runbook
linked below. Import its two credentials into the vault from private input files. Set the shell
variables to those files' paths before running these commands.

```sh
lucy vault set --org acme --passphrase-file "$pass_file" github-app-id < "$app_id_file"
lucy vault set --org acme --passphrase-file "$pass_file" github-app-key < "$app_key_file"
```

Each command prints `set:` followed by the org and entry name. Use the following as the
`config` block under `spec` in the gateway binding. Keep any existing routes under `routes`.
Replace both repository placeholders and set `identity` to the App's bot login including `[bot]`.

```yaml
  config:
    forge: github
    identity: "example-app[bot]"
    routes:
      - name: github
        for: daemon
        upstream: https://api.github.com
        githubApp:
          appIdEntry: github-app-id
          privateKeyEntry: github-app-key
          installation: repository
          identityRepository: example-org/example-repo
        allow:
          - {methods: [GET, POST, PUT, PATCH], path: /repos/example-org/example-repo}
          - {methods: [POST], path: /graphql}
```

Validate the config and restart the daemon and gateway. Start the gateway as soon as the daemon
is serving so it can answer the 15-second startup probe. Look for `forge identity verified` in the
daemon log. If verification is refused, check the bot login, App installation and repository
allowlist before restarting both processes.

A [Runway](../concepts.md#the-terms) can set `spec.mergeMethod` to `squash` (the default) or
`merge`. A cleared Git push uses a separate
[push-only route](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/gateway.md#cleared-git-pushes).
To exercise the forge client, App authentication and a cleared merge on the throwaway repository,
follow the [live forge test runbook](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/github-forge-live.md).
