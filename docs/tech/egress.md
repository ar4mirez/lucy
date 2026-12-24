---
id: tech-egress
title: A Pilot run's egress
status: active
version: 3
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-003, LUCY-SBX-001, LUCY-SBX-002]
---

# A Pilot run's egress

What a Pilot's shell in its org's container can reach while its run lives, besides the run's git socket ([sandbox-pilots](sandbox-pilots.md)): the run's gateway socket, and the container's network. lucy narrows both to what the run needs. The gateway side is built and enforced. The network side is built in lucy behind `sandbox.Egress` and needs a berth feature that does not exist yet ([below](#the-berth-dependency)).

## The run's gateway token

A run's [capability](capability.md) covers its org's ordinary routes and only reads through them, but for its model calls (`Server.issueRunCapability`):

- **Its routes.** The token's routes are the org's ordinary routes: every route not marked `for: daemon` or `for: push`, the [model route](gateway.md#the-model-route) among them. A route marked `for: daemon` or `for: push` is never on it, so the daemon's forge route and the push route are refused to a run with `capability refused: not for this org or route`. Each route's own `allow` rules still bound what a run reaches through it, and a run reaches only its own org's gateway.
- **Read-only, for every run.** Every run's token, a ship run's as much as a research run's, is read-only: on any of its routes it allows GET and HEAD, and POST only to the two model calls on the model route (`/v1/messages` and `/v1/messages/count_tokens`). Anything else a route's rules allow, a forge route's POST, PUT, PATCH or DELETE as much as the model API's batches or files, is refused as `read-only`. A ship run delivers its work through its git socket and the push gate, and the daemon opens its pull request through its own `for: daemon` route, so no run needs a write of its own.
- **No forge write is reachable.** A Pilot's shell can call the run's gateway socket as its harness does. Through it, it reaches no forge write: an ordinary route only reads, a `for: daemon` or `for: push` route needs a capability lucy never gives a run, and no ordinary route may name `git-receive-pack` ([gateway](gateway.md)).
- **Model calls are metered against the run.** The gateway cannot tell the harness's model calls from a shell's in the same container: both come over the same socket with the same token. Nor can any binding lucy could add: the shell is the harness's child, under the same user in the same container, so a harness-only socket, credential or file descriptor is one the shell can read too (`/proc/<pid>/environ`, inherited descriptors), and refusing the shell's calls would only look enforced. Refusing them needs berth to run the harness apart from its shell. So a shell's model call is not refused, but it is recorded as the harness's are. Each forwarded call is a `gateway.forwarded` event on the org's `gateway/<org>` stream that names the run and the token's id, after a recorded policy decision that names the run, so every model call a run makes, whoever in the container made it, is counted against that run. The token dies with the run's lease, and never lives past four hours from the lease's first token or from the owner's latest answer ([capabilities](capability.md)).

Every refusal is a `gateway.denied` event with the run, the token's id and the reason.

## The run's network

The org's berth container reaches the hosts of its firewall allowlist (`berth fw allow`), which serves the owner's own sessions as well as lucy's runs. A run should reach less: its Runway's package registries.

- **The run's egress set** is its Runway's `spec.egress`: lowercase host names, optionally under `*.` for their subdomains, or provider presets such as `@go`, at most 64, none twice (`sandbox.CheckEgress`, and the Runway schema). Empty (`egress: []`), the run reaches no host at all; its sockets are mounted, not network, so its model, git and gateway still work. Absent, the run is not narrowed: it keeps the org's whole allowlist, so a Runway written before `spec.egress` keeps the package downloads its checks need, and the run's record says `Runway <org>/<project> names no spec.egress`; `lucy runner --require-egress` refuses such a run instead (`ErrNoEgressSet`). A runner that reads no Runway for the run at all (started with `--berth-socket` and without the daemon's `--resources`) does not narrow it either and does not refuse it: its record says `the runner reads no Runway <org>/<project> to take its egress set from`, and `--require-egress` refuses it (`ErrNoEgressSet`). A Runway whose `spec.egress` cannot be read refuses the run.
- **Narrowed while the run holds the container.** A runner placed in containers reads the set from its `--resources` at each run, as it reads the Runway's repository. Once a run claims its org's container, and before the Pilot or any check process starts there, the runner asks the provider to narrow the container's network to the set (`sandbox.Egress.NarrowEgress`, the run's process name as the holder). It lifts it (`LiftEgress`) when the run releases the container, after the run's processes are removed and before the container is free for the org's next run. This covers a Pilot run, a review-only continuation and a validation run alike: each runs the work's code in the container through its checks. The run's record says which set its container reaches.
- **Never wider than the org.** The provider must refuse a host the org's allowlist does not hold, so a Runway cannot add a host the owner did not allow.
- **Fails closed when it can.** A set that does not check refuses the run. A provider that can narrow and fails refuses the run too, after lifting what it may have narrowed. A lift that fails leaves the container narrowed, never wider, and is logged.
- **When the provider cannot narrow.** A provider without `sandbox.Egress`, or one that answers `ErrUnsupported` or `ErrNotFound`, leaves the container on the org's whole allowlist. The run goes on, and its record says `org <org>'s container keeps its whole firewall allowlist during this run, not the run's egress set`. `lucy runner --require-egress` refuses such a run instead, before anything starts in the container.

## The berth dependency

berth (API v1, up to 0.17.0) has no way to narrow a container's network for a while: its firewall allowlist is per org, and changing it is the owner's `berth fw allow`. So lucy's berth client does not implement `sandbox.Egress`, and every run today keeps its org's whole allowlist, as its record says. What lucy needs from berth, as an API it can call with the writes scope:

- `PUT /v1/orgs/{org}/egress/{holder}` with `{"hosts": [...]}`: narrow the running container's outbound network to those hosts and presets, as berth's own allowlist entries name them, until lifted. One narrowing per container: a new one replaces any held. A host or preset the org's allowlist does not hold is a 400, nothing changed. It answers once the firewall enforces it, and the narrowing holds across a restart of the container. A process already connected outside the set is cut off.
- `DELETE /v1/orgs/{org}/egress/{holder}`: lift it, if `holder` holds it; otherwise nothing changes. Both answer 200, and berth's error documents otherwise.
- `GET /v1/orgs/{org}/egress`: what the container reaches now, for `lucy preflight` and the owner.

When berth ships it, its OpenAPI excerpt in `internal/sandbox/berth/testdata` takes the new operations, the client implements `sandbox.Egress` against them with a contract test, and the fake berth (`berthtest`) serves them.

## What is left

- **Until berth narrows it, the container's network is the org's.** A Pilot's shell reaches every host of the org's allowlist, and what it sends there is out of lucy's sight. Use `--require-egress` to run nothing until it can be narrowed, or keep the org's allowlist to what its runs need.
- **The model is the shell's too.** A shell can spend the run's model calls for as long as the run lives, and send the model what it read. That is metered and recorded against the run, not refused.
- **The org's ordinary routes are read by the shell too.** Whatever a run's token reads through an ordinary route, within its `allow` rules, a shell in the run can read too, and send on to the model or a host in the set. Keep an org's ordinary routes to what its runs should read, and give the forge's writes only to `for: daemon`.
- **A Runway without `spec.egress` is not narrowed.** Its runs keep the org's whole allowlist even once berth can narrow, so existing Runways keep working; add `spec.egress` to each Runway, or run with `--require-egress`, to close that.
- **A host in the set is the shell's too.** A package registry in the set receives whatever a shell sends it, in a request's path, headers or body. The set bounds where a run's data can go, not what.
- **DNS.** Whether a narrowed container still resolves names outside its set is berth's to decide. Name lookups can carry data out.
- **What is tested.** Unit tests (`internal/runner/egress_test.go`, `internal/server/runscope_test.go`) cover the narrowing and lifting order, every refusal, and that each model call and read a run makes is recorded against it. `TestPilotIsolation` runs against real berth: it checks that each run's record names its egress set, or says its Runway names none, and says whether the container reaches only that set or keeps the org's allowlist. It cannot yet show a shell refused a host outside the set, or a check downloading packages under a narrowed set, because berth cannot narrow. Both join it when berth can.
- **Inside the container nothing separates the run's processes**, as before ([SECURITY.md](../../SECURITY.md#what-is-left)).
