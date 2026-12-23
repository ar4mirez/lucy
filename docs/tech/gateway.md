---
id: tech-gateway
title: The credential gateway
status: active
version: 23
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-004, LUCY-CRED-005, LUCY-SPEC-016, LUCY-VAL-007, LUCY-VAL-009]
---

# The credential gateway

How a worker reaches a service without ever holding its credential (TECH.md section 6,
[D3c](../decisions/D3c-credential-free-workers.md)). The code is `internal/gateway`; one
`gateway.Gateway` serves one org and runs outside the org's container.

- **Routes.** A worker calls `http://<gateway>/<route>/<path>` instead of the service. A route
  names an `https://` upstream (host, optional port and base path; no other scheme, no user info),
  the credential's name in the org's store, the scope it grants, the header it goes in
  (`Authorization` by default, with an optional prefix such as `Bearer `), and an allowlist of
  rules: methods on a path prefix that ends at a segment boundary (`/repos/acme/web` allows
  `/repos/acme/web/pulls`, never `/repos/acme/web-other`). Nothing else is forwarded
  (LUCY-CRED-001).
- **Paths are taken as written.** A path with an encoded slash, backslash or dot, a dot segment, an
  empty segment or a control character is refused, not normalised, so what the allowlist matched is
  exactly what the upstream gets.
- **Addresses** (LUCY-CRED-004). Each upstream name is resolved once per request, and the request
  is refused if any address it resolves to is not public: loopback, private, link-local (the
  `169.254.169.254` metadata address), shared address space (`100.64.0.0/10`), reserved,
  documentation, benchmarking, multicast, and IPv6 forms that embed an IPv4 address (mapped, NAT64,
  6to4, Teredo) or a private one (`fc00::/7`, `fe80::/10`). The connection goes only to the
  addresses that were checked, rechecked at dial time, so an answer that changes in between (DNS
  rebinding) is never used. Environment proxies are ignored.
- **Capability.** Every request carries a capability token in `X-Lucy-Capability`
  ([capabilities](capability.md)); one without is refused before any credential is read, the
  daemon checks the token in `gateway.verify` before the credential is read or the upstream looked
  up, and again in `gateway.use` before the credential's use is decided. A run's token covers
  the org's ordinary routes and is read-only: any method but GET or HEAD is refused and recorded, whatever the route allows,
  except a call of [the model](#the-model-route). It is never forwarded. A supervisor capability (`supervisor/<org>`, LUCY-RUN-010) binds to the
  org's model route alone and lives for at most ten minutes. The
  gateway verifies it the same way, with no lease to check. A proof capability (`proof/<org>`) is
  the daemon's own for the gateway's proof signing ([proof](proof.md)), bound to the reserved route
  `_proof` alone. A `for: daemon` route requires the org's `forge/<org>` capability at both
  verification and use. A `for: push` route requires the org's `push/<org>` capability.
- **Headers.** The worker's own credential and forwarding headers (`Authorization`, `Cookie`,
  `X-Api-Key`, `Proxy-Authorization`, `Forwarded`, `X-Forwarded-*` and the like) and hop-by-hop
  headers are removed before the route's credential is added. The gateway also consumes
  `X-Lucy-Decision` and `X-Lucy-Head-Sha` locally. So are `Accept-Encoding`, `Range`
  and `If-Range`, and the upstream is asked for `Accept-Encoding: identity`, so a worker cannot ask
  for an answer the scrubber cannot read whole.
- **Policy and audit.** Each forwarded request is a `credential_use` by the org's gateway, decided
  by the policy engine (rule `credential.gateway-only`, the route's scope as a fact, the worker's
  request as an untrusted `agent` input, so the record is marked tainted). The decision is recorded
  on the `policy` stream and a `gateway.forwarded` event on the org's `gateway/<org>` stream, in one
  transaction, before anything is sent. Every gateway event is on that org stream.
  The outcome follows as `gateway.completed` (status, how many echoed copies were scrubbed, or that
  the call failed). A refused request is a `gateway.denied` event with its reason. The gateway
  itself turns the worker's path into its recorded form before it calls its recorder, as
  `policy.RecordedResource` records a fetch: redacted, capped, with the SHA-256 of the whole path.
  An empty path is recorded as `(empty path)`. The recorder records it as given, so a path of any
  length is recorded and its hash covers all of it. A method other than GET, HEAD, POST, PUT,
  PATCH, DELETE or OPTIONS is refused before anything else, recorded with the method clipped to 16
  bytes. No event holds a credential, a query string or a body. Every event is in the audit chain.
- **The daemon's repeated polls are recorded on change.** The forge watcher reads the same few
  paths of each open pull request (the pull, its commits, the comparison, check runs, status and
  branch rules). The first read of each path is recorded as above. A repeat records nothing, not
  even its `api.command`, while it ends as the last one did; a different end (an error, a rate
  limit, a recovery, a scrubbed echo) adds one `gateway.completed` naming the first decision. A
  restart or a new config records each path again. This holds only for a `GET` under the daemon's
  own `forge/<org>` capability on those paths: everything a run sends, every other daemon read,
  every write and every refusal is recorded each time. What the watcher observes is recorded on
  the flight when it changes. The capability itself is still recorded each time it is issued.
- **No redirect is followed.** The gateway uses one transport round trip per request; a redirect
  goes back to the worker as it came, so the credential is never sent to a host the route does not
  name.
- **Echoes are scrubbed** (LUCY-CRED-005). Every copy of the credential in the upstream's headers
  and body is replaced by `<redacted>` as the answer streams (a server-sent event stream is
  flushed as it comes), including one split across reads, so an upstream that reflects the request never hands the credential to the worker. An answer in
  any content coding but identity is refused with a 502 and recorded as `gateway.completed` with
  an error; none of it reaches the worker.
- **Fails closed.** An unknown route, a refused path or address, a credential that cannot be read,
  or a decision that cannot be recorded is a refusal; nothing is forwarded without its record.
- Ordinary routes refuse `git-receive-pack`, including smart HTTP discovery. A container Pilot
  can send its commit to the runner's quarantine through its run's git socket. The daemon decides
  whether the host runner can deliver it. See [the push gate](check.md#push).

## The model route

A Pilot in its org's container holds no model key and no login. Its harness reaches the model
through the run's gateway socket ([sandbox](sandbox-pilots.md)) and the org's route named
`models` (`gateway.ModelRoute`), where the gateway adds the org's model credential from the vault
like any other route's, after a recorded decision. The org's model supervisor and reviewer use
the route their own configs name, which can be the same one.

```yaml
- name: models
  upstream: https://api.anthropic.com
  credential: anthropic        # the vault entry
  header: x-api-key            # an API key
  allow:
    - { methods: [POST], path: /v1/messages }
```

- **A subscription's token** (`claude setup-token`) goes in `Authorization` instead: leave out
  `header` and set `prefix: "Bearer "`. Anthropic's API takes such a token (`sk-ant-oat...`) only
  with its OAuth beta named, and the Pilot, holding no token, does not name it, so the gateway
  adds `oauth-2025-04-20` to `Anthropic-Beta` when the credential it puts in `Authorization` is
  one.
- **Claude Code's side.** The runner sets `ANTHROPIC_UNIX_SOCKET` to the run's socket and
  `ANTHROPIC_BASE_URL` to `http://gateway/models`. Claude Code starts only with a login or a key,
  so lucy's session settings give it an `apiKeyHelper` that prints the fixed word `lucy-gateway`.
  It is no credential: the gateway drops the worker's `Authorization` and `X-Api-Key`.
- **Every run** may `POST` this route's `/v1/messages` and `/v1/messages/count_tokens`, since
  a Pilot cannot work without its model. Its token is read-only, so every other write, on this
  route or any other, stays refused. A shell in the run's container can make
  the same calls; each is recorded against the run ([egress](egress.md)).
- An org with no `models` route has its Pilot's first model call refused (`no such route`), and
  the run fails.
- One upstream call, headers and body, is bounded at five minutes, a model's streamed answer
  included.

## Cleared Git pushes

A `for: push` route names `https://github.com` and allows only `POST` to exact
`/<owner>/<repo>.git/git-receive-pack` paths. The daemon requires a unique such route for the
cleared repository. The runner handles smart HTTP discovery on the host from the expected old
object ID in the clearance.

The gateway inspects the bounded command packet before reading a credential or resolving the
upstream. It requires a single complete branch update followed by the flush packet and the pack
header. Deletion, extra commands, push certificates and push options are refused. The daemon
matches the route, upstream, repository, ref and both object IDs against the capability's
recorded scope. The gateway sends the checked bytes and streams the pack with the route's
credential. It strips the capability and all inbound headers except the Git content type.

The daemon spends the capability in the same transaction that records the credential decision
and `gateway.forwarded`. The latter names the original push decision. Once spent, the token
cannot be used again, even if the upstream rejects the update or the response is lost. The
[takeover gate](takeover-gate.md) allows a real remote only for a class lucy holds. See [capability tokens](capability.md).

## Forge decisions

On a `for: daemon` route, the gateway sends checked request metadata to `gateway.use` for
authorization. Every write carries its policy decision sequence in `X-Lucy-Decision`. The daemon
reads that sequence on the policy stream and requires a cleared decision for the same org,
operation and target. The target's Runway must resolve to the repository in the request path.

| Request | Policy kind | Target |
|---|---|---|
| `POST /repos/{o}/{r}/pulls` | `push` | The JSON body's `head` branch and the observed commit in `X-Lucy-Head-Sha` |
| `PUT /repos/{o}/{r}/pulls/{n}/merge` | `merge` | `pr/{n}` and the JSON body's `sha` |
| `PUT /repos/{o}/{r}/pulls/{n}/update-branch` | `update_branch` | `pr/{n}` and the JSON body's `expected_head_sha` |
| `PATCH /repos/{o}/{r}/issues/{n}` | `reopen` | `#{n}` with JSON body `{"state":"open"}` |

The decision binds pull-request creation to the caller's observed branch head. The create
request to the upstream still names the branch. Merge and update-branch send the head in the
upstream body. The merge body accepts `merge` or `squash` as its optional `merge_method`.

GET and HEAD are reads. `POST /graphql` accepts a single JSON query without a mutation or
subscription token. The gateway rejects all other methods and paths on a daemon-only route.
Inspected bodies are capped at 1 MiB. The gateway checks the path it will forward, including the
upstream's base path. Each authorized forge write records `forge_decision_seq` on
`gateway.forwarded` version 2, alongside the sequence for credential use. The policy decision can be
reused to recover or retry a write. The [GitHub forge client](forge.md) sends REST and GraphQL
requests through this route. The gateway passes conditional-read and rate-limit headers between
the client and GitHub with its usual response scrubbing.

On regular routes, the gateway continues to refuse REST pull-request, auto-merge and branch
merges, and POSTs to GraphQL that name a merge mutation. It also refuses writes to a pull request's
`update-branch` endpoint and POSTs to GraphQL that name `updatePullRequestBranch`. A GraphQL body
over 1 MiB, or one that is not JSON, is taken as naming them. Each refusal is a `gateway.denied`
event. The forge capability's merge exception covers only the REST merge in the table. See
[merge](merge.md) for the clearance rules.

## GitHub App authentication

The daemon-only forge route and cleared push route can declare `githubApp` with
`appIdEntry` and `privateKeyEntry` naming separate entries in the org's encrypted vault,
and `installation: repository` for repository-based discovery. The forge uses
`https://api.github.com` and the push uses `https://github.com`. A forge route allowing GraphQL
also names an `identityRepository` with an allowed repository GET. That repository scopes the
startup viewer query. The closing-issues query uses its repository variables and must match an
allowed repository GET. REST and Git requests take the repository from the checked request path.

After capability and policy approval, the gateway signs a short-lived RS256 JWT from the vault
key. It looks up the repository's installation and exchanges the JWT at the fixed GitHub API
origin for an installation token limited to that one repository and the
[D18 permissions](../decisions/D18-forge-client.md#github-app-authentication-11c6). Both auth calls
use the gateway's address checks, checked TLS transport and redirect refusal. It checks the
returned repository, permissions and expiry before use. An authentication failure completes the
audit record with a fixed error and the request is refused.

The gateway caches the token in memory per App entry pair and repository, with one refresh at
a time for that entry. It accepts up to one minute of clock skew from GitHub: a token may
report up to one hour and one minute of life, the local reuse window is capped at one hour, and
reuse ends at least five minutes before expiry within that skew. GitHub REST and GraphQL
receive a bearer token. Git HTTPS receives it as the password of `x-access-token` using Basic
authentication. The gateway scrubs both the raw token and the Basic encoding from echoed
response headers and bodies. The App JWT is used only for the two authentication calls.
[GitHub App installation authentication](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app-installation).

## The Pilot's environment

The runner gives a Pilot only `PATH`, `HOME`, `TMPDIR` and the run's `LUCY_RUN_*` variables (in a
container they [come over the run's socket](sandbox-pilots.md), never through berth), and
the harness adapter adds only its fixed switches (and, in a container, the two
[model route](#the-model-route) variables), whatever the runner's own environment holds. A
test sets a range of credential variables in the runner's environment and checks that none of
their names or values reaches the Pilot (LUCY-CRED-005). What an org's container itself holds is
checked by [`lucy preflight --check`](preflight.md#containers).

## The gateway process and its config

- **Config.** An org's routes are an ai-sdlc `AdapterBinding` with `interface: SecretStore` and
  `type: lucy-gateway` in the org's namespace (LUCY-SPEC-016), version 1.x, with `config.routes`:
  each a `name`, `upstream`, optional `scope`, optional `for: daemon` or `for: push`, and
  either `githubApp` or a static `credential` name with optional `header` and `prefix`.
  Each declares `allow` rules of `methods` (GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS) and a
  `path`. A binding that combines App and static credential fields is refused. The daemon
  reads the binding when it loads config (`gateway.Bindings`). An unknown or misspelt
  key, a value of the wrong type, a route that does not check, or a second gateway binding for the
  same org is logged and that org's gateway gets no routes at all, so it forwards nothing.
- **Recording through the daemon.** A gateway records through a `gateway.Recorder`: the daemon's
  `StoreRecorder` over its event store, which a gateway process reaches over the API as
  `gateway.Remote`. The methods are `gateway.routes` (the org's routes, read), `gateway.verify`
  (check a request's capability first), `gateway.use` (decide and record a credential use before
  forwarding), `gateway.deny` and `gateway.complete`, all under
  the `gateway` scope. The daemon decides from its own routes. It checks the route name and
  upstream host for every use, plus the checked operation metadata for dedicated routes. Each call is an
  `api.command` holding only its parameters' digest.
- **Forge binding.** Set `config.forge` to the name of a route marked `for: daemon` and
  `config.identity` to the installed App's bot login, including `[bot]`. Set them together. The
  route must point to `https://api.github.com` and allow `POST /graphql` for the startup identity
  check and closing-issue reads. Allow repository paths for the repositories the org serves.
  The daemon's API starts first so the gateway can fetch its routes. The daemon gives the gateway
  15 seconds to answer the startup probe. An org whose probe failed only to reach the gateway is
  probed again on its next use, at most once per Tower poll interval, under the same identity
  check. An identity mismatch or any other refusal keeps the org's forge offline until restart.
  The same binding can carry other routes.
- **`lucy gateway --org <org>`** fetches the org's routes from the daemon, listens on a Unix socket
  (`gateway/<org>.sock` in lucy's runtime directory by default: a 0700 directory that must not be
  a symlink, the socket 0600; a socket still answering is refused, a stale one replaced) and serves
  until a signal. Its credentials come from the org's vault ([vault](vault.md)), for its org only;
  a missing App entry refuses the binding at startup. A missing static credential refuses use of
  its route and records the refusal.

## Not built yet

- TODO(LUCY-CRED-001, LUCY-CRED-003): a Pilot's forge reads (the forge CLI) pointed at the run's
  gateway socket, which adds the run's capability token ([capabilities](capability.md)). Its model
  calls go there already, and its git goes to the run's git socket.
