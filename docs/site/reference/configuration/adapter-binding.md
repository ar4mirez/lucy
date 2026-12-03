---
id: site-config-adapter-binding
title: AdapterBinding
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-003, LUCY-SPEC-016]
---

# AdapterBinding

An AdapterBinding selects an implementation of an interface in its Airspace. This table follows
the [AdapterBinding schema](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/spec/schemas/ai-sdlc/v1alpha1/adapter-binding.schema.json).
Adapter-specific validation applies to the contents of `config`. See the
[shared resource fields](index.md#shared-resource-fields) for the rest of the document.

| Field under `spec` | Required by schema | Schema value |
|---|---|---|
| `interface` | Yes | Interface name from the schema's enumeration. See the supported pairs below. |
| `type` | Yes | String. Implementation name. |
| `version` | Yes | SemVer string. Use `1.0.0` for these adapters. |
| `config` | Optional | Object. The selected adapter defines its keys and required fields. |
| `source` | Optional | String. Standard schema field for an adapter location. |
| `soulOverrides` | Optional | List of mappings with a required `soul` string and `config` object in each. |
| `healthCheck` | Optional | Object with optional duration strings `interval` and `timeout`. Use shorthand such as `30s` or ISO 8601 such as `PT30S`. |

Use the fields in the adapter's configuration instructions. The optional schema fields
`source`, `soulOverrides` and `healthCheck` do not enable adapter discovery, overrides or probing
in {{ lucy_release }}. An adapter can reject an otherwise schema-valid binding.

| Interface | Type | Configuration |
|---|---|---|
| `SecretStore` | `lucy-gateway` | [Gateway configuration](#gateway-configuration) below. |
| `Sandbox` | `berth` | Binds the org's container provider for placement verification. See [sandbox configuration](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/sandbox.md) and [Run Pilots in containers](../../how-to/containers.md). |
| `CodeAnalysis` | `lucy-check` | Names a Runway and its check stages. See [check configuration](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/check.md#config). |
| `CodeAnalysis` | `lucy-review` | Names a Runway, gateway route, review model, model family and daily token budget. See [review configuration](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/check.md#review). |

## Gateway configuration

Use one `SecretStore` binding of type `lucy-gateway` per Airspace. lucy reads these keys under
`spec.config`. The [gateway configuration parser](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/gateway/config.go)
defines these fields because the schema leaves `config` open.

| Field under `config` | Required | Value |
|---|---|---|
| `routes` | Yes | List of 1–64 uniquely named route objects. |
| `forge` | With `identity` | Name of a route with `for: daemon`, upstream `https://api.github.com` and an allow rule for `POST /graphql`. |
| `identity` | With `forge` | GitHub App bot login including the `[bot]` suffix. lucy checks it against GitHub. |

| Field in `routes[]` | Required | Value |
|---|---|---|
| `name` | Yes | Unique route name. |
| `upstream` | Yes | HTTPS URL, optionally with a clean base path for a regular route. |
| `credential` | When using a static credential | Name of an entry in the org's vault. |
| `githubApp` | When using a GitHub App | Mapping of vault entry names and repository selection fields described below. |
| `scope` | Optional | Scope label recorded for the credential permission. |
| `header` | Optional, static routes | Credential header. Default `Authorization`. |
| `prefix` | Optional, static routes | String prepended to a static credential, such as `"Bearer "`. Default empty. |
| `for` | Optional | Omit for an ordinary capability route. Use `daemon` for daemon-only requests or `push` for cleared Git pushes. |
| `allow` | Yes | List of 1–64 method and path rules. |
| `allow[].methods` | Yes | List of 1–9 entries. Accepted verbs are `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE` and `OPTIONS`. |
| `allow[].path` | Yes | Clean absolute URL path. Ordinary rules match the path and its descendants at segment boundaries. |

A push route points to `https://github.com`. Each of its rules allows only `POST` on an exact
repository receive-pack path. See [Run an org gateway](../../how-to/gateway.md) for setup.

### GitHub App routes

A route with `githubApp` uses `for: daemon` with `https://api.github.com`, or `for: push`
with `https://github.com`. Use a bare upstream host with no base path or query. Omit
`credential`, `header` and `prefix` on these routes.

| Field under `githubApp` | Required | Value |
|---|---|---|
| `appIdEntry` | Yes | Vault entry name for the App ID. |
| `privateKeyEntry` | Yes | Separate vault entry name for the App's private key. |
| `installation` | Yes | Literal `repository`. Selects the installation by repository. |
| `identityRepository` | For a daemon route that allows GraphQL | Repository in `<org>/<repo>` form used during the bot identity check. The route must allow `GET /repos/<org>/<repo>`. Omit it on a push route, which takes the repository from the cleared push. |

See [Configure the GitHub forge route](../../how-to/gateway.md#configure-the-github-forge-route)
for an example and [Limitations](../../limitations.md#repositories-and-flights) for which GitHub
operations you can try in this release.
