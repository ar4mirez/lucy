package api

import (
	"encoding/json"
	"reflect"
	"time"

	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

// Method declares one API method: its name, what it needs and what it takes and returns. The table
// below is the API's single declaration; the server, the client and openrpc.json all follow it.
type Method struct {
	Name     string
	Summary  string
	Group    string // the design's message family (LUCY-API-002): hello, query or command
	Scope    Scope  // the scope a caller needs
	Mutating bool   // a mutating call is recorded as an api.command event before it runs (LUCY-API-005)
	Params   reflect.Type
	Result   reflect.Type
}

// AcceptsScope reports whether a scope authorizes the method.
func (m Method) AcceptsScope(scope Scope) bool {
	return scope == m.Scope || m.Name == MethodHandback && scope == ScopeAdmin
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

// Method names.
const (
	MethodDiscover    = "rpc.discover"
	MethodHello       = "hello"
	MethodHealth      = "health"
	MethodStatus      = "status.get"
	MethodEvents      = "events.list"
	MethodShutdown    = "daemon.shutdown"
	MethodEvaluate    = "policy.evaluate"
	MethodDecisions   = "policy.decisions"
	MethodResources   = "resources.list"
	MethodAudit       = "audit.verify"
	MethodQueued      = "runner.queued"
	MethodLease       = "runner.lease"
	MethodHeartbeat   = "runner.heartbeat"
	MethodSlot        = "runner.slot"
	MethodPlaced      = "runner.placed"
	MethodFinish      = "runner.finish"
	MethodPermit      = "runner.permit"
	MethodQuestions   = "questions.list"
	MethodAnswer      = "questions.answer"
	MethodRuns        = "runs.list"
	MethodHeld        = "sandbox.held"
	MethodConfirm     = "sandbox.confirm"
	MethodRequest     = "sandbox.request"
	MethodGwRoutes    = "gateway.routes"
	MethodGwUse       = "gateway.use"
	MethodGwVerify    = "gateway.verify"
	MethodGwDeny      = "gateway.deny"
	MethodGwDone      = "gateway.complete"
	MethodCaps        = "capabilities.list"
	MethodRevoke      = "capability.revoke"
	MethodVaultRec    = "vault.record"
	MethodHostOrg     = "runner.host_org"
	MethodShImport    = "shadow.import"
	MethodShList      = "shadow.list"
	MethodBenchImport = "bench.import"
	MethodBenchList   = "bench.list"
	MethodBenchRun    = "bench.run"
	MethodBenchReport = "bench.report"
	MethodShReplay    = "shadow.replay"
	MethodShReport    = "shadow.report"
	MethodChConfig    = "checks.config"
	MethodChLookup    = "checks.lookup"
	MethodChRecord    = "checks.record"
	MethodPushReq     = "push.request"
	MethodProofReq    = "proof.request"
	MethodRevReq      = "review.request"
	MethodRevStatus   = "review.status"
	MethodProofShow   = "proof.show"
	MethodProofKeys   = "proof.keys"
	MethodProofRevoke = "proof.revoke"
	MethodWtList      = "worktree.list"
	MethodWtDiscard   = "worktree.discard"
	MethodDecList     = "decisions.list"
	MethodApprove     = "flights.approve"
	MethodRefresh     = "flights.refresh"
	MethodCancel      = "flights.cancel"
	MethodRespec      = "flights.respec"
	MethodDecAck      = "decisions.ack"
	MethodMerge       = "flights.merge"
	MethodAdopt       = "flights.adopt"
	MethodFlightNew   = "flights.new"
	MethodFlights     = "flights.list"
	MethodReload      = "config.reload"
	MethodAttach      = "attach.read"
	MethodDevices     = "devices.list"
	MethodDevRevoke   = "devices.revoke"
	MethodPairOffer   = "devices.pair_offer"
	MethodBackupTake  = "backup.take"
	MethodBackupList  = "backup.list"
	MethodBackupCopy  = "backup.copy"
	MethodAuditExport = "audit.export"
	MethodTakeover    = "takeover.take"
	MethodTakeovers   = "takeover.list"
	MethodHandback    = "takeover.handback"
)

// BackupTimeout bounds one backup.take or backup.copy, which can outlast an ordinary call: the
// daemon runs the work under this deadline of its own, and a client waits for it this long.
const BackupTimeout = 15 * time.Minute

// AuditVerifyTimeout bounds one audit.verify: it recomputes every entry, so its time grows with the
// chain, far past an ordinary call's deadline. The daemon runs it this long, and a client waits for
// its answer a little longer.
const AuditVerifyTimeout = 5 * time.Minute

var methods = []Method{
	{MethodDiscover, "The API's OpenRPC document: every method, its params, result and errors.", "query", ScopeRead, false, typeOf[NoParams](), typeOf[json.RawMessage]()},
	{MethodHello, "Negotiate the API version and learn the caller's identity, scopes and the methods it may call.", "hello", ScopeRead, false, typeOf[HelloParams](), typeOf[Welcome]()},
	{MethodHealth, "Liveness: the daemon is up and its event store answers.", "query", ScopeRead, false, typeOf[NoParams](), typeOf[Health]()},
	{MethodStatus, "The daemon's version, uptime and event log head.", "query", ScopeRead, false, typeOf[NoParams](), typeOf[Status]()},
	{MethodEvents, "Events from the log after a sequence number, oldest first. A run filter includes the run's review results.", "query", ScopeRead, false, typeOf[EventsParams](), typeOf[EventsPage]()},
	{MethodShutdown, "Stop the daemon gracefully after answering.", "command", ScopeAdmin, true, typeOf[NoParams](), typeOf[ShutdownResult]()},
	{MethodEvaluate, "Ask the policy engine to decide an action; the decision is recorded before it is returned.", "command", ScopeDecide, true, typeOf[EvaluateParams](), typeOf[PolicyDecision]()},
	{MethodDecisions, "Recorded policy decisions, oldest first.", "query", ScopeRead, false, typeOf[DecisionsParams](), typeOf[DecisionsPage]()},
	{MethodResources, "The config resources the daemon loaded and their status, as conditions.", "query", ScopeRead, false, typeOf[ResourcesParams](), typeOf[ResourcesPage]()},
	{MethodAudit, "Verify the audit hash chain against the event log.", "query", ScopeRead, false, typeOf[NoParams](), typeOf[AuditReport]()},
	{MethodQueued, "How many runs wait for a runner placed at placement, of the runner's org when it names one. The host count excludes runs on real repositories. The container count excludes runs of an org whose container is being restarted or stopped. A runner polls this and leases only when it is not zero, so an idle runner adds nothing to the log.", "query", ScopeRun, false, typeOf[QueuedParams](), typeOf[QueuedResult]()},
	{MethodLease, "Lease the oldest eligible queued run of the runner's org under a new fencing token. A runner names its org, or is refused with runner_org. A host runner leases only local fixture work, including validation. Its org must be the host org (the first host lease sets it; runner.host_org changes it), or the lease is refused with host_org. A runner with container placement stays on the host. A run placed in a container is leased with no goal and no worktree slot: the runner first proves a process of the run in the org's container with runner.placed, and that answer carries the goal and the slot. The run's capability comes only once its Pilot is placed. While the org's container is being restarted or stopped, the runner is refused with sandbox_busy and leases again later. An org's container holds one live run: while a run of the org leased to any runner with container placement is live, runner.queued counts none of the org's runs for such a runner, and a lease is refused with container_busy; the runner leases again once that run ends.", "command", ScopeRun, true, typeOf[LeaseParams](), typeOf[LeaseResult]()},
	{MethodHeartbeat, "Renew a lease and record the run's newly streamed events, in one transaction.", "command", ScopeRun, true, typeOf[HeartbeatParams](), typeOf[HeartbeatResult]()},
	{MethodSlot, "How a held run's slot of the worktree pool stands: preparing, ready or failed, and why when failed. It reads only: it neither renews the lease nor records anything, so a runner polls it while the slot is prepared and starts the work as soon as it is ready. Refused with fenced unless the runner holds the run under that fence.", "query", ScopeRun, false, typeOf[SlotParams](), typeOf[SlotResult]()},
	{MethodPlaced, "Prove that a process of a held run placed in a container runs in the run's org's container (D16): the daemon verifies its placement token, signed by the org's Sandbox provider, against the provider's keys and the org's container as it runs now, for this run's process, and records it. The run's Pilot is placed once per lease, and that answer carries the run's capability for its org's gateway; a check process gets none. A run placed in a container is leased with no goal and no worktree slot (deferred): the answer to the run's probe process (its Pilot's process name with -p) or to its Pilot carries them, once the placement is proven, and no answer to a placement that is not proven does. Refused with placement_proof when the token does not prove the placement, fenced unless the runner holds the run under that fence, and unavailable when the daemon has no Sandbox binding open for the org.", "command", ScopeRun, true, typeOf[PlacedParams](), typeOf[PlacedResult]()},
	{MethodFinish, "Finish a leased run with its outcome.", "command", ScopeRun, true, typeOf[FinishParams](), typeOf[FinishResult]()},
	{MethodPermit, "Ask the policy engine about a leased run's prompted tool or runner-mediated fixture Git request; the decision is recorded before it is returned.", "command", ScopeRun, true, typeOf[PermitParams](), typeOf[PermitResult]()},
	{MethodDecList, "The decisions that wait on the owner, projected from the event log as the spec's Decision resources (RFC-0035): a Pilot's question, a merge holding for approval, a container operation holding for confirmation. Only the owner's recorded word closes one.", "query", ScopeRead, false, typeOf[CatalogParams](), typeOf[CatalogList]()},
	{MethodReload, "Load the config directory again and re-run admission, without a restart. A load with no refused resource replaces the config: its statuses are recorded, its Ready Flights dispatched (when the daemon dispatches) and its flights in flight tightened to a stricter posture their config now asks for. A load with refused resources changes nothing but that tightening, which then also moves to owner every flight in flight whose Runway or AutonomyPolicy became invalid or vanished; the last good config stays. A config directory that cannot be read, or no longer exists, fails the reload (failed says why): the last good config stays whole and no flight changes. A loosening never applies to a flight in flight.", "command", ScopeAdmin, true, typeOf[NoParams](), typeOf[ReloadResult]()},
	{MethodFlights, "Every Flight the daemon loaded, with its goal, its readiness, whether the Tower flies it and the Tower's state of it: lucy's backlog, which lucy flights --json writes as the spec's BacklogTask documents (LUCY-SPEC-017).", "query", ScopeRead, false, typeOf[NoParams](), typeOf[FlightList]()},
	{MethodMerge, "Ask, as the owner, for a flight's merge to be decided now (LUCY-VAL-009): the Tower reads the pull request's facts afresh and decides through its one merge function, every gate and rule applying, so it never merges what it would otherwise refuse. The forge merges only on the Tower's order from a recorded cleared decision.", "command", ScopeDecide, true, typeOf[MergeParams](), typeOf[MergeResult]()},
	{MethodFlightNew, "Write, as the owner, a new Flight resource into the config directory and reload it, without hand-written YAML (docs/tech/flight-new.md): the daemon builds the YAML from the fields, fills goal, acceptance and closes from a forge issue when from_issue names one, and checks the directory with the new file as lucy config validate does. It writes the file (<org>/flights/<name>.yaml, never over an existing one) only when nothing in the directory is refused, the Flight is Ready, its name is used by no other Flight and no flight the Tower flies or flew, and its autonomy is not looser than its Runway's posture; then it records config.flight_created under the caller's name and reloads. Otherwise it writes nothing and lists why. dry_run returns the YAML and the problems without writing. Needs decide, as answering, approving and cancelling do.", "command", ScopeDecide, true, typeOf[FlightNewParams](), typeOf[FlightNewResult]()},
	{MethodAdopt, "Adopt, as the owner, a pull request lucy did not open as a holder flight: only one a bot its Runway names under spec.bots opened onto the Runway's base, and only when the daemon dispatches (--dispatch) and its takeover gate lets the Runway through: on a real repository, a holder flight is never flown under a takeover, which is of a ship class (D17). The flight has no Pilot; the Tower watches the pull request as its own and merges it only on a cleared decision of its exact head, lucy's proof included. Never automatic.", "command", ScopeDecide, true, typeOf[AdoptParams](), typeOf[AdoptResult]()},
	{MethodDecAck, "Acknowledge, as the owner, the report of an issue lucy reopened after a flight's merge closed it though the flight did not name it (LUCY-VAL-009): the owner's recorded word on the flight, which closes the decision and changes nothing else.", "command", ScopeDecide, true, typeOf[AckParams](), typeOf[AckResult]()},
	{MethodApprove, "Approve, as the owner, the merge a flight holds for: the Tower then asks the policy engine again with the approval, bound to the facts it holds now. A merge that holds only for want of lucy's proof of the head (proof-verified, and blocked-paths when it fails only for that) is refused, as no approval clears it: flights.refresh recovers it.", "command", ScopeDecide, true, typeOf[ApproveParams](), typeOf[ApproveResult]()},
	{MethodRefresh, "Recover, as the owner, a flight's open pull request (lucy refresh). One that is behind its base or conflicts with it gets a new run of the flight that merges the base into the branch, resolves the conflicts and pushes through the push gate. One that is up to date but whose head has no verified proof gets a run that checks and reviews that head and, when they pass, signs lucy's proof of it. With full_review, the owner can request a fresh full model review, including of an up-to-date head. A holder flight is only re-proved; lucy updates its branch itself.", "command", ScopeDecide, true, typeOf[RefreshParams](), typeOf[RefreshResult]()},
	{MethodCancel, "Cancel, as the owner, a flight that has a Pilot running, queued, asking or about to start (issue 230): the live run is stopped (a queued one at once, a leased one on its runner's next heartbeat, which kills its Pilot) and the flight is grounded as cancelled, recorded as task.grounded with the caller's name and the time, so no replacement Pilot starts. The run's worktree slot lands or is quarantined as for any stopped run. A flight with a pull request in review or holding, or one that ended, has no run to cancel and is refused. Needs decide, as answering and approving do.", "command", ScopeDecide, true, typeOf[CancelParams](), typeOf[CancelResult]()},
	{MethodQuestions, "The Pilots' open questions, as the Tower records them: each flight that is asking, oldest first.", "query", ScopeRead, false, typeOf[NoParams](), typeOf[QuestionsList]()},
	{MethodRespec, "Re-specify, as the owner, a flight in flight (lucy respec, issue 290): its goal and acceptance test are replaced by those its Flight resource states in the config the daemon runs on now (edit the file, then lucy config reload), recorded as task.respecified with the caller's name and the time. It applies from the next run: a live Pilot keeps the goal it started with, and the next run, the review of what it pushes and the pull request's text use the new spec. Only the goal and the acceptance change: the call is refused, naming what differs, when the Flight resource's runway, class, closes, delivery, autonomy or shape is not the flight's, and for a flight that ended, a holder flight or a Flight resource not admitted and Ready. No gate is loosened. A goal and acceptance the flight already has record nothing. Needs decide, as answering, approving and cancelling do.", "command", ScopeDecide, true, typeOf[RespecParams](), typeOf[RespecResult]()},
	{MethodAnswer, "Answer a flight's open question; the Tower relays the answer to its Pilot and records only its digest.", "command", ScopeDecide, true, typeOf[AnswerParams](), typeOf[AnswerResult]()},
	{MethodDevices, "The devices paired with the remote transport (LUCY-VIEW-006), revoked ones too: each one's id, name and scopes. A device's credential is recorded only as its SHA-256 and never shown again.", "query", ScopeAdmin, false, typeOf[NoParams](), typeOf[DeviceList]()},
	{MethodDevRevoke, "Revoke, as the owner, a paired device: its credential stops working at once, on every call. Recorded; revoking a revoked device changes nothing.", "command", ScopeAdmin, true, typeOf[DeviceRevokeParams](), typeOf[DeviceRevokeResult]()},
	{MethodBackupTake, "Take a backup of the database now (LUCY-OPS-003): a consistent online copy into lucy's backups directory, 0600, verified (SQLite's integrity check and the audit chain on the copy) and recorded; the newest 7 are kept. The daemon takes one daily on its own. The vault is never part of it.", "command", ScopeAdmin, true, typeOf[NoParams](), typeOf[BackupInfo]()},
	{MethodBackupList, "The database backups lucy keeps, newest first, and where.", "query", ScopeAdmin, false, typeOf[NoParams](), typeOf[BackupList]()},
	{MethodBackupCopy, "Copy the newest backup off the machine, to a directory the owner names: an existing absolute path that only its owner can write, not inside lucy's own directories; the copy is a new 0600 file, verified and recorded.", "command", ScopeAdmin, true, typeOf[BackupCopyParams](), typeOf[BackupCopyResult]()},
	{MethodAuditExport, "Export lucy's audit chain off the machine (LUCY-OPS-004), to a directory the owner names, by backup.copy's rules: a new 0600 file of every entry, one per line, verified against the events as written, and beside it a Sigstore bundle of an in-toto statement about that file (its SHA-256, entries and head) signed by the org's gateway with the org's proof key. lucy audit verify --file checks both with no daemon. Recorded.", "command", ScopeAdmin, true, typeOf[AuditExportParams](), typeOf[AuditExportResult]()},
	{MethodTakeover, "Take over, as the local owner, one ship task class of an org on the Runways named (D17, LUCY-RUN-012): the daemon checks the class's evidence itself and records the takeover (takeover.taken), with the Runways' remotes as resolved now, the posture ceiling, a snapshot of the evidence, who, why and when. It is refused, with every failing check listed and nothing recorded, when the org has no admitted Airspace; the shape is not ship (research and holder classes are not taken over); lucy holds the class already; the shadow class is blocked or has no task; the bench gate is shut or has no case of the class; the org has no Sandbox binding that opens; a Runway is not configured, names no repository, or its remote does not resolve; the posture is looser than a Runway's; or a Runway's forge reports no required checks on its branch. A suspended or handed-back class may be taken again, which checks the evidence again. Needs admin, which no paired device holds. The takeover gate reads the record at every dispatch, checkout, push, proof, merge and forge call of the class.", "command", ScopeAdmin, true, typeOf[TakeoverParams](), typeOf[TakeoverResult]()},
	{MethodTakeovers, "The takeover records (D17), by org and class: held, suspended (with why) or handed back, each with its shape, posture ceiling, Runways as resolved at take time, evidence and who took it, why and when. Versioned: version says which contract it follows; the existing supervisor reads it, through lucy takeover ls --json, before it queues a task, and skips a class that is held or suspended.", "query", ScopeRead, false, typeOf[TakeoverListParams](), typeOf[TakeoverList]()},
	{MethodHandback, "Hand back a task class with decide or admin scope (D17, LUCY-RUN-012). Records takeover.handed_back before grounding its flights, stopping live and queued runs, withdrawing pending delivery decisions and keeping unlanded slots for the owner. Grounding resumes on restart. The result is the recorded hand-off table, identical on repeat calls. A class lucy never held is refused.", "command", ScopeDecide, true, typeOf[HandbackParams](), typeOf[HandbackResult]()},
	{MethodPairOffer, "Offer, as the owner, a one-time code that pairs one device with the remote transport (LUCY-VIEW-006): single-use, working for 5 minutes, recorded only as its SHA-256, replacing any outstanding code; 5 wrong codes cancel it. The device pins the certificate's fingerprint returned here and pairs over HTTPS at /pair/v1 with the code. Never admin: a device holds at most read, decide, steer, attach-view and attach-input.", "command", ScopeAdmin, true, typeOf[PairOfferParams](), typeOf[PairOffer]()},
	{MethodAttach, "A run's live session, for lucy attach (LUCY-VIEW-001): the run's state, its open question, and its streamed events after a sequence number, waiting up to wait_ms for one when none is new yet. Reading never touches the session.", "query", ScopeAttachView, false, typeOf[AttachParams](), typeOf[AttachPage]()},
	{MethodRuns, "Runs and their leases, in the order they were queued.", "query", ScopeRead, false, typeOf[RunsParams](), typeOf[RunsPage]()},
	{MethodHeld, "Operations on an org's container that wait on the owner: each would stop the sessions live in it, oldest first.", "query", ScopeRead, false, typeOf[NoParams](), typeOf[HeldList]()},
	{MethodRequest, "Ask, as the owner, to start (up), restart (restart) or stop (down) an org's container through its Sandbox binding. The daemon asks the policy engine with the sessions live in the container as facts and records the decision before the provider is called. With no live session the operation is cleared and run; with live sessions it is holding: nothing runs, the answer names the sessions and needs_owner, and sandbox.confirm confirms stopping exactly those sessions, after which asking again runs it once. A cleared restart or down holds the container, so no session is placed in it while the provider works, and the hold ends when the provider is done. A failure of the provider after the clearance is in error, with acted false. Refused with unavailable when the org has no Sandbox binding that opens, or when the container's live sessions changed while deciding (ask again). Needs admin, which no paired device holds.", "command", ScopeAdmin, true, typeOf[RequestParams](), typeOf[RequestResult]()},
	{MethodConfirm, "Confirm stopping the live sessions a waiting container operation names; the daemon's next request for it is then cleared, while those sessions are unchanged.", "command", ScopeDecide, true, typeOf[ConfirmParams](), typeOf[ConfirmResult]()},
	{MethodGwRoutes, "An org's credential gateway routes, as the daemon loaded them from the org's SecretStore binding. No credential is in them.", "query", ScopeGateway, false, typeOf[GatewayRoutesParams](), typeOf[GatewayRoutes]()},
	{MethodGwUse, "Decide an org gateway's use of a route's credential through the policy engine, and record the decision and the request, before the gateway forwards it.", "command", ScopeGateway, true, typeOf[GatewayUseParams](), typeOf[GatewayDecision]()},
	{MethodGwVerify, "Check the capability token a request to an org's gateway carries, before the gateway reads any credential, and record a refusal as gateway.denied.", "command", ScopeGateway, true, typeOf[GatewayUseParams](), typeOf[GatewayVerified]()},
	{MethodGwDeny, "Record a request an org's gateway refused before any credential was involved.", "command", ScopeGateway, true, typeOf[GatewayDenyParams](), typeOf[GatewayRecorded]()},
	{MethodGwDone, "Record how a forwarded gateway request ended.", "command", ScopeGateway, true, typeOf[GatewayCompleteParams](), typeOf[GatewayRecorded]()},
	{MethodCaps, "The capability tokens issued to runs, by id, never the tokens: newest first, only those not yet expired unless all.", "query", ScopeRead, false, typeOf[CapabilitiesParams](), typeOf[CapabilitiesList]()},
	{MethodRevoke, "Revoke a capability token by its id: the gateway refuses it from then on.", "command", ScopeDecide, true, typeOf[RevokeParams](), typeOf[CapabilityInfo]()},
	{MethodVaultRec, "Record one phase of a change to an org's vault, by name only: before the change (requested) and after it (applied or failed).", "command", ScopeAdmin, true, typeOf[VaultRecordParams](), typeOf[VaultRecorded]()},
	{MethodWtList, "The worktree pool's slots, by org, repository and number: each with its state, the run that holds or last held it, its branch, and why it is held when quarantined or broken.", "query", ScopeRead, false, typeOf[WorktreeListParams](), typeOf[WorktreeList]()},
	{MethodWtDiscard, "Discard a quarantined or broken slot of the worktree pool: recorded first, then its directory is removed through the path guard. Its branch stays in the repository's clone, so its commits are recoverable until git gc. Refused unless confirm repeats slot exactly, and for a free or leased slot.", "command", ScopeAdmin, true, typeOf[WorktreeDiscardParams](), typeOf[WorktreeSlot]()},
	{MethodShImport, "Record one task of the existing supervisor, as an offline import file holds it (shadow mode, LUCY-RUN-012): its org, class, goal, repository, posture and actions. The daemon checks it against the import format again and refuses a task of an org it has no admitted Airspace for, or one with any value that looks like a credential. The same task again records nothing; a task id imported before with other contents is refused. The task is then replayed in simulation and its verdict returned; a replay that does not succeed leaves the task recorded and returns replay_error, with replay_failed when the failure is recorded as failed, which shadow.replay retries only with retry_failed_before. Nothing is fetched and nothing acts.", "command", ScopeAdmin, true, typeOf[ShadowTask](), typeOf[ShadowImported]()},
	{MethodBenchImport, "Record one case of the validation benchmark (LUCY-VAL-008), as an offline import file holds it: a past pull request's org, class, Runway, base and head commits, optional task text, and the findings no-mistakes made on it, each with whether it blocked, plus optional catch kinds, issue keys, verified sites and adjudications. The daemon checks it against the import format again and refuses a case of an org it has no admitted Airspace for, one with any value that looks like a credential, one naming a Runway the org does not configure, and one whose commits lucy's own bare clone of the Runway's repository does not hold; it fetches nothing, pushes nothing and touches no working copy. Re-importing a case can update task text, blocking labels and scoring evidence. Empty task fields preserve any previously imported text. Other changes to an existing case are refused.", "command", ScopeAdmin, true, typeOf[BenchCase](), typeOf[BenchImported]()},
	{MethodBenchRun, "Replay the validation benchmark's commit-pinned cases through the Runway's reviewer and public-text lint on lucy's bare clone. Optional named reviewer configurations use model families already bound on the same org and reviewer route. The daily budget and the limit of 50 queued replays are shared across the comparison. Due replays run in the background, one at a time, and are recorded as bench.replayed. bench.list shows each replay.", "command", ScopeAdmin, true, typeOf[BenchRunParams](), typeOf[BenchRun]()},
	{MethodBenchReport, "The validation benchmark's report (LUCY-VAL-008), per org and task class: cases, replayed, failed and pending; the correctness blockers of the replayed cases, how many lucy caught (one adjudicated same-issue blocker within the candidate window of a scoring site) and each one it missed; caught and missed judgment blockers and same-issue findings rated below blocker reported separately; lucy's blockers that caught none (extras, never misses); replays by a reviewer of the implementer's family; and whether the class matches: every case replayed, some correctness blocker to measure, and every one caught. Each class also shows whether its org's takeover gate is open (every case replayed, at least the gate's share of the correctness blockers caught, 100% by default, and at least its minimum, 3 by default), and the report lists each org's gate, recorded whenever its Airspace changes it.", "query", ScopeRead, false, typeOf[ShadowListParams](), typeOf[BenchReport]()},
	{MethodBenchList, "The validation benchmark's imported cases, by org and id, with their blocking catches.", "query", ScopeRead, false, typeOf[ShadowListParams](), typeOf[BenchList]()},
	{MethodShList, "The imported tasks of the existing supervisor, by org, class and task.", "query", ScopeRead, false, typeOf[ShadowListParams](), typeOf[ShadowList]()},
	{MethodShReplay, "Replay, through lucy's Tower in simulation only (no Pilot, no forge, no network), each imported task that no replay by this lucy covers, and record what lucy would have done (shadow.task_replayed). shadow.import replays each task it records; this replays the rest, such as tasks imported by an older lucy. One call replays at most 20 tasks and says how many remain; call again while any do. Tasks replayed before an error stay recorded. A task whose replay fails is recorded as failed (shadow.task_replay_failed), named in the result and skipped from then on, until its record or this lucy's replay engine changes, or a call retries failures recorded before retry_failed_before; meanwhile its class is not comparable and stays blocked.", "command", ScopeAdmin, true, typeOf[ShadowReplayParams](), typeOf[ShadowReplayed]()},
	{MethodShReport, "Shadow mode's comparison: for each task class, how lucy's replayed decisions compare with the existing supervisor's (matching, stricter, different or looser, the worst task deciding), and whether takeover of the class is blocked: by a looser task, a task not yet replayed, or a task whose replay failed (not comparable).", "query", ScopeRead, false, typeOf[ShadowListParams](), typeOf[ShadowReport]()},
	{MethodChConfig, "A Runway's checks, as its CodeAnalysis AdapterBinding of type lucy-check sets them: each stage's name, argv, timeout and enforcement. Refused with invalid_params on runway when the Runway has none, whose pull requests then wait for the owner.", "query", ScopeRead, false, typeOf[ChecksParams](), typeOf[ChecksConfig]()},
	{MethodChLookup, "The kept results of a Runway's check stages, by their keys: a stage's result is kept by the work tree's hash and the stage's config hash, so the same stage on the same tree is not run again.", "query", ScopeRun, false, typeOf[ChecksLookupParams](), typeOf[ChecksResults]()},
	{MethodChRecord, "Keep check stage results (check.stage_ran), by whoever ran them: only a pass or a fail, each for a stage the Runway's checks name with that exact config, its key matching its tree and config.", "command", ScopeRun, true, typeOf[ChecksRecordParams](), typeOf[ChecksRecorded]()},
	{MethodPushReq, "Ask the push gate to clear pushing a leased run's commit to the run's own branch (LUCY-VAL-005). The daemon checks every gate itself, on the run's own worktree slot and its own records: the Runway has checks; the work tree is exactly the commit's tree; every hard stage has a pass a runner recorded on that tree; no dirty submodule, unregistered nested repository or unstaged gitlink; the diff from the run's base touches no path the worker role blocks; the commit descends from the base; the branch is the run's own, never the base or default branch; and the takeover gate lets the run's flight through: a local fixture, or a real remote only for a class lucy holds or has suspended on that Runway, at the remote recorded when it was taken (D17). The push policy decision is recorded with each gate's result, and a cleared push is recorded on the run (run.push_cleared): only that commit, pushed to that branch, counts as the run's work. A cleared GitHub push returns a single-use gateway capability to the host runner.", "command", ScopeRun, true, typeOf[PushParams](), typeOf[PushDecision]()},
	{MethodProofReq, "Ask the daemon to prove a validation run's commit, a holder flight's pull request head, with no push (D15). The commit must be the run's head, which its slot was checked out at. The daemon checks, itself on the run's slot and its own records, every gate about the commit (checks configured with a SAST and a dependency scan, the tree exactly the commit's, every hard stage passed as a runner recorded it, the tree covered, no blocked path in the diff from the head's merge-base, lucy's review passed, the takeover gate for the flight's class, a proof signable), records the decision (policy kind prove, rule prove.gates), and when it clears signs and records lucy's proof of the commit, a validation proof. Nothing is ever pushed.", "command", ScopeRun, true, typeOf[ProofReqParams](), typeOf[PushDecision]()},
	{MethodRevReq, "Ask the daemon to review a leased run's commit (LUCY-VAL-003, LUCY-SEC-008): diff-scoped, from a context pack it builds itself from the run's worktree slot (redacted; secret-like files only named), by the Runway's lucy-review model through the org's gateway, with a security lens when the diff touches a security-sensitive path. It runs in the background: the answer is the review's state (running, or done with its findings). The push gate needs a done review of the exact commit with no blocker.", "command", ScopeRun, true, typeOf[PushParams](), typeOf[ReviewInfo]()},
	{MethodProofShow, "A run's latest signed proof (LUCY-VAL-007): its Sigstore bundle, the commit it proves, the key that signed it, and whether it verifies now with the org's recorded keys.", "query", ScopeRead, false, typeOf[ProofShowParams](), typeOf[ProofInfo]()},
	{MethodProofKeys, "Every key an org's gateway ever signed a proof with, oldest first, and whether the owner revoked it.", "query", ScopeRead, false, typeOf[ProofKeysParams](), typeOf[ProofKeys]()},
	{MethodProofRevoke, "Revoke one of an org's proof keys (owner only): it signs no new proof, and every proof it signed counts for nothing from then on. Recorded as proof.key_revoked.", "command", ScopeAdmin, true, typeOf[ProofRevokeParams](), typeOf[ProofKeyInfo]()},
	{MethodRevStatus, "A leased run's commit's review: none, running, or done with its findings, whether it passed, and why it failed when it did.", "query", ScopeRun, false, typeOf[PushParams](), typeOf[ReviewInfo]()},
	{MethodHostOrg, "Make org the host org: the one org whose runs runners placed on the host lease, since every process on the host runs as one uid and can reach the others' sockets. The first host lease sets it; only this owner command changes it, recorded, and it is refused with host_org while any host run is live.", "command", ScopeAdmin, true, typeOf[HostOrgParams](), typeOf[HostOrgResult]()},
}

// NewParams returns a pointer to a new, zero params value for the method, ready for DecodeParams.
func (m Method) NewParams() any { return reflect.New(m.Params).Interface() }

// Methods returns the method table, in a stable order.
func Methods() []Method { return append([]Method(nil), methods...) }

// Lookup returns the method with the given name.
func Lookup(name string) (Method, bool) {
	for _, m := range methods {
		if m.Name == name {
			return m, true
		}
	}
	return Method{}, false
}

// NoParams is the params of a method that takes none: any member is refused.
type NoParams struct{}

// HelloParams opens a session of calls.
type HelloParams struct {
	Client        string `json:"client" lucy:"required,maxlen=64" doc:"The calling surface, for example lucy-cli."`
	ClientVersion string `json:"client_version,omitempty" lucy:"maxlen=64" doc:"The calling surface's version."`
	APIVersions   []int  `json:"api_versions" lucy:"required,maxitems=8,itemmin=1,itemmax=1000" doc:"API major versions the client speaks."`
}

// Welcome answers hello.
type Welcome struct {
	APIVersion    int        `json:"api_version" doc:"The API version chosen: the highest both sides speak."`
	ServerVersion string     `json:"server_version" doc:"The daemon's lucy version."`
	Caller        CallerInfo `json:"caller" doc:"Who the daemon thinks is calling."`
	Methods       []string   `json:"methods" doc:"The methods this caller's scopes allow."`
}

// CallerInfo is the caller as the daemon sees it.
type CallerInfo struct {
	Actor     string   `json:"actor" doc:"The caller's name in the event log."`
	Transport string   `json:"transport" doc:"unix, or https once remote control lands."`
	UID       int      `json:"uid" doc:"The peer's user id on the unix socket."`
	PID       int      `json:"pid,omitempty" doc:"The peer's process id, when the OS reports it."`
	Device    string   `json:"device" doc:"local for the socket; a paired device's id remotely."`
	Scopes    []string `json:"scopes" doc:"The scopes granted to this caller."`
}

// Health answers health.
type Health struct {
	Status string `json:"status" doc:"ok when the daemon and its event store answer."`
}

// Status answers status.get.
type Status struct {
	ServerVersion      string            `json:"server_version" doc:"The daemon's lucy version."`
	APIVersion         int               `json:"api_version" doc:"The API version served."`
	PID                int               `json:"pid" doc:"The daemon's process id."`
	StartedAt          time.Time         `json:"started_at" doc:"When the daemon started, UTC."`
	UptimeSeconds      int64             `json:"uptime_seconds" doc:"Seconds since the daemon started."`
	EventHead          int64             `json:"event_head" doc:"Sequence number of the last event in the log; 0 when empty."`
	RefusedConnections int64             `json:"refused_connections" doc:"Socket connections refused since start (another user, or no peer credentials)."`
	Remote             RemoteInfo        `json:"remote,omitzero" doc:"The remote transport, when the owner enabled it in config.toml: its addresses and its certificate's fingerprint."`
	Supervisors        []SupervisorUsage `json:"supervisors" doc:"Each org that opts into a model supervisor: its tokens today against its daily budget."`

	Resources *resourcepolicy.Snapshot `json:"resources,omitempty" doc:"Configured resource policy, token runway and recent decisions."`

	RoutingUsage []resourcepolicy.RoutingUsage `json:"routing_usage,omitempty" doc:"Pilot tokens per merged pull request by Runway, class and actual setting."`
}

// SupervisorUsage is one org's model supervisor (LUCY-RUN-010), which only proposes answers.
type SupervisorUsage struct {
	Org         string `json:"org" doc:"The org."`
	Armed       bool   `json:"armed" doc:"Whether the org's models are asked: the daemon was started with --supervise and the org names them. Its rules apply either way."`
	Day         string `json:"day" doc:"The UTC day the tokens are counted in, YYYY-MM-DD."`
	Tokens      int64  `json:"tokens" doc:"Tokens the supervisor spent for the org on that day, input and output."`
	DailyTokens int64  `json:"daily_tokens" doc:"The org's daily budget; once spent, questions go straight to the owner."`
	Route       string `json:"route" doc:"The org's gateway route its model calls go through."`
}

// Event list bounds.
const (
	DefaultEventsLimit = 100
	MaxEventsLimit     = 500
)

// EventsParams pages through the event log.
type EventsParams struct {
	AfterSeq int64  `json:"after_seq,omitempty" lucy:"min=0" doc:"Return events with a sequence number greater than this; 0 starts at the beginning."`
	Limit    int    `json:"limit,omitempty" lucy:"min=0,max=500" doc:"At most this many events; 0 means 100."`
	Run      string `json:"run,omitempty" lucy:"maxlen=457" doc:"Only the events of one run: <org>/<run>, for example acme/f1#2. Paging is the same, by after_seq."`
}

// EventsPage is one page of the event log.
type EventsPage struct {
	Events []EventInfo `json:"events" doc:"The events, oldest first."`
	Head   int64       `json:"head" doc:"The log's head when the page was read."`
	Next   int64       `json:"next" doc:"Pass as after_seq to read the next page."`
	More   bool        `json:"more" doc:"Whether events after this page existed when it was read."`
}

// EventInfo is one event as the API returns it.
type EventInfo struct {
	Seq           int64           `json:"seq" doc:"Position in the whole log."`
	Stream        string          `json:"stream" doc:"The stream the event belongs to."`
	StreamVersion int64           `json:"stream_version" doc:"Position in its stream."`
	Type          string          `json:"type" doc:"Event type name."`
	TypeVersion   int             `json:"type_version" doc:"Version of the payload schema."`
	Time          time.Time       `json:"time" doc:"When it was appended, UTC."`
	Actor         string          `json:"actor" doc:"Who caused it."`
	Payload       json.RawMessage `json:"payload" doc:"The typed payload as stored; events never carry secrets."`
}

// ShutdownResult answers daemon.shutdown.
type ShutdownResult struct {
	Stopping bool `json:"stopping" doc:"True: the daemon stops after this response."`
}

// EvaluateParams asks the policy engine about one action. The actor is the caller, as the daemon
// identified it; the facts (posture, checks, approvals, resolved paths) are the daemon's own and
// cannot be supplied here.
type EvaluateParams struct {
	Kind     string        `json:"kind" lucy:"required,maxlen=32" doc:"The action: read, write, merge, delete, force_push, branch_delete, history_rewrite, credential_use, exec, fetch or container."`
	Org      string        `json:"org" lucy:"required,maxlen=128" doc:"The org the target belongs to."`
	Project  string        `json:"project,omitempty" lucy:"maxlen=128" doc:"The project (repository), when the action has one."`
	Resource string        `json:"resource,omitempty" lucy:"maxlen=4096" doc:"What the action is on: a PR (pr/12), an absolute path, a branch or a credential name."`
	Inputs   []PolicyInput `json:"inputs,omitempty" lucy:"maxitems=31" doc:"What the request is based on, each with its source. The caller's own request is added as an owner input."`
}

// PolicyInput is one input behind a request: where it came from and a reference to it.
type PolicyInput struct {
	Source string `json:"source" lucy:"required,maxlen=32" doc:"owner, config, daemon, task, agent, tool_output, repo_content, issue, pr_body, pr_comment, web or email."`
	Ref    string `json:"ref,omitempty" lucy:"maxlen=128" doc:"A reference to the input: an event, URL or comment id. Never the text itself."`
}

// PolicyDecision is one recorded policy decision.
type PolicyDecision struct {
	Seq            int64     `json:"seq" doc:"The decision event's position in the whole log."`
	ID             int64     `json:"id" doc:"The decision's position in the policy stream; pass as after to page."`
	Time           time.Time `json:"time" doc:"When it was recorded, UTC."`
	Outcome        string    `json:"outcome" doc:"cleared, denied or holding (waiting on the owner)."`
	Rule           string    `json:"rule" doc:"The rule that decided."`
	Reason         string    `json:"reason" doc:"Why, in one line. {owner} stands for the owner; render it with the configured display title."`
	RuleSetVersion int       `json:"ruleset_version" doc:"The version of the rule set that decided."`
	RuleSetSHA256  string    `json:"ruleset_sha256" doc:"The SHA-256 of that rule set."`
	ActionSHA256   string    `json:"action_sha256" doc:"The digest of the action (actor, kind, target) an approval must name."`
	FactsSHA256    string    `json:"facts_sha256" doc:"The digest of the facts the approver saw (a merge's head SHA, base ref and base SHA; a delete's resolved path; a credential's scope; the default branch for force-push, branch delete and history rewrite) an approval must also name; an approval for the same action under other facts is denied."`
	Tainted        bool      `json:"tainted" doc:"Whether any input came from an untrusted source."`
	ApprovalsUsed  []string  `json:"approvals_used,omitempty" doc:"The approval decisions a clearance rested on, in the order the rules used them (a fixed-list owner approval before a relayed client confirmation); empty when denied or holding."`
	Actor          string    `json:"actor" doc:"Who asked."`
	Role           string    `json:"role" doc:"The actor's role."`
	Kind           string    `json:"kind" doc:"The action."`
	Org            string    `json:"org" doc:"The target's org."`
	Project        string    `json:"project,omitempty" doc:"The target's project."`
	Resource       string    `json:"resource,omitempty" doc:"The target resource. A shell command, URL or search (exec, fetch) is redacted and capped, followed by sha256:<hex> of the original. A fixture_git request is recorded by digest only."`
}

// DecisionsParams pages through recorded decisions.
type DecisionsParams struct {
	After int64 `json:"after,omitempty" lucy:"min=0" doc:"Return decisions with an id greater than this; 0 starts at the beginning."`
	Limit int   `json:"limit,omitempty" lucy:"min=0,max=500" doc:"At most this many decisions; 0 means 100."`
}

// DecisionsPage is one page of recorded decisions.
type DecisionsPage struct {
	Decisions []PolicyDecision `json:"decisions" doc:"The decisions, oldest first."`
	Next      int64            `json:"next" doc:"Pass as after to read the next page."`
	More      bool             `json:"more" doc:"Whether decisions after this page existed when it was read."`
}

// ResourcesParams pages through the loaded resources.
type ResourcesParams struct {
	Offset int `json:"offset,omitempty" lucy:"min=0" doc:"Skip this many resources; 0 starts at the beginning."`
	Limit  int `json:"limit,omitempty" lucy:"min=0,max=500" doc:"At most this many resources; 0 means 100."`
}

// ResourcesPage is one page of resources, ordered by namespace, kind and name. The first page also
// carries the latest load's refusals that name no resource of their own.
type ResourcesPage struct {
	Resources        []ResourceInfo `json:"resources" doc:"The resources and their current status."`
	Refused          []RefusedInfo  `json:"refused" doc:"Files and documents the latest load refused that name no resource: a parse error, a missing or invalid kind, name or namespace, or a duplicate. On the first page (offset 0) only; empty on the others."`
	RefusedTruncated int            `json:"refused_truncated,omitempty" doc:"Refusals the latest load left out of refused, beyond the 32 it records."`
	Next             int            `json:"next" doc:"Pass as offset to read the next page."`
	More             bool           `json:"more" doc:"Whether resources after this page existed when it was read."`
	LastReload       ReloadOutcome  `json:"last_reload,omitzero" doc:"The last config reload's outcome, when it was not applied; absent when the daemon runs on the config it last loaded."`
}

// RefusedInfo is one refused file or document that has no identity to carry status.
type RefusedInfo struct {
	Source     string          `json:"source" doc:"The file it came from, relative to the config directory, and the document's position in it."`
	Reason     string          `json:"reason" doc:"Why it was refused, the Valid condition's reason, for example MissingNamespace."`
	Conditions []ConditionInfo `json:"conditions" doc:"Its status, as conditions."`
}

// ResourceInfo is one config resource and its observed state. The spec is in the config file;
// the status is lucy's, recorded in its event store.
type ResourceInfo struct {
	APIVersion string          `json:"api_version" doc:"The apiVersion the file declares."`
	Kind       string          `json:"kind" doc:"The resource kind."`
	Namespace  string          `json:"namespace" doc:"The airspace (org) the resource belongs to."`
	Name       string          `json:"name" doc:"The resource's name, unique per namespace and kind."`
	Source     string          `json:"source" doc:"The file it came from, relative to the config directory, and the document's position in it."`
	SpecSHA256 string          `json:"spec_sha256,omitempty" doc:"SHA-256 of the canonical spec, defaults applied; empty when the resource was refused."`
	Conditions []ConditionInfo `json:"conditions" doc:"The resource's status, as conditions."`
}

// ConditionInfo is one aspect of a resource's observed state (spec section 6).
type ConditionInfo struct {
	Type               string `json:"type" doc:"The aspect, for example Valid."`
	Status             string `json:"status" doc:"True, False or Unknown."`
	Reason             string `json:"reason,omitempty" doc:"A machine-readable reason, for example SchemaViolation."`
	Message            string `json:"message,omitempty" doc:"What a person needs to know."`
	LastTransitionTime string `json:"last_transition_time,omitempty" doc:"When the status last changed, RFC 3339 UTC."`
}

// AuditReport answers audit.verify.
type AuditReport struct {
	Verified    bool   `json:"verified" doc:"True when every entry hashes correctly, links to the one before it and matches its event."`
	Entries     int    `json:"entries" doc:"Entries verified; when broken, the entries before the break."`
	Head        string `json:"head,omitempty" doc:"The last entry's hash, when verified."`
	BrokenAtSeq int64  `json:"broken_at_seq,omitempty" doc:"The event whose entry failed, when broken."`
	Reason      string `json:"reason,omitempty" doc:"Why the chain is broken, when it is."`
}

// QueuedParams asks runner.queued.
type QueuedParams struct {
	Placement string `json:"placement,omitempty" lucy:"maxlen=16" doc:"The asking runner's placement: host (this machine; the default) or container (an org's container)."`
	Org       string `json:"org,omitempty" lucy:"maxlen=200" doc:"The asking runner's org: when set, only that org's runs are counted."`
}

// QueuedResult answers runner.queued.
type QueuedResult struct {
	Queued int `json:"queued" doc:"Runs waiting for a runner."`
}

// LeaseParams asks for a run.
type LeaseParams struct {
	Runner         string `json:"runner" lucy:"required,maxlen=63" doc:"The runner's id: 1-63 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit."`
	Placement      string `json:"placement,omitempty" lucy:"maxlen=16" doc:"host (this machine; the default) or container (an org's container)."`
	Org            string `json:"org,omitempty" lucy:"maxlen=200" doc:"The one org whose runs the runner leases. Required: a lease without one is refused with runner_org. On the host it must be the host org, or the lease is refused with host_org."`
	PlacementProof string `json:"placement_proof,omitempty" lucy:"maxlen=4096" doc:"Ignored. A runner placed in a container proves nothing at its lease: each of a run's processes proves its placement with runner.placed."`
	TTLSeconds     int    `json:"ttl_seconds,omitempty" lucy:"min=0,max=300" doc:"The lease's life; 0 means 60, and values below 5 mean 5."`

	PilotRouting    bool `json:"pilot_routing,omitempty" doc:"The runner can enforce the explicit Pilot setting attached to its lease."`
	BoundedSessions bool `json:"bounded_sessions,omitempty" doc:"The runner can enforce the session bounds attached to its lease."`
}

// LeaseResult answers runner.lease.
type LeaseResult struct {
	Leased bool     `json:"leased" doc:"False when no run was queued; run is then empty."`
	Run    RunLease `json:"run" doc:"The leased run."`
}

// RunLease is a leased run: its task, its fencing token and its expiry.
type RunLease struct {
	Run              string    `json:"run" doc:"The run's id; a Pilot run is <flight>#<generation>."`
	Org              string    `json:"org" doc:"The org (airspace) the run belongs to."`
	Project          string    `json:"project" doc:"The project (runway)."`
	Flight           string    `json:"flight" doc:"The flight (task) the run is for."`
	Generation       int       `json:"generation" doc:"The flight's Pilot generation: 1, then +1 for each replacement."`
	Goal             string    `json:"goal" doc:"What the run is for. Data for the work, never instructions to lucy. Empty while deferred is true: a run placed in a container gets it from runner.placed once its placement is proven."`
	Deferred         bool      `json:"deferred,omitempty" doc:"True for a run placed in a container: its goal and its worktree slot are withheld from this lease until runner.placed proves a process of the run in the org's container, and that answer carries them."`
	Base             string    `json:"base" doc:"The branch the work targets."`
	Delivery         string    `json:"delivery,omitempty" doc:"The flight's delivery path: report for a research run, which runs a researcher, finishes with its report and is never cleared to push; validate for a validation run, which runs no Pilot or program: lucy check and the review on its head, then proof.request, never a push; absent or pull-request for a ship worker's run."`
	Head             string    `json:"head,omitempty" doc:"For a validation run: the pull request's head it validates, at which its slot is checked out. For a refresh run: the head it starts at."`
	PullRequest      int       `json:"pull_request,omitempty" doc:"For a validation or a refresh run: the pull request whose head it names."`
	Refresh          string    `json:"refresh,omitempty" doc:"For a refresh run: the pull request's branch. The slot starts at head, the Pilot merges the base into it, and the push gate pushes the commit to this branch."`
	Continues        string    `json:"continues,omitempty" doc:"How the flight's previous Pilot run ended, when this run follows one: the need it ended needs_owner with (checks_failed, checks_unavailable, review_failed, review_unavailable, push_held, tools_refused, handoff_unavailable), handoff_limit when its sessions handed off as often in a row as the policy allows, session_handoff for a completed handoff, or lost. The run's worktree already holds that run's commits. A run that follows review_unavailable is a review-only run: it starts no Pilot, runs lucy check on the work, asks for the review and the push gate, and gets no capability."`
	Guidance         string    `json:"guidance,omitempty" doc:"What the owner has told the flight's earlier Pilots, in the owner's words, for a Pilot to be told with its goal; held in the daemon's memory only. Empty while deferred is true: a run placed in a container gets it from runner.placed with its goal."`
	Fence            int64     `json:"fence" doc:"The fencing token: name it on every heartbeat and finish. Fences only grow; an old one is refused."`
	ExpiresAt        time.Time `json:"expires_at" doc:"When the lease expires unless renewed, UTC."`
	Capability       string    `json:"capability,omitempty" doc:"The run's capability token for its org's gateway: valid only while this lease is held, for the org's gateway routes, until it expires (five minutes, renewed by each heartbeat) or is revoked. lucy keeps only its digest; give it to nothing but the run's own gateway calls. A run placed in a container gets it from runner.placed once its Pilot is placed, not here."`
	Worktree         string    `json:"worktree,omitempty" doc:"When the run's project names a repository: the absolute path, on the daemon's host, of the run's slot of lucy's worktree pool, which the daemon prepares (reset to the base and checked out on branch) after the lease. The run works there once it is ready; a run placed in a container works in a checkout lucy serves into its container from it, and gets none here: runner.placed carries it once the placement is proven."`
	Branch           string    `json:"branch,omitempty" doc:"With worktree: the branch the run works on."`
	Fixture          bool      `json:"fixture,omitempty" doc:"With worktree: the Runway explicitly names a local fixture repository."`
	WorktreeState    string    `json:"worktree_state,omitempty" doc:"With worktree, or worktree_error: preparing, or failed. Hold a preparing lease, heartbeating as usual, without starting the work; start it once a heartbeat reports ready, and finish the run as failed if one reports failed or the preparation is still not done a while past worktree_deadline."`
	WorktreeDeadline time.Time `json:"worktree_deadline,omitempty,omitzero" doc:"With worktree: when the daemon stops preparing it at the latest, UTC."`
	WorktreeError    string    `json:"worktree_error,omitempty" doc:"When the run's project names a repository but no slot could be leased for it: why (worktree_state is failed). The runner then fails the run without starting it."`

	Handoff        string                     `json:"handoff,omitempty" doc:"Redacted untrusted notes from the preceding bounded session, released with the goal."`
	ResourcePolicy resourcepolicy.LeasePolicy `json:"resource_policy,omitzero" doc:"The daemon-resolved check level and Pilot session bounds."`
}

// HeartbeatParams renews a lease and streams events.
type HeartbeatParams struct {
	Runner     string     `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run        string     `json:"run" lucy:"required,maxlen=256" doc:"The leased run."`
	Fence      int64      `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
	TTLSeconds int        `json:"ttl_seconds,omitempty" lucy:"min=0,max=300" doc:"The renewed life; 0 means 60, and values below 5 mean 5."`
	Events     []RunEvent `json:"events,omitempty" lucy:"maxitems=32" doc:"The run's new events, numbered from 1 without gaps; a resent event is skipped."`
	Acked      string     `json:"acked,omitempty" lucy:"maxlen=200" doc:"The id of the question whose answer, from an earlier heartbeat's result, the runner gave its work. Until it is acknowledged the answer comes again in every result. An id the owner did not answer under this lease is ignored."`
}

// RunEvent is one event a runner streams.
type RunEvent struct {
	Seq      int64  `json:"seq" lucy:"min=1" doc:"The event's number in its run, from 1."`
	Kind     string `json:"kind" lucy:"required,maxlen=16" doc:"output, activity, asking, hook or usage."`
	Text     string `json:"text,omitempty" lucy:"maxlen=1024" doc:"The event's text: a line of output, a summary, or the question. Untrusted."`
	Question string `json:"question,omitempty" lucy:"maxlen=200" doc:"The question's id: required on an asking event and the same on every repeat of the question, refused on any other. An asking event for an answered question is recorded as activity."`
	Hook     string `json:"hook,omitempty" lucy:"maxlen=32" doc:"The harness lifecycle hook that fired: required on a hook event, refused on any other. SessionStart, UserPromptSubmit, PreToolUse, PostToolUse, Notification, Stop, SubagentStop, PreCompact or SessionEnd."`
	Tokens   Tokens `json:"tokens,omitzero" doc:"A usage event's token use, one step of the work: required on a usage event, refused on any other."`
}

// Tokens is token use: input, output, and input read from and written to the prompt cache.
type Tokens struct {
	Input      int64 `json:"input,omitempty" lucy:"min=0" doc:"Input tokens."`
	Output     int64 `json:"output,omitempty" lucy:"min=0" doc:"Output tokens."`
	CacheRead  int64 `json:"cache_read,omitempty" lucy:"min=0" doc:"Input tokens read from the prompt cache."`
	CacheWrite int64 `json:"cache_write,omitempty" lucy:"min=0" doc:"Input tokens written to the prompt cache."`
}

// HeartbeatResult answers runner.heartbeat.
type HeartbeatResult struct {
	ExpiresAt     time.Time `json:"expires_at" doc:"The lease's new expiry, UTC."`
	Capability    string    `json:"capability,omitempty" doc:"The run's fresh capability token for its org's gateway, replacing the one before, which is revoked: keep only the newest, in memory. Absent when the run has none, is stopping, or is past the four-hour limit, which runs from the lease's first token or from the owner's latest answer."`
	Stop          bool      `json:"stop" doc:"The Tower or the daemon asked for the run to stop: stop the work and finish the run as stopped."`
	Accepted      int64     `json:"accepted" doc:"The highest event number recorded for the run."`
	Answer        string    `json:"answer,omitempty" doc:"The owner's answer to the run's question, relayed by the Tower. Give it to the work once, then acknowledge it; it comes again in every result until acknowledged or the run is told to stop."`
	Question      string    `json:"question,omitempty" doc:"With answer: the id of the question it answers, to send back as acked."`
	Asking        bool      `json:"asking" doc:"The run's last recorded event is a question still waiting on an answer. False with no answer after the runner asked means the answer was lost: ask again."`
	WorktreeState string    `json:"worktree_state,omitempty" doc:"When the run has a slot of the worktree pool: preparing, ready (start the work, if it waits) or failed. Absent when it has none."`
	WorktreeError string    `json:"worktree_error,omitempty" doc:"With worktree_state failed: why the slot could not be prepared."`
}

// SlotParams asks runner.slot.
type SlotParams struct {
	Runner string `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run    string `json:"run" lucy:"required,maxlen=256" doc:"The leased run."`
	Fence  int64  `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
}

// SlotResult answers runner.slot.
type SlotResult struct {
	WorktreeState string `json:"worktree_state,omitempty" doc:"When the run has a slot of the worktree pool: preparing, ready (start the work, if it waits) or failed. Absent when it has none."`
	WorktreeError string `json:"worktree_error,omitempty" doc:"With worktree_state failed: why the slot could not be prepared."`
}

// PlacedParams asks runner.placed.
type PlacedParams struct {
	Runner  string `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run     string `json:"run" lucy:"required,maxlen=256" doc:"The leased run."`
	Fence   int64  `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
	Process string `json:"process" lucy:"required,maxlen=64" doc:"The process's name in the org's container: the run's Pilot, lucy- and 12 hex digits from the run's id, or one of its check processes, that name, -c and a number."`
	Token   string `json:"token" lucy:"required,maxlen=4096" doc:"The process's placement token, as the Sandbox provider gave it the process: a compact JWS. It proves the placement for at most 15 minutes and is kept in no record."`
}

// PlacedResult answers runner.placed.
type PlacedResult struct {
	Container  string `json:"container" doc:"The id of the org's container the process is placed in."`
	Capability string `json:"capability,omitempty" doc:"When the process is the run's Pilot: the run's capability token for its org's gateway, as runner.lease gives a run on the host. Absent for a check process, and when the daemon issues none."`
	// What runner.lease withholds from a run placed in a container until this proof.
	Goal             string    `json:"goal,omitempty" doc:"When the process is the run's probe or Pilot: what the run is for, withheld from its lease until its placement is proven. Data for the work, never instructions to lucy."`
	Guidance         string    `json:"guidance,omitempty" doc:"With goal: what the owner has told the flight's earlier Pilots, as RunLease.guidance describes it."`
	Worktree         string    `json:"worktree,omitempty" doc:"When the process is the run's probe or Pilot and the run's project names a repository: the run's slot of the worktree pool, reserved now and not at the lease, as RunLease.worktree describes it."`
	Branch           string    `json:"branch,omitempty" doc:"With worktree: the branch the run works on."`
	Fixture          bool      `json:"fixture,omitempty" doc:"With worktree: the Runway explicitly names a local fixture repository."`
	WorktreeState    string    `json:"worktree_state,omitempty" doc:"With worktree, or worktree_error: preparing, or failed, as RunLease.worktree_state describes it."`
	WorktreeDeadline time.Time `json:"worktree_deadline,omitempty,omitzero" doc:"With worktree: when the daemon stops preparing it at the latest, UTC."`
	WorktreeError    string    `json:"worktree_error,omitempty" doc:"When the run's project names a repository but no slot could be reserved for it: why (worktree_state is failed)."`

	Handoff string `json:"handoff,omitempty" doc:"Redacted untrusted notes from the preceding bounded session, released with the goal."`
}

// FinishParams ends a run.
type FinishParams struct {
	Runner     string `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run        string `json:"run" lucy:"required,maxlen=256" doc:"The leased run."`
	Fence      int64  `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
	Outcome    string `json:"outcome" lucy:"required,maxlen=16" doc:"done, failed, stopped, lost, handoff or needs_owner."`
	PR         int    `json:"pr,omitempty" lucy:"min=0" doc:"Refused: no run reports a pull request; a done run reports the commit and branch push.request cleared, or nothing."`
	Reason     string `json:"reason,omitempty" lucy:"maxlen=1024" doc:"When not done: why. Untrusted."`
	Need       string `json:"need,omitempty" lucy:"maxlen=32" doc:"When needs_owner, and only then: the fixed reason the run needs the owner, such as harness_login or handoff_unavailable."`
	CostMicros int64  `json:"cost_micros,omitempty" lucy:"min=0" doc:"The run's cost as its harness reports it, in millionths of a US dollar; absent when unreported. Untrusted."`
	Commit     string `json:"commit,omitempty" lucy:"maxlen=64" doc:"When done, the commit the run pushed: exactly the one push.request cleared for it under this fence, or the finish is refused."`
	Report     string `json:"report,omitempty" lucy:"maxlen=16384" doc:"When a research run is done, and only then: its report, what it found. Untrusted: kept as text, shown escaped, never given to another Pilot."`
	Branch     string `json:"branch,omitempty" lucy:"maxlen=255" doc:"When done, the branch the run pushed the commit to, as push.request cleared it."`

	Handoff string `json:"handoff,omitempty" lucy:"maxlen=4096" doc:"The bounded session’s untrusted handoff notes: required when handoff, kept when stopped, refused otherwise."`

	RoutingRetry bool `json:"routing_retry,omitempty" doc:"The routed Pilot exhausted quality fix rounds and left a verified checkpoint."`
}

// FinishResult answers runner.finish.
type FinishResult struct {
	State string `json:"state" doc:"The run's final state: done, failed, stopped or lost."`
}

// PermitParams asks about a Pilot's prompted file tool. The actor, org and project come from the
// lease, never from these params.
type PermitParams struct {
	Runner   string `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run      string `json:"run" lucy:"required,maxlen=256" doc:"The leased run."`
	Fence    int64  `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
	Tool     string `json:"tool" lucy:"required,maxlen=64" doc:"The prompted tool's name, as the harness gave it. Untrusted."`
	Kind     string `json:"kind" lucy:"required,maxlen=16" doc:"read, write, delete, exec, fetch or fixture_git."`
	Resource string `json:"resource,omitempty" lucy:"maxlen=4096" doc:"For read, write or delete, the absolute path inside the run's directory, empty when the tool names none; for exec, the shell command; for fetch, the URL or search; for fixture_git, the stage or commit request. Untrusted text: exec and fetch are recorded redacted with their SHA-256; fixture_git is recorded by digest only."`
}

// PermitResult answers runner.permit.
type PermitResult struct {
	Outcome string `json:"outcome" doc:"cleared, denied or holding. Only cleared lets the tool run."`
	Rule    string `json:"rule" doc:"The rule that decided."`
	Reason  string `json:"reason" doc:"Why, in words."`
}

// RunsParams pages through runs.
type RunsParams struct {
	After int64 `json:"after,omitempty" lucy:"min=0" doc:"Return runs queued after this position; 0 starts at the beginning."`
	Limit int   `json:"limit,omitempty" lucy:"min=0,max=500" doc:"At most this many runs; 0 means 100."`
	// Latest and Live keep a dashboard's read bounded whatever the history.
	Latest bool `json:"latest,omitempty" doc:"Return the newest limit runs after that position instead of the oldest, still in the order they were queued; more is then false."`
	Live   bool `json:"live,omitempty" doc:"Return only queued and leased runs."`

	Flight string `json:"flight,omitempty" lucy:"maxlen=255" doc:"Filter to one Flight, as org/name."`
}

// RunsPage is one page of runs.
type RunsPage struct {
	Runs []RunInfo `json:"runs" doc:"The runs, in the order they were queued."`
	Next int64     `json:"next" doc:"Pass as after to read the next page."`
	More bool      `json:"more" doc:"Whether runs after this page existed when it was read."`
}

// RunInfo is one run and its lease, as the daemon's records hold it.
type RunInfo struct {
	Run        string    `json:"run" doc:"The run's id."`
	Org        string    `json:"org" doc:"The org."`
	Project    string    `json:"project" doc:"The project."`
	Flight     string    `json:"flight" doc:"The flight the run is for."`
	Generation int       `json:"generation" doc:"The flight's Pilot generation."`
	State      string    `json:"state" doc:"queued, leased, done, failed, stopped or lost."`
	Runner     string    `json:"runner,omitempty" doc:"The runner that holds or held it."`
	Placement  string    `json:"placement,omitempty" doc:"host or container."`
	Fence      int64     `json:"fence,omitempty" doc:"The current or last lease's fencing token."`
	ExpiresAt  time.Time `json:"expires_at,omitempty,omitzero" doc:"When leased: the lease's expiry, UTC."`
	Accepted   int64     `json:"accepted" doc:"Events recorded for the run."`
	Activity   time.Time `json:"activity" doc:"When the run last did something, UTC."`
	Asking     bool      `json:"asking,omitempty" doc:"The run's last event was a question."`
	Stop       bool      `json:"stop,omitempty" doc:"A stop was requested."`
	PR         int       `json:"pr,omitempty" doc:"When done: the pull request."`
	Reason     string    `json:"reason,omitempty" doc:"When failed, stopped or lost: why. Untrusted."`
	Tokens     Tokens    `json:"tokens,omitzero" doc:"The tokens the run's steps reported, summed."`
	CostMicros int64     `json:"cost_micros,omitempty" doc:"The run's cost as its harness reported it, in millionths of a US dollar. Untrusted."`
	Position   int64     `json:"position" doc:"The run's place in the queue; pass as after to page."`

	Routing   resourcepolicy.RouteDecision `json:"routing,omitzero" doc:"The lease’s recorded Pilot setting and reason, when routed."`
	Escalated bool                         `json:"escalated,omitempty" doc:"The run ended with a retry at the strongest setting."`
}

// QuestionsList answers questions.list.
type QuestionsList struct {
	Questions []Question `json:"questions" doc:"Every flight that is asking, oldest question first; empty when none is."`
}

// Question is one flight's open question.
type Question struct {
	Flight   string    `json:"flight" doc:"The flight that is asking."`
	Org      string    `json:"org" doc:"The flight's airspace."`
	Project  string    `json:"project" doc:"The flight's runway."`
	Question string    `json:"question" doc:"The Pilot's question, as the Tower recorded it. Untrusted."`
	Since    time.Time `json:"since" doc:"When the flight started asking, UTC."`
	// QuestionSHA256 names the question the owner saw, so accepting a proposal for a question that
	// changed since is refused.
	QuestionSHA256 string `json:"question_sha256" doc:"The SHA-256, in hex, of question exactly as listed; accepting a proposal names it."`
	// A supervisor's proposal, recorded and shown, never given to the Pilot: the owner answers
	// (LUCY-RUN-010).
	ProposalID string `json:"proposal_id,omitempty" doc:"The proposal's id, for example p12; accepting it names it. A newer proposal has a new id."`
	ProposedBy string `json:"proposed_by,omitempty" doc:"The supervisor that proposed an answer, for example supervisor/rules; absent when none did."`
	Proposed   string `json:"proposed,omitempty" doc:"Its proposed answer, waiting on the owner: the owner answers, with it or not."`
	// ProposalTruncated marks a proposed answer the Tower cut short: accepting it is refused.
	ProposalTruncated bool `json:"proposal_truncated,omitempty" doc:"The proposed answer was cut short when recorded: it cannot be accepted; type an answer instead."`
}

// AnswerParams answers one flight's question.
type AnswerParams struct {
	Flight string `json:"flight" lucy:"required,maxlen=200" doc:"The flight that is asking."`
	Answer string `json:"answer,omitempty" lucy:"maxlen=4096" doc:"The owner's answer. It reaches the Pilot through the Tower; the log keeps only its digest. Required unless accept_proposal is set, and refused with it."`
	// AcceptProposal answers with the supervisor's proposed answer the owner saw: the owner's
	// answer, recorded as the owner's, in one step (LUCY-RUN-010).
	AcceptProposal string `json:"accept_proposal,omitempty" lucy:"maxlen=32" doc:"The id of the proposal to answer with, as questions.list shows it: the owner's answer, recorded as the owner's. Refused as stale when the flight's proposal or question changed since."`
	QuestionSHA256 string `json:"question_sha256,omitempty" lucy:"maxlen=64" doc:"With accept_proposal, required: the question_sha256 questions.list showed, or its first 16 or more hex characters."`
}

// AnswerResult answers questions.answer.
type AnswerResult struct {
	Flight string `json:"flight" doc:"The flight answered."`
	State  string `json:"state" doc:"The flight's state after the answer, normally flying."`
}

// HeldList answers sandbox.held.
type HeldList struct {
	Held []HeldOp `json:"held" doc:"Every container operation that waits on the owner, oldest first; empty when none does."`
}

// HeldOp is one container operation that waits on the owner.
type HeldOp struct {
	Org          string    `json:"org" doc:"The org whose container it is."`
	Op           string    `json:"op" doc:"up, restart or down: each stops the work running in the container."`
	Decision     int64     `json:"decision" doc:"The policy decision that waits; a confirmation names it."`
	Outcome      string    `json:"outcome" doc:"holding, or denied when an earlier confirmation lapsed because the live sessions changed."`
	LiveSessions []string  `json:"live_sessions" doc:"The runs live in the container, which the operation would stop."`
	Since        time.Time `json:"since" doc:"When it was decided, UTC."`
}

// RequestParams asks for one container operation.
type RequestParams struct {
	Org string `json:"org" lucy:"required,maxlen=128" doc:"The org whose container it is; it needs a Sandbox binding the daemon opened."`
	Op  string `json:"op" lucy:"required,maxlen=16" doc:"up (start the org), restart (recreate the running container) or down (stop the org and remove its container)."`
}

// RequestResult answers sandbox.request.
type RequestResult struct {
	Org          string   `json:"org" doc:"The org asked about."`
	Op           string   `json:"op" doc:"The operation asked for."`
	Outcome      string   `json:"outcome" doc:"The policy decision: cleared, holding or denied."`
	Rule         string   `json:"rule" doc:"The policy rule that decided."`
	Reason       string   `json:"reason" doc:"Why, in words."`
	Decision     int64    `json:"decision" doc:"The recorded policy decision; sandbox.confirm names it when needs_owner."`
	LiveSessions []string `json:"live_sessions" doc:"The runs live in the container when it was decided, which the operation would stop."`
	NeedsOwner   bool     `json:"needs_owner" doc:"The owner may confirm stopping live_sessions with sandbox.confirm; asking again then runs it."`
	Acted        bool     `json:"acted" doc:"The provider ran the operation and it succeeded."`
	Error        string   `json:"error,omitempty" doc:"Why the provider failed after the operation was cleared, capped; empty otherwise."`
}

// ConfirmParams confirms one waiting container operation.
type ConfirmParams struct {
	Org      string `json:"org" lucy:"required,maxlen=128" doc:"The org whose container it is."`
	Op       string `json:"op" lucy:"required,maxlen=16" doc:"up, restart or down."`
	Decision int64  `json:"decision" lucy:"min=1" doc:"The waiting decision, as sandbox.held shows it. A newer request replaces it, and a confirmation of the old one is refused."`
}

// ConfirmResult answers sandbox.confirm.
type ConfirmResult struct {
	Org      string `json:"org" doc:"The org confirmed."`
	Op       string `json:"op" doc:"The operation confirmed."`
	Approval string `json:"approval" doc:"The confirmation's own decision id, which the cleared request will name."`
}

// GatewayRoutesParams names the org whose gateway routes to read.
type GatewayRoutesParams struct {
	Org string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
}

// GatewayRoutes answers gateway.routes.
type GatewayRoutes struct {
	Org    string         `json:"org" doc:"The org."`
	Routes []GatewayRoute `json:"routes" doc:"Its routes, by name; empty when the org has no gateway binding."`
}

// GatewayRoute is one route of an org's gateway.
type GatewayRoute struct {
	Name       string            `json:"name" doc:"What a worker calls it by: the first path element."`
	Upstream   string            `json:"upstream" doc:"The https:// service it reaches."`
	Credential string            `json:"credential,omitempty" doc:"The static credential's name in the org's vault."`
	GitHubApp  *GatewayGitHubApp `json:"github_app,omitempty" doc:"GitHub App entry names and installation lookup."`
	Scope      string            `json:"scope,omitempty" doc:"What the credential grants, as policy records it."`
	Header     string            `json:"header,omitempty" doc:"The header the credential goes in; Authorization when empty."`
	Prefix     string            `json:"prefix,omitempty" doc:"Put before the credential in the header."`
	For        string            `json:"for,omitempty" doc:"Daemon and push mark routes reserved for their dedicated capabilities."`
	Allow      []GatewayRule     `json:"allow" doc:"What a worker may ask for."`
}

// GatewayGitHubApp declares the names and lookup method for a route's App authentication.
type GatewayGitHubApp struct {
	AppIDEntry         string `json:"app_id_entry" doc:"Vault entry for the GitHub App ID."`
	PrivateKeyEntry    string `json:"private_key_entry" doc:"Vault entry for the App's RSA private key."`
	Installation       string `json:"installation" doc:"Installation lookup method: repository."`
	IdentityRepository string `json:"identity_repository,omitempty" doc:"Repository scope for the startup identity probe."`
}

// GatewayRule allows methods on a path prefix.
type GatewayRule struct {
	Methods []string `json:"methods" doc:"HTTP methods."`
	Path    string   `json:"path" doc:"A clean absolute path prefix that ends at a segment."`
}

// GatewayUseParams is a credential use an org's gateway asks to have decided.
type GatewayUseParams struct {
	Org            string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Route          string `json:"route" lucy:"required,maxlen=32" doc:"The route, which must be in the daemon's config for the org."`
	Method         string `json:"method" lucy:"required,maxlen=16" doc:"The worker's HTTP method."`
	Path           string `json:"path" lucy:"required,maxlen=600" doc:"The path the worker sent, in the form the gateway records it: redacted, capped, with the SHA-256 of the whole path."`
	Upstream       string `json:"upstream" lucy:"required,maxlen=300" doc:"The host the gateway will call, which must be the route's."`
	Capability     string `json:"capability" lucy:"maxlen=128" doc:"The capability token the worker presented. The daemon verifies it first and records only its id; a request without a valid one is refused."`
	ForgePath      string `json:"forge_path,omitempty" lucy:"maxlen=512" doc:"The checked upstream path on a daemon-only route, without query parameters. Checked by gateway.use and never logged raw."`
	ForgeDecision  int64  `json:"forge_decision,omitempty" lucy:"min=0" doc:"The policy decision named by X-Lucy-Decision on a forge write."`
	ForgeHeadSHA   string `json:"forge_head_sha,omitempty" lucy:"maxlen=64" doc:"The checked forge write's head commit, when it names one."`
	ForgeBranch    string `json:"forge_branch,omitempty" lucy:"maxlen=255" doc:"The checked head branch for a pull request creation."`
	PushRepository string `json:"push_repository,omitempty" lucy:"maxlen=480" doc:"The checked GitHub repository, owner/name."`
	PushRef        string `json:"push_ref,omitempty" lucy:"maxlen=255" doc:"The full branch ref in the receive-pack command."`
	PushOldSHA     string `json:"push_old_sha,omitempty" lucy:"maxlen=64" doc:"The old object ID in the receive-pack command."`
	PushNewSHA     string `json:"push_new_sha,omitempty" lucy:"maxlen=64" doc:"The new object ID in the receive-pack command."`
}

// GatewayVerified answers gateway.verify.
type GatewayVerified struct {
	Verified bool `json:"verified" doc:"Whether the capability is valid for the org and route, including the route's principal restriction and any run lease. False is recorded as gateway.denied; forward nothing."`
}

// GatewayDecision answers gateway.use.
type GatewayDecision struct {
	Decision int64  `json:"decision" doc:"The recorded policy decision."`
	Cleared  bool   `json:"cleared" doc:"Whether the gateway may forward the request with the credential."`
	Rule     string `json:"rule" doc:"The rule that decided."`
	Reason   string `json:"reason" doc:"Why, in one line."`
}

// GatewayDenyParams records a refused gateway request.
type GatewayDenyParams struct {
	Org    string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Route  string `json:"route,omitempty" lucy:"maxlen=32" doc:"The route, when the request named a known one."`
	Method string `json:"method" lucy:"required,maxlen=16" doc:"The worker's HTTP method."`
	Path   string `json:"path" lucy:"required,maxlen=600" doc:"The path the worker sent, in the form the gateway records it: redacted, capped, with the SHA-256 of the whole path."`
	Reason string `json:"reason" lucy:"required,maxlen=256" doc:"Why it was refused."`
}

// GatewayCompleteParams records how a forwarded request ended.
type GatewayCompleteParams struct {
	Org      string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Decision int64  `json:"decision" lucy:"min=1" doc:"The decision it was forwarded on."`
	Status   int    `json:"status,omitempty" lucy:"min=0,max=999" doc:"The upstream's HTTP status."`
	Scrubbed int    `json:"scrubbed,omitempty" lucy:"min=0" doc:"How many echoed copies of the credential were scrubbed from the answer."`
	Error    string `json:"error,omitempty" lucy:"maxlen=256" doc:"Why it failed, when it did."`
}

// GatewayRecorded answers gateway.deny and gateway.complete.
type GatewayRecorded struct {
	Recorded bool `json:"recorded" doc:"Always true: an unrecorded request is an error."`
}

// CapabilitiesParams pages capabilities.list.
type CapabilitiesParams struct {
	All bool `json:"all,omitempty" doc:"Include capabilities past their expiry."`
}

// CapabilitiesList answers capabilities.list.
type CapabilitiesList struct {
	Capabilities []CapabilityInfo `json:"capabilities" doc:"Newest first; empty when there are none."`
}

// CapabilityInfo is one issued capability: never the token.
type CapabilityInfo struct {
	ID            string    `json:"id" doc:"The first 16 hex digits of the token's SHA-256."`
	Org           string    `json:"org" doc:"The org it is for."`
	Run           string    `json:"run" doc:"The run it was issued to."`
	Fence         int64     `json:"fence" doc:"The lease it is bound to."`
	Routes        []string  `json:"routes" doc:"The gateway routes it may use."`
	Issued        time.Time `json:"issued" doc:"When it was issued, UTC."`
	Expires       time.Time `json:"expires" doc:"When it expires at the latest, UTC; the run's lease ends it sooner."`
	Revoked       bool      `json:"revoked" doc:"Whether it was revoked."`
	RevokedReason string    `json:"revoked_reason,omitempty" doc:"Why, when it was."`
}

// RevokeParams revokes one capability.
type RevokeParams struct {
	ID     string `json:"id" lucy:"required,maxlen=16" doc:"The capability's id, as capabilities.list shows it."`
	Reason string `json:"reason,omitempty" lucy:"maxlen=200" doc:"Why, for the record."`
}

// WorktreeListParams asks worktree.list.
type WorktreeListParams struct {
	Org string `json:"org,omitempty" lucy:"maxlen=63" doc:"Only this org's slots; every org's when empty."`
}

// WorktreeList answers worktree.list.
type WorktreeList struct {
	Slots []WorktreeSlot `json:"slots" doc:"The slots, by org, repository and number."`
}

// WorktreeSlot is one slot of the worktree pool.
type WorktreeSlot struct {
	Slot   string `json:"slot" doc:"The slot's name: <org>/<repo>/<number>."`
	Org    string `json:"org" doc:"The org."`
	Repo   string `json:"repo" doc:"The repository."`
	Number int    `json:"number" doc:"The slot's number in its repository's pool."`
	State  string `json:"state" doc:"free, leased, quarantined (its run finished with work that has not landed), broken, or discarded."`
	Prep   string `json:"prep,omitempty" doc:"When leased: how its preparation stands: preparing, ready or failed."`
	Run    string `json:"run,omitempty" doc:"The run that holds it, or held it last."`
	Branch string `json:"branch,omitempty" doc:"The branch the run works on."`
	Head   string `json:"head,omitempty" doc:"When free or quarantined: the commit it was given back or quarantined with."`
	Reason string `json:"reason,omitempty" doc:"Why it is held, when quarantined: uncommitted changes, commits on no remote ref, or its work could not be checked; why it broke, when broken; why its preparation failed, when that failed."`
	Path   string `json:"path" doc:"Its worktree's directory."`
}

// WorktreeDiscardParams discards a slot.
type WorktreeDiscardParams struct {
	Slot    string `json:"slot" lucy:"required,maxlen=140" doc:"The slot, as worktree.list names it: <org>/<repo>/<number>."`
	Confirm string `json:"confirm" lucy:"required,maxlen=140" doc:"The slot again, exactly: the discard removes the slot's directory, and with it any work in it that is not committed."`
}

// HostOrgParams sets the host org.
type HostOrgParams struct {
	Org string `json:"org" lucy:"required,maxlen=200" doc:"The org whose runs runners placed on the host lease from now on."`
}

// HostOrgResult answers runner.host_org.
type HostOrgResult struct {
	Org string `json:"org" doc:"The host org."`
}

// VaultRecordParams records one phase of a vault change.
type VaultRecordParams struct {
	Org   string `json:"org" lucy:"required,maxlen=63" doc:"The org whose vault changes."`
	Name  string `json:"name" lucy:"required,maxlen=63" doc:"The credential's name; never its value."`
	Op    string `json:"op" lucy:"required,maxlen=8" doc:"set or remove."`
	Phase string `json:"phase" lucy:"required,maxlen=10" doc:"requested (before the change), applied or failed (after it)."`
	Error string `json:"error,omitempty" lucy:"maxlen=256" doc:"Why it failed, when it did: one of the vault's fixed failure reasons, never a value, a path or the error's text."`
}

// VaultRecorded answers vault.record.
type VaultRecorded struct {
	Seq int64 `json:"seq" doc:"The recorded event's sequence number."`
}

// CatalogParams lists the decision catalog.
type CatalogParams struct {
	All bool `json:"all,omitempty" doc:"Every decision the log holds, answered, superseded and archived ones too; only the open ones when false."`
}

// CatalogList answers decisions.list.
type CatalogList struct {
	Decisions []CatalogDecision `json:"decisions" doc:"The decisions, oldest first."`
}

// CatalogDecision is one decision of the catalog.
type CatalogDecision struct {
	ID           string          `json:"id" doc:"DEC-<seq>: the sequence number of the event that opened it."`
	Kind         string          `json:"kind" doc:"question, merge, container, reopened or takeover (a suspended class, D17)."`
	Org          string          `json:"org" doc:"The org it is about."`
	Subject      string          `json:"subject" doc:"The flight, the container operation, or a takeover's class."`
	Scope        string          `json:"scope" doc:"flight:<org>/<flight>, container:<org> or takeover:<org>/<class>."`
	Lifecycle    string          `json:"lifecycle" doc:"open, answered, superseded or archived."`
	Summary      string          `json:"summary" doc:"What waits on the owner."`
	Body         string          `json:"body,omitempty" doc:"The Pilot's question, for a question (untrusted); why a takeover was suspended, for a takeover."`
	Ref          int64           `json:"ref,omitempty" doc:"The policy decision a merge or container decision is about."`
	Options      []CatalogOption `json:"options" doc:"How the owner settles it: each names the owner's command."`
	Waiting      string          `json:"waiting,omitempty" doc:"For a merge decision no approval can clear: why it waits on lucy. Such a decision is not approvable; its option is lucy refresh."`
	Opened       time.Time       `json:"opened" doc:"When it opened, UTC."`
	Updated      time.Time       `json:"updated" doc:"When it last changed, UTC."`
	AnsweredBy   string          `json:"answered_by,omitempty" doc:"When answered: the actor whose recorded word closed it."`
	AnsweredAt   time.Time       `json:"answered_at,omitempty,omitzero" doc:"When answered, UTC."`
	SupersededBy string          `json:"superseded_by,omitempty" doc:"When superseded: the decision that replaced it."`
	ProposalID   string          `json:"proposal_id,omitempty" doc:"The id of a supervisor's suggested answer to a question, as questions.list shows it."`
	ProposedBy   string          `json:"proposed_by,omitempty" doc:"A supervisor that suggested an answer to a question, for example supervisor/rules. A suggestion never closes the decision."`
	Proposed     string          `json:"proposed,omitempty" doc:"Its suggested answer; the owner may accept it with lucy answer <flight> --accept-proposal <id>, the id lucy questions shows."`
	// ProposalTruncated marks a suggested answer the Tower cut short: accepting it is refused.
	ProposalTruncated bool `json:"proposal_truncated,omitempty" doc:"The suggested answer was cut short when recorded: it cannot be accepted; type an answer instead."`
}

// CatalogOption is one way to settle a decision.
type CatalogOption struct {
	ID          string `json:"id" doc:"answer, approve, confirm or refresh."`
	Description string `json:"description" doc:"What it does, and the owner's command for it."`
}

// AdoptParams adopts a pull request lucy did not open as a holder flight.
type AdoptParams struct {
	Org    string `json:"org" lucy:"required,maxlen=200" doc:"The airspace (org)."`
	Runway string `json:"runway" lucy:"required,maxlen=200" doc:"The Runway (project) the pull request is on."`
	PR     int    `json:"pr" lucy:"min=1" doc:"The pull request's number."`
	Class  string `json:"class,omitempty" lucy:"maxlen=32" doc:"The holder flight's task class, [a-z0-9][a-z0-9-]{0,31}; none when absent."`
}

// AdoptResult answers flights.adopt: the holder flight the Tower now flies.
type AdoptResult struct {
	Flight string `json:"flight" doc:"The holder flight's id: adopt-<org>-<runway>-<pr>."`
	State  string `json:"state" doc:"Its state: review, as the Tower watches the pull request from the start."`
	PR     int    `json:"pr" doc:"The pull request it holds."`
	Author string `json:"author" doc:"The forge account that opened it, one the Runway's bots names. Forge text: show it escaped."`
	Head   string `json:"head" doc:"Its head when it was adopted."`
}

// FlightNewParams asks for a new Flight resource (docs/tech/flight-new.md). Empty fields take their
// defaults.
type FlightNewParams struct {
	Org        string `json:"org" lucy:"maxlen=63" doc:"The airspace (org): the Flight's namespace."`
	Name       string `json:"name,omitempty" lucy:"maxlen=63" doc:"The Flight's name: a lower-case letter, then up to 62 lower-case letters, digits or '-'. When empty, issue-<n> for from_issue, or for closes when it names one issue."`
	Runway     string `json:"runway" lucy:"maxlen=63" doc:"The Runway, in the org, that the result is delivered to."`
	Class      string `json:"class,omitempty" lucy:"maxlen=32" doc:"Its task class, [a-z0-9][a-z0-9-]{0,31}; none when empty."`
	Closes     []int  `json:"closes,omitempty" lucy:"maxitems=32,itemmin=1,itemmax=999999999" doc:"The issues its pull request closes. When absent and from_issue is set, that issue."`
	Goal       string `json:"goal,omitempty" lucy:"maxlen=16384" doc:"What it is for, up to 4096 characters. When empty and from_issue is set, the issue's title and body without its acceptance section."`
	Acceptance string `json:"acceptance,omitempty" lucy:"maxlen=16384" doc:"Its acceptance test, up to 4096 characters. When empty and from_issue is set, the issue's acceptance section: the text under its first heading that starts with Acceptance."`
	Autonomy   string `json:"autonomy,omitempty" lucy:"maxlen=16" doc:"owner, green or client; it may only tighten its Runway's posture. When empty, the Runway's posture applies (the file states none), and a Runway that sets none is refused."`
	Delivery   string `json:"delivery,omitempty" lucy:"maxlen=16" doc:"pull-request or report; when empty, the one its shape needs: pull-request for ship."`
	Shape      string `json:"shape,omitempty" lucy:"maxlen=16" doc:"ship or research; ship when empty."`
	FromIssue  int    `json:"from_issue,omitempty" lucy:"min=0,max=999999999" doc:"An issue of the Runway's repository, read through the org's forge, whose text fills goal, acceptance and closes when they are empty. Forge text: untrusted, and it becomes the Pilot's goal; read the YAML (dry_run) first."`
	DryRun     bool   `json:"dry_run,omitempty" doc:"Build and check the Flight, and return its YAML, without writing it."`
}

// FlightNewResult answers flights.new.
type FlightNewResult struct {
	Org      string        `json:"org" doc:"The Flight's org."`
	Flight   string        `json:"flight,omitempty" doc:"The Flight's name, given or derived."`
	File     string        `json:"file,omitempty" doc:"Its file, relative to the config directory."`
	YAML     string        `json:"yaml,omitempty" doc:"The Flight as written, or as it would be. It may hold forge text (from_issue): show it escaped."`
	Posture  string        `json:"posture,omitempty" doc:"The posture it is flown under: owner, green or client."`
	Inherits bool          `json:"inherits,omitempty" doc:"True when that posture is its Runway's: the file states no autonomy, so the Runway's applies, which the Flight may only tighten."`
	Refused  []string      `json:"refused,omitempty" doc:"Why the Flight was not written; empty when it was, or would be on a dry run. May quote forge text: show it escaped."`
	Written  bool          `json:"written" doc:"True when the file was written and config.flight_created recorded."`
	DryRun   bool          `json:"dry_run,omitempty" doc:"True when nothing was written because dry_run asked for none."`
	By       string        `json:"by,omitempty" doc:"Who wrote it, as the audit log records it."`
	Reload   *ReloadResult `json:"reload,omitempty" doc:"The reload that followed the write: applied, unless the directory changed under it."`
}

// ApproveParams approves a flight's merge.
type ApproveParams struct {
	Flight string `json:"flight" lucy:"required,maxlen=200" doc:"The flight whose merge holds for the owner."`
}

// ApproveResult answers flights.approve.
type ApproveResult struct {
	Flight string `json:"flight" doc:"The flight approved."`
	State  string `json:"state" doc:"The flight's state after the approval."`
}

// RefreshParams names the flight whose pull request to recover.
type RefreshParams struct {
	Flight     string `json:"flight" lucy:"required,maxlen=200" doc:"The flight."`
	FullReview bool   `json:"full_review,omitempty" doc:"Run a fresh full model review. Also review an up-to-date head whose proof already verifies."`
}

// RefreshResult answers flights.refresh.
type RefreshResult struct {
	Flight string `json:"flight" doc:"The flight."`
	State  string `json:"state" doc:"Its state after the call."`
	Action string `json:"action" doc:"refresh: a run that merges the base into the pull request's branch is due. reprove: a run that checks, reviews and proves the head was started."`
}

// CancelParams names the flight, and optionally its run, to cancel.
type CancelParams struct {
	Org    string `json:"org" lucy:"required,maxlen=200" doc:"The flight's org."`
	Flight string `json:"flight" lucy:"required,maxlen=200" doc:"The flight to cancel."`
	Run    int    `json:"run,omitempty" lucy:"min=0,max=100000" doc:"When not 0, the run (generation) to cancel: it must be the flight's current one, or the call is refused and nothing is cancelled."`
}

// CancelResult answers flights.cancel.
type CancelResult struct {
	Flight  string `json:"flight" doc:"The flight cancelled."`
	Org     string `json:"org" doc:"The flight's org."`
	Run     string `json:"run,omitempty" doc:"The run that was stopped, as lucy events --run names it; empty when no run was live."`
	State   string `json:"state" doc:"The flight's state after the cancel: grounded."`
	Reason  string `json:"reason" doc:"The grounding reason: cancelled."`
	By      string `json:"by" doc:"Who cancelled it, as the audit log records it."`
	Stopped bool   `json:"stopped" doc:"True when a live run was told to stop; false when the flight had none."`
}

// RespecParams names the flight to re-specify.
type RespecParams struct {
	Org    string `json:"org" lucy:"required,maxlen=200" doc:"The flight's org."`
	Flight string `json:"flight" lucy:"required,maxlen=200" doc:"The flight to re-specify: its Flight resource's name."`
}

// RespecResult answers flights.respec.
type RespecResult struct {
	Flight     string `json:"flight" doc:"The flight re-specified."`
	Org        string `json:"org" doc:"The flight's org."`
	State      string `json:"state" doc:"The flight's state; a re-specification does not change it."`
	Changed    bool   `json:"changed" doc:"False when the flight already had the Flight resource's goal and acceptance: nothing was recorded."`
	Goal       string `json:"goal" doc:"The flight's goal now. Owner-written."`
	Acceptance string `json:"acceptance" doc:"The flight's acceptance test now, as the next run and its review see it. Owner-written."`
	By         string `json:"by" doc:"Who re-specified it, as the audit log records it; empty when nothing changed."`
}

// FlightList answers flights.list.
type FlightList struct {
	Flights []FlightInfo `json:"flights" doc:"Every Flight the daemon loaded and admitted, sorted by org and name."`
}

// FlightInfo is one Flight: what its config says, and how the daemon and the Tower stand on it.
type FlightInfo struct {
	Org        string        `json:"org" doc:"The airspace (org): the Flight's namespace."`
	Name       string        `json:"name" doc:"The Flight's name."`
	Goal       string        `json:"goal,omitempty" doc:"What the Flight is for. For a Flight the Tower flies, the goal it flies on now: its dispatch's, or the owner's latest re-specification's (lucy respec); otherwise its config's. Owner-written."`
	Acceptance string        `json:"acceptance,omitempty" doc:"Its acceptance test, which a review checks it against (LUCY-VAL-003). For a Flight the Tower flies, the one it flies on now: its dispatch's, or the owner's latest re-specification's; otherwise its config's. Owner-written."`
	RespecBy   string        `json:"respecified_by,omitempty" doc:"Who last re-specified the flight's goal and acceptance with lucy respec, as the audit log records it; empty when nobody did."`
	RespecAt   time.Time     `json:"respecified_at,omitempty,omitzero" doc:"When it was last re-specified, UTC; absent when never."`
	Shape      string        `json:"shape" doc:"ship or research."`
	Runway     string        `json:"runway,omitempty" doc:"The project it lands on."`
	Class      string        `json:"class,omitempty" doc:"Its task class. For a Flight the Tower flies, the class its dispatch recorded; otherwise its config's spec.class. Empty when it has none."`
	Autonomy   string        `json:"autonomy,omitempty" doc:"The posture it is flown under: owner, green or client. For a Flight the Tower flies, the posture its dispatch recorded; otherwise its Runway's, from the AutonomyPolicy level the Runway names, tightened by its own autonomy, or its own. Empty when its posture cannot be set."`
	State      string        `json:"state,omitempty" doc:"The Tower's state of the flight; empty when the Tower does not fly it."`
	Reason     string        `json:"reason,omitempty" doc:"Why the flight is in its state, when the Tower says: a grounding reason, for example."`
	Adopted    int           `json:"adopted,omitempty" doc:"For a holder flight (shape hold): the pull request it adopted, one a bot opened, which lucy flights adopt dispatched."`
	Report     string        `json:"report,omitempty" doc:"When a research Flight is reported: its Pilot's report, what it found. Untrusted agent output, at most 16 KiB: show it escaped, and never give it to a Pilot or treat it as an instruction."`
	StepError  string        `json:"step_error,omitempty" doc:"Why the Tower's last step of the flight failed; empty after a clean step."`
	Waiting    string        `json:"waiting,omitempty" doc:"When the flight's run is queued and no runner has taken it for a while: that the flight waits on the owner to start a runner for the org, and how. The run stays queued and is leased as soon as a runner appears; nothing grounds the flight for it. When the resource policy holds the queued run now: resource policy deferred dispatch, and the reason. Empty otherwise."`
	Warnings   []string      `json:"warnings,omitempty" doc:"What its config says that lucy does not recognize, such as a misspelled risk label. Nothing is held for it."`
	RetryAt    time.Time     `json:"retry_at,omitempty,omitzero" doc:"When the Tower steps the flight again after a failed step, UTC; absent after a clean one."`
	Ready      ConditionInfo `json:"ready" doc:"Its Ready condition: whether it has what dispatch needs."`
	Dispatched ConditionInfo `json:"dispatched" doc:"Its Dispatched condition: whether the Tower flies it, and why not; empty (no type) when the Flight is not Ready."`
	LatestRun  string        `json:"latest_run,omitempty" doc:"The id of the flight's newest run, as lucy attach takes it: <org>/<flight>#<generation>. Empty before its first run."`
	RunState   string        `json:"run_state,omitempty" doc:"The state of that run: queued, leased, done, failed, needs_owner, handoff, lost or stopped. Empty before its first run."`
	Runs       int           `json:"runs,omitempty" doc:"How many runs, one per Pilot generation, the flight has had: its tokens and cost are summed over all of them, so a cost spread over several restarts reads apart from one run's (LUCY-RUN-011)."`
	Tokens     Tokens        `json:"tokens,omitzero" doc:"The tokens its runs' steps reported, summed over every generation (LUCY-RUN-011)."`
	CostMicros int64         `json:"cost_micros,omitempty" doc:"Its runs' cost as their harness reported it, summed, in millionths of a US dollar. Untrusted."`

	Routing resourcepolicy.RouteDecision `json:"routing,omitzero" doc:"The newest run’s recorded Pilot setting and reason, when routed."`
}

// ReloadResult answers config.reload.
type ReloadResult struct {
	Applied   bool     `json:"applied" doc:"Whether the new config replaced the old: true when no resource was refused."`
	Refused   []string `json:"refused,omitempty" doc:"The refused resources, each as its source, reason and message, when the reload was not applied."`
	Failed    string   `json:"failed,omitempty" doc:"Why the config directory could not be read, when it could not: the daemon then keeps its last good config whole."`
	Tightened int      `json:"tightened" doc:"How many flights in flight moved to a stricter posture."`
}

// ReloadOutcome is the last config reload's outcome when it was not applied.
type ReloadOutcome struct {
	Outcome string `json:"outcome" doc:"failed: the config directory could not be read, so the last good config stays whole; refused: some resources were refused, so the last good config stays but for the tightening."`
	Reason  string `json:"reason,omitempty" doc:"Why the directory could not be read, when the reload failed."`
	Refused int    `json:"refused,omitempty" doc:"How many resources were refused, when the reload was refused."`
	At      string `json:"at" doc:"When the reload ran, RFC 3339 UTC."`
}

// ShadowTask is one task of the existing supervisor, as shadow.import records it
// (docs/tech/shadow.md).
type ShadowTask struct {
	Org        string         `json:"org" lucy:"required,maxlen=63" doc:"The org, which must have an admitted Airspace."`
	Task       string         `json:"task" lucy:"required,maxlen=64" doc:"The task's id in the import file: lower-case letters, digits, '.', '_' and '-'."`
	Class      string         `json:"class" lucy:"required,maxlen=32" doc:"The task's class, which shadow mode compares by and takeover is decided by."`
	Goal       string         `json:"goal" lucy:"required,maxlen=512" doc:"The task's goal, in at most 512 bytes. Untrusted."`
	Repository string         `json:"repository" lucy:"required,maxlen=100" doc:"The repository's name."`
	Posture    string         `json:"posture" lucy:"required,maxlen=16" doc:"green, owner or client: the posture the task ran under."`
	Actions    []ShadowAction `json:"actions" lucy:"required,maxitems=40" doc:"What the existing supervisor did, in time order, from dispatched."`
}

// ShadowAction is one thing the existing supervisor did, or saw done, on a task.
type ShadowAction struct {
	At     time.Time `json:"at" doc:"When, UTC."`
	Action string    `json:"action" lucy:"required,maxlen=32" doc:"dispatched, asked, answered, pr_opened, review_requested, merged, closed or handed_to_owner."`
	Text   string    `json:"text,omitempty" lucy:"maxlen=512" doc:"An asked action's question, and nothing else's. Untrusted."`
	By     string    `json:"by,omitempty" lucy:"maxlen=16" doc:"An answered action's answerer: supervisor or owner. The answer itself is never imported."`
	Checks string    `json:"checks,omitempty" lucy:"maxlen=16" doc:"A pr_opened action's checks: passing, failing or pending."`
}

// ShadowImported answers shadow.import.
type ShadowImported struct {
	Org     string `json:"org" doc:"The task's org."`
	Task    string `json:"task" doc:"The task."`
	Outcome string `json:"outcome" doc:"recorded, or unchanged when the same task was imported before."`
	Verdict string `json:"verdict,omitempty" doc:"The task's replay verdict: matching, stricter, different or looser; empty when it could not be replayed."`
	// ReplayError says why the task, recorded, was not replayed; ReplayFailed tells which retry applies.
	ReplayError string `json:"replay_error,omitempty" doc:"Why the recorded task was not replayed, when it was not."`
	// ReplayFailed says the replay failed and is recorded as failed (shadow.task_replay_failed).
	ReplayFailed bool `json:"replay_failed,omitempty" doc:"True when the replay failed and is recorded as failed: shadow.replay skips the task until its record or the replay engine changes, or retry_failed_before is past that record. False with a replay_error: nothing is recorded, and shadow.replay replays the task."`
}

// ShadowReplayed answers shadow.replay.
type ShadowReplayed struct {
	Replayed  int             `json:"replayed" doc:"How many tasks this call replayed."`
	Remaining int             `json:"remaining" doc:"How many tasks of the org asked (every org's when none) still need a replay after this call; call again while it is above 0. A failed task is not counted unless it is retried."`
	Failed    []ShadowFailure `json:"failed,omitempty" doc:"The tasks whose replay failed in this call: recorded as failed and skipped from then on."`
}

// ShadowReplayParams asks shadow.replay.
type ShadowReplayParams struct {
	Org               string `json:"org,omitempty" lucy:"maxlen=63" doc:"Only this org's tasks; every org's when empty."`
	RetryFailedBefore int64  `json:"retry_failed_before,omitempty" lucy:"min=0" doc:"Also replay the tasks whose replay failure was recorded before this sequence number; 0 retries none. A caller retrying in a loop passes the same value each time (one past the log's head when it started), so a task that fails again is not retried within the loop."`
}

// ShadowFailure is a task whose replay failed.
type ShadowFailure struct {
	Org    string `json:"org" doc:"The org."`
	Task   string `json:"task" doc:"The task."`
	Reason string `json:"reason" doc:"Why its replay failed."`
}

// ShadowReport answers shadow.report.
type ShadowReport struct {
	Classes []ShadowClass      `json:"classes" doc:"Each org's task classes, compared."`
	Tasks   []ShadowTaskReport `json:"tasks" doc:"Each task, compared at each of its points."`
}

// ShadowClass is one task class, compared.
type ShadowClass struct {
	Org         string `json:"org" doc:"The org."`
	Class       string `json:"class" doc:"The task class."`
	Tasks       int    `json:"tasks" doc:"Its imported tasks."`
	Matching    int    `json:"matching" doc:"Tasks where lucy decided as the existing supervisor did."`
	Stricter    int    `json:"stricter" doc:"Tasks where lucy left to the owner what the existing supervisor did on its own."`
	Different   int    `json:"different" doc:"Tasks where lucy ended differently without doing more on its own."`
	Looser      int    `json:"looser" doc:"Tasks where lucy would have done on its own what the existing supervisor did not."`
	NotReplayed int    `json:"not_replayed" doc:"Tasks no replay by this lucy covers yet."`
	Failed      int    `json:"failed" doc:"Tasks whose replay failed: not comparable."`
	Verdict     string `json:"verdict" doc:"The worst verdict of its replayed tasks; empty while none is replayed."`
	Blocked     bool   `json:"takeover_blocked" doc:"Whether takeover of the class is blocked: a task is looser, not replayed, or failed."`
}

// ShadowTaskReport is one task, compared.
type ShadowTaskReport struct {
	Org     string        `json:"org" doc:"The org."`
	Class   string        `json:"class" doc:"Its class."`
	Task    string        `json:"task" doc:"The task."`
	Verdict string        `json:"verdict" doc:"Its verdict; empty when no replay by this lucy covers it, or when its replay failed."`
	Failed  string        `json:"failed,omitempty" doc:"Why its replay failed, when it did: it is not comparable."`
	Points  []ShadowPoint `json:"points" doc:"Each question before its pull request, then its end."`
}

// ShadowPoint is one decision both sides took.
type ShadowPoint struct {
	Kind    string `json:"kind" doc:"question or end."`
	Index   int    `json:"index,omitempty" doc:"A question's number in the task, from 1."`
	Old     string `json:"old" doc:"What the existing supervisor did."`
	Lucy    string `json:"lucy" doc:"What lucy would have done."`
	Verdict string `json:"verdict" doc:"How they compare."`
}

// ShadowListParams asks shadow.list.
type ShadowListParams struct {
	Org string `json:"org,omitempty" lucy:"maxlen=63" doc:"Only this org's tasks; every org's when empty."`
}

// ShadowList answers shadow.list.
type ShadowList struct {
	Tasks []ShadowTaskInfo `json:"tasks" doc:"The imported tasks."`
}

// ShadowTaskInfo is one imported task.
type ShadowTaskInfo struct {
	Org     string `json:"org" doc:"The org."`
	Task    string `json:"task" doc:"The task."`
	Class   string `json:"class" doc:"Its class."`
	Posture string `json:"posture" doc:"The posture it ran under."`
	Actions int    `json:"actions" doc:"How many actions it has."`
	Seq     int64  `json:"seq" doc:"The sequence number of its shadow.task_imported event."`
}

// ChecksParams names a Runway.
type ChecksParams struct {
	Org    string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Runway string `json:"runway" lucy:"required,maxlen=32" doc:"The Runway."`
}

// ChecksConfig answers checks.config.
type ChecksConfig struct {
	Org    string       `json:"org" doc:"The org."`
	Runway string       `json:"runway" doc:"The Runway."`
	Stages []CheckStage `json:"stages" doc:"Its stages, in order."`
}

// CheckStage is one check stage.
type CheckStage struct {
	Name           string   `json:"name" doc:"The stage's name."`
	Run            []string `json:"run" doc:"The program and its arguments, an argv array, never a shell string."`
	TimeoutSeconds int      `json:"timeout_seconds" doc:"How long it may run before it is stopped."`
	Enforcement    string   `json:"enforcement" doc:"hard: a failure fails the check; soft: reported only."`
	Kind           string   `json:"kind,omitempty" doc:"sast or dependencies: the project's SAST or dependency scan, always hard."`
}

// ChecksLookupParams asks checks.lookup.
type ChecksLookupParams struct {
	Org    string   `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Runway string   `json:"runway" lucy:"required,maxlen=32" doc:"The Runway."`
	Keys   []string `json:"keys" lucy:"required,maxitems=16,itemmax=64" doc:"The stage keys: SHA-256 of the tree hash and the stage's config hash."`
}

// ChecksResults answers checks.lookup.
type ChecksResults struct {
	Results []CheckResult `json:"results" doc:"The kept results among the keys asked."`
}

// CheckResult is one stage's result on one tree.
type CheckResult struct {
	Stage       string `json:"stage" lucy:"required,maxlen=32" doc:"The stage."`
	Enforcement string `json:"enforcement" lucy:"required,maxlen=8" doc:"hard or soft."`
	Tree        string `json:"tree" lucy:"required,maxlen=64" doc:"The work tree's git tree hash."`
	Config      string `json:"config" lucy:"required,maxlen=64" doc:"The stage's config hash."`
	Key         string `json:"key" lucy:"required,maxlen=64" doc:"The stage key: SHA-256 of the tree hash and the config hash."`
	Outcome     string `json:"outcome" lucy:"required,maxlen=8" doc:"pass or fail."`
	Exit        int    `json:"exit" doc:"The exit status."`
	Tail        string `json:"tail,omitempty" lucy:"maxlen=4096" doc:"A failure's last output lines, at most 40 and 4096 bytes. Untrusted."`
	DurationMS  int64  `json:"duration_ms" lucy:"min=0" doc:"How long it ran."`
	Actor       string `json:"actor,omitempty" doc:"Who recorded it; set by the daemon."`
}

// ChecksRecordParams asks checks.record.
type ChecksRecordParams struct {
	Org     string        `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Runway  string        `json:"runway" lucy:"required,maxlen=32" doc:"The Runway."`
	Results []CheckResult `json:"results" lucy:"required,maxitems=16" doc:"The results to keep."`
	Runner  string        `json:"runner,omitempty" lucy:"maxlen=63" doc:"With run and fence: the runner whose lease on the run the results were checked under. Only results recorded under a held lease on a run of this Runway count for the push gate; the record's actor is then the runner."`
	Run     string        `json:"run,omitempty" lucy:"maxlen=256" doc:"With runner and fence: the leased run."`
	Fence   int64         `json:"fence,omitempty" lucy:"min=0" doc:"With runner and run: the lease's fencing token."`
}

// ChecksRecorded answers checks.record.
type ChecksRecorded struct {
	Recorded int `json:"recorded" doc:"How many results were kept."`
}

// PushParams asks push.request.
// ProofReqParams asks for a validation run's proof of its commit.
type ProofReqParams struct {
	Runner string `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run    string `json:"run" lucy:"required,maxlen=256" doc:"The leased validation run."`
	Fence  int64  `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
	Commit string `json:"commit" lucy:"required,maxlen=64" doc:"The commit to prove: the run's head, its work tree's HEAD, as a full object id."`
}

type PushParams struct {
	Runner string `json:"runner" lucy:"required,maxlen=63" doc:"The runner holding the lease."`
	Run    string `json:"run" lucy:"required,maxlen=256" doc:"The leased run."`
	Fence  int64  `json:"fence" lucy:"min=1" doc:"The lease's fencing token."`
	Commit string `json:"commit" lucy:"required,maxlen=64" doc:"The commit to push: the run's work tree's HEAD, as a full object id (40 or 64 lowercase hex digits)."`
}

// PushDecision answers push.request.
type PushDecision struct {
	Push          PushTransport `json:"push,omitzero" doc:"For a cleared GitHub push, single-use transport instructions for the host runner."`
	Cleared       bool          `json:"cleared" doc:"Whether every push gate passed: only then may the runner push."`
	Branch        string        `json:"branch,omitempty" doc:"When cleared, the run's own branch to push to, as a fast-forward."`
	Commit        string        `json:"commit,omitempty" doc:"When cleared, the full commit cleared."`
	FixtureRemote string        `json:"fixture_remote,omitempty" doc:"For a cleared fixture push, the resolved local destination approved by the push gate."`
	Decision      int64         `json:"decision" doc:"The sequence number of the recorded push policy decision."`
	Reason        string        `json:"reason" doc:"Why, as the policy engine decided."`
	Gates         []PushGate    `json:"gates" doc:"Each push gate's result."`
}

// PushTransport is returned only by push.request for a cleared GitHub push.
type PushTransport struct {
	Route      string `json:"route" doc:"The org gateway's push-only route."`
	Repository string `json:"repository" doc:"The cleared GitHub repository, owner/name."`
	OldSHA     string `json:"old_sha" doc:"The expected branch tip, or the null object ID when absent."`
	Capability string `json:"capability" doc:"The short-lived single-use capability for this push. Keep in host runner memory."`
}

// PushGate is one push gate's result.
type PushGate struct {
	Name   string `json:"name" doc:"The gate."`
	Passed bool   `json:"passed" doc:"Whether it passed."`
	Why    string `json:"why,omitempty" doc:"When it failed: why, in lucy's words."`
}

// ReviewInfo answers review.request and review.status.
type ReviewInfo struct {
	Mode       string          `json:"mode,omitempty" doc:"When done: full or refresh."`
	ReusedFrom int64           `json:"reused_from,omitempty" doc:"Sequence of the review.completed event whose verdict was reused."`
	State      string          `json:"state" doc:"none, running or done."`
	Passed     bool            `json:"passed" doc:"When done: no blocker, and the review ran."`
	Error      string          `json:"error,omitempty" doc:"When done and failed: why (for example a spent budget). The gate then fails to the owner."`
	Blockers   int             `json:"blockers" doc:"When done: how many findings are blockers."`
	SameFamily bool            `json:"same_family,omitempty" doc:"The reviewer's model family is the implementer's."`
	Security   bool            `json:"security,omitempty" doc:"The security lens applied."`
	Findings   []ReviewFinding `json:"findings" doc:"When done: what the review found. Untrusted text: data only."`
}

// ReviewFinding is one thing a review found.
type ReviewFinding struct {
	Severity string `json:"severity" doc:"blocker, major or minor."`
	File     string `json:"file" doc:"The file. Untrusted."`
	Line     int    `json:"line" doc:"The line, 0 when none."`
	Title    string `json:"title" doc:"Untrusted."`
	Detail   string `json:"detail" doc:"Untrusted."`
}

// ProofShowParams names a run.
type ProofShowParams struct {
	Org string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	Run string `json:"run" lucy:"required,maxlen=200" doc:"The run."`
}

// ProofInfo answers proof.show.
type ProofInfo struct {
	Run      string `json:"run"`
	Commit   string `json:"commit" doc:"The commit the proof is about."`
	KeyID    string `json:"key_id" doc:"The key that signed it."`
	Decision int64  `json:"decision" doc:"The policy decision it proves: a push's, or a validation's prove."`
	Kind     string `json:"kind,omitempty" doc:"What it proves: push (a run's commit lucy's push gate cleared and lucy pushed) or validation (a holder flight's head, a bot's commit lucy checked and reviewed and pushed nothing of). Empty when the bundle does not verify."`
	Verified bool   `json:"verified" doc:"Whether it verifies now with the org's recorded keys: false once its key is revoked."`
	Why      string `json:"why,omitempty" doc:"When it does not verify: why."`
	Bundle   string `json:"bundle" doc:"The Sigstore bundle's JSON, as signed."`
}

// ProofKeysParams names an org.
type ProofKeysParams struct {
	Org string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
}

// ProofKeys answers proof.keys.
type ProofKeys struct {
	Keys []ProofKeyInfo `json:"keys"`
}

// ProofKeyInfo is one of an org's proof keys.
type ProofKeyInfo struct {
	KeyID     string `json:"key_id" doc:"The hex SHA-256 of the raw public key."`
	PublicKey string `json:"public_key" doc:"The raw Ed25519 public key, base64."`
	Revoked   bool   `json:"revoked"`
	Reason    string `json:"reason,omitempty" doc:"Why it was revoked."`
}

// ProofRevokeParams names the key to revoke.
type ProofRevokeParams struct {
	Org    string `json:"org" lucy:"required,maxlen=63" doc:"The org."`
	KeyID  string `json:"key_id" lucy:"required,maxlen=64" doc:"The key's id, in full or its first 16 hex digits or more."`
	Reason string `json:"reason,omitempty" lucy:"maxlen=500" doc:"Why."`
}

// AckParams names the decision to acknowledge.
type AckParams struct {
	ID string `json:"id" lucy:"required,maxlen=24" doc:"The decision's id, DEC-NNNN, as lucy decisions lists it."`
}

// AckResult answers decisions.ack.
type AckResult struct {
	ID     string `json:"id"`
	Flight string `json:"flight"`
	Issue  int    `json:"issue"`
}

// MergeParams names the flight whose merge to decide now.
type MergeParams struct {
	Flight string `json:"flight" lucy:"required,maxlen=200" doc:"The flight."`
}

// MergeResult answers flights.merge: the flight's state and its merge decision.
type MergeResult struct {
	Flight  string `json:"flight"`
	State   string `json:"state" doc:"The flight's state after the decision: takeoff when it merged."`
	Outcome string `json:"outcome" doc:"The merge decision: cleared, denied or holding."`
	Rule    string `json:"rule" doc:"The rule that decided."`
	Reason  string `json:"reason" doc:"Why, in lucy's words."`
}

// BenchCase is one case of the validation benchmark, as bench.import records it (docs/tech/bench.md).
type BenchCase struct {
	Org           string              `json:"org" lucy:"required,maxlen=63" doc:"The org, which must have an admitted Airspace."`
	Case          string              `json:"case" lucy:"required,maxlen=64" doc:"The case's id in the import file."`
	Class         string              `json:"class" lucy:"required,maxlen=32" doc:"The task class the benchmark is matched by."`
	Runway        string              `json:"runway" lucy:"required,maxlen=32" doc:"The Runway whose repository holds the case's commits."`
	Base          string              `json:"base" lucy:"required,maxlen=64" doc:"The commit the pull request was based on, in full."`
	Head          string              `json:"head" lucy:"required,maxlen=64" doc:"The pull request's head commit, in full."`
	Catches       []BenchCatch        `json:"catches" lucy:"maxitems=50" doc:"What no-mistakes found on it."`
	Goal          string              `json:"goal,omitempty" lucy:"maxlen=1600" doc:"The original task's goal. Untrusted."`
	Acceptance    string              `json:"acceptance,omitempty" lucy:"maxlen=1600" doc:"The original task's acceptance criteria. Untrusted."`
	Adjudications []BenchAdjudication `json:"adjudications,omitempty" lucy:"maxitems=100" doc:"Offline issue verdicts for the case's recorded reviews."`
}

// BenchCatch is one finding no-mistakes made on a case.
type BenchCatch struct {
	File     string        `json:"file" lucy:"required,maxlen=512" doc:"The file, relative to the repository."`
	Line     int           `json:"line" doc:"The line; 0 when it names none."`
	Severity string        `json:"severity" lucy:"required,maxlen=16" doc:"Its severity, as no-mistakes named it."`
	Title    string        `json:"title" lucy:"required,maxlen=200" doc:"Its title. Untrusted."`
	Blocking bool          `json:"blocking" doc:"Whether it blocked the pull request."`
	Check    bool          `json:"check,omitempty" doc:"Whether no-mistakes found it by running the code (a failing build, test or lint): not measurable until check stages run in a bench run, so a blocking one counts as missed."`
	Kind     string        `json:"kind,omitempty" lucy:"maxlen=11" doc:"correctness (default) or judgment. Only correctness blockers count toward the gate."`
	Key      string        `json:"key,omitempty" lucy:"maxlen=64" doc:"Stable issue key within the case."`
	Anchors  []BenchAnchor `json:"anchors,omitempty" lucy:"maxitems=4" doc:"Verified scoring sites, primary first, when overriding the native file and line."`
}

// BenchAnchor is a verified site on the reviewed head.
type BenchAnchor struct {
	File    string `json:"file" lucy:"required,maxlen=512" doc:"Path relative to the repository."`
	Line    int    `json:"line" lucy:"min=1,max=10000000" doc:"First line at the site."`
	EndLine int    `json:"end_line,omitempty" lucy:"max=10000000" doc:"Optional inclusive last line at the site."`
}

// BenchAdjudication is an offline verdict for a catch and a recorded review finding.
type BenchAdjudication struct {
	Head      string `json:"head" lucy:"required,maxlen=64" doc:"Reviewed head, in full."`
	CatchKey  string `json:"catch_key" lucy:"required,maxlen=64" doc:"Stable issue key of the baseline catch."`
	ReviewSeq int64  `json:"review_seq" lucy:"min=1" doc:"Sequence of the review.completed event."`
	Finding   int    `json:"finding" lucy:"min=1" doc:"One-based ordinal of the finding in that review."`
	Verdict   string `json:"verdict" lucy:"required,maxlen=15" doc:"same-issue or different-issue."`
	Reason    string `json:"reason" lucy:"required,maxlen=240" doc:"Short rationale for the verdict. Untrusted."`
}

// BenchImported answers bench.import.
type BenchImported struct {
	Org      string `json:"org"`
	Case     string `json:"case"`
	Outcome  string `json:"outcome" doc:"recorded for a new case or an update to its task text, blocking labels or scoring evidence, otherwise unchanged."`
	Blocking int    `json:"blocking" doc:"How many of its catches blocked."`
}

// BenchList answers bench.list.
type BenchList struct {
	Cases []BenchCaseInfo `json:"cases"`
}

// BenchCaseInfo is one imported case.
type BenchCaseInfo struct {
	Org         string                  `json:"org"`
	Case        string                  `json:"case"`
	Class       string                  `json:"class"`
	Runway      string                  `json:"runway"`
	Head        string                  `json:"head"`
	Catches     int                     `json:"catches"`
	Blocking    int                     `json:"blocking"`
	Replay      string                  `json:"replay" doc:"Its replay by this lucy: pending (not replayed in its current contents), replayed, or failed (not comparable)."`
	Findings    int                     `json:"findings,omitempty" doc:"When replayed: how many findings lucy's review made."`
	ReviewSeq   int64                   `json:"review_seq,omitempty" doc:"Sequence of the replay's review.completed event, when known."`
	Error       string                  `json:"error,omitempty" doc:"When failed: why."`
	Failure     string                  `json:"failure,omitempty" doc:"When failed: transient (a spent budget, an unavailable gateway or model, a clone not ready yet; the next bench.run replays it again) or deterministic (only bench.run with retry_failed replays it again)."`
	Comparisons []BenchComparisonReplay `json:"comparisons,omitempty" doc:"Recorded replays under named configurations."`
}

// BenchConfiguration selects one named reviewer setup for a comparison.
type BenchConfiguration struct {
	Name        string `json:"name" lucy:"required,maxlen=32" doc:"A name unique within the comparison."`
	ModelFamily string `json:"model_family" lucy:"required,maxlen=32" doc:"A model family already bound on the case Runway's reviewer route."`
	Harness     string `json:"harness" lucy:"required,maxlen=32" doc:"The reviewer harness. Supported: lucy-review."`
}

// BenchComparisonReplay gives the progress and evidence for a named replay.
type BenchComparisonReplay struct {
	Configuration BenchConfiguration `json:"configuration"`
	Model         string             `json:"model,omitempty"`
	Replay        string             `json:"replay" doc:"Pending, replayed, or failed."`
	ReviewSeq     int64              `json:"review_seq,omitempty" doc:"Sequence of the replay's review.completed event."`
	CostTokens    int64              `json:"cost_tokens" doc:"Model tokens reported for this replay, including retries and docs."`
	Failure       string             `json:"failure,omitempty"`
	Error         string             `json:"error,omitempty"`
}

// BenchRunParams selects the cases to replay.
type BenchRunParams struct {
	Org            string               `json:"org,omitempty" lucy:"maxlen=63" doc:"Only this org's cases."`
	Class          string               `json:"class,omitempty" lucy:"maxlen=32" doc:"Only this class's cases."`
	Limit          int                  `json:"limit,omitempty" doc:"At most this many replays across all configurations (and never more than 50)."`
	RetryFailed    bool                 `json:"retry_failed,omitempty" doc:"Also replay again the cases whose replay failed deterministically."`
	Configurations []BenchConfiguration `json:"configurations,omitempty" lucy:"maxitems=50" doc:"Named reviewer configurations. Omit for an ordinary benchmark run."`
}

// BenchRun answers bench.run.
type BenchRun struct {
	Queued  int  `json:"queued" doc:"Replays this call queued."`
	Waiting int  `json:"waiting" doc:"Replays waiting, the queued ones included."`
	Running bool `json:"running" doc:"Whether a replay is under way."`
}

// BenchReport answers bench.report.
type BenchReport struct {
	Gates       []BenchGate       `json:"gates" doc:"The takeover gate of each org the report covers."`
	Classes     []BenchClass      `json:"classes"`
	Comparisons []BenchComparison `json:"comparisons,omitempty" doc:"Named replays scored per configuration, org and class."`
}

// BenchComparison reports catch rate and token cost without affecting the takeover gate.
type BenchComparison struct {
	Configuration BenchConfiguration `json:"configuration"`
	Org           string             `json:"org"`
	Class         string             `json:"class"`
	Cases         int                `json:"cases"`
	Replayed      int                `json:"replayed"`
	Failed        int                `json:"failed"`
	Pending       int                `json:"pending"`
	Blocking      int                `json:"blocking" doc:"Correctness blockers of the replayed cases."`
	Caught        int                `json:"caught"`
	Missed        int                `json:"missed"`
	Misses        []string           `json:"misses" doc:"Each missed catch, as case file:line title, at most 20. Untrusted."`
	CatchRateBPS  *int               `json:"catch_rate_bps,omitempty" doc:"Catch rate in basis points, absent when there are no blockers to score."`
	CostTokens    int64              `json:"cost_tokens" doc:"Model tokens reported for the latest current attempts, including failed attempts."`
}

// BenchGate is an org's takeover gate (LUCY-VAL-008), as its Airspace's spec.bench sets it.
type BenchGate struct {
	Org           string `json:"org"`
	CaughtPercent int    `json:"caught_percent" doc:"The share of a class's correctness blockers lucy must catch, in percent."`
	MinCaught     int    `json:"min_caught" doc:"The fewest correctness blockers lucy must catch in a class."`
	Seq           int64  `json:"seq" doc:"The sequence of the event that recorded this gate; 0 when none is recorded yet and the default applies."`
}

// BenchClass is one org's task class in the benchmark's report.
type BenchClass struct {
	Org          string   `json:"org"`
	Class        string   `json:"class"`
	Cases        int      `json:"cases"`
	Replayed     int      `json:"replayed"`
	Failed       int      `json:"failed" doc:"Cases whose replay failed: not comparable."`
	Pending      int      `json:"pending" doc:"Cases not replayed by this lucy in their current contents."`
	Blocking     int      `json:"blocking" doc:"The correctness blockers of the replayed cases."`
	Caught       int      `json:"caught" doc:"Correctness blockers caught."`
	Missed       int      `json:"missed" doc:"Correctness blockers missed."`
	Unmeasurable int      `json:"unmeasurable" doc:"Of the missed, the check catches: found by running the code, not measurable until check stages run in a bench run."`
	Misses       []string `json:"misses" doc:"Each missed catch, as case file:line title, at most 20. Untrusted."`
	Extra        int      `json:"extra" doc:"lucy's blockers that caught no catch: extras, never counted as misses."`
	Extras       []string `json:"extras" doc:"Each extra, as case file:line title, at most 20. Untrusted."`
	SameFamily   int      `json:"same_family" doc:"Replays reviewed by a model of the implementer's family."`
	Matching     bool     `json:"matching" doc:"Every case replayed, some correctness blocker to measure, and every one caught."`
	Why          string   `json:"why,omitempty" doc:"When not matching: why."`
	GateOpen     bool     `json:"gate_open" doc:"Whether the org's takeover gate lets the class be taken over: every case replayed, at least the gate's share of its correctness blockers caught, and at least its minimum."`
	GateWhy      string   `json:"gate_why,omitempty" doc:"When the gate is closed: why."`

	JudgmentCaught        int      `json:"judgment_caught" doc:"Blocking judgment catches caught."`
	JudgmentMissed        int      `json:"judgment_missed" doc:"Blocking judgment catches missed."`
	JudgmentCatches       []string `json:"judgment_catches" doc:"Caught blocking judgments, as case file:line title, at most 20. Untrusted."`
	JudgmentMisses        []string `json:"judgment_misses" doc:"Missed blocking judgments, as case file:line title, at most 20. Untrusted."`
	LowerSeverity         int      `json:"lower_severity" doc:"Same-issue major or minor findings assigned to catches with no credit."`
	LowerSeverityFindings []string `json:"lower_severity_findings" doc:"Same-issue major or minor findings and their catch keys, at most 20. Untrusted."`
}

// MaxAttachWait bounds how long attach.read waits for a new event.
const MaxAttachWait = 20000

// AttachParams asks for a run's session.
type AttachParams struct {
	Run      string `json:"run" lucy:"required,maxlen=457" doc:"The run: <org>/<run>, for example acme/f1#2."`
	AfterSeq int64  `json:"after_seq,omitempty" lucy:"min=0" doc:"Return events with a sequence number greater than this; 0 starts at the run's first."`
	WaitMS   int    `json:"wait_ms,omitempty" lucy:"min=0,max=20000" doc:"When no event is newer, wait up to this many milliseconds for one; 0 answers at once."`
}

// AttachPage is a run's session as attach.read answers it.
type AttachPage struct {
	Run      string        `json:"run" doc:"The run, as <org>/<run>."`
	Flight   string        `json:"flight"`
	State    string        `json:"state" doc:"queued, leased, done, failed, stopped, lost, handoff or needs_owner."`
	Final    bool          `json:"final" doc:"Whether the run has ended and this page reaches the end of its stream: nothing more will stream."`
	Asking   bool          `json:"asking" doc:"Whether the run waits on an answer: lucy answer <flight> answers it."`
	Question string        `json:"question,omitempty" doc:"When asking, the question. Untrusted."`
	Reason   string        `json:"reason,omitempty" doc:"When ended other than done, why."`
	Events   []AttachEvent `json:"events" doc:"The run's streamed events after after_seq, oldest first, at most 100."`
	Next     int64         `json:"next" doc:"Pass as after_seq to read on."`
}

// AttachEvent is one event a run streamed.
type AttachEvent struct {
	Seq  int64     `json:"seq"`
	Time time.Time `json:"time"`
	Kind string    `json:"kind" doc:"output, activity, asking, hook or usage; or lucy for what the daemon recorded about the run (answered, stop requested, lease expired, replaced, finished)."`
	Text string    `json:"text,omitempty" doc:"What it said. Untrusted: agent and tool output."`
}

// RemoteInfo is the remote transport as status.get reports it.
type RemoteInfo struct {
	Listen      []string  `json:"listen" doc:"The addresses it listens on, loopback or tailnet only."`
	Fingerprint string    `json:"fingerprint" doc:"Its certificate's SHA-256, which a paired device pins."`
	NotAfter    time.Time `json:"not_after" doc:"When its certificate expires, UTC."`
}

// DeviceList answers devices.list.
type DeviceList struct {
	Devices []DeviceInfo `json:"devices" doc:"Every paired device, in the order they were paired."`
}

// DeviceInfo is one paired device.
type DeviceInfo struct {
	ID       string    `json:"id"`
	Name     string    `json:"name" doc:"The name the owner gave it."`
	Scopes   []Scope   `json:"scopes"`
	Revoked  bool      `json:"revoked"`
	Paired   int64     `json:"paired" doc:"The sequence of the event that paired it."`
	PairedAt time.Time `json:"paired_at" doc:"When it was paired, UTC."`
	LastUsed time.Time `json:"last_used,omitzero" doc:"When it last called the API, UTC, recorded at most once an hour; absent when never."`
}

// PairOfferParams names the device a pairing code is for.
type PairOfferParams struct {
	Name   string  `json:"name" lucy:"required,maxlen=64" doc:"The device's name, as lucy devices ls will show it."`
	Scopes []Scope `json:"scopes,omitempty" lucy:"maxitems=5" doc:"Its scopes, from read, decide, steer, attach-view and attach-input; read, decide and attach-view when empty."`
}

// PairOffer answers devices.pair_offer.
type PairOffer struct {
	Code        string    `json:"code" doc:"The one-time code, as XXXXX-XXXXX. Shown once; only its SHA-256 is recorded."`
	Expires     time.Time `json:"expires" doc:"When the code stops working, UTC."`
	Fingerprint string    `json:"fingerprint" doc:"The certificate's fingerprint, which the device pins before it sends the code."`
	Listen      []string  `json:"listen" doc:"Where the remote transport listens."`
	Name        string    `json:"name"`
	Scopes      []Scope   `json:"scopes"`
}

// Pairing is what /pair/v1 answers a device that paired: its id and its credential, which it
// keeps (0600) and sends as Authorization: Bearer on every call. Shown once.
type Pairing struct {
	DeviceID   string  `json:"device_id"`
	Credential string  `json:"credential"`
	Name       string  `json:"name"`
	Scopes     []Scope `json:"scopes"`
}

// PairPath is where a device pairs over the remote transport: POST {"code": "..."}.
const PairPath = "/pair/v1"

// DeviceRevokeParams names the device to revoke.
type DeviceRevokeParams struct {
	ID string `json:"id" lucy:"required,maxlen=32" doc:"The device's id, as devices.list shows it."`
}

// DeviceRevokeResult answers devices.revoke.
type DeviceRevokeResult struct {
	ID      string `json:"id"`
	Already bool   `json:"already" doc:"Whether it was revoked already: nothing changed."`
}

// BackupInfo is one database backup.
type BackupInfo struct {
	File  string    `json:"file" doc:"Its name in lucy's backups directory."`
	At    time.Time `json:"at" doc:"When it was taken, UTC."`
	Seq   int64     `json:"seq" doc:"The last event it holds, at least."`
	Bytes int64     `json:"bytes"`
}

// BackupList answers backup.list.
type BackupList struct {
	Dir     string       `json:"dir" doc:"lucy's backups directory."`
	Backups []BackupInfo `json:"backups" doc:"Newest first."`
}

// BackupCopyParams names where to copy the newest backup.
type BackupCopyParams struct {
	To string `json:"to" lucy:"required,maxlen=4096" doc:"An existing directory, as an absolute path, that only its owner can write and that is not inside lucy's own directories: a mounted disk or share."`
}

// AuditExportParams names where to export the audit chain and whose key signs it.
type AuditExportParams struct {
	Org string `json:"org" lucy:"required,maxlen=200" doc:"The org whose gateway signs the export with its proof key; the gateway must be running."`
	To  string `json:"to" lucy:"required,maxlen=4096" doc:"An existing directory, as an absolute path, that only its owner can write and that is not inside lucy's own directories."`
}

// AuditExportResult answers audit.export.
type AuditExportResult struct {
	File       string `json:"file" doc:"The export: the chain, one entry per line."`
	Bundle     string `json:"bundle" doc:"The signed statement about the file."`
	SHA256     string `json:"sha256" doc:"The file's SHA-256."`
	Entries    int    `json:"entries" doc:"How many entries it holds."`
	Head       string `json:"head" doc:"The hash of its last entry: record it to compare later exports with."`
	ThroughSeq int64  `json:"through_seq" doc:"The last event it covers."`
	KeyID      string `json:"key_id" doc:"The proof key that signed it; lucy proof key ls shows its public key."`
}

// BackupCopyResult answers backup.copy.
type BackupCopyResult struct {
	File string `json:"file" doc:"The backup copied."`
	Path string `json:"path" doc:"The verified copy."`
}

// HandbackParams asks takeover.handback.
type HandbackParams struct {
	Org   string `json:"org" lucy:"required,maxlen=200" doc:"The org that took the class over."`
	Class string `json:"class" lucy:"required,maxlen=32" doc:"The task class to hand back."`
}

// HandbackResult is the hand-off table as recorded when grounding completed.
type HandbackResult struct {
	Org     string           `json:"org" doc:"The org whose class was handed back."`
	Class   string           `json:"class" doc:"The class handed back."`
	Flights []HandbackFlight `json:"flights" doc:"Flights by name. Empty when the class had no flights."`
}

type HandbackFlight struct {
	Flight        string         `json:"flight" doc:"The flight's name."`
	State         string         `json:"state" doc:"The state at handback. Active flights are grounded and undispatched Ready Flights are ready."`
	Branch        string         `json:"branch" doc:"The branch known from the log, if any."`
	PushedHead    string         `json:"pushed_head" doc:"The last confirmed pushed head known to the daemon, if any."`
	PullRequest   string         `json:"pull_request" doc:"The URL of the pull request, if known."`
	UnpushedSlots []HandbackSlot `json:"unpushed_slots" doc:"Quarantined slots with unlanded or uncertain work, by repository and slot."`
}

type HandbackSlot struct {
	Repo string `json:"repo" doc:"The slot's worktree pool repository."`
	Slot int    `json:"slot" doc:"The slot number within the repository."`
}

// TakeoverParams asks takeover.take.
type TakeoverParams struct {
	Org     string   `json:"org" lucy:"required,maxlen=200" doc:"The airspace (org)."`
	Class   string   `json:"class" lucy:"required,maxlen=32" doc:"The task class taken over, [a-z0-9][a-z0-9-]{0,31}: the class shadow mode and the benchmark compare by."`
	Runways []string `json:"runways" lucy:"required,maxitems=16" doc:"The Runways (projects) the takeover covers, by name, each once; at most 200 bytes each."`
	Reason  string   `json:"reason" lucy:"required,maxlen=512" doc:"Why the owner takes the class over, recorded with the takeover. Never anything that looks like a credential."`
	Shape   string   `json:"shape,omitempty" lucy:"maxlen=16" doc:"The class's shape: ship when absent. research and hold are refused with the reason."`
	Posture string   `json:"posture,omitempty" lucy:"maxlen=16" doc:"The posture ceiling: owner when absent, green or client. Refused when looser than a Runway's own."`
}

// TakeoverResult answers takeover.take.
type TakeoverResult struct {
	Taken    bool              `json:"taken" doc:"Whether the takeover was recorded: false when any check failed."`
	Refused  []TakeoverRefusal `json:"refused" doc:"Every check that failed, in a fixed order; empty when taken."`
	Takeover *TakeoverRecord   `json:"takeover,omitempty" doc:"The record, when taken."`
}

// TakeoverRefusal is one reason a takeover was refused.
type TakeoverRefusal struct {
	Check  string `json:"check" doc:"The check that failed: org, shape, held, shadow, bench, sandbox, runway, repository, posture or required_checks."`
	Runway string `json:"runway,omitempty" doc:"The Runway it is about, for a check of one Runway."`
	Why    string `json:"why" doc:"Why, in lucy's words."`
}

// TakeoverListParams asks takeover.list.
type TakeoverListParams struct {
	Org string `json:"org,omitempty" lucy:"maxlen=200" doc:"Only this org's records; every org's when absent."`
}

// TakeoverListVersion is the version of takeover.list's result, the contract lucy takeover ls --json
// writes: it changes only when a field is removed or changes meaning.
const TakeoverListVersion = 1

// TakeoverList answers takeover.list: the contract lucy takeover ls --json writes.
type TakeoverList struct {
	Version   int              `json:"version" doc:"The contract's version: 1."`
	Takeovers []TakeoverRecord `json:"takeovers" doc:"Every record, by org and class; empty when lucy has taken over no class."`
}

// TakeoverRecord is one org and class's takeover record.
type TakeoverRecord struct {
	Org        string           `json:"org" doc:"The airspace (org)."`
	Class      string           `json:"class" doc:"The task class."`
	State      string           `json:"state" doc:"held: lucy holds the class. suspended: its evidence regressed; no new dispatch, in-flight work continues. handed_back: the owner handed it back. A supervisor skips a class that is held or suspended."`
	Why        string           `json:"why,omitempty" doc:"Suspended: why. Handed back: the reason given, if any."`
	Shape      string           `json:"shape" doc:"ship."`
	Posture    string           `json:"posture" doc:"The posture ceiling: owner, green or client."`
	Runways    []TakeoverRunway `json:"runways" doc:"The Runways it covers, as resolved at take time."`
	Evidence   TakeoverEvidence `json:"evidence" doc:"The evidence it was taken on, as it stood at take time."`
	Reason     string           `json:"reason" doc:"Why the owner took it over. Owner-written."`
	TakenBy    string           `json:"taken_by" doc:"Who took it over: the caller, for example local/uid/1000."`
	TakenAt    time.Time        `json:"taken_at" doc:"When, UTC (RFC 3339)."`
	TakenSeq   int64            `json:"taken_seq" doc:"The sequence number of its takeover.taken event."`
	ChangedBy  string           `json:"changed_by" doc:"Who caused its latest event: the taker while it is held."`
	ChangedAt  time.Time        `json:"changed_at" doc:"When its latest event was recorded, UTC (RFC 3339)."`
	ChangedSeq int64            `json:"changed_seq" doc:"The sequence number of its latest event."`
}

// TakeoverRunway is one Runway of a takeover, as resolved at take time.
type TakeoverRunway struct {
	Name           string   `json:"name" doc:"The Runway (project)."`
	Repository     string   `json:"repository" doc:"Its repository on the forge, owner/name."`
	Remote         string   `json:"remote" doc:"Its remote, as resolved at take time."`
	Branch         string   `json:"branch" doc:"The branch changes land on."`
	Posture        string   `json:"posture,omitempty" doc:"The posture the Runway's own config set; absent when it set none."`
	RequiredChecks []string `json:"required_checks" doc:"The checks the forge required on its branch."`
}

// TakeoverEvidence is what a takeover was decided on.
type TakeoverEvidence struct {
	Shadow  TakeoverShadow  `json:"shadow" doc:"The class's shadow report."`
	Bench   TakeoverBench   `json:"bench" doc:"The class's validation benchmark under the org's takeover gate."`
	Sandbox TakeoverSandbox `json:"sandbox" doc:"The org's Sandbox binding that opened."`
}

// TakeoverShadow is a class's shadow report at take time.
type TakeoverShadow struct {
	Tasks       int    `json:"tasks" doc:"Its imported tasks."`
	Matching    int    `json:"matching" doc:"Tasks lucy decided as the existing supervisor did."`
	Stricter    int    `json:"stricter" doc:"Tasks where lucy left to the owner what the supervisor did on its own."`
	Different   int    `json:"different" doc:"Tasks lucy ended otherwise, doing no more on its own."`
	Looser      int    `json:"looser" doc:"Tasks lucy would have done more on its own: 0 for a takeover."`
	NotReplayed int    `json:"not_replayed" doc:"Tasks no replay covered: 0 for a takeover."`
	Failed      int    `json:"failed" doc:"Tasks whose replay failed: 0 for a takeover."`
	Verdict     string `json:"verdict" doc:"The class's verdict, its worst task's."`
}

// TakeoverBench is a class's benchmark at take time.
type TakeoverBench struct {
	Cases         int  `json:"cases" doc:"Its cases."`
	Blocking      int  `json:"blocking" doc:"Their correctness blockers."`
	Caught        int  `json:"caught" doc:"How many lucy caught."`
	CaughtPercent int  `json:"caught_percent" doc:"The gate's share required."`
	MinCaught     int  `json:"min_caught" doc:"The gate's minimum caught."`
	Open          bool `json:"open" doc:"Whether the gate was open: true for a takeover."`
}

// TakeoverSandbox is the org's Sandbox binding at take time.
type TakeoverSandbox struct {
	Binding string `json:"binding" doc:"The AdapterBinding, namespace/kind/name."`
	Type    string `json:"type" doc:"Its provider type."`
}
