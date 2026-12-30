package tower

import (
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"time"
)

// A flight's events, on its stream "task/<org>/<id>". The log holds the neutral id task for a
// flight (GLOSSARY.md); the Tower's state is a projection of these events, rebuilt on restart.

// Dispatched starts a flight.
type Dispatched struct {
	Org        string             `json:"org"`
	Project    string             `json:"project"`
	Goal       string             `json:"goal"`
	Base       string             `json:"base"`
	Posture    policy.Posture     `json:"posture"`
	Exceptions []policy.Exception `json:"exceptions,omitempty"`
	Delivery   string             `json:"delivery,omitempty"`   // empty for a flight dispatched before readiness was checked
	Acceptance string             `json:"acceptance,omitempty"` // the acceptance test, capped
	Fixture    bool               `json:"fixture,omitempty"`    // the Flight delivers to a local fixture branch
	// Pipeline is how the flight is flown; nil for a flight dispatched before Pipelines were
	// read, which the Tower flies on its own defaults.
	Pipeline *Pipeline `json:"pipeline,omitempty"`
	// Closes are the issues the flight's pull request closes (LUCY-VAL-009).
	Closes []int `json:"closes,omitempty"`
	// Adopted is a holder flight's pull request: one lucy did not open, adopted by the owner's
	// word. The flight has no Pilot; the Tower watches the pull request as its own.
	Adopted *Adoption `json:"adopted,omitempty"`
	// Class is the flight's task class (D17); empty for none, and for a flight dispatched before
	// classes were recorded.
	Class string `json:"class,omitempty"`
}

// Adoption is the pull request a holder flight holds: opened by an author its Runway allows (a bot),
// onto the Runway's base, and not lucy's own.
type Adoption struct {
	PR     int    `json:"pr"`
	Author string `json:"author"` // the forge account that opened it
	Head   string `json:"head"`   // its head when it was adopted
	Branch string `json:"branch,omitempty"`
}

// Pipeline is what the Tower takes from a flight's ai-sdlc Pipeline (LUCY-SPEC-014).
type Pipeline struct {
	Name string `json:"name"` // ship or research, and the namespace it came from: lucy/ship or acme/ship
	// MaxRestarts is how many lost Pilot sessions the Tower replaces before it grounds the flight:
	// the pilot stage's FailurePolicy, retry's maxRetries, 0 for abort.
	MaxRestarts int `json:"max_restarts"`
	// ApprovalRequired holds every merge for the owner, whatever the autonomy posture: the merge
	// stage's ApprovalPolicy required. It can only add an approval, never waive one.
	ApprovalRequired bool `json:"approval_required,omitempty"`
	// ApprovalTimeout bounds how long a merge holds for the owner; 0 for no limit. OnTimeout is
	// abort with a timeout: the flight is grounded. A timeout never approves a merge.
	ApprovalTimeout time.Duration `json:"approval_timeout_ns,omitempty"`
	OnTimeout       string        `json:"on_timeout,omitempty"`
}

// PilotStartFailed records a Pilot start the runtime failed for a reason a retry may change (an
// outage). The flight stays dispatched, and the Tower starts it again after a backoff doubling with
// each consecutive failure, from the recorded times, so a restarted Tower keeps the same schedule
// (LUCY-SPEC-008).
type PilotStartFailed struct {
	Generation int    `json:"generation"`
	Error      string `json:"error"` // the runtime's error, capped
}

// PostureTightened records a flight in flight moved to a stricter posture: its Runway was demoted,
// its own autonomy tightened, or its posture can no longer be resolved from the config (then
// owner). A posture is never loosened in flight: a promotion applies only to flights dispatched
// after it.
type PostureTightened struct {
	From   policy.Posture `json:"from"`
	To     policy.Posture `json:"to"`
	Reason string         `json:"reason"` // why, capped
}

// PilotStarted records a Pilot session started for the flight.
type PilotStarted struct {
	Session    string `json:"session"`
	Generation int    `json:"generation"`
}

// PilotAsked records the Pilot's question; the flight waits on the owner's answer.
type PilotAsked struct {
	Session  string `json:"session"`
	Question string `json:"question"` // untrusted agent output, capped; the Tower's own words when Need is set
	// Need is set when the Tower asks, not the Pilot: the session did not start because its harness
	// needs the owner first (harness_login). The owner's answer then starts the next generation.
	Need string `json:"need,omitempty"`
}

// AnswerProposed records a Supervisor's proposed answer to the Pilot's open question
// (LUCY-RUN-010). It is a suggestion to the owner: it never reaches the Pilot and never closes the
// question, under any posture.
type AnswerProposed struct {
	Session string `json:"session"`
	By      string `json:"by"`     // the supervisor, for example supervisor/rules
	Answer  string `json:"answer"` // the proposed answer, capped: lucy's own text, never the owner's
	// Truncated is set when Answer is shorter than the answer proposed: the owner may not accept it
	// as it is, and types an answer instead.
	Truncated bool `json:"truncated,omitempty"`
}

// PilotAnswered records that the owner answered. The answer itself is not kept, only its digest.
type PilotAnswered struct {
	Session      string `json:"session"`
	AnswerSHA256 string `json:"answer_sha256"`
}

// Pilot exits.
const (
	ExitDone      = "done"              // finished with a pull request
	ExitEscalated = "routing_escalated" // a stronger Pilot will continue the work
	ExitHandoff   = "handoff"           // the bounded session ended with work to continue
	ExitFailed    = "failed"            // the Pilot gave up
	ExitLost      = "lost"              // the session crashed or vanished
	ExitStopped   = "stopped"           // the Tower stopped it
	// ExitNeedsOwner: the session did not start: its harness needs the owner first.
	ExitNeedsOwner = "needs_owner"
)

// PilotExited records that a Pilot session ended.
type PilotExited struct {
	Session    string `json:"session"`
	Generation int    `json:"generation"`
	Exit       string `json:"exit"`
	PR         int    `json:"pr,omitempty"`
	Reason     string `json:"reason,omitempty"` // untrusted agent output when the Pilot failed, capped
	// Branch and Commit, when lucy pushed the run's commit after its push gate cleared it and the
	// Tower opened the pull request from that branch (LUCY-VAL-005).
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// PRObserved records the pull request's facts whenever they change.
type PRObserved struct {
	PullRequest
}

// Approved records the owner's approval of one merge under the facts the owner saw. It binds to
// the action and facts digests (internal/policy), so it lapses when the head or base moves.
type Approved struct {
	policy.Approval
}

// Cleared records the Tower's clearance for a merge: the policy.decision event at DecisionSeq,
// appended in the same transaction.
type Cleared struct {
	DecisionSeq  int64          `json:"decision_seq"`
	Outcome      policy.Outcome `json:"outcome"`
	Rule         string         `json:"rule"`
	HeadSHA      string         `json:"head_sha"` // the head commit the decision was about
	ActionSHA256 string         `json:"action_sha256"`
	FactsSHA256  string         `json:"facts_sha256"`
	// GatesUnavailable, when the merge gates could not be evaluated (LUCY-VAL-007): why, capped. The
	// decision holds, and the Tower checks the gates again on its own backoff.
	GatesUnavailable string `json:"gates_unavailable,omitempty"`
	// Reason is the decision's reason, capped: why it holds or is denied, in lucy's words.
	Reason string `json:"reason,omitempty"`
}

// MergeFailed records a merge the forge refused after a clearance.
type MergeFailed struct {
	PR      int    `json:"pr"`
	HeadSHA string `json:"head_sha"`
	Reason  string `json:"reason"`           // conflict, head_moved or error
	Detail  string `json:"detail,omitempty"` // the forge's error, untrusted text
}

// Takeoff records the merge.
type Takeoff struct {
	PR          int    `json:"pr"`
	HeadSHA     string `json:"head_sha"`
	MergeSHA    string `json:"merge_sha"`
	DecisionSeq int64  `json:"decision_seq"` // the cleared policy.decision it rested on
}

// Reported records a research flight's delivery: its Pilot's report, for the owner to read
// (LUCY-SPEC-012). The report is untrusted agent output, capped at MaxReportBytes, shown escaped,
// never given to another Pilot or treated as an instruction. The flight opened no branch or pull
// request and merged nothing.
type Reported struct {
	Session string `json:"session"`
	Report  string `json:"report"`
}

// BranchUpdated records the Tower updating a holder flight's pull request with its base (D15): the
// head it expected (Head) and the base's head (BaseSHA) it saw, by the policy decision at
// DecisionSeq; NewHead is the forge's new head, and Error says why there is none (the decision did
// not clear it, the head had moved, the forge failed). The Tower asks once per head and base.
type BranchUpdated struct {
	PR          int    `json:"pr"`
	Head        string `json:"head"`
	BaseSHA     string `json:"base_sha"`
	DecisionSeq int64  `json:"decision_seq"`
	NewHead     string `json:"new_head,omitempty"`
	Error       string `json:"error,omitempty"`
}

// ValidationStarted records a validation-only run started for a head of the flight's pull request (a
// holder flight's, D15, or one lucy refresh asked for): lucy
// check and the review on it, then lucy's proof of it when they pass; no Pilot, no push.
type ValidationStarted struct {
	Session    string `json:"session"`
	Generation int    `json:"generation"`
	Head       string `json:"head"`
}

// Validated records a validation-only run's end: OK when lucy proved the head, else why not
// (untrusted when a runner said it). Each head is validated once.
type Validated struct {
	Session string `json:"session,omitempty"` // empty when the run was refused a start
	Head    string `json:"head"`
	OK      bool   `json:"ok,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// RefreshRequested records that a Pilot flight's open pull request needs a new run on its branch
// (issues 283 and 284): its head is behind its base or conflicts with it, so the next Pilot
// generation merges the base into it. The Tower records it itself, once per head and base, for a
// head lucy pushed or proved, and before it asks about one pushed outside lucy; the owner records it
// with lucy refresh. It voids the flight's last clearance.
type RefreshRequested struct {
	PR       int    `json:"pr"`
	Head     string `json:"head"`
	BaseSHA  string `json:"base_sha"`
	Behind   bool   `json:"behind,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
}

// FullReviewRequested records the owner's review choice for the pending refresh.
type FullReviewRequested struct{}

func (FullReviewRequested) EventType() string { return "task.full_review_requested" }
func (FullReviewRequested) EventVersion() int { return 1 }

// Respecified records the owner re-specifying a flight in flight (issue 290): its goal and its
// acceptance test are replaced by those its Flight resource states now, from the next run. Nothing
// else of the flight changes through it: not its autonomy, posture, exceptions, delivery, closes,
// class or pipeline, so no merge gate, proof gate or posture is loosened by it. Acceptance is capped
// as a dispatch caps it; the event's actor, and By, are the caller.
type Respecified struct {
	Goal       string `json:"goal"`
	Acceptance string `json:"acceptance"`
	By         string `json:"by"`
}

// NeedRefresh is the need of the Tower's own question after a refresh run did not bring the pull
// request up to date, or before the first one when its head was pushed outside lucy.
const NeedRefresh = "refresh_failed"

// Grounding reasons.
const (
	GroundStartFailed = "start_failed" // the runtime refused to start a Pilot (ErrStartRefused)
	GroundPilotFailed = "pilot_failed" // the Pilot gave up
	GroundPilotLost   = "pilot_lost"   // the Pilot was lost more often than the Tower restarts it
	GroundTimeout     = "pilot_timeout"
	GroundStalled     = "stalled" // the pull request made no progress toward a clearance
	// GroundApprovalTimeout: a merge held for the owner past its Pipeline's approval timeout, under
	// onTimeout abort. A timeout never approves a merge.
	GroundApprovalTimeout = "approval_timeout"
)

// Who merged a pull request lucy did not merge, as MergedOutside records it.
const (
	AttributionExternal = "external" // the forge reports an account other than lucy's
	AttributionUnknown  = "unknown"  // the forge reports no account
)

// MergedOutside ends a flight whose pull request the forge reports merged by someone other than
// lucy, or by no one it can name. It cites no clearance: lucy did not merge it.
type MergedOutside struct {
	PR          int    `json:"pr"`
	HeadSHA     string `json:"head_sha"`
	MergeSHA    string `json:"merge_sha"`
	MergedBy    string `json:"merged_by,omitempty"` // the forge's account; empty when unknown
	Attribution string `json:"attribution"`         // external or unknown
}

// MergeWithdrawn invalidates the flight's outstanding merge decision on handback.
type MergeWithdrawn struct {
	DecisionSeq int64 `json:"decision_seq,omitempty"`
	HandbackSeq int64 `json:"handback_seq"`
}

func (MergeWithdrawn) EventType() string { return "task.merge_withdrawn" }
func (MergeWithdrawn) EventVersion() int { return 1 }

// FinalFlightHandedBack ends post-merge follow-up while retaining the flight's final state.
type FinalFlightHandedBack struct {
	HandbackSeq int64 `json:"handback_seq"`
}

func (FinalFlightHandedBack) EventType() string { return "task.final_flight_handed_back" }
func (FinalFlightHandedBack) EventVersion() int { return 1 }

const GroundHandback = "handed_back"

// GroundCancelled grounds a flight the owner cancelled (flights.cancel). The task.grounded event's
// actor is who cancelled it, and its time is when; its Detail repeats both for a reader of the flight.
const GroundCancelled = "cancelled"

// Grounded ends a flight without a takeoff.
type Grounded struct {
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Dispatched) EventType() string        { return "task.dispatched" }
func (PilotStarted) EventType() string      { return "task.pilot_started" }
func (PilotAsked) EventType() string        { return "task.pilot_asked" }
func (PilotAnswered) EventType() string     { return "task.pilot_answered" }
func (PilotExited) EventType() string       { return "task.pilot_exited" }
func (PRObserved) EventType() string        { return "task.pr_observed" }
func (Approved) EventType() string          { return "task.approved" }
func (Cleared) EventType() string           { return "task.clearance" }
func (MergeFailed) EventType() string       { return "task.merge_failed" }
func (Takeoff) EventType() string           { return "task.takeoff" }
func (Grounded) EventType() string          { return "task.grounded" }
func (MergedOutside) EventType() string     { return "task.merged_outside" }
func (Reported) EventType() string          { return "task.reported" }
func (BranchUpdated) EventType() string     { return "task.branch_updated" }
func (ValidationStarted) EventType() string { return "task.validation_started" }
func (Validated) EventType() string         { return "task.validated" }
func (RefreshRequested) EventType() string  { return "task.refresh_requested" }
func (Respecified) EventType() string       { return "task.respecified" }

func (Dispatched) EventVersion() int        { return 1 }
func (PilotStarted) EventVersion() int      { return 1 }
func (PilotAsked) EventVersion() int        { return 1 }
func (PilotAnswered) EventVersion() int     { return 1 }
func (PilotExited) EventVersion() int       { return 1 }
func (PRObserved) EventVersion() int        { return 1 }
func (Approved) EventVersion() int          { return 1 }
func (Cleared) EventVersion() int           { return 1 }
func (MergeFailed) EventVersion() int       { return 1 }
func (Takeoff) EventVersion() int           { return 1 }
func (Grounded) EventVersion() int          { return 1 }
func (PilotStartFailed) EventType() string  { return "task.pilot_start_failed" }
func (PilotStartFailed) EventVersion() int  { return 1 }
func (PostureTightened) EventType() string  { return "task.posture_tightened" }
func (AnswerProposed) EventType() string    { return "task.answer_proposed" }
func (AnswerProposed) EventVersion() int    { return 1 }
func (PostureTightened) EventVersion() int  { return 1 }
func (MergedOutside) EventVersion() int     { return 1 }
func (Reported) EventVersion() int          { return 1 }
func (BranchUpdated) EventVersion() int     { return 1 }
func (ValidationStarted) EventVersion() int { return 1 }
func (Validated) EventVersion() int         { return 1 }
func (RefreshRequested) EventVersion() int  { return 1 }
func (Respecified) EventVersion() int       { return 1 }

// Payloads returns a sample of every event the Tower appends, for an eventstore.Registry. The
// Tower also appends policy.DecisionRecord.
func Payloads() []eventstore.Payload {
	return []eventstore.Payload{
		Dispatched{}, PilotStarted{}, PilotAsked{}, PilotAnswered{}, PilotExited{}, PRObserved{},
		Approved{}, Cleared{}, MergeFailed{}, Takeoff{}, Grounded{}, MergeWithdrawn{}, FinalFlightHandedBack{}, MergedOutside{}, PilotStartFailed{}, PostureTightened{}, AnswerProposed{},
		IssueReopened{}, IssuesChecked{}, ReopenAcknowledged{}, Reported{}, BranchUpdated{}, ValidationStarted{}, Validated{}, RefreshRequested{}, FullReviewRequested{}, Respecified{},
	}
}

// IssueReopened records lucy reopening an issue the flight's merge closed though the flight did not
// name it (LUCY-VAL-009), by the policy decision at DecisionSeq; Error says why it is still closed
// when the decision or the reopen failed. The owner acknowledges the report.
type IssueReopened struct {
	PR          int    `json:"pr"`
	Issue       int    `json:"issue"`
	DecisionSeq int64  `json:"decision_seq"`
	Error       string `json:"error,omitempty"`
}

// IssuesChecked records that the issues the flight's merge closed were checked: those it closed,
// and those of them the flight did not name.
type IssuesChecked struct {
	PR         int   `json:"pr"`
	Closed     []int `json:"closed,omitempty"`
	Unintended []int `json:"unintended,omitempty"`
}

// ReopenAcknowledged records the owner's acknowledgement of a reopened issue's report: their word,
// which changes nothing else.
type ReopenAcknowledged struct {
	Issue int `json:"issue"`
}

// EventType and EventVersion implement eventstore.Payload.
func (IssueReopened) EventType() string      { return "task.issue_reopened" }
func (IssueReopened) EventVersion() int      { return 1 }
func (IssuesChecked) EventType() string      { return "task.issues_checked" }
func (IssuesChecked) EventVersion() int      { return 1 }
func (ReopenAcknowledged) EventType() string { return "task.reopen_acknowledged" }
func (ReopenAcknowledged) EventVersion() int { return 1 }
