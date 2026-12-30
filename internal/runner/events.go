package runner

import (
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

// A run's events, on its stream "run/<org>/<run>". The broker's state is the runner_runs
// projection of them, so a daemon restarted mid-run knows every lease, fence and expiry.

// Queued records a run waiting for a runner.
type Queued struct {
	Org        string `json:"org"`
	Project    string `json:"project"`
	Flight     string `json:"flight"`
	Generation int    `json:"generation"`
	Goal       string `json:"goal"`
	Base       string `json:"base"`
	Delivery   string `json:"delivery,omitempty"`  // tower.DeliveryReport for a research run, tower.DeliveryValidate for a validation run
	Head       string `json:"head,omitempty"`      // a validation run's head
	PR         int    `json:"pr,omitempty"`        // a validation run's pull request
	Continues  string `json:"continues,omitempty"` // how the flight's previous run ended (Task.Continues)
	Refresh    string `json:"refresh,omitempty"`   // a refresh run's pull request branch (Task.Refresh)
}

// FullReviewRequested records that the owner requested a fresh full review of this run.
type FullReviewRequested struct{}

func (FullReviewRequested) EventType() string { return "run.full_review_requested" }
func (FullReviewRequested) EventVersion() int { return 1 }

// Leased records a runner taking the run. The event's sequence number is the lease's fence.
type Leased struct {
	Runner    string                     `json:"runner"`
	Placement Placement                  `json:"placement"`
	ExpiresAt time.Time                  `json:"expires_at"`
	Policy    resourcepolicy.LeasePolicy `json:"policy,omitzero"`
}

type leasedV1 struct {
	Runner    string        `json:"runner"`
	Placement Placement     `json:"placement"`
	ExpiresAt time.Time     `json:"expires_at"`
	Policy    leasePolicyV1 `json:"policy,omitzero"`
}

type leasePolicyV1 struct {
	Session    resourcepolicy.Session `json:"session,omitzero"`
	CheckLevel string                 `json:"check_level,omitempty"`
}

func (leasedV1) EventType() string { return "run.leased" }
func (leasedV1) EventVersion() int { return 1 }

func (l Leased) payload() eventstore.Payload {
	if l.Policy.Routing.Reason != "" {
		return l
	}
	return leasedV1{Runner: l.Runner, Placement: l.Placement, ExpiresAt: l.ExpiresAt,
		Policy: leasePolicyV1{Session: l.Policy.Session, CheckLevel: l.Policy.CheckLevel}}
}

// Renewed records a heartbeat: the lease under Fence now expires at ExpiresAt. Answered is the id
// of the question whose answer the runner acknowledged giving its work, if any.
type Renewed struct {
	Fence     int64     `json:"fence"`
	ExpiresAt time.Time `json:"expires_at"`
	Answered  string    `json:"answered,omitempty"`
}

// Resumed records that the daemon, starting again, moved a held lease later by its outage: the
// lease was not renewed only because the daemon was not there to hear its heartbeats, so its runner
// may still be working, and it is not lost before ExpiresAt (LUCY-OPS-005, LUCY-RUN-005). The fence
// is unchanged: the runner carries on under it, and a runner that is really gone still expires. It
// moves the lease's expiry only, not what the runner earned (RunInfo.Earned).
type Resumed struct {
	Fence     int64     `json:"fence"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Streamed records one event the runner streamed under Fence.
type Streamed struct {
	Fence int64     `json:"fence"`
	Seq   int64     `json:"seq"`
	Kind  EventKind `json:"kind"`
	Text  string    `json:"text,omitempty"` // untrusted output of the work, capped
	// Question, when asking, is the question's id. An asking event for a question already
	// answered is recorded as activity, so an answered question never re-opens.
	Question string `json:"question,omitempty"`
	// Hook, on a hook event, is the harness lifecycle hook that fired.
	Hook string `json:"hook,omitempty"`
	// Tokens is a usage event's token use (LUCY-RUN-011).
	Tokens Tokens `json:"tokens,omitzero"`
}

// StopRequested records that the Tower asked for the run to stop. A queued run finishes at once;
// a leased one learns it on its next heartbeat. Reason, when the daemon stopped the run itself
// rather than the owner asking (Broker.StopWith), says why, in words the owner can read.
type StopRequested struct {
	Reason string `json:"reason,omitempty"`
}

// AccessWindowReached is the StopRequested reason of a run whose gateway access window ended while
// it was working. It stays the run's reason when the run then finishes as stopped or failed.
const AccessWindowReached = "access window of 4h reached"

// Answered records that the Tower relayed the owner's answer to the run's question under Fence.
// Only the answer's digest is kept: its text goes to the runner on each heartbeat until the runner
// acknowledges it (Renewed.Answered), and never into the log.
type Answered struct {
	Fence        int64  `json:"fence"`
	Question     string `json:"question"` // the id of the question answered
	AnswerSHA256 string `json:"answer_sha256"`
}

// Finished ends a run. Fence is 0 when no runner held it (a queued run stopped).
type Finished struct {
	Handoff string  `json:"handoff,omitempty"` // redacted, untrusted Pilot notes
	Fence   int64   `json:"fence"`
	Outcome Outcome `json:"outcome"`
	PR      int     `json:"pr,omitempty"`
	Reason  string  `json:"reason,omitempty"` // untrusted text, capped
	Need    string  `json:"need,omitempty"`   // when needs_owner: a known need (harness.NeedLogin)
	// CostMicros is the run's cost as its harness reported it, in millionths of a US dollar.
	CostMicros int64 `json:"cost_micros,omitempty"`
	// Pushed is set when the run pushed the commit the daemon cleared for it (PushCleared): the
	// Tower then opens the pull request from that branch (LUCY-VAL-005).
	Pushed bool `json:"pushed,omitempty"`
	// Report is a done research run's report: untrusted, at most tower.MaxReportBytes.
	Report string `json:"report,omitempty"`
}

// PushCleared records that the daemon cleared the run, under Fence, to push Commit to its own
// Branch, by the recorded policy decision at DecisionSeq (LUCY-VAL-005). Only this commit, pushed by
// the run, counts as the run's work.
type PushCleared struct {
	Fence       int64  `json:"fence"`
	Commit      string `json:"commit"`
	Branch      string `json:"branch"`
	DecisionSeq int64  `json:"decision_seq"`
}

// ProofCleared records that the daemon proved a validation run's commit, under Fence, by the policy
// decision at DecisionSeq (prove.gates) and the signed proof it then recorded (D15). Nothing is
// pushed: the commit is the pull request's head the run validated.
type ProofCleared struct {
	Fence       int64  `json:"fence"`
	Commit      string `json:"commit"`
	DecisionSeq int64  `json:"decision_seq"`
}

// Placed records that a process of the run, under Fence, proved it runs in the run's org's
// container (D16): the daemon verified its Sandbox provider's placement token against the
// provider's keys and the org's container as it runs now. Process is the run's Pilot (ProcessName),
// its probe (ProbeName) or one of its check processes; Container and ContainerStartedAt are the container the token
// names. A run placed in a container gets its goal and its worktree slot once a process of it is
// placed, and its gateway capability only once its Pilot is placed.
type Placed struct {
	Fence              int64  `json:"fence"`
	Process            string `json:"process"`
	Container          string `json:"container"`
	ContainerStartedAt string `json:"container_started_at"`
}

// Expired ends a run whose lease under Fence was not renewed by ExpiresAt. The run is lost.
type Expired struct {
	Fence     int64     `json:"fence"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Replaced ends a run because the Tower queued a newer Pilot generation of its flight, By, while
// this one was still queued or leased: the old run is fenced in the same transaction that queues
// the new one, so a flight never has two live runs (LUCY-RUN-004). Fence is 0 when no runner held
// it. The run is lost; its runner is refused under Fence from then on.
type Replaced struct {
	Fence int64  `json:"fence"`
	By    string `json:"by"` // the run that replaces it
}

// ContainerHeld records that an operation which stops org's container is under way: until
// ContainerReleased or ExpiresAt, no run of org is leased to a runner placed in a container. It is
// on the stream "container/<org>".
type ContainerHeld struct {
	Org       string    `json:"org"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ContainerReleased records that the operation on org's container ended.
type ContainerReleased struct {
	Org string `json:"org"`
}

// HostOrgSet records the one org whose runs runners placed on the host lease: set by the first
// host lease, and changed only by the owner while no host run is live. It is on HostOrgStream.
type HostOrgSet struct {
	Org string `json:"org"`
}

// EventType and EventVersion implement eventstore.Payload.

func (Queued) EventType() string        { return "run.queued" }
func (Leased) EventType() string        { return "run.leased" }
func (Renewed) EventType() string       { return "run.renewed" }
func (Resumed) EventType() string       { return "run.resumed" }
func (Streamed) EventType() string      { return "run.event" }
func (StopRequested) EventType() string { return "run.stop_requested" }
func (Answered) EventType() string      { return "run.answered" }
func (Finished) EventType() string      { return "run.finished" }
func (PushCleared) EventType() string   { return "run.push_cleared" }
func (ProofCleared) EventType() string  { return "run.proof_cleared" }
func (PushCleared) EventVersion() int   { return 1 }
func (ProofCleared) EventVersion() int  { return 1 }
func (Replaced) EventType() string      { return "run.replaced" }
func (Expired) EventType() string       { return "run.expired" }
func (Placed) EventType() string        { return "run.placed" }
func (Placed) EventVersion() int        { return 1 }

func (ContainerHeld) EventType() string     { return "container.held" }
func (ContainerReleased) EventType() string { return "container.released" }
func (HostOrgSet) EventType() string        { return "runner.host_org_set" }

func (Queued) EventVersion() int        { return 1 }
func (Leased) EventVersion() int        { return 2 }
func (Renewed) EventVersion() int       { return 1 }
func (Resumed) EventVersion() int       { return 1 }
func (Streamed) EventVersion() int      { return 1 }
func (StopRequested) EventVersion() int { return 1 }
func (Answered) EventVersion() int      { return 1 }
func (Finished) EventVersion() int      { return 1 }
func (Replaced) EventVersion() int      { return 1 }
func (Expired) EventVersion() int       { return 1 }

func (ContainerHeld) EventVersion() int     { return 1 }
func (ContainerReleased) EventVersion() int { return 1 }
func (HostOrgSet) EventVersion() int        { return 1 }

// Payloads returns the run, container hold and host org events, for the store's registry.
func Payloads() []eventstore.Payload {
	return append(resourcepolicy.DecisionPayloads(), resourcepolicy.RoutingProof{}, resourcepolicy.RoutingRegression{}, RoutingEscalation{}, Queued{}, FullReviewRequested{}, leasedV1{}, Leased{}, Renewed{}, Resumed{}, Streamed{}, StopRequested{}, Answered{}, Finished{}, Expired{}, Replaced{},
		ContainerHeld{}, ContainerReleased{}, HostOrgSet{}, PushCleared{}, PushWithdrawn{}, ProofCleared{}, Placed{})
}

// StreamPrefix starts every run stream.
const StreamPrefix = "run/"

// Stream returns a run's stream.
func Stream(org, run string) string { return StreamPrefix + org + "/" + run }

// HostOrgStream is the stream of the host org's changes.
const HostOrgStream = "runner/host-org"

// ContainerStreamPrefix starts every container hold stream.
const ContainerStreamPrefix = "container/"

// ContainerStream returns the stream of org's container holds.
func ContainerStream(org string) string { return ContainerStreamPrefix + org }

// PushWithdrawn withdraws a push clearance whose delivery has not been confirmed.
type PushWithdrawn struct {
	DecisionSeq int64 `json:"decision_seq"`
	HandbackSeq int64 `json:"handback_seq"`
}

func (PushWithdrawn) EventType() string { return "run.push_withdrawn" }
func (PushWithdrawn) EventVersion() int { return 1 }
