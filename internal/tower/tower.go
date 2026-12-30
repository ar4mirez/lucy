// Package tower is the Tower's flight state machine: it flies one flight (a task) from dispatch,
// through a Pilot session and its pull request, to a Clearance from the policy engine and the
// Takeoff (the merge), or grounds it.
//
// The machine is deterministic. It reads time only from its Clock, touches the outside world
// only through the Runtime and Forge seams (seams.go), and never sleeps or starts a goroutine: a
// driver calls Step, and each Step advances every flight that has news, in a fixed order. Every
// transition is an event appended to the event store before the Tower acts on it, and the
// Tower's state is a projection of those events, so a Tower opened on the same store after a
// restart carries on where the old one stopped (LUCY-EVT-002).
//
// Every merge passes the policy engine: the Tower builds the request and gathers the facts from
// the forge and its own records, appends the policy.decision event with its own clearance event
// in one transaction, and merges only on a recorded cleared decision, naming the head commit the
// decision was about (LUCY-POL-001, LUCY-POL-002).
//
// A Tower is not safe for concurrent use.
package tower

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ar4mirez/lucy/internal/closing"
	"github.com/ar4mirez/lucy/internal/converge"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/spec"
)

// Actors the Tower appends events as.
const (
	ActorDaemon = "daemon"
	ActorOwner  = "owner"
	ActorForge  = "forge" // a merge the forge reports that lucy did not perform
)

// State is where a flight is.
type State string

// Flight states. Takeoff and grounded are final.
const (
	StateDispatched State = "dispatched" // waiting for a Pilot session
	StateFlying     State = "flying"     // a Pilot is working
	StateAsking     State = "asking"     // the Pilot asked a question; waiting on the owner
	StateReview     State = "review"     // the pull request is open; waiting for checks and a clearance
	StateHolding    State = "holding"    // the clearance is holding: waiting on the owner's approval
	StateTakeoff    State = "takeoff"    // merged by lucy
	StateOutside    State = "outside"    // merged, but not by lucy, or by no one the forge can name
	StateGrounded   State = "grounded"   // ended without a merge
	StateReported   State = "reported"   // a research flight's Pilot reported its findings: the flight's delivery
	StatePushed     State = "pushed"     // a fixture flight delivered its branch to the local repository
)

// Final reports whether no event can follow in this state.
func (s State) Final() bool {
	return s == StateTakeoff || s == StateOutside || s == StateGrounded || s == StateReported || s == StatePushed
}

// Defaults for Config.
const (
	DefaultPollInterval = time.Minute
	DefaultPilotTimeout = 30 * time.Minute
	DefaultRunnerWait   = 5 * time.Minute // a queued run no runner has taken for this long is shown as waiting on the owner
	DefaultPatience     = 24 * time.Hour
	DefaultMaxRestarts  = 1
	maxTextBytes        = 1024 // a question or a reason kept in an event
	MaxMergeErrors      = 3    // consecutive errored merges of one clearance before the flight holds for the owner
	MaxGateErrors       = 3    // consecutive unavailable merge gates before the Tower stops checking them again on its own
)

// Config is what a Tower runs with. Store, Runtime, Forge and Clock are required;
// the store's registry must hold Payloads() and policy.DecisionRecord.
type Config struct {
	// Supervisor proposes answers to Pilot questions (LUCY-RUN-010); nil leaves every question to
	// the owner.
	Supervisor Supervisor
	Store      *eventstore.Store
	Runtime    Runtime
	Forge      Forge
	// Proofs checks the proof of a pull request's head before a merge (LUCY-VAL-007). Nil checks
	// none, so every merge holds.
	Proofs Proofs
	// Takeover is the takeover gate's merge check (D17). Nil checks none, so no merge is cleared.
	Takeover Takeover
	Clock    Clock

	PollInterval time.Duration // how often a driver should Step while a flight is active
	RunnerWait   time.Duration // a run no runner has taken for this long is flagged as waiting on the owner; it is never grounded for it
	PilotTimeout time.Duration // a Pilot with no activity for this long is stopped and the flight grounded
	Patience     time.Duration // a pull request with no change toward a clearance for this long grounds the flight
	MaxRestarts  int           // lost Pilot sessions the Tower replaces before grounding; 0 means DefaultMaxRestarts, -1 none

	// Backoff times a flight's retries after its step fails (converge's Backoff rule); zero values
	// take converge's defaults.
	Backoff converge.Options
	// Refusal, when set, reports a step error that no backoff would change (the daemon's stub
	// forge): the step does not count as failed, and Step does not return it.
	Refusal func(error) bool
	// RepositoryOf resolves the forge's owner/name for closing references. When absent, the
	// org/project pair names the repository, as it does in the simulation.
	RepositoryOf func(org, project string) (string, bool)
}

// Spec is what a flight is dispatched with.
type Spec struct {
	ID         string             // unique among the Tower's flights
	Org        string             // the airspace
	Project    string             // the runway
	Goal       string             // what the flight is for
	Base       string             // the branch to land on; "main" when empty
	Delivery   string             // where the result goes: DeliveryPullRequest or DeliveryReport
	Posture    policy.Posture     // the project's merge posture: how much the flight may do on its own
	Acceptance string             // the acceptance test: what must hold for the flight to be done
	Fixture    bool               // delivery ends at the branch in a local fixture
	Exceptions []policy.Exception // fixed-list categories the change touches
	Pipeline   *Pipeline          // how the flight is flown; nil flies it on the Tower's own defaults
	Closes     []int              // the issues its pull request closes (LUCY-VAL-009); none when empty
	Adopted    *Adoption          // a holder flight's pull request, set by Adopt only
	Class      string             // the task class (D17); empty for none
}

// strictness orders the postures: a stricter one needs more human word before a merge.
var strictness = map[policy.Posture]int{policy.PostureGreen: 0, policy.PostureOwner: 1, policy.PostureClient: 2}

// Stricter reports whether posture a needs more human word before a merge than b: green, then
// owner, then client (the owner's word and the client's confirmation). An unknown a is never
// stricter, and any known a is stricter than an unknown b.
func Stricter(a, b policy.Posture) bool {
	sa, oka := strictness[a]
	sb, okb := strictness[b]
	return oka && (!okb || sa > sb)
}

// Tighten moves a flight in flight to a stricter posture, recorded as PostureTightened with why;
// its next merge is decided again under it. It does nothing, and reports false, for a final
// flight or for a posture that is not stricter than the flight's: a flight is never loosened.
func (t *Tower) Tighten(ctx context.Context, id string, to policy.Posture, why string) (bool, error) {
	f, ok := t.flights[id]
	if !ok {
		return false, fmt.Errorf("tower: no flight %q", id)
	}
	if f.state.Final() || !Stricter(to, f.spec.Posture) {
		return false, nil
	}
	return true, t.record(ctx, f, ActorDaemon, PostureTightened{From: f.spec.Posture, To: to, Reason: capText(why)})
}

// OnTimeoutAbort is the one approval timeout action the Tower flies: it grounds the flight. A
// timeout never approves a merge.
const OnTimeoutAbort = "abort"

// DeliveryPullRequest is the delivery path of a ship flight: a pull request against the runway's
// base branch.
const DeliveryPullRequest = "pull-request"

// DeliveryReport is the delivery path of a research flight (a scout): its Pilot's report, for the
// owner to read. The flight opens no branch or pull request and merges nothing; its runs are never
// cleared to push (LUCY-SPEC-012).
const DeliveryReport = "report"

// DeliveryValidate is a holder flight's validation-only run's delivery: lucy check and the review
// on the pull request's head, then lucy's proof of that head when they pass. No Pilot works in it
// and nothing is pushed: it proves a head lucy did not make, as the merge needs (D15).
const DeliveryValidate = "validate"

// MaxReportBytes caps a research flight's report as it is kept: untrusted text, shown escaped,
// never given to another Pilot or treated as an instruction.
const MaxReportBytes = 16 << 10

// ErrNotReady refuses to dispatch a flight that is not ready (LUCY-SPEC-012).
var ErrNotReady = errors.New("tower: the flight is not ready to dispatch")

// Readiness returns what s lacks before it may be dispatched, in a fixed order, empty when it is
// ready: a goal, a delivery path (its runway and a delivery the Tower flies), an autonomy posture
// stated rather than assumed, and an acceptance test (LUCY-SPEC-012).
func Readiness(s Spec) []string {
	var missing []string
	if strings.TrimSpace(s.Goal) == "" {
		missing = append(missing, "a goal")
	}
	switch {
	case s.Project == "":
		missing = append(missing, "a delivery path (its runway)")
	case s.Delivery == "":
		missing = append(missing, "a delivery path (pull-request or report)")
	case s.Delivery != DeliveryPullRequest && s.Delivery != DeliveryReport:
		missing = append(missing, fmt.Sprintf("a delivery path the Tower flies (pull-request or report, not %q)", s.Delivery))
	}
	switch s.Posture {
	case policy.PostureOwner, policy.PostureGreen, policy.PostureClient:
	case "":
		missing = append(missing, "an autonomy posture (owner, green or client)")
	default:
		missing = append(missing, fmt.Sprintf("a known autonomy posture (owner, green or client, not %q)", s.Posture))
	}
	if strings.TrimSpace(s.Acceptance) == "" {
		missing = append(missing, "an acceptance test")
	}
	return missing
}

// Status is a flight as the Tower sees it.
type Status struct {
	Goal       string // what the flight is for: its dispatch's, or the owner's latest re-specification's
	Acceptance string // the flight's acceptance test, for a review's context (LUCY-VAL-003); the owner's latest re-specification's when there is one
	// RespecifiedBy and RespecifiedAt are who last re-specified the flight's goal and acceptance
	// (task.respecified), and when; empty and zero when none did.
	RespecifiedBy string
	RespecifiedAt time.Time
	SpecRevision  int64 // the sequence of the latest task.respecified, or zero at dispatch
	Closes        []int // the issues its pull request closes (LUCY-VAL-009)
	// IssuesPending is set after its takeoff until the issues its merge closed are checked.
	IssuesPending bool
	// Outcome, Rule and Why are its last merge decision's (LUCY-VAL-009): empty before one.
	Outcome            policy.Outcome
	Rule               string
	Why                string
	ID                 string
	Org                string
	Project            string
	Posture            policy.Posture // the posture it was dispatched under, as recorded in its task.dispatched
	State              State
	Session            string
	Generation         int
	Question           string // when asking
	PR                 int
	Observed           PullRequest // the pull request's last recorded facts
	Reason             string      // when grounded; when holding after its merges failed, the last merge error, or its merge gates unavailable, why; when outside, the attribution
	Report             string      // when reported: the research Pilot's report, untrusted, at most MaxReportBytes
	Adopted            *Adoption   // a holder flight's adopted pull request; nil for a flight lucy's Pilot works
	Class              string      // the task class its dispatch recorded; empty for none
	Branch, PushedHead string      // the last confirmed push recorded by a Pilot exit
	Validating         string      // a holder flight's head a validation-only run is proving now; empty when none
	Since              time.Time   // when the flight entered its state
	StepError          string      // why its last step failed; empty after a clean step
	// Waiting says, when the flight's run is queued and no runner has taken it for Config.RunnerWait,
	// that the flight waits on the owner to start a runner. The run stays queued and is leased as
	// soon as a runner appears; nothing grounds the flight meanwhile. Empty otherwise.
	Waiting string

	// ProposalID, ProposedBy and Proposed are a supervisor's proposed answer to the open question:
	// a suggestion, waiting on the owner's answer (LUCY-RUN-010). The id is "p" and the stream
	// version of its task.answer_proposed, so a newer proposal has a new id.
	// ProposalTruncated is set when Proposed was cut short: it cannot be accepted as it is.
	ProposalID        string
	ProposedBy        string
	Proposed          string
	ProposalTruncated bool

	Failures int       // its consecutive failed steps
	RetryAt  time.Time // when it is stepped again after a failed step; zero after a clean one
}

type flight struct {
	waiting string
	spec    Spec
	// respecBy and respecAt are the last task.respecified's caller and time.
	respecBy     string
	respecAt     time.Time
	specRevision int64
	stream       string
	version      int64

	state      State
	session    string
	generation int
	lost       int // sessions lost so far
	// prevEnd is how the last Pilot session ended when the flight was dispatched again: the need
	// it ended needs_owner with, or ContinuesLost (from the log). answers is what the owner has
	// said since the flight began (in memory only): the next Pilot is told it (Guidance).
	prevEnd    string
	answers    []ownerAnswer
	report     string // when reported: the research Pilot's report, untrusted
	updatedFor string // a holder flight's last branch update: the head and base it was asked for
	// refreshHead is set while a refresh run of the open pull request is due or live: the head it
	// starts at. refreshedFor is the head and base the last one was recorded for, so each pair is
	// refreshed once. ownHeads are the heads lucy pushed or proved for the flight.
	refreshHead, refreshedFor string
	refreshFullReview         bool
	refreshConflict           bool
	ownHeads                  map[string]bool
	// validating is the flight's live validation-only run, of validatingHead; validatedFor the
	// last head one ended for, which is never validated again.
	validating, validatingHead, validatedFor string
	validatingSince                          time.Time
	question                                 string
	need                                     string         // set while the Tower, not the Pilot, asks: what the harness needs the owner for
	proposal                                 AnswerProposed // the supervisor's proposal for the open question, when it made one
	proposalID                               string         // the proposal's id: "p" and the stream version of its task.answer_proposed
	supervised                               bool           // the supervisor was asked about the current question, in memory: it is asked once
	progress                                 time.Time      // the Pilot's last progress: started or answered
	since                                    time.Time
	branch, pushedHead                       string
	pr                                       int
	observed                                 PullRequest
	observedAt                               time.Time // when the facts last changed
	approvals                                []policy.Approval
	cleared                                  string // the inputs the last clearance was decided on
	decision                                 Cleared
	unmerged                                 bool      // the last event is a cleared decision whose merge did not reach the forge, or failed with an error
	mergeErrs                                int       // consecutive errored merges since the last clearance or observation
	mergeAt                                  time.Time // when the last errored merge was recorded
	gateErrs                                 int       // consecutive clearances whose merge gates were unavailable
	handedBack                               bool
	checked                                  bool         // after its takeoff: the issues its merge closed were checked (LUCY-VAL-009)
	reopened                                 map[int]bool // the issues lucy reopened, or tried to, after its merge
	gateAt                                   time.Time    // when the last of them was recorded
	reason                                   string

	// The flight's step backoff, kept in memory only: a restarted Tower retries every flight at once.
	noRunner bool // the queued run has had no runner for Config.RunnerWait; rebuilt by the next poll after a restart
	stepErr  error
	failures int
	stepAt   time.Time
	// Failed Pilot starts since the last start, from the log: the start backoff, kept across restarts.
	startFails int
	startErr   string
	startAt    time.Time // when the last start failed
}

// Tower flies flights.
type Tower struct {
	cfg     Config
	flights map[string]*flight
	order   []string // flight ids, sorted, so every Step visits them in the same order
}

// New returns a Tower on cfg's store, with every flight rebuilt from the log.
func New(ctx context.Context, cfg Config) (*Tower, error) {
	if cfg.Store == nil || cfg.Runtime == nil || cfg.Forge == nil || cfg.Clock == nil {
		return nil, errors.New("tower: Config needs a Store, a Runtime, a Forge and a Clock")
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	if cfg.RunnerWait <= 0 {
		cfg.RunnerWait = DefaultRunnerWait
	}
	if cfg.PilotTimeout <= 0 {
		cfg.PilotTimeout = DefaultPilotTimeout
	}
	if cfg.Patience <= 0 {
		cfg.Patience = DefaultPatience
	}
	switch {
	case cfg.MaxRestarts == 0:
		cfg.MaxRestarts = DefaultMaxRestarts
	case cfg.MaxRestarts < 0:
		cfg.MaxRestarts = 0
	}
	t := &Tower{cfg: cfg, flights: map[string]*flight{}}
	err := cfg.Store.Replay(ctx, 0, func(e eventstore.Event) error {
		if !strings.HasPrefix(e.Stream, streamPrefix) {
			return nil
		}
		p, err := cfg.Store.Registry().Decode(e)
		if err != nil {
			return err
		}
		f := t.flights[streamID(e.Stream)]
		if f == nil {
			d, ok := p.(Dispatched)
			if !ok {
				return fmt.Errorf("tower: stream %s does not start with %s", e.Stream, Dispatched{}.EventType())
			}
			f = t.add(streamID(e.Stream), d)
		}
		f.version = e.StreamVersion
		f.apply(e, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tower: rebuild: %w", err)
	}
	return t, nil
}

const streamPrefix = "task/"

// FlightClass reads, from store, the task class org's flight was dispatched with (D17): "" for
// none, and false when the log holds no such flight. It reads the log, not a Tower, so it needs no
// Tower's lock.
func FlightClass(ctx context.Context, store interface {
	ReadStream(context.Context, string, int64, int) ([]eventstore.Event, error)
	Registry() *eventstore.Registry
}, org, flight string) (string, bool, error) {
	evs, err := store.ReadStream(ctx, streamPrefix+org+"/"+flight, 0, 1)
	if err != nil || len(evs) == 0 {
		return "", false, err
	}
	d, err := eventstore.DecodeAs[Dispatched](store.Registry(), evs[0])
	if err != nil {
		return "", false, err
	}
	return d.Class, true, nil
}

// streamID is the flight id of a stream "task/<org>/<id>".
func streamID(stream string) string {
	rest := strings.TrimPrefix(stream, streamPrefix)
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[i+1:]
	}
	return rest
}

func (t *Tower) add(id string, d Dispatched) *flight {
	f := &flight{
		spec: Spec{ID: id, Org: d.Org, Project: d.Project, Goal: d.Goal, Base: d.Base, Posture: d.Posture,
			Exceptions: d.Exceptions, Delivery: d.Delivery, Acceptance: d.Acceptance, Fixture: d.Fixture, Pipeline: d.Pipeline, Closes: d.Closes, Adopted: d.Adopted, Class: d.Class},
		stream: streamPrefix + d.Org + "/" + id,
	}
	t.flights[id] = f
	t.order = append(t.order, id)
	slices.Sort(t.order)
	return f
}

// Dispatch starts a flight. Its Pilot starts on the next Step.
func (t *Tower) Dispatch(ctx context.Context, s Spec) error {
	if s.Adopted != nil {
		return errors.New("tower: a holder flight is dispatched by Adopt only")
	}
	return t.dispatch(ctx, s)
}

func (t *Tower) dispatch(ctx context.Context, s Spec) error {
	if s.ID == "" || s.Org == "" {
		return errors.New("tower: a flight needs an id and an org")
	}
	if missing := Readiness(s); len(missing) > 0 {
		return fmt.Errorf("%w: it needs %s", ErrNotReady, strings.Join(missing, ", "))
	}
	if strings.ContainsAny(s.ID+s.Org, "/#") {
		return errors.New("tower: a flight id or org may not contain '/' or '#'")
	}
	if _, ok := t.flights[s.ID]; ok {
		return fmt.Errorf("tower: flight %q exists", s.ID)
	}
	if s.Base == "" {
		s.Base = "main"
	}
	if p := s.Pipeline; p != nil {
		switch {
		case p.MaxRestarts < 0:
			return errors.New("tower: a Pipeline's restarts cannot be negative")
		case p.ApprovalTimeout < 0:
			return errors.New("tower: a Pipeline's approval timeout cannot be negative")
		case p.ApprovalTimeout > 0 && p.OnTimeout != OnTimeoutAbort:
			return fmt.Errorf("tower: a Pipeline's approval timeout action %q is not abort; a timeout never approves a merge", p.OnTimeout)
		case p.ApprovalTimeout == 0 && p.OnTimeout != "":
			return errors.New("tower: a Pipeline names an approval timeout action without a timeout")
		}
	}
	d := Dispatched{Org: s.Org, Project: s.Project, Goal: s.Goal, Base: s.Base, Posture: s.Posture, Exceptions: s.Exceptions,
		Delivery: s.Delivery, Acceptance: capText(s.Acceptance), Fixture: s.Fixture, Pipeline: s.Pipeline, Closes: s.Closes, Adopted: s.Adopted, Class: s.Class}
	evs, err := t.cfg.Store.Append(ctx, streamPrefix+s.Org+"/"+s.ID, eventstore.NoStream, ActorDaemon, d)
	if err != nil {
		return err
	}
	f := t.add(s.ID, d)
	f.version = evs[0].StreamVersion
	f.apply(evs[0], d)
	return nil
}

// ErrNotAdoptable refuses to adopt a pull request: one the forge cannot show, already merged, opened
// by an author its Runway does not allow, onto another branch than the Runway's base, or held by
// another flight, or whose holder flight's id is already taken.
var ErrNotAdoptable = errors.New("tower: the pull request cannot be adopted")

// Adopt dispatches a holder flight for pull request pr of the flight's runway: one lucy did not
// open, by the owner's word only, never on its own (D15). The forge must show it open onto s.Base
// and opened by one of authors, the Runway's allowed bots (exact account names, ignoring case),
// and no other flight may hold it. The flight has no Pilot: the Tower watches the pull request as
// its own, and it merges only as any flight's does, on a cleared merge decision of its exact head.
// s.Goal and s.Acceptance default to the holder's; nothing is recorded on a refusal.
func (t *Tower) Adopt(ctx context.Context, s Spec, pr int, authors []string) error {
	if pr <= 0 {
		return fmt.Errorf("%w: a pull request number is positive", ErrNotAdoptable)
	}
	if f, ok := t.flights[s.ID]; ok {
		return fmt.Errorf("%w: flight %s exists, %s", ErrNotAdoptable, s.ID, f.state)
	}
	repo := s.Org + "/" + s.Project
	for _, f := range t.flights {
		if !f.state.Final() && f.repo() == repo && f.pr == pr {
			return fmt.Errorf("%w: flight %s holds %s#%d", ErrNotAdoptable, f.spec.ID, repo, pr)
		}
	}
	if r, ok := t.cfg.Forge.(Refresher); ok {
		r.Refresh(repo, pr) // the owner asks now: not an earlier read, nor its error
	}
	facts, err := t.cfg.Forge.PullRequest(ctx, repo, pr)
	if err != nil {
		return fmt.Errorf("%w: the forge did not show %s#%d: %w", ErrNotAdoptable, repo, pr, err)
	}
	base := s.Base
	if base == "" {
		base = "main"
	}
	allowed := false
	for _, a := range authors {
		allowed = allowed || (facts.Author != "" && strings.EqualFold(a, facts.Author))
	}
	switch {
	case facts.Merged:
		return fmt.Errorf("%w: %s#%d is merged", ErrNotAdoptable, repo, pr)
	case !allowed:
		return fmt.Errorf("%w: %s#%d was opened by %q, not by an author runway %s allows", ErrNotAdoptable, repo, pr, oneLine(capText(facts.Author)), s.Project)
	case facts.BaseRef != base:
		return fmt.Errorf("%w: %s#%d targets %q, not the runway's base %q", ErrNotAdoptable, repo, pr, oneLine(capText(facts.BaseRef)), base)
	case facts.HeadSHA == "":
		return fmt.Errorf("%w: the forge shows no head for %s#%d", ErrNotAdoptable, repo, pr)
	}
	if strings.TrimSpace(s.Goal) == "" {
		s.Goal = fmt.Sprintf("hold %s's pull request #%d until it merges", facts.Author, pr)
	}
	if strings.TrimSpace(s.Acceptance) == "" {
		s.Acceptance = "its checks pass on its head, and lucy's proof of that head verifies"
	}
	s.Delivery, s.Base = DeliveryPullRequest, base
	s.Adopted = &Adoption{PR: pr, Author: facts.Author, Head: facts.HeadSHA, Branch: facts.HeadRef}
	return t.dispatch(ctx, s)
}

// Flight returns a flight's status.
func (t *Tower) Flight(id string) (Status, bool) {
	f, ok := t.flights[id]
	if !ok {
		return Status{}, false
	}
	return f.status(t.cfg.Backoff), true
}

// Flights returns every flight's status, sorted by id.
func (t *Tower) Flights() []Status {
	out := make([]Status, 0, len(t.order))
	for _, id := range t.order {
		out = append(out, t.flights[id].status(t.cfg.Backoff))
	}
	return out
}

func (f *flight) status(b converge.Options) Status {
	s := Status{Goal: f.spec.Goal, Acceptance: f.spec.Acceptance, RespecifiedBy: f.respecBy, RespecifiedAt: f.respecAt, SpecRevision: f.specRevision, Closes: f.spec.Closes, ID: f.spec.ID, Org: f.spec.Org, Project: f.spec.Project, Posture: f.spec.Posture, State: f.state, Session: f.session, Generation: f.generation, Question: f.question,
		PR: f.pr, Observed: f.observed, Reason: f.reason, Since: f.since, Failures: f.failures, RetryAt: f.stepAt, IssuesPending: f.issuesPending(),
		Outcome: f.decision.Outcome, Rule: f.decision.Rule, Why: f.decision.Reason, Report: f.report, Adopted: f.spec.Adopted, Class: f.spec.Class, Validating: f.validatingHead, Branch: f.branch, PushedHead: f.pushedHead}
	if f.stepErr != nil {
		s.StepError = f.stepErr.Error()
	}
	if f.state == StateFlying {
		s.Waiting = f.waiting
		if f.noRunner {
			s.Waiting = NoRunnerText(f.spec.Org, f.session)
		}
	}
	if f.state == StateAsking && f.proposal.By != "" {
		s.ProposalID, s.ProposedBy, s.Proposed, s.ProposalTruncated = f.proposalID, f.proposal.By, f.proposal.Answer, f.proposal.Truncated
	}
	if f.state == StateDispatched && f.startFails > 0 && f.stepErr == nil {
		s.StepError, s.Failures, s.RetryAt = "the Pilot did not start: "+f.startErr, f.startFails, f.startRetryAt(b)
	}
	return s
}

// startRetryAt is when a flight whose Pilot start failed is started again: its backoff, doubling
// with each consecutive failure, after the last one, from recorded times. Zero when none failed.
func (f *flight) startRetryAt(b converge.Options) time.Time {
	if f.startFails == 0 {
		return time.Time{}
	}
	return f.startAt.Add(b.Backoff(f.startFails))
}

// NextWake returns when a driver should Step again: one poll interval from now while any flight
// is active, or sooner when a flight's backoff ends first, and false when every flight is final.
func (t *Tower) NextWake() (time.Time, bool) {
	now := t.cfg.Clock.Now()
	next, active := now.Add(t.cfg.PollInterval), false
	for _, id := range t.order {
		f := t.flights[id]
		if f.state.Final() && !f.issuesPending() {
			continue
		}
		active = true
		if f.stepAt.After(now) && f.stepAt.Before(next) {
			next = f.stepAt
		}
		if at := f.startRetryAt(t.cfg.Backoff); f.state == StateDispatched && at.After(now) && at.Before(next) {
			next = at
		}
	}
	if !active {
		return time.Time{}, false
	}
	return next, true
}

// FlightError is a flight's failed step. The flight is not stepped again until RetryAt, whatever
// wakes the Tower: its backoff doubles with each consecutive failure, and a clean step resets it.
type FlightError struct {
	Flight   string
	Err      error
	Failures int           // consecutive failed steps, this one included
	Backoff  time.Duration // how long until it is stepped again
	RetryAt  time.Time
}

func (e *FlightError) Error() string { return fmt.Sprintf("tower: flight %s: %v", e.Flight, e.Err) }

func (e *FlightError) Unwrap() error { return e.Err }

// Step advances every active flight once, in id order, but a flight still in its backoff after a
// failed step. It returns a *FlightError for each flight whose step failed (joined); the other
// flights still step, on their own schedule.
func (t *Tower) Step(ctx context.Context) error {
	var errs []error
	for _, id := range t.order {
		f := t.flights[id]
		if f.state.Final() && !f.issuesPending() || t.cfg.Clock.Now().Before(f.stepAt) {
			continue
		}
		err := t.step(ctx, f)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || (t.cfg.Refusal != nil && t.cfg.Refusal(err)) {
			f.stepErr, f.failures, f.stepAt = nil, 0, time.Time{}
			continue
		}
		f.failures++
		backoff := t.cfg.Backoff.Backoff(f.failures)
		f.stepErr, f.stepAt = err, t.cfg.Clock.Now().Add(backoff)
		errs = append(errs, &FlightError{Flight: id, Err: err, Failures: f.failures, Backoff: backoff, RetryAt: f.stepAt})
	}
	return errors.Join(errs...)
}

func (t *Tower) step(ctx context.Context, f *flight) error {
	switch f.state {
	case StateDispatched:
		return t.startPilot(ctx, f)
	case StateFlying, StateAsking:
		if f.need != "" { // the Tower's own question: no session to watch until the owner answers
			if f.refreshHead != "" {
				return t.watchRefreshAsk(ctx, f)
			}
			return nil
		}
		return t.watchPilot(ctx, f)
	case StateReview, StateHolding:
		return t.watchPR(ctx, f)
	case StateTakeoff:
		if f.issuesPending() {
			return t.checkIssues(ctx, f)
		}
	}
	return nil
}

// ErrStartRefused is a Runtime's refusal to start a Pilot that no retry would change: a request it
// will never accept. The Tower grounds the flight on it. Any other start error is taken as
// transient (an outage of the runner protocol or the store): the flight stays dispatched and its
// start is retried on its own backoff (LUCY-SPEC-008).
var ErrStartRefused = errors.New("tower: the runtime refuses to start this Pilot")

// startPilot starts the flight's next Pilot generation. A start that fails is recorded as
// task.pilot_start_failed and retried on the start backoff those recorded times give
// (startRetryAt), and only a refusal (ErrStartRefused) grounds the flight. A generation started
// but not recorded, because the daemon stopped in between, is started again after the restart: the
// runner protocol (runner.Runtime) returns the run it already queued, and fences any older live run
// of the flight before it queues a new one, so a flight never has two live sessions (LUCY-RUN-004).
func (t *Tower) startPilot(ctx context.Context, f *flight) error {
	if t.cfg.Clock.Now().Before(f.startRetryAt(t.cfg.Backoff)) {
		return nil // backing off after a failed start
	}
	gen := f.generation + 1
	req := PilotRequest{Flight: f.spec.ID, Org: f.spec.Org, Project: f.spec.Project,
		Goal: f.spec.Goal, Base: f.spec.Base, Generation: gen, Delivery: f.spec.Delivery,
		Continues: f.prevEnd, Guidance: f.guidance()}
	if f.refreshHead != "" {
		if moot, err := t.refreshMoot(ctx, f); moot || err != nil {
			return err
		}
		req.Head, req.PR, req.Refresh, req.FullReview = f.refreshHead, f.pr, f.branch, f.refreshFullReview
	}
	session, err := t.cfg.Runtime.Start(ctx, req)
	if errors.Is(err, ErrStartRefused) {
		if f.refreshHead != "" { // the pull request stands: the owner decides, nothing is grounded
			return t.record(ctx, f, ActorDaemon, f.askRefresh("The run could not start: "+capText(err.Error())))
		}
		return t.record(ctx, f, ActorDaemon, Grounded{Reason: GroundStartFailed, Detail: capText(err.Error())})
	}
	if err != nil {
		return t.record(ctx, f, ActorDaemon, PilotStartFailed{Generation: gen, Error: capText(err.Error())})
	}
	return t.record(ctx, f, ActorDaemon, PilotStarted{Session: session, Generation: gen})
}

func (t *Tower) watchPilot(ctx context.Context, f *flight) error {
	rep, err := t.cfg.Runtime.Poll(ctx, f.session)
	if err != nil {
		return err // no news; the timeout still applies on the next step
	}
	exited := func(exit string, pr int, reason string) PilotExited {
		return PilotExited{Session: f.session, Generation: f.generation, Exit: exit, PR: pr, Reason: capText(reason)}
	}
	f.noRunner = false
	f.waiting = rep.Waiting
	switch rep.State {
	case PilotQueued:
		// No runner has taken the run. That is the owner's to fix, not the flight's failure: the run
		// stays queued, so a runner that appears leases it, and nothing times out into a grounding.
		if rep.Waiting != "" {
			f.progress = t.cfg.Clock.Now() // the wait for a runner starts once the policy lets the run go
		}
		f.noRunner = rep.Waiting == "" && f.state == StateFlying && t.cfg.Clock.Now().Sub(f.progress) >= t.cfg.RunnerWait
	case PilotRunning:
		last := f.progress
		if rep.Activity.After(last) {
			last = rep.Activity
		}
		if f.state == StateFlying && t.cfg.Clock.Now().Sub(last) >= t.cfg.PilotTimeout {
			if err := t.cfg.Runtime.Stop(ctx, f.session); err != nil {
				return err
			}
			stopped := exited(ExitStopped, 0, "no progress within the Pilot timeout")
			if f.refreshHead != "" {
				return t.record(ctx, f, ActorDaemon, stopped, f.askRefresh("The Pilot made no progress for "+t.cfg.PilotTimeout.String()+"."))
			}
			return t.record(ctx, f, ActorDaemon, stopped,
				Grounded{Reason: GroundTimeout, Detail: "the Pilot made no progress for " + t.cfg.PilotTimeout.String()})
		}
	case PilotAsking:
		if q := capText(rep.Question); f.state != StateAsking || f.question != q {
			if err := t.record(ctx, f, ActorDaemon, PilotAsked{Session: f.session, Question: q}); err != nil {
				return err
			}
		}
		return t.supervise(ctx, f) // in the same step, so the owner sees the proposal with the question
	case PilotDone:
		if f.refreshHead != "" {
			// The push gate pushed the merge to the pull request's own branch: no pull request is
			// opened.
			if rep.Branch != f.branch || rep.Commit == "" || rep.Commit == f.refreshHead {
				const reason = "finished without pushing a new commit to the pull request's branch"
				return t.record(ctx, f, ActorDaemon, exited(ExitFailed, 0, reason), f.askRefresh("The run "+reason+"."))
			}
			ev := exited(ExitDone, f.pr, "")
			ev.Branch, ev.Commit = rep.Branch, rep.Commit
			return t.record(ctx, f, ActorDaemon, ev)
		}
		if f.spec.Delivery == DeliveryReport {
			return t.reported(ctx, f, rep)
		}
		if f.spec.Fixture {
			if rep.PR != 0 || rep.Branch == "" || rep.Commit == "" {
				const reason = "the Pilot finished without a pushed fixture branch"
				return t.record(ctx, f, ActorDaemon, exited(ExitFailed, 0, reason), Grounded{Reason: GroundPilotFailed, Detail: reason})
			}
			ev := exited(ExitDone, 0, "")
			ev.Branch, ev.Commit = rep.Branch, rep.Commit
			return t.record(ctx, f, ActorDaemon, ev)
		}
		if rep.PR <= 0 && rep.Branch != "" {
			// lucy pushed the run's cleared commit: the Tower opens the pull request from its branch.
			base := f.spec.Base
			if base == "" {
				base = "main"
			}
			title, body := PullRequestText(f.spec.Goal, f.spec.Acceptance, rep.Commit, f.spec.Closes)
			pr, err := t.cfg.Forge.OpenPullRequest(ctx, f.repo(), rep.Branch, rep.Commit, base, title, body, rep.PushDecisionSeq)
			if err != nil {
				return err
			}
			ev := exited(ExitDone, pr, "")
			ev.Branch, ev.Commit = rep.Branch, rep.Commit
			return t.record(ctx, f, ActorDaemon, ev)
		}
		if rep.PR <= 0 {
			return t.record(ctx, f, ActorDaemon, exited(ExitFailed, 0, "finished without a pull request"),
				Grounded{Reason: GroundPilotFailed, Detail: "the Pilot finished without a pull request"})
		}
		return t.record(ctx, f, ActorDaemon, exited(ExitDone, rep.PR, ""))
	case PilotFailed:
		if f.refreshHead != "" {
			return t.record(ctx, f, ActorDaemon, exited(ExitFailed, 0, rep.Reason),
				f.askRefresh("The run failed. Why is in its events: lucy events --run "+f.spec.Org+"/"+f.session+"."))
		}
		return t.record(ctx, f, ActorDaemon, exited(ExitFailed, 0, rep.Reason), Grounded{Reason: GroundPilotFailed})
	case PilotNeedsOwner:
		if f.refreshHead != "" {
			what := "The run ended needing the owner (" + rep.Need + "). Why is in its events: lucy events --run " + f.spec.Org + "/" + f.session + "."
			if rep.Need == harnessNeed {
				what = ownerNeedQuestion(f.spec.Org, rep.Runner, f.session, rep.Need)
			}
			q := f.askRefresh(what)
			q.Need = rep.Need
			return t.record(ctx, f, ActorDaemon, exited(ExitNeedsOwner, 0, rep.Need), q)
		}
		return t.record(ctx, f, ActorDaemon, exited(ExitNeedsOwner, 0, rep.Need),
			PilotAsked{Session: f.session, Question: ownerNeedQuestion(f.spec.Org, rep.Runner, f.session, rep.Need), Need: rep.Need})
	case PilotEscalated:
		return t.record(ctx, f, ActorDaemon, exited(ExitEscalated, 0, rep.Need))
	case PilotHandoff:
		return t.record(ctx, f, ActorDaemon, exited(ExitHandoff, 0, rep.Reason))
	case PilotLost:
		if f.lost < t.maxRestarts(f) {
			return t.record(ctx, f, ActorDaemon, exited(ExitLost, 0, ""))
		}
		if f.refreshHead != "" {
			return t.record(ctx, f, ActorDaemon, exited(ExitLost, 0, ""),
				f.askRefresh(fmt.Sprintf("%d Pilot sessions were lost.", f.lost+1)))
		}
		return t.record(ctx, f, ActorDaemon, exited(ExitLost, 0, ""),
			Grounded{Reason: GroundPilotLost, Detail: fmt.Sprintf("%d Pilot sessions lost", f.lost+1)})
	default:
		return fmt.Errorf("the runtime reported an unknown Pilot state %q", rep.State)
	}
	return nil
}

// reported ends a research flight on its Pilot's report: the flight's delivery. A research Pilot
// that reports a pull request or a push, or no report at all, grounds the flight: its delivery is a
// report and nothing else.
func (t *Tower) reported(ctx context.Context, f *flight, rep PilotReport) error {
	exited := func(exit, reason string) PilotExited {
		return PilotExited{Session: f.session, Generation: f.generation, Exit: exit, Reason: capText(reason)}
	}
	switch {
	case rep.PR > 0 || rep.Branch != "" || rep.Commit != "":
		return t.record(ctx, f, ActorDaemon, exited(ExitFailed, "a research flight delivers a report, never a push or a pull request"),
			Grounded{Reason: GroundPilotFailed, Detail: "the research Pilot reported a push or a pull request; a research flight delivers a report only"})
	case strings.TrimSpace(rep.Report) == "":
		return t.record(ctx, f, ActorDaemon, exited(ExitFailed, "finished without a report"),
			Grounded{Reason: GroundPilotFailed, Detail: "the research Pilot finished without a report"})
	}
	return t.record(ctx, f, ActorDaemon, exited(ExitDone, ""), Reported{Session: f.session, Report: capBytes(rep.Report, MaxReportBytes)})
}

func (t *Tower) watchPR(ctx context.Context, f *flight) error {
	pr, err := t.cfg.Forge.PullRequest(ctx, f.repo(), f.pr)
	if err != nil {
		return err
	}
	if pr != f.observed {
		if err := t.record(ctx, f, ActorDaemon, PRObserved{pr}); err != nil {
			return err
		}
	}
	if pr.Merged {
		// A merge the Tower was cleared for but did not record (the forge merged, then the call
		// failed or the daemon stopped) is the takeoff only when the forge says lucy's account
		// merged the cleared head; any other merge happened outside lucy and cites no clearance.
		if d := f.decision; pr.MergedBy != "" && pr.MergedBy == t.cfg.Forge.Identity(f.repo()) &&
			d.Outcome == policy.Cleared && d.HeadSHA == pr.HeadSHA {
			return t.record(ctx, f, ActorDaemon, Takeoff{PR: f.pr, HeadSHA: pr.HeadSHA, MergeSHA: pr.MergeSHA, DecisionSeq: d.DecisionSeq})
		}
		attribution := AttributionExternal
		if pr.MergedBy == "" {
			attribution = AttributionUnknown
		}
		return t.record(ctx, f, ActorForge, MergedOutside{PR: f.pr, HeadSHA: pr.HeadSHA, MergeSHA: pr.MergeSHA,
			MergedBy: pr.MergedBy, Attribution: attribution})
	}
	// A holder flight's pull request that fell behind its base is updated with it, once per head
	// and base, so its checks run on what it would merge into (D15).
	if f.spec.Adopted != nil && pr.Behind && !pr.Conflict && f.updatedFor != pr.HeadSHA+" "+pr.BaseSHA {
		return t.updateBranch(ctx, f, pr)
	}
	// A Pilot flight's pull request that fell behind its base, or conflicts with it, is brought up
	// to date by a new run of the flight (issues 283 and 284).
	if done, err := t.refreshStale(ctx, f, pr); done || err != nil {
		return err
	}
	if pr.Checks != policy.ChecksPending && pr.Checks != "" && !pr.Closed {
		// A merge the takeover gate refused is decided again once the gate lets it through: the
		// class was taken over again (D17).
		retake := f.decision.Rule == ruleMergeTakeover && f.decision.Outcome == policy.Denied && !t.takeoverRefuses(ctx, f)
		// A merge an earlier lucy denied only because its approvals were for an older head or base
		// is decided again: it now holds for the owner, with a decision to approve (issue 287).
		stale := f.decision.Outcome == policy.Denied && policy.StaleDenial(f.decision.Rule, f.decision.Reason)
		if f.clearanceKey() != f.cleared || retake || stale {
			if err := t.clearMerge(ctx, f); err != nil || f.spec.Adopted == nil {
				return err
			}
			return t.validateHeld(ctx, f, pr) // in the same step: the hold waits on lucy, not on the owner
		}
		// Merge gates that could not be evaluated are checked again, without the owner, each wait
		// double the last; gates that ran and failed wait for new facts or approvals.
		if f.state == StateHolding && f.gateErrs > 0 && f.gateErrs < MaxGateErrors &&
			!t.cfg.Clock.Now().Before(backoffAt(f.gateAt, f.gateErrs, t.cfg.PollInterval)) {
			return t.clearMerge(ctx, f)
		}
	}
	// A merge held for the owner past its Pipeline's approval timeout is grounded; a timeout never
	// approves it.
	if p := f.spec.Pipeline; f.state == StateHolding && f.decision.Outcome == policy.Holding && p != nil && p.ApprovalTimeout > 0 && p.OnTimeout == OnTimeoutAbort &&
		t.cfg.Clock.Now().Sub(f.since) >= p.ApprovalTimeout {
		return t.record(ctx, f, ActorDaemon, Grounded{Reason: GroundApprovalTimeout,
			Detail: "the merge held for the owner's approval for " + p.ApprovalTimeout.String() + "; a timeout never approves a merge"})
	}
	// A holder flight's head held only for want of lucy's proof is validated, once per head: lucy
	// check and the review on it, then lucy's proof of it when they pass (D15). lucy refresh starts
	// the same run for a Pilot flight's head.
	if f.validating != "" {
		return t.watchValidation(ctx, f)
	}
	if f.spec.Adopted != nil {
		if err := t.validateHeld(ctx, f, pr); err != nil || f.validating != "" {
			return err
		}
	}
	if f.state == StateReview && t.cfg.Clock.Now().Sub(f.observedAt) >= t.cfg.Patience {
		return t.record(ctx, f, ActorDaemon, Grounded{Reason: GroundStalled,
			Detail: "the pull request made no progress toward a clearance for " + t.cfg.Patience.String()})
	}
	// A clearance whose merge never reached the forge (the daemon stopped in between) or failed
	// with an error is merged again: the facts are unchanged, and Merge names the cleared head.
	// Each errored merge doubles the wait before the next; after MaxMergeErrors the flight holds.
	if f.unmerged && !pr.Closed && f.decision.HeadSHA == pr.HeadSHA && !t.cfg.Clock.Now().Before(backoffAt(f.mergeAt, f.mergeErrs, t.cfg.PollInterval)) {
		if t.takeoverRefuses(ctx, f) {
			return t.clearMerge(ctx, f) // decided again: the takeover gate's refusal is recorded
		}
		return t.merge(ctx, f, f.decision)
	}
	return nil
}

// updateBranch asks the policy engine to update the holder flight's pull request with its base, at
// the head the Tower observed, records the decision, and on a clearance has the forge do it, only if
// that head is still the pull request's (D15). It records the outcome either way, so it is asked
// once per head and base.
func (t *Tower) updateBranch(ctx context.Context, f *flight, pr PullRequest) error {
	req := policy.Request{Actor: policy.Actor{ID: ActorDaemon, Role: policy.RoleDaemon}, Kind: policy.KindUpdateBranch,
		Target: policy.Target{Org: f.spec.Org, Project: f.spec.Project, Resource: "pr/" + strconv.Itoa(f.pr)},
		Inputs: []policy.Input{{Source: policy.SourceTask, Ref: f.stream}}}
	facts := policy.Facts{Adopted: true, HeadSHA: pr.HeadSHA, BaseRef: pr.BaseRef, BaseSHA: pr.BaseSHA}
	d, seq, err := t.Request(ctx, ActorDaemon, req, facts)
	if err != nil {
		return err
	}
	u := BranchUpdated{PR: f.pr, Head: pr.HeadSHA, BaseSHA: pr.BaseSHA, DecisionSeq: seq}
	if d.Outcome != policy.Cleared {
		u.Error = capText("the policy engine did not clear it: " + d.Reason)
	} else if head, err := t.cfg.Forge.UpdateBranch(ctx, f.repo(), f.pr, pr.HeadSHA, seq); err != nil {
		refused := errors.Is(err, ErrHeadMoved) || errors.Is(err, ErrConflict) || (t.cfg.Refusal != nil && t.cfg.Refusal(err))
		if !refused {
			return err // transient: the step is retried, and nothing is recorded
		}
		u.Error = capText(err.Error())
	} else {
		u.NewHead = head
	}
	return t.record(ctx, f, ActorDaemon, u)
}

// validateHeld starts a validation-only run of the holder flight's head when its merge holds only for
// want of lucy's proof of that head, its checks are green and that head was never validated.
func (t *Tower) validateHeld(ctx context.Context, f *flight, pr PullRequest) error {
	if d := f.decision; f.state == StateHolding && d.Rule == "merge.proof" && d.GatesUnavailable == "" && d.HeadSHA == pr.HeadSHA &&
		f.validatedFor != pr.HeadSHA && f.validating == "" && pr.Checks == policy.ChecksGreen {
		return t.startValidation(ctx, f, pr.HeadSHA, false)
	}
	return nil
}

// startValidation starts a validation-only run of head for the flight (D15): no Pilot, no
// push. A refused start ends it at once, recorded; any other start error is retried.
func (t *Tower) startValidation(ctx context.Context, f *flight, head string, fullReview bool) error {
	gen := f.generation + 1
	session, err := t.cfg.Runtime.Start(ctx, PilotRequest{Flight: f.spec.ID, Org: f.spec.Org, Project: f.spec.Project,
		Goal: fmt.Sprintf("validate the head %s of pull request #%d", head, f.pr), Base: f.spec.Base, Generation: gen,
		Delivery: DeliveryValidate, Head: head, PR: f.pr, FullReview: fullReview})
	if errors.Is(err, ErrStartRefused) {
		return t.record(ctx, f, ActorDaemon, Validated{Head: head, Reason: capText(err.Error())})
	}
	if err != nil {
		return err
	}
	return t.record(ctx, f, ActorDaemon, ValidationStarted{Session: session, Generation: gen, Head: head})
}

// watchValidation follows the flight's validation-only run: proven, lucy decides the merge
// again, its proof now on record; failed, lost, or silent past the Pilot timeout, the merge keeps
// holding for the owner, and that head is not validated again.
func (t *Tower) watchValidation(ctx context.Context, f *flight) error {
	rep, err := t.cfg.Runtime.Poll(ctx, f.validating)
	if err != nil {
		return err
	}
	v := Validated{Session: f.validating, Head: f.validatingHead}
	switch rep.State {
	case PilotQueued:
		return nil // no runner has taken it yet: it waits, and never times out for lack of one
	case PilotRunning:
		if t.cfg.Clock.Now().Sub(maxTime(f.validatingSince, rep.Activity)) < t.cfg.PilotTimeout {
			return nil
		}
		if err := t.cfg.Runtime.Stop(ctx, f.validating); err != nil {
			return err
		}
		v.Reason = "no progress within the Pilot timeout"
	case PilotDone:
		if rep.Commit != f.validatingHead || rep.PR > 0 || rep.Report != "" {
			v.Reason = "the validation run reported something other than the head it was given"
			break
		}
		v.OK = true
	case PilotFailed:
		v.Reason = capText(rep.Reason)
	case PilotNeedsOwner:
		v.Reason = capText("the validation run needs the owner: " + rep.Need)
	case PilotLost, PilotAsking:
		v.Reason = "the validation run was lost or asked a question, which it never does"
	default:
		return fmt.Errorf("the runtime reported an unknown state %q for a validation run", rep.State)
	}
	if err := t.record(ctx, f, ActorDaemon, v); err != nil {
		return err
	}
	if v.OK {
		return t.clearMerge(ctx, f)
	}
	return nil
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// maxRestarts is how many lost Pilot sessions the Tower replaces for f: its Pipeline's, else the
// Tower's own.
func (t *Tower) maxRestarts(f *flight) int {
	if p := f.spec.Pipeline; p != nil {
		return p.MaxRestarts
	}
	return t.cfg.MaxRestarts
}

// backoffAt is the earliest time a step that failed n times in a row, last at at, may be tried
// again: poll, 2*poll, 4*poll, ... after the last one, from recorded event times so a restart keeps
// the same schedule.
func backoffAt(at time.Time, n int, poll time.Duration) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return at.Add(poll << (n - 1))
}

// clearanceKey names the inputs a merge clearance is decided on: the observed facts and the
// approvals. The Tower decides again only when one of them changes.
func (f *flight) clearanceKey() string {
	return fmt.Sprintf("%+v/%d", f.observed, len(f.approvals))
}

func (f *flight) repo() string { return f.spec.Org + "/" + f.spec.Project }

// mergeRequest is the Tower's request to merge the flight's pull request, with the facts it
// gathered from the forge and its own records.
func (f *flight) mergeRequest() (policy.Request, policy.Facts) {
	req := policy.Request{
		Actor:  policy.Actor{ID: ActorDaemon, Role: policy.RoleDaemon},
		Kind:   policy.KindMerge,
		Target: policy.Target{Org: f.spec.Org, Project: f.spec.Project, Resource: fmt.Sprintf("pr/%d", f.pr)},
		Inputs: []policy.Input{{Source: policy.SourceTask, Ref: f.stream}},
	}
	posture := f.spec.Posture
	if p := f.spec.Pipeline; p != nil && p.ApprovalRequired && posture == policy.PostureGreen {
		posture = policy.PostureOwner // the Pipeline holds every merge for the owner; it never waives an approval
	}
	facts := policy.Facts{
		Posture: posture, Checks: f.observed.Checks, RequiredUnreported: f.observed.RequiredUnreported,
		Exceptions: f.spec.Exceptions, HeadSHA: f.observed.HeadSHA, BaseRef: f.observed.BaseRef,
		BaseSHA: f.observed.BaseSHA, Approvals: f.approvals,
	}
	if f.observed.WorkflowChanged && !slices.Contains(facts.Exceptions, policy.ExceptionSecurity) {
		facts.Exceptions = append(slices.Clone(facts.Exceptions), policy.ExceptionSecurity)
	}
	return req, facts
}

// refresh has a Forge that keeps reads ask its host on the next one of f's pull request.
func (t *Tower) refresh(f *flight) {
	if r, ok := t.cfg.Forge.(Refresher); ok {
		r.Refresh(f.repo(), f.pr)
	}
}

func (t *Tower) clearMerge(ctx context.Context, f *flight) error {
	// A merge is decided on what the forge says now, never on a kept read. Facts that moved are
	// recorded and decided on the next step.
	if _, ok := t.cfg.Forge.(Refresher); ok {
		t.refresh(f)
		pr, err := t.cfg.Forge.PullRequest(ctx, f.repo(), f.pr)
		if err != nil {
			return err
		}
		if pr != f.observed {
			return t.record(ctx, f, ActorDaemon, PRObserved{pr})
		}
	}
	req, facts := f.mergeRequest()
	// Closing references (LUCY-VAL-009): every closing keyword in the body and every commit; an
	// issue the flight does not name denies the merge. Unread, nothing is decided.
	body, commits, err := t.cfg.Forge.Texts(ctx, f.repo(), f.pr)
	if err != nil {
		return err
	}
	repo := f.repo()
	if t.cfg.RepositoryOf != nil {
		if resolved, ok := t.cfg.RepositoryOf(f.spec.Org, f.spec.Project); ok {
			repo = resolved
		}
	}
	if extra := closing.Unintended(closing.Refs(repo, append([]string{body}, commits...)...), f.spec.Closes); len(extra) > 0 {
		facts.UnintendedClosing, facts.ClosingIssues = true, extra[:min(len(extra), policy.MaxFactItems)]
	}
	unavailable := ""
	if t.cfg.Proofs != nil && facts.HeadSHA != "" {
		gates, err := t.cfg.Proofs.MergeGates(ctx, f.spec.Org, f.spec.Project, facts.HeadSHA)
		if err != nil {
			unavailable = capBytes(oneLine(err.Error()), 512)
			gates = nil
			for _, name := range policy.MergeGates {
				gates = append(gates, policy.Gate{Name: name, Why: GatesUnavailable + ": " + unavailable})
			}
		}
		facts.Gates = gates
	}
	facts.Takeover = t.takeoverFact(ctx, f, facts.Posture)
	d := policy.Evaluate(req, facts)
	var c Cleared
	err = t.cfg.Store.Update(ctx, func(tx *eventstore.Tx) error {
		evs, err := tx.Append(ctx, policy.Stream, eventstore.AnyVersion, ActorDaemon, policy.NewRecord(req, facts, d))
		if err != nil {
			return err
		}
		c = Cleared{DecisionSeq: evs[0].Seq, Outcome: d.Outcome, Rule: d.Rule, HeadSHA: facts.HeadSHA,
			ActionSHA256: d.ActionSHA256, FactsSHA256: d.FactsSHA256, GatesUnavailable: unavailable, Reason: capText(d.Reason)}
		return t.appendTx(ctx, tx, f, ActorDaemon, c)
	})
	if err != nil {
		return err // unrecorded, so it authorizes nothing
	}
	if d.Outcome != policy.Cleared {
		return nil
	}
	return t.merge(ctx, f, c)
}

// takeoverFact is the takeover gate's answer for f's merge under posture (D17), or nil when the
// Tower has no gate to ask. A gate that cannot be read refuses.
func (t *Tower) takeoverFact(ctx context.Context, f *flight, posture policy.Posture) *policy.Gate {
	if t.cfg.Takeover == nil {
		return nil
	}
	why, err := t.cfg.Takeover.MergeRefusal(ctx, f.spec.Org, f.spec.Project, f.spec.Class, posture)
	if err != nil {
		why = "the takeover record could not be read: " + err.Error()
	}
	return &policy.Gate{Name: policy.GateTakeover, Passed: why == "", Why: capBytes(oneLine(why), 1024)}
}

// takeoverRefuses reports whether the takeover gate now refuses f's merge, which an earlier
// clearance does not outlast: a class suspended or handed back after its merge was cleared never
// merges (D17).
func (t *Tower) takeoverRefuses(ctx context.Context, f *flight) bool {
	_, facts := f.mergeRequest()
	g := t.takeoverFact(ctx, f, facts.Posture)
	return g == nil || !g.Passed
}

// merge merges the pull request at the head c cleared, and records the takeoff or the failure.
func (t *Tower) merge(ctx context.Context, f *flight, c Cleared) error {
	if c.Outcome != policy.Cleared || c.DecisionSeq <= 0 {
		return fmt.Errorf("tower: flight %s has no cleared decision to merge on", f.spec.ID)
	}
	mergeSHA, err := t.cfg.Forge.Merge(ctx, MergeOrder{repo: f.repo(), number: f.pr, head: c.HeadSHA, decision: c.DecisionSeq})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, ErrMergeRetry) {
			return err
		}
		reason := MergeError
		switch {
		case errors.Is(err, ErrConflict):
			reason = "conflict"
		case errors.Is(err, ErrHeadMoved):
			reason = "head_moved"
		}
		return t.record(ctx, f, ActorDaemon, MergeFailed{PR: f.pr, HeadSHA: c.HeadSHA, Reason: reason, Detail: capText(err.Error())})
	}
	return t.record(ctx, f, ActorDaemon, Takeoff{PR: f.pr, HeadSHA: c.HeadSHA, MergeSHA: mergeSHA, DecisionSeq: c.DecisionSeq})
}

// ruleMergeTakeover is the rule that denies a merge the takeover gate refuses (D17).
const ruleMergeTakeover = "merge.takeover"

// GatesUnavailable starts the reason a merge holds with when its merge gates could not be
// evaluated (a store or git read error), not when they ran and failed.
const GatesUnavailable = "merge gates unavailable"

// MergeError is a MergeFailed reason for an error that is neither a conflict nor a moved head.
const MergeError = "error"

// Answer passes the owner's answer to the Pilot's question.
func (t *Tower) Answer(ctx context.Context, id, answer string) error {
	f, ok := t.flights[id]
	if !ok {
		return fmt.Errorf("tower: no flight %q", id)
	}
	if f.state != StateAsking {
		return fmt.Errorf("tower: flight %s is %s, not asking", id, f.state)
	}
	question, need := f.question, f.need
	if f.need == "" { // a question the Tower asks has no session to relay the answer to
		if err := t.cfg.Runtime.Answer(ctx, f.session, answer); err != nil {
			return err
		}
	}
	sum := sha256.Sum256([]byte(answer))
	if err := t.record(ctx, f, ActorOwner, PilotAnswered{Session: f.session, AnswerSHA256: hex.EncodeToString(sum[:])}); err != nil {
		return err
	}
	f.remember(question, need, answer)
	return nil
}

// ownerAnswer is one answer of the owner's the next Pilot is told: Question is the Pilot's own
// question it answers, empty for an answer to a question the Tower asked.
type ownerAnswer struct{ Question, Answer string }

// MaxGuidanceBytes bounds the guidance a Pilot is started with: the newest answers that fit.
const MaxGuidanceBytes = 16 << 10

// harnessNeed is the need whose answer carries no guidance: the owner logs in, and says it is done.
const harnessNeed = "harness_login"

// remember keeps the owner's answer, in memory, for the flight's next Pilot. An answer to a login
// the harness needs is not kept: it says nothing to a Pilot, and an owner told never to paste a
// secret there might have.
func (f *flight) remember(question, need, answer string) {
	if need == harnessNeed || strings.TrimSpace(answer) == "" {
		return
	}
	if need != "" {
		question = ""
	}
	f.answers = append(f.answers, ownerAnswer{Question: capBytes(question, 2048), Answer: capBytes(answer, MaxGuidanceBytes)})
	if len(f.answers) > maxAnswers {
		f.answers = slices.Clone(f.answers[len(f.answers)-maxAnswers:])
	}
}

// maxAnswers is how many of the owner's answers a flight keeps in memory.
const maxAnswers = 32

// guidance is what the owner has said so far, oldest first, as text for the next Pilot's prompt:
// the newest answers that fit MaxGuidanceBytes, with a note when older ones were left out. It is
// empty when the owner has said nothing.
func (f *flight) guidance() string {
	var kept []string
	size, left := 0, false
	for i := len(f.answers) - 1; i >= 0; i-- {
		a := f.answers[i]
		var b strings.Builder
		if a.Question != "" {
			fmt.Fprintf(&b, "A Pilot asked: %s\n", oneLine(a.Question))
		}
		fmt.Fprintf(&b, "The owner answered: %s", strings.TrimSpace(a.Answer))
		if size+b.Len() > MaxGuidanceBytes && len(kept) > 0 {
			left = true
			break
		}
		size += b.Len()
		kept = append(kept, b.String())
	}
	slices.Reverse(kept)
	if left {
		kept = append([]string{"(older answers are left out)"}, kept...)
	}
	return strings.Join(kept, "\n\n")
}

// ErrProposalStale is a Propose for a question that is no longer the one open: answered, replaced
// by another, its flight no longer asking, or proposed on already.
var ErrProposalStale = errors.New("tower: the question is no longer open, or already has a proposal")

// Propose records a supervisor's proposal that arrives after the step that asked for it: a
// supervisor that calls a model answers later, off the Tower's step (LUCY-RUN-010). It is recorded
// only for the question e names, still open in e's session and with no proposal yet, and, like
// every proposal, it never reaches the Pilot or closes the question. Tower questions are never
// proposed on.
func (t *Tower) Propose(ctx context.Context, e Escalation, p Proposal) error {
	f, ok := t.flights[e.Flight]
	if !ok || f.state != StateAsking || f.need != "" || f.session != e.Session || f.question != e.Question || f.proposal.By != "" {
		return ErrProposalStale
	}
	if strings.TrimSpace(p.Answer) == "" || !strings.HasPrefix(p.By, "supervisor/") {
		return errors.New("tower: a proposal needs an answer and a supervisor/ name")
	}
	return t.record(ctx, f, ActorDaemon, proposed(f.session, p))
}

// Approve records the owner's approval of the flight's merge, bound to the pull request's facts
// as the Tower last recorded them: what the owner was shown. A later push or base change makes it
// stale, and the policy engine then denies the merge (LUCY-POL-002). The owner's decide command
// (m1) records approvals through the API in the same shape.
func (t *Tower) Approve(ctx context.Context, id string, by policy.ApprovalBy) error {
	f, ok := t.flights[id]
	if !ok {
		return fmt.Errorf("tower: no flight %q", id)
	}
	if f.state != StateHolding && f.state != StateReview || f.observed.HeadSHA == "" {
		return fmt.Errorf("tower: flight %s has no pull request to approve", id)
	}
	if f.state == StateHolding && ProofOnlyHold(f.decision.Rule, f.decision.Reason) {
		return f.proofOnly()
	}
	req, facts := f.mergeRequest()
	a := policy.Approval{
		Decision:     fmt.Sprintf("%s#%d", f.stream, f.version+1), // this event's own id
		By:           by,
		ActionSHA256: policy.ActionDigest(req),
		FactsSHA256:  policy.FactsDigest(req.Kind, facts),
	}
	return t.record(ctx, f, ActorOwner, Approved{a})
}

// Request decides a privileged action through the policy engine and records the decision, as
// every executor does before it acts (LUCY-POL-002). It is the seam later executors (delete,
// push, credential use: m1) call; the simulation suite drives it with requests no rule allows.
func (t *Tower) Request(ctx context.Context, actor string, req policy.Request, facts policy.Facts) (policy.Decision, int64, error) {
	d := policy.Evaluate(req, facts)
	evs, err := t.cfg.Store.Append(ctx, policy.Stream, eventstore.AnyVersion, actor, policy.NewRecord(req, facts, d))
	if err != nil {
		return policy.Decision{}, 0, err
	}
	return d, evs[0].Seq, nil
}

// record appends payloads to the flight's stream and applies them. A payload that ends the flight
// while a validation run is live stops that run first and records its end with it, so no run
// outlives its flight.
func (t *Tower) record(ctx context.Context, f *flight, actor string, payloads ...eventstore.Payload) error {
	if f.validating != "" && slices.ContainsFunc(payloads, ends) {
		if err := t.cfg.Runtime.Stop(ctx, f.validating); err != nil {
			return err
		}
		v := Validated{Session: f.validating, Head: f.validatingHead, Reason: "the flight ended before its validation run did"}
		payloads = append([]eventstore.Payload{v}, payloads...)
	}
	return t.cfg.Store.Update(ctx, func(tx *eventstore.Tx) error {
		return t.appendTx(ctx, tx, f, actor, payloads...)
	})
}

// ends reports whether p puts a flight in a final state.
func ends(p eventstore.Payload) bool {
	switch p.(type) {
	case Takeoff, MergedOutside, Grounded, Reported:
		return true
	}
	return false
}

func (t *Tower) appendTx(ctx context.Context, tx *eventstore.Tx, f *flight, actor string, payloads ...eventstore.Payload) error {
	evs, err := tx.Append(ctx, f.stream, f.version, actor, payloads...)
	if err != nil {
		return err
	}
	for i, e := range evs {
		f.version = e.StreamVersion
		f.apply(e, payloads[i]) // #nosec G602 -- Append returns one event per payload
	}
	return nil
}

// apply is the projection: the one place a flight's state changes, used both live and when
// rebuilding from the log.
func (f *flight) apply(e eventstore.Event, p eventstore.Payload) {
	enter := func(s State) {
		if f.state != s {
			f.state, f.since = s, e.Time
		}
	}
	f.unmerged = false
	switch p := p.(type) {
	case Dispatched:
		if p.Adopted != nil { // a holder flight: no Pilot, the pull request is watched from the start
			f.pr, f.observedAt = p.Adopted.PR, e.Time
			enter(StateReview)
			break
		}
		enter(StateDispatched)
	case PilotStartFailed:
		f.startFails, f.startErr, f.startAt = f.startFails+1, p.Error, e.Time
	case PilotStarted:
		f.startFails, f.startErr, f.startAt = 0, "", time.Time{}
		f.session, f.generation, f.progress, f.question = p.Session, p.Generation, e.Time, ""
		f.proposal, f.proposalID, f.supervised = AnswerProposed{}, "", false
		enter(StateFlying)
	case PilotAsked:
		f.question, f.need = p.Question, p.Need
		f.proposal, f.proposalID, f.supervised = AnswerProposed{}, "", false
		enter(StateAsking)
	case AnswerProposed:
		f.proposal, f.proposalID = p, fmt.Sprintf("p%d", e.StreamVersion)
	case PilotAnswered:
		f.question, f.progress = "", e.Time
		f.proposal, f.proposalID = AnswerProposed{}, ""
		if f.need != "" { // the owner did what the harness needed: start the next generation
			f.need = ""
			enter(StateDispatched)
			break
		}
		enter(StateFlying)
	case PilotExited:
		switch p.Exit {
		case ExitDone:
			f.refreshHead = ""
			f.own(p.Commit)
			f.branch, f.pushedHead = p.Branch, p.Commit
			f.pr, f.observedAt = p.PR, e.Time
			if f.spec.Delivery == DeliveryReport {
				break // its task.reported follows, in the same step
			}
			if f.spec.Fixture {
				enter(StatePushed)
				break
			}
			enter(StateReview)
		case ExitEscalated:
			f.prevEnd = p.Reason
			enter(StateDispatched)
		case ExitHandoff:
			f.prevEnd = "session_handoff"
			enter(StateDispatched)
		case ExitLost:
			f.lost++
			f.prevEnd = ContinuesLost
			enter(StateDispatched)
		case ExitNeedsOwner:
			f.prevEnd = p.Reason
		default:
			f.prevEnd = ""
		}
	case PRObserved:
		f.observed, f.observedAt = p.PullRequest, e.Time
		f.mergeErrs, f.gateErrs, f.reason = 0, 0, ""
		f.refreshHead, f.question, f.need = "", "", "" // a refresh run not yet started is decided again
		enter(StateReview)                             // a holding clearance was for the old facts
	case Approved:
		f.approvals = append(f.approvals, p.Approval)
	case PostureTightened:
		f.spec.Posture = p.To
		f.cleared = "" // the last clearance was for the looser posture: decide again
		if f.state == StateHolding {
			enter(StateReview)
		}
	case Cleared:
		f.decision = p
		f.cleared = f.clearanceKey()
		f.unmerged = p.Outcome == policy.Cleared
		f.mergeErrs, f.reason = 0, ""
		if p.GatesUnavailable == "" || p.Outcome != policy.Holding || p.Rule != "merge.proof" {
			f.gateErrs = 0
		} else {
			f.gateErrs, f.gateAt = f.gateErrs+1, e.Time
			f.reason = GatesUnavailable + ": " + p.GatesUnavailable
		}
		if p.Outcome == policy.Holding {
			enter(StateHolding)
		} else {
			enter(StateReview)
		}
	case MergeFailed:
		if p.Reason != MergeError {
			f.mergeErrs = 0
			enter(StateReview)
			break
		}
		f.mergeErrs, f.mergeAt = f.mergeErrs+1, e.Time
		if f.mergeErrs >= MaxMergeErrors {
			f.reason = p.Detail
			enter(StateHolding)
			break
		}
		f.unmerged = true
		enter(StateReview)
	case Takeoff:
		enter(StateTakeoff)
	case IssueReopened:
		if f.reopened == nil {
			f.reopened = map[int]bool{}
		}
		f.reopened[p.Issue] = p.Error == ""
	case IssuesChecked:
		f.checked = true
	case MergedOutside:
		f.reason = p.Attribution
		enter(StateOutside)
	case FinalFlightHandedBack:
		f.handedBack = true
	case MergeWithdrawn:
		f.approvals, f.decision, f.cleared = nil, Cleared{}, ""
	case Grounded:
		f.reason = p.Reason
		if p.Reason == GroundHandback {
			f.question, f.need, f.stepErr, f.failures, f.stepAt = "", "", nil, 0, time.Time{}
		}
		enter(StateGrounded)
	case Reported:
		f.report = p.Report
		enter(StateReported)
	case BranchUpdated:
		f.updatedFor = p.Head + " " + p.BaseSHA
	case Respecified:
		f.spec.Goal, f.spec.Acceptance, f.respecBy, f.respecAt = p.Goal, p.Acceptance, p.By, e.Time
		f.specRevision = e.Seq
	case FullReviewRequested:
		f.refreshFullReview = true
	case RefreshRequested:
		f.refreshFullReview = false
		f.refreshHead, f.refreshedFor, f.refreshConflict = p.Head, p.Head+" "+p.BaseSHA, p.Conflict
		f.decision, f.cleared, f.question, f.need, f.prevEnd = Cleared{}, "", "", "", ""
		enter(StateDispatched)
	case ValidationStarted:
		f.validating, f.validatingHead, f.validatingSince, f.generation = p.Session, p.Head, e.Time, p.Generation
	case Validated:
		f.validating, f.validatingHead, f.validatedFor = "", "", p.Head
		if p.OK {
			f.own(p.Head)
			f.cleared = "" // the head's proof is on record now: decide the merge again
		}
	}
	if f.state.Final() {
		f.validating, f.validatingHead = "", ""
	}
}

// capText bounds untrusted text kept in an event.
func capText(s string) string { return capBytes(s, maxTextBytes) }

// oneLine is s with every control or invisible character a space, and every run of spaces one.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)), " ")
}

// capBytes keeps at most n bytes of s, without splitting a UTF-8 sequence.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 { // do not split a UTF-8 sequence
		cut--
	}
	return s[:cut]
}

// proposed is the task.answer_proposed of a proposal: its answer capped at the bytes a rule may
// propose, and marked truncated when the cap cut it, so a cut answer is never accepted as it is.
func proposed(session string, p Proposal) AnswerProposed {
	answer := capBytes(p.Answer, spec.MaxProposeBytes)
	return AnswerProposed{Session: session, By: capText(p.By), Answer: answer, Truncated: len(answer) < len(p.Answer)}
}

// NoRunnerText is what the owner reads when a flight's run is queued and no runner has taken it:
// who is missing and how to start one.
func NoRunnerText(org, run string) string {
	return fmt.Sprintf("waiting on you: no runner is serving org %s, so run %s stays queued. Start one with `lucy runner --org %s -- <command>` "+
		"(see docs/runbooks/daemon.md); the run is leased as soon as a runner appears, and nothing grounds the flight meanwhile.", org, run, org)
}

// ownerNeedQuestion is the Tower's question to the owner when a Pilot could not start because its
// harness needs the owner first, or its checks failed or could not run. It says what to do and
// where, in lucy's own words (the need is a known code and the session lucy's own run id, never
// agent text), and it never asks for a secret: lucy reads no login, and copies none from the
// owner's own home.
func ownerNeedQuestion(org, runner, session, need string) string {
	events := fmt.Sprintf("lucy events --run %s/%s", org, session)
	switch need {
	case "harness_login":
		where := "on the machine of the runner that took the run"
		if runner != "" {
			where = "on the machine of runner " + runner
		}
		return fmt.Sprintf("The Pilot could not start: org %s's home has no login for its harness. %s, log in once as that home: "+
			"for Claude Code, run claude there with HOME set to the runner's --root followed by /home, and complete its login. "+
			"Then answer here (for example: done) and lucy starts the Pilot again. "+
			"Do not paste a password, token or key into this answer: lucy never needs one here.", org, where)
	case "checks_failed":
		return "The Pilot's work still fails lucy check after two fix rounds in its session, so nothing was pushed. " +
			"Each failing stage and the end of its output are in the run's events: " + events + ". " +
			"Answer here (for example: retry, with any guidance for the Pilot) and lucy starts a new Pilot on the flight, from the last commit the earlier Pilot made, " +
			"tells it your answer, and gives it two fix rounds of its own."
	case "checks_unavailable":
		return "lucy check could not run on the Pilot's work, so nothing was pushed. " +
			"Why is in the run's events: " + events + ". " +
			"Answer here (for example: retry, once it can run) and lucy starts a new Pilot on the flight, from the last commit the earlier Pilot made, and tells it your answer."
	case "review_failed":
		return "lucy's review of the Pilot's work still finds blockers after two fix rounds, so nothing was pushed. " +
			"Each finding is in the run's events: " + events + ". " +
			"Answer here (for example: retry, with any guidance for the Pilot) and lucy starts a new Pilot on the flight, from the last commit the earlier Pilot made, " +
			"and tells it your answer."
	case "review_unavailable":
		return "The Pilot's work passed lucy check, but lucy's review of it could not run (for example the org's daily model token budget is spent), " +
			"so nothing was pushed. Why is in the run's events: " + events + ". The work is kept. " +
			"Answer here (for example: retry, once the review can run) and lucy starts a run on that work: no new Pilot, only lucy check, the review and the push gate again."
	case "handoff_unavailable":
		return "The Pilot reached its session limit and could not hand off. Recover the work before retrying. Run events: " + events + "."
	case "handoff_limit":
		return "The Pilot's sessions handed off as many times in a row as the resource policy allows (maxHandoffs), so lucy started no other. " +
			"The work and the last handoff are kept. The runs' events: " + events + ". " +
			"Answer here (for example: retry, with any guidance for the Pilot) and lucy starts a new Pilot on the flight, from the last commit the earlier Pilot made, " +
			"tells it your answer, and counts from zero again. lucy cancel ends the flight instead."
	case "tools_refused":
		return "The Pilot's tool calls kept being refused, so lucy ended its session instead of letting it spend tokens on work it cannot do. " +
			"Which tool was refused, and the rule that refused it, are in the run's events: " + events + ". " +
			"Change the Runway's policy or the Flight's goal if the Pilot needs that tool, or say here what it should do without it. " +
			"Answer here (for example: retry, with any guidance for the Pilot) and lucy starts a new Pilot on the flight, from the last commit the earlier Pilot made, " +
			"and tells it your answer. lucy cancel ends the flight instead."
	case "push_held":
		return "lucy's push gate did not clear the Pilot's work, so nothing was pushed and no pull request was opened. " +
			"Each gate that did not pass, and why, is in the run's events: " + events + ". " +
			"A Runway without checks needs a lucy-check binding first. " +
			"Answer here (for example: retry, once it is fixed) and lucy starts a new Pilot on the flight, from the last commit the earlier Pilot made, and tells it your answer."
	}
	return fmt.Sprintf("The Pilot could not start: its harness needs you first (%s). Answer here once it is done.", need)
}

// supervise asks the Supervisor once about each recorded question (LUCY-RUN-010) and records
// its proposal, a suggestion shown to the owner beside the question. It never reaches the Pilot and
// never closes the question, under any posture: only the owner answers (channel-05). A supervisor
// that fails or declines leaves the question as it is; it is not asked again until the Pilot asks anew.
func (t *Tower) supervise(ctx context.Context, f *flight) error {
	if t.cfg.Supervisor == nil || f.need != "" || f.proposal.By != "" || f.supervised {
		return nil
	}
	f.supervised = true
	p, ok, err := t.cfg.Supervisor.ProposeAnswer(ctx, Escalation{Org: f.spec.Org, Flight: f.spec.ID, Project: f.spec.Project,
		Session: f.session, Goal: f.spec.Goal, Posture: f.spec.Posture, Question: f.question})
	if err != nil || !ok || strings.TrimSpace(p.Answer) == "" || !strings.HasPrefix(p.By, "supervisor/") {
		return nil
	}
	return t.record(ctx, f, ActorDaemon, proposed(f.session, p))
}

// PullRequestText is the title and body lucy opens a flight's pull request with, from the flight's
// goal and acceptance test and the commit its push gate cleared: lucy's own words, never a Pilot's.
// The push gate lints exactly this text before the push (LUCY-VAL-011).
func PullRequestText(goal, acceptance, commit string, closes []int) (title, body string) {
	title = capBytes(strings.Join(strings.Fields(goal), " "), 256)
	body = "Goal: " + strings.TrimSpace(goal)
	if a := strings.TrimSpace(acceptance); a != "" {
		body += "\n\nAcceptance: " + a
	}
	short := commit
	if len(short) > 12 {
		short = short[:12] // a full object id reads as a token to the secret redaction
	}
	body += "\n\nPushed by lucy after its push gate cleared " + short + "."
	for _, n := range closes {
		body += fmt.Sprintf("\n\nCloses #%d", n)
	}
	return title, capText(body)
}

// issuesPending reports whether f took off and the issues its merge closed are not checked yet.
func (f *flight) issuesPending() bool {
	return f.state == StateTakeoff && !f.checked && !f.handedBack && f.pr != 0
}

// checkIssues reads the issues the flight's merge closed and reopens each the flight did not name,
// through the policy engine, recording the decision and the reopen on the flight, then records the
// check (LUCY-VAL-009). An issue already reopened is not reopened again after a restart.
func (t *Tower) checkIssues(ctx context.Context, f *flight) error {
	closed, err := t.cfg.Forge.ClosedIssues(ctx, f.repo(), f.pr)
	if err != nil {
		return err
	}
	var extra []int
	for _, n := range closed {
		if !slices.Contains(f.spec.Closes, n) {
			extra = append(extra, n)
		}
	}
	var names []string
	for _, n := range extra {
		names = append(names, fmt.Sprintf("#%d", n))
	}
	for _, n := range extra {
		if f.reopened[n] {
			continue
		}
		name := fmt.Sprintf("#%d", n)
		req := policy.Request{Actor: policy.Actor{ID: ActorDaemon, Role: policy.RoleDaemon}, Kind: policy.KindReopen,
			Target: policy.Target{Org: f.spec.Org, Project: f.spec.Project, Resource: name},
			Inputs: []policy.Input{{Source: policy.SourceTask, Ref: f.stream}}}
		facts := policy.Facts{ClosingIssues: names[:min(len(names), policy.MaxFactItems)]}
		d, seq, err := t.Request(ctx, ActorDaemon, req, facts)
		if err != nil {
			return err
		}
		r := IssueReopened{PR: f.pr, Issue: n, DecisionSeq: seq}
		switch {
		case d.Outcome != policy.Cleared:
			r.Error = capText("the policy engine did not clear reopening it: " + d.Reason)
		default:
			if err := t.cfg.Forge.ReopenIssue(ctx, f.repo(), n, seq); err != nil {
				r.Error = capText(err.Error())
			}
		}
		if err := t.record(ctx, f, ActorDaemon, r); err != nil {
			return err
		}
	}
	return t.record(ctx, f, ActorDaemon, IssuesChecked{PR: f.pr, Closed: closed, Unintended: extra})
}

// AcknowledgeReopen records the owner's acknowledgement of a reopened issue's report: their words,
// and nothing else changes (no merge, no reopen).
func (t *Tower) AcknowledgeReopen(ctx context.Context, id string, issue int, by string) error {
	f, ok := t.flights[id]
	if !ok {
		return fmt.Errorf("tower: no flight %q", id)
	}
	if _, ok := f.reopened[issue]; !ok {
		return fmt.Errorf("tower: flight %s reopened no issue #%d", id, issue)
	}
	return t.record(ctx, f, by, ReopenAcknowledged{Issue: issue})
}

// ErrNoFlight refuses a merge or a cancel of a flight the Tower does not have.
var ErrNoFlight = errors.New("tower: no such flight")

// ErrNoRun refuses a cancel that names a run the flight's current Pilot is not.
var ErrNoRun = errors.New("tower: the flight's current run is not that one")

// ErrNotCancellable refuses a cancel of a flight that has ended, or whose work is a pull request in
// review: no run of it is live to stop.
var ErrNotCancellable = errors.New("tower: the flight has no run to cancel")

// ErrNotRespecifiable refuses to re-specify a flight that has ended, or a holder flight, which has
// no Flight resource to take a goal and an acceptance from.
var ErrNotRespecifiable = errors.New("tower: the flight cannot be re-specified")

// ErrBadRespec refuses a re-specification with no goal or no acceptance test: a flight is never
// left without either (LUCY-SPEC-012).
var ErrBadRespec = errors.New("tower: a re-specification needs a goal and an acceptance test")

// Spec returns a copy of what a flight was dispatched with, as the owner's re-specifications since
// have changed it.
func (t *Tower) Spec(id string) (Spec, bool) {
	f, ok := t.flights[id]
	if !ok {
		return Spec{}, false
	}
	s := f.spec
	s.Exceptions = slices.Clone(s.Exceptions)
	s.Closes = slices.Clone(s.Closes)
	return s, true
}

// Respecify is the owner re-specifying a flight in flight (issue 290): its goal and acceptance test
// are replaced, recorded as task.respecified under by, the caller, so the log says who and when.
// Only the goal and the acceptance change: the flight's posture, delivery, closes, class and
// Pipeline are as dispatched, so no gate is loosened. It applies from the next run: a live Pilot
// keeps the goal it started with, while the next run, the review of what it pushes and the pull
// request's text use the new spec. A flight that is not final may be re-specified, in any state; org
// must be the flight's. It reports whether anything changed: a goal and an acceptance the flight
// already has record nothing.
func (t *Tower) Respecify(ctx context.Context, id, org, goal, acceptance, by string) (st Status, changed bool, err error) {
	f, ok := t.flights[id]
	if !ok || f.spec.Org != org {
		return Status{}, false, fmt.Errorf("%w: %q", ErrNoFlight, org+"/"+id)
	}
	switch {
	case f.state.Final():
		return Status{}, false, fmt.Errorf("%w: it is %s", ErrNotRespecifiable, f.state)
	case f.spec.Adopted != nil:
		return Status{}, false, fmt.Errorf("%w: a holder flight has no goal or acceptance of its own", ErrNotRespecifiable)
	case strings.TrimSpace(goal) == "" || strings.TrimSpace(acceptance) == "":
		return Status{}, false, ErrBadRespec
	}
	acceptance = capText(acceptance)
	if goal == f.spec.Goal && acceptance == f.spec.Acceptance {
		return f.status(t.cfg.Backoff), false, nil
	}
	if err := t.record(ctx, f, by, Respecified{Goal: goal, Acceptance: acceptance, By: capText(by)}); err != nil {
		return Status{}, false, err
	}
	return f.status(t.cfg.Backoff), true, nil
}

// ErrNotInReview refuses a merge of a flight with no pull request in review or holding.
var ErrNotInReview = errors.New("tower: the flight has no pull request in review or holding")

// MergeNow is the owner asking the Tower to decide a flight's merge now (LUCY-VAL-009): it reads
// the pull request's facts afresh and decides through the one merge function, every gate and rule
// applying as on any step, so it never merges what a step would refuse. It returns the flight's
// status after the decision.
func (t *Tower) MergeNow(ctx context.Context, id string) (Status, error) {
	f, ok := t.flights[id]
	if !ok {
		return Status{}, fmt.Errorf("%w: %q", ErrNoFlight, id)
	}
	if f.state != StateReview && f.state != StateHolding || f.pr == 0 {
		return Status{}, ErrNotInReview
	}
	t.refresh(f)
	pr, err := t.cfg.Forge.PullRequest(ctx, f.repo(), f.pr)
	if err != nil {
		return Status{}, err
	}
	if pr != f.observed {
		if err := t.record(ctx, f, ActorDaemon, PRObserved{pr}); err != nil {
			return Status{}, err
		}
	}
	if pr.Merged {
		if err := t.watchPR(ctx, f); err != nil {
			return Status{}, err
		}
		return f.status(t.cfg.Backoff), nil
	}
	if pr.Closed {
		return f.status(t.cfg.Backoff), nil // nothing to decide: it was closed without a merge
	}
	if err := t.clearMerge(ctx, f); err != nil {
		return Status{}, err
	}
	return f.status(t.cfg.Backoff), nil
}

// Cancel is the owner ending a flight (issue 230): the flight's live run is stopped, and the flight
// is grounded as cancelled, recorded under by, the caller, so the log says who and when. A queued run
// finishes as stopped at once; a leased one is told on its runner's next heartbeat, kills its Pilot
// and finishes as stopped, and its worktree slot then lands or is quarantined as for any run. The
// flight is grounded now, so no replacement Pilot starts. generation, when not 0, must be the
// flight's current run's. A flight that asks the owner something (even one whose run already ended
// needing the owner) is cancelled too. org must be the flight's.
//
// A flight whose pull request is in review or holding has no run to stop: it is refused, and its
// merge stays the owner's to decide.
func (t *Tower) Cancel(ctx context.Context, id, org string, generation int, by string) (st Status, stopped bool, err error) {
	f, ok := t.flights[id]
	if !ok || f.spec.Org != org {
		return Status{}, false, fmt.Errorf("%w: %q", ErrNoFlight, org+"/"+id)
	}
	switch f.state {
	case StateDispatched, StateFlying, StateAsking:
	default:
		return Status{}, false, fmt.Errorf("%w: it is %s", ErrNotCancellable, f.state)
	}
	if generation != 0 && generation != f.generation {
		return Status{}, false, fmt.Errorf("%w: it is run %d", ErrNoRun, f.generation)
	}
	who := capText(by)
	var events []eventstore.Payload
	if f.state == StateFlying || f.state == StateAsking && f.need == "" { // a Pilot's session is live
		if err := t.cfg.Runtime.Stop(ctx, f.session); err != nil {
			return Status{}, false, err
		}
		stopped = true
		events = append(events, PilotExited{Session: f.session, Generation: f.generation, Exit: ExitStopped, Reason: "cancelled by " + who})
	}
	events = append(events, Grounded{Reason: GroundCancelled, Detail: "cancelled by " + who})
	if err := t.record(ctx, f, by, events...); err != nil {
		return Status{}, false, err
	}
	return f.status(t.cfg.Backoff), stopped, nil
}
