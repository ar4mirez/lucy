// Package api defines lucy's one typed API (LUCY-API-001): the methods every surface calls, their
// typed parameters and results, the error model, caller identity and the wire format.
//
// The wire format is JSON-RPC 2.0, restricted for safety (ADR D10):
//
//   - one request per HTTP POST to /rpc/v1; batches and notifications are refused;
//   - params are by name (an object), decoded strictly: unknown fields, duplicate keys, trailing
//     data and values outside the declared bounds are errors (LUCY-API-006);
//   - error messages are fixed per code; details about the caller's own input go in error.data,
//     and internal error text never leaves the daemon.
//
// The method table in methods.go is the single declaration of the API. The server binds handlers to
// it, the client wraps it, and the OpenRPC document in openrpc.json is generated from it
// (`mise run api-schema`), so other surfaces (TUI, dashboard, MCP) can generate their clients from
// the schema.
package api

import (
	"context"
	"fmt"
	"strconv"
)

// Version is the API's major version. A breaking change is a new major version, served at its own
// path alongside the old one; additive changes (new methods, new optional result fields) keep it.
const Version = 1

// SchemaRevision is the minor part of the OpenRPC document's version (Version.SchemaRevision.0). It is
// bumped whenever the schema changes within a major version: by additive changes once a release
// serves v1 (ADR D10), and until then also by renamed values. Revision 1 renamed the policy
// outcomes to cleared, denied and holding, and the human role and input source to owner. Revision 2
// added the runner protocol: the run scope, the fenced error and the runner and runs methods.
// Revision 3 added the owner's relayed answer and the asking state to runner.heartbeat's result.
// Revision 4 added runner.permit: the policy engine's decision on a Pilot's prompted file tool.
// Revision 5 added the exec and fetch action kinds and renamed runner.permit's path to resource.
// Revision 6 added hook events: the hook kind and its name on runner.heartbeat's events.
// Revision 7 added questions.list and questions.answer.
// Revision 8 added the container action kind: starting, restarting or stopping an org's container,
// the sandbox_busy error runner.lease answers while it is, and runner.queued's placement.
// Revision 9 added sandbox.held and sandbox.confirm.
// Revision 10 added the gateway scope and gateway.routes, gateway.use, gateway.deny and
// gateway.complete.
// Revision 11 added capability tokens: runner.lease's and runner.heartbeat's capability,
// gateway.use's capability, gateway.verify, capabilities.list and capability.revoke.
// Revision 12 added vault.record.
// Revision 13 bound host placement to one org: runner.lease's and runner.queued's org, the
// runner_org, host_org and placement_proof errors, runner.lease's placement_proof, and
// runner.host_org.
// Revision 14 added the worktree pool: runner.lease's worktree, branch, worktree_state and
// worktree_error, runner.heartbeat's worktree_state and worktree_error, worktree.list and
// worktree.discard.
// Revision 15 added runner.slot: a read-only query of a held run's worktree state.
// Revision 16 added decisions.list (the decision catalog) and flights.approve.
// Revision 17 added the delete action kind to runner.permit.
// Revision 18 added flights.list.
// Revision 19 added flights.list's step_error and retry_at.
// Revision 20: flights.list's autonomy is the posture a Flight is flown under: the one its
// dispatch recorded, or else its Runway's from an AutonomyPolicy level, tightened by its own.
// Revision 21 added config.reload.
// Revision 22 added runner.finish's needs_owner outcome and its need.
// Revision 23 added token use and cost: runner.heartbeat's usage events and tokens, runner.finish's
// cost_micros, runs.list's and flights.list's tokens and cost.
// Revision 24 added a supervisor's proposed answer: questions.list's and decisions.list's proposal_id,
// proposed_by and proposed, questions.list's question_sha256, and questions.answer's accept_proposal
// and question_sha256.
// Revision 25 added status.get's supervisors: each org's model supervisor tokens today against its
// daily budget.
// Revision 26 lists in status.get's supervisors each org that opts in, a rules-only one included,
// with armed true only when its models are asked, and adds questions.list's and decisions.list's
// proposal_truncated: a proposed answer the Tower cut short, which questions.answer refuses to accept.
// Revision 27 added shadow.import and shadow.list: the existing supervisor's tasks, imported from an
// offline file.
// Revision 28 added shadow.replay and shadow.report, and shadow.import's verdict, replay_error and
// replay_failed (the replay failed and is recorded as failed, so only retry_failed_before retries it):
// each imported task replayed through lucy's Tower in simulation and compared per task class;
// shadow.replay replays at most a batch per call and says how many tasks remain; a task whose replay
// fails is recorded as failed, skipped, reported, and retried with retry_failed_before.
// Revision 29 added checks.config, checks.lookup and checks.record: a Runway's lucy check stages and
// their results, kept by tree and stage config.
// Revision 30 added events.list's run: only the events of one run, <org>/<run>.
// Revision 31 added push.request, the push gate, and runner.finish's commit and branch: a run's
// commit is pushed only once every push gate passed on it, and runner.finish refuses a pr, since a
// run's work reaches the Tower only as the commit the push gate cleared.
// Revision 32 added review.request and review.status, and lucy-check stages' kind: a run's
// commit is reviewed by the daemon before it is pushed. Revision 33 added proof.show, proof.keys and
// proof.revoke: each cleared push has a signed proof, and the owner may revoke an org's proof key.
// Revision 34 added decisions.ack: the owner acknowledges the report of an issue lucy reopened.
// Revision 35 added flights.merge: the owner asks for a flight's merge to be decided now. Revision
// 36 added bench.import and bench.list: the validation benchmark's cases. Revision 37 added bench.run
// and each case's replay in bench.list. Revision 38 added bench.report.
// Revision 39 added the takeover gate to bench.report. Revision 40 added check catches.
// Revision 41 added attach.read. Revision 42 added the remote transport: devices.list,
// devices.revoke and status.get's remote. Revision 43 added pairing: devices.pair_offer and
// devices.list's paired_at and last_used. Revision 44 added backups: backup.take, backup.list and
// backup.copy. Revision 45 added audit.export. Revision 46 added research Flights: a run lease's
// delivery, runner.finish's report and a Flight's report. Revision 47 added flights.adopt and a
// Flight's adopted pull request. Revision 48 added validation runs: a run lease's head and pull
// request, proof.request and a proof's kind. Revision 49 added runner.placed: a run placed in a
// container proves each process's placement there, and gets its capability once its Pilot is.
// Revision 50 added the container_busy error: runner.lease refuses a runner with container
// placement while a run of its org leased to any such runner is live.
// Revision 51 added daemon-only gateway routes and forge write decision metadata.
// Revision 52 added fixture Git requests, fixture leases and the local destination of a fixture push.
// Revision 53 added a Flight's task class: flights.adopt's class and flights.list's.
// Revision 54 added the takeover record: takeover.take and takeover.list.
// Revision 55 made the takeover gate read the takeover record, and added the takeover decision: a
// class suspended at a dispatch.
// Revision 56 added takeover.handback and its hand-off table.
// Revision 57 added sandbox.request: the owner's guarded up, restart or down of an org's container.
// Revision 58 added a run lease's continues and guidance, and runner.placed's guidance: a retry or a
// replacement of a flight's Pilot continues the earlier run's work, and a run that follows a review
// that could not run starts no Pilot.
// Revision 59 added flights.cancel, and the need tools_refused a run ends needs_owner with when its
// Pilot's tool calls keep being refused.
// Revision 60 added flights.list's latest_run and run_state: a flight's newest run and its state.
// Revision 61 added runs.list's latest and live: the newest runs, and only the queued and leased ones.
// Revision 62 added flights.new: the owner writes a new Flight resource, checked, and reloads.
// Revision 63 added flights.refresh, the refusal by flights.approve of a hold only lucy's proof
// clears, decisions.list's waiting, and a run lease's refresh.
// Revision 64 added flights.respec, and flights.list's acceptance, respecified_by and respecified_at:
// the owner re-specifies an in-flight flight's goal and acceptance from its reloaded Flight resource.
// Revision 65 added flights.refresh's full_review, a review's mode and reused_from, and a run's review
// results in events.list.
// Revision 66 added resource status and daemon-resolved policy on runner leases.
// Revision 67 added a runner lease's pilot_routing and routing decision, runner.finish's
// routing_retry, runs.list's flight filter, routing and escalated, a flight's routing, and status's
// routing_usage.
const SchemaRevision = 67

// Path is the HTTP path the API is served at, over the unix socket and, later, over HTTPS.
const Path = "/rpc/v1"

// SupportedVersions lists every API version this build serves.
var SupportedVersions = []int{Version}

// Limits at the API boundary. They bound the work one request can make the daemon do.
const (
	MaxRequestBytes = 64 << 10 // the HTTP body of one request
	MaxMethodBytes  = 64       // a method name
	MaxIDBytes      = 128      // a string request id
	MaxJSONDepth    = 32       // nesting depth of a request
)

// Scope is a permission a caller holds. Every method needs one (LUCY-API-004).
type Scope string

// Scopes. The local owner holds all of them; paired devices (m1) hold a subset.
const (
	ScopeRead        Scope = "read"
	ScopeDecide      Scope = "decide"
	ScopeSteer       Scope = "steer"
	ScopeAttachView  Scope = "attach-view"
	ScopeAttachInput Scope = "attach-input"
	ScopeAdmin       Scope = "admin"
	ScopeRun         Scope = "run"     // a runner: lease runs, heartbeat, stream their events, finish them
	ScopeGateway     Scope = "gateway" // an org's credential gateway: read its routes, record its requests
)

// AllScopes lists every scope, in a stable order.
var AllScopes = []Scope{ScopeRead, ScopeDecide, ScopeSteer, ScopeAttachView, ScopeAttachInput, ScopeAdmin, ScopeRun, ScopeGateway}

// Caller is who sent a request, as established by the transport: the kernel's peer credentials on
// the unix socket, and (m1) a paired device's credential over HTTPS. It rides on the request
// context so every handler and the authorizer see it (LUCY-API-004).
type Caller struct {
	Transport string  // "unix"; "https" in m1
	UID       int     // the peer's user id (unix socket)
	GID       int     // the peer's group id (unix socket)
	PID       int     // the peer's process id; 0 when the OS does not report it
	Device    string  // "local" for the socket; the paired device's id in m1
	Scopes    []Scope // granted scopes; filled in by the authorizer
}

// Actor is the caller's name in the event log, for example "local/uid/1000".
func (c Caller) Actor() string {
	if c.Transport == "unix" {
		return "local/uid/" + strconv.Itoa(c.UID)
	}
	return fmt.Sprintf("%s/device/%s", c.Transport, c.Device)
}

// HasScope reports whether the caller holds s.
func (c Caller) HasScope(s Scope) bool {
	for _, have := range c.Scopes {
		if have == s {
			return true
		}
	}
	return false
}

type callerKey struct{}

// WithCaller returns ctx carrying the caller.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the caller on ctx, if any.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}
