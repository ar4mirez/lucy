package tower

import (
	"context"
	"errors"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
)

// The seams below are what the Tower drives a flight through. Real adapters implement them in m1
// (a harness adapter for Runtime, the GitHub client for Forge, the system clock for Clock); the
// simulation harness (internal/sim) implements them with fakes, so the same state machine runs in
// tests without agents, network or wall-clock time (LUCY-SIM-001).

// Clock is the Tower's only source of time. The Tower never sleeps: it reads the clock on each
// Step, and a driver decides when to call Step next (NextWake).
type Clock interface {
	Now() time.Time
}

// PilotState is what a Pilot session reports.
type PilotState string

// Pilot states.
const (
	PilotRunning PilotState = "running" // working
	// PilotQueued: the session is queued and no runner has taken it yet. It is not working, so the
	// Pilot timeout does not apply: the Tower waits for a runner, and tells the owner when none has
	// come within Config.RunnerWait.
	PilotQueued    PilotState = "queued"
	PilotAsking    PilotState = "asking"            // waiting on an answer to its question
	PilotDone      PilotState = "done"              // finished; its pull request is open
	PilotEscalated PilotState = "routing_escalated" // retry from the previous Pilot checkpoint
	PilotHandoff   PilotState = "handoff"           // a bounded session left its work for a fresh session
	PilotFailed    PilotState = "failed"            // gave up, with a reason
	PilotLost      PilotState = "lost"              // the session is gone: the process crashed or the runner lost it
	// PilotNeedsOwner: the session did not start because its harness needs the owner first (Need,
	// a known code, never agent text), so the Tower holds the flight for the owner (LUCY-RUN-008).
	PilotNeedsOwner PilotState = "needs_owner"
)

// PilotRequest is what a Pilot session is started with.
type PilotRequest struct {
	Flight     string // the flight's id
	Org        string
	Project    string
	Goal       string
	Base       string // the branch the pull request targets
	Generation int    // 1 for the first session of a flight, +1 for each restart
	// Delivery is the flight's delivery path: DeliveryReport runs a researcher, which reports and
	// is never cleared to push; DeliveryValidate a validation-only run of Head; anything else a
	// ship worker.
	Delivery string
	// Head, for a validation-only run: the commit, the pull request's head, that lucy checks,
	// reviews and, when they pass, proves, with no Pilot and no push (D15). For a refresh run, the
	// head it starts at.
	Head string
	PR   int // for a validation-only or a refresh run: the pull request whose head it is
	// Refresh, for a refresh run: the pull request's branch. The run's Pilot starts at Head,
	// merges the base into it, and lucy's push gate pushes its commit to that branch.
	Refresh string
	// FullReview asks for a fresh full model review, from the owner's lucy refresh request.
	FullReview bool
	// Continues says how the flight's previous Pilot run ended, when this run follows one: the
	// need it ended needs_owner with, or ContinuesLost when its session was lost. The new run's
	// checkout starts at that run's last commit, and a run that follows a review that could not
	// run starts no Pilot at all (issue 235).
	Continues string
	// Guidance is what the owner has answered since the flight began, in the owner's words, for
	// the next Pilot's prompt. It is in the Tower's memory only, as the log keeps an answer's
	// digest and never its text, and so it is not recorded with the start either.
	Guidance string
}

// ContinuesLost is PilotRequest.Continues for a run that follows a session that was lost.
const ContinuesLost = "lost"

// PilotReport is a Pilot session's state, as the runtime last saw it.
type PilotReport struct {
	Waiting  string // reason admission is deferred
	State    PilotState
	Activity time.Time // when the session last did something (output, a tool call); zero when unknown
	Question string    // when asking: the question, untrusted agent output
	PR       int       // when done: the pull request the Pilot opened (a fake Pilot's; a real run pushes instead)
	// Branch and Commit, when done without a pull request: what lucy pushed for the run, with the
	// decision sequence that cleared the push. The Tower uses it to open the pull request (LUCY-VAL-005).
	Branch, Commit  string
	PushDecisionSeq int64
	Reason          string // when failed: why, untrusted agent output
	// Report, when a research flight's Pilot is done: what it found, untrusted agent output. The
	// Tower keeps at most MaxReportBytes of it.
	Report string
	Need   string // when needs_owner: what for (harness_login)
	Runner string // when needs_owner: the runner whose org home needs it, as the lease names it
}

// Runtime starts and watches Pilot sessions: a harness adapter on a runner (LUCY-RUN-001, m1).
// Session ids are opaque to the Tower.
type Runtime interface {
	Start(ctx context.Context, req PilotRequest) (session string, err error)
	Poll(ctx context.Context, session string) (PilotReport, error)
	Answer(ctx context.Context, session, answer string) error
	Stop(ctx context.Context, session string) error
}

// PullRequest is a pull request as the forge's authenticated API reports it. These are the facts a
// merge clearance rests on.
type PullRequest struct {
	Number             int               `json:"number"`
	HeadRef            string            `json:"head_ref,omitempty"`
	HeadSHA            string            `json:"head_sha"`
	BaseRef            string            `json:"base_ref"`
	BaseSHA            string            `json:"base_sha"`
	Checks             policy.CheckState `json:"checks"`                        // "" when no check has reported
	RequiredUnreported bool              `json:"required_unreported,omitempty"` // a required check has not reported
	Conflict           bool              `json:"conflict,omitempty"`            // the head does not merge cleanly into the base
	Merged             bool              `json:"merged,omitempty"`
	Closed             bool              `json:"closed,omitempty"`           // closed without a merge
	MergeSHA           string            `json:"merge_sha,omitempty"`        // when merged
	MergedBy           string            `json:"merged_by,omitempty"`        // when merged: the forge account that merged it; empty when the forge cannot say
	Author             string            `json:"author,omitempty"`           // the forge account that opened it; empty when the forge cannot say
	Behind             bool              `json:"behind,omitempty"`           // the base has moved on since the head was made: the head lacks the base's head
	WorkflowChanged    bool              `json:"workflow_changed,omitempty"` // the diff changes a path under .github/workflows
}

// Refresher is a Forge that may answer PullRequest from an earlier read, to spare the host's
// rate limit. Refresh makes the next read of that pull request ask the host: the Tower calls it
// before it decides a merge.
type Refresher interface {
	Refresh(repo string, number int)
}

// Errors returned by a Forge.
var (
	ErrConflict   = errors.New("forge: the pull request does not merge cleanly")
	ErrHeadMoved  = errors.New("forge: the pull request's head is not the commit that was cleared")
	ErrMergeRetry = errors.New("forge: retry the merge without counting a failed attempt")
	ErrNoDecision = errors.New("forge: the write has no matching cleared decision")
)

// Forge reads pull requests and makes writes on cleared policy decisions. repo is "org/project".
// Merge merges only if the pull request's head is still head, so a push after the clearance can
// never land unreviewed code; it returns ErrHeadMoved or ErrConflict otherwise.
type Forge interface {
	// Identity returns the account lucy uses for the repository's org, or "" if none is known.
	Identity(repo string) string
	PullRequest(ctx context.Context, repo string, number int) (PullRequest, error)
	// Merge merges the pull request an order names, only at its head; it refuses an order the Tower
	// did not make (LUCY-VAL-009).
	Merge(ctx context.Context, order MergeOrder) (mergeSHA string, err error)
	// OpenPullRequest opens a pull request of branch, at head, onto base, or returns the one
	// already open for that branch: calling it again never opens a second (LUCY-VAL-005).
	// decisionSeq names the push decision for that branch and head.
	OpenPullRequest(ctx context.Context, repo, branch, head, base, title, body string, decisionSeq int64) (number int, err error)
	// Texts returns the pull request's body and every commit message on it (LUCY-VAL-009).
	Texts(ctx context.Context, repo string, number int) (body string, commits []string, err error)
	// ClosedIssues returns the repository's issues the pull request's merge closed.
	ClosedIssues(ctx context.Context, repo string, number int) ([]int, error)
	// ReopenIssue reopens one of the repository's issues.
	ReopenIssue(ctx context.Context, repo string, issue int, decisionSeq int64) error
	// UpdateBranch merges the pull request's base into its branch, only if its head is still head
	// (ErrHeadMoved otherwise), and returns the new head (D15).
	UpdateBranch(ctx context.Context, repo string, number int, head string, decisionSeq int64) (newHead string, err error)
}

// Proofs checks, before the Tower merges a pull request, lucy's signed proof of its exact head
// (LUCY-VAL-007): the merge gates policy.MergeGates names, each passed or failed with why in lucy's
// words. A pull request without a lucy proof never merges through lucy.
type Proofs interface {
	MergeGates(ctx context.Context, org, project, head string) ([]policy.Gate, error)
}

// Takeover is the takeover gate's merge check (D17): why the takeover record refuses a merge of a
// flight of class on org's Runway project under posture, "" when it lets it through. A local
// fixture passes. The Tower records its answer as the merge's takeover fact (rule merge.takeover):
// a merge without it never merges.
type Takeover interface {
	MergeRefusal(ctx context.Context, org, project, class string, posture policy.Posture) (string, error)
}

// Supervisor proposes how to settle what the Tower's rules leave to a person (LUCY-RUN-010). It
// proposes only and never acts: the Tower records every proposal and shows it beside the question,
// and under every posture only the owner's words answer it and close the decision (corpus rule
// channel-05). The owner may accept a proposal in one step, which is then the owner's answer.
type Supervisor interface {
	// ProposeAnswer proposes an answer to a Pilot's question, or returns false to leave it to the
	// owner. The question is untrusted Pilot output.
	ProposeAnswer(ctx context.Context, q Escalation) (Proposal, bool, error)
}

// Escalation is what a Supervisor is asked about: one flight's open question.
type Escalation struct {
	Org, Flight, Project string
	Session              string         // the Pilot session that asked, for Tower.Propose
	Goal                 string         // the flight's goal
	Posture              policy.Posture // the flight's posture
	Question             string         // the Pilot's question, untrusted
}

// Proposal is a Supervisor's proposed answer.
type Proposal struct {
	By     string // who proposed it: "supervisor/" and the supervisor's name, for example supervisor/rules
	Answer string
}

// MergeOrder is the one thing a Forge merges on (LUCY-VAL-009): a pull request, the head it may
// merge at, and the recorded policy decision that cleared it. Its fields are unexported, so only
// the Tower makes one, in its one merge function, from a cleared decision it recorded; any other
// value (the zero one) is not valid and every Forge refuses it. No other code path can merge.
type MergeOrder struct {
	repo     string
	number   int
	head     string
	decision int64
}

// Repo, Number, Head and Decision read an order.
func (o MergeOrder) Repo() string    { return o.repo }
func (o MergeOrder) Number() int     { return o.number }
func (o MergeOrder) Head() string    { return o.head }
func (o MergeOrder) Decision() int64 { return o.decision }

// Valid reports whether the order names a pull request, a head and a recorded decision.
func (o MergeOrder) Valid() bool {
	return o.repo != "" && o.number > 0 && o.head != "" && o.decision > 0
}

// ErrNoOrder is a Forge's refusal of a merge the Tower did not order.
var ErrNoOrder = errors.New("forge: no merge without the Tower's order from a recorded clearance")
