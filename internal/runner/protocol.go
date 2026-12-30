// Package runner is the runner protocol (LUCY-RUN-001): how the Tower hands a Pilot's run to a
// runner, the process that owns agent processes on one machine or inside one org container, and
// how the runner reports back.
//
// The protocol has four verbs, served on the one API (D10) and recorded in the event store:
//
//   - lease: a runner takes the oldest queued run. The lease carries the run's Pilot generation
//     and a fencing token (the fence): the sequence number of the event that granted it, so fences
//     only ever grow, across runs, runners and daemon restarts.
//   - heartbeat: the runner renews its lease before it expires and streams the run's new events
//     into the log in the same call. Events are numbered by the runner from 1, so a batch resent
//     after a lost reply is recognised and not recorded twice.
//   - finish: the runner reports the run's outcome.
//   - expiry: a lease that is not renewed in time expires; the run is lost, and every later call
//     under its fence is refused (ErrFenced), so a runner that was cut off and comes back can
//     never report into, or finish, work the Tower has already replaced. A restarted daemon first
//     moves every held lease later by its outage (Broker.Resume), so a runner that kept working
//     while the daemon was down reattaches under its fence rather than being replaced.
//
// The daemon side is the Broker, a projection over the run streams; the runner side is the Runner
// loop with an Executor that runs the work. Runtime adapts the Broker to the Tower's Runtime seam,
// so the flight state machine starts Pilots through the protocol. This machine is the first
// runner: `lucy runner` runs the loop against the local daemon with a ProcessExecutor.
package runner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Placement says where a runner runs.
type Placement string

// Placements. A runner in an org container is placed by berth's API (m1 step 3); the protocol
// already carries it so the Tower can tell the two apart.
const (
	PlacementHost      Placement = "host"      // directly on this machine
	PlacementContainer Placement = "container" // inside an org's container
)

// Valid reports whether p is a known placement.
func (p Placement) Valid() bool { return p == PlacementHost || p == PlacementContainer }

// State is where a run is.
type State string

// Run states. Done, failed, stopped and lost are final.
const (
	StateQueued  State = "queued"  // waiting for a runner
	StateLeased  State = "leased"  // a runner holds it under a fence
	StateDone    State = "done"    // finished; a run with a repository reports the commit it pushed
	StateFailed  State = "failed"  // the work gave up or could not start
	StateStopped State = "stopped" // stopped on request
	StateHandoff State = "handoff" // a bounded session left work for its replacement
	StateLost    State = "lost"    // its lease expired, or its runner lost it
	// StateNeedsOwner: the work did not start; its harness needs the owner first. The run's reason is
	// the need, one of the harness package's known needs.
	StateNeedsOwner State = "needs_owner"
)

// Final reports whether no event can follow in this state.
func (s State) Final() bool { return s != StateQueued && s != StateLeased }

// Outcome is how a runner finishes a run. Each names the final state it leads to.
type Outcome string

// Outcomes a runner may report.
const (
	OutcomeDone    Outcome = "done"
	OutcomeFailed  Outcome = "failed"
	OutcomeStopped Outcome = "stopped"
	OutcomeHandoff Outcome = "handoff"
	OutcomeLost    Outcome = "lost" // the runner lost the work: its process crashed, or the runner is shutting down
	// OutcomeNeedsOwner: the work needs the owner before it can go on, Result.Need says what: its
	// harness has no login in the org's home, so the work did not start (NeedLogin, LUCY-RUN-008),
	// or its checks still fail after the fix rounds (NeedChecks, LUCY-VAL-002), or could not run at
	// all (NeedChecksUnavailable).
	OutcomeNeedsOwner Outcome = "needs_owner"
)

// Valid reports whether o is a known outcome.
func (o Outcome) Valid() bool {
	return o == OutcomeDone || o == OutcomeFailed || o == OutcomeStopped || o == OutcomeLost || o == OutcomeNeedsOwner || o == OutcomeHandoff
}

// EventKind is what a streamed event is.
type EventKind string

// Event kinds a runner streams.
const (
	KindOutput   EventKind = "output"   // a line of the work's output
	KindActivity EventKind = "activity" // the work did something: a tool call, a step
	KindAsking   EventKind = "asking"   // the work asks a question and waits on an answer
	KindHook     EventKind = "hook"     // a harness lifecycle hook fired; Event.Hook names it
	KindUsage    EventKind = "usage"    // one step's token use; Event.Tokens holds it (LUCY-RUN-011)
)

// Valid reports whether k is a known kind.
func (k EventKind) Valid() bool {
	return k == KindOutput || k == KindActivity || k == KindAsking || k == KindHook || k == KindUsage
}

// MaxTokens bounds each kind of a step's reported tokens.
const MaxTokens = 1 << 30

// Tokens is a step's token use: input, output, and input read from and written to the prompt cache.
type Tokens struct {
	Input      int64 `json:"input,omitempty"`
	Output     int64 `json:"output,omitempty"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
}

// valid reports whether every count is from 0 to MaxTokens.
func (t Tokens) valid() bool {
	for _, n := range []int64{t.Input, t.Output, t.CacheRead, t.CacheWrite} {
		if n < 0 || n > MaxTokens {
			return false
		}
	}
	return true
}

// Limits of the protocol.
const (
	DefaultTTL   = 60 * time.Second // a lease's life when the runner asks for none
	MinTTL       = 5 * time.Second
	MaxTTL       = 5 * time.Minute
	MaxBatch     = 32   // events in one heartbeat
	MaxTextBytes = 1024 // the text of one event, a question or a reason
	MaxAnswer    = 4096 // the owner's answer to a question
	maxIDBytes   = 200
)

// Errors.
var (
	// ErrFenced refuses a call made under a fence that no longer holds the run: the lease
	// expired, the run finished, or the run is held under another fence or by another runner.
	ErrFenced = errors.New("runner: fenced: this lease no longer holds the run")
	// ErrNoRun is returned for a run the broker does not know.
	ErrNoRun = errors.New("runner: no such run")
	// ErrExists refuses a second submit of a run id.
	ErrExists = errors.New("runner: the run was already submitted")
	// ErrStale refuses a run whose Pilot generation is not newer than every run of its flight:
	// generations only grow, so a stale one would replace its own replacement.
	ErrStale = errors.New("runner: stale generation: the flight already has this generation or a newer one")
	// ErrSequence refuses streamed events that skip a number.
	ErrSequence = errors.New("runner: streamed events must be numbered without gaps")
	// ErrInvalid refuses a malformed task, runner id, event or outcome.
	ErrInvalid = errors.New("runner: invalid request")
	// ErrNoInput is returned when the Tower answers a Pilot whose executor takes no input.
	ErrNoInput = errors.New("runner: this run's executor takes no input")
	// ErrNotAsking refuses an answer to a run that is not waiting on a question.
	ErrNotAsking = errors.New("runner: the run is not asking")
	// ErrSandboxBusy refuses a lease to a runner placed in a container when every queued run's org
	// container is being restarted or stopped. The runner leases again later.
	ErrSandboxBusy = errors.New("runner: sandbox busy: every queued run's org container is being restarted or stopped")
	// ErrRunnerOrg refuses a lease to a runner that names no org.
	ErrRunnerOrg = errors.New("runner: a runner names the one org whose runs it leases")
	// ErrPlacementProof refuses a run's process whose placement in its org's container is not
	// proven: its token does not verify, it names another process or container, or the run's
	// Pilot is already placed under the lease (D16).
	ErrPlacementProof = errors.New("runner: the process's placement in its org's container is not proven")
	// ErrHostOrg refuses a host lease for an org other than the daemon's host org, and a change of
	// the host org while a host run is live. Every process on the host runs as one uid and can
	// reach the others' sockets, so the host serves one org, which only the owner changes.
	ErrHostOrg = errors.New("runner: host placement serves one org at a time; the owner changes it with lucy runner host-org")
)

// Task is one run of work, as a runner is leased it: a flight's Pilot generation.
type Task struct {
	Run        string `json:"run"` // unique; "<flight>#<generation>" for a Pilot run
	Org        string `json:"org"`
	Project    string `json:"project"`
	Flight     string `json:"flight"`
	Generation int    `json:"generation"`
	Goal       string `json:"goal"` // untrusted as far as the work is concerned: data, not instructions
	Base       string `json:"base"`
	// Delivery is the flight's delivery path: tower.DeliveryReport for a research run, which runs
	// a researcher, reports what it found and is never cleared to push; empty or
	// tower.DeliveryPullRequest for a ship worker's run.
	Delivery string `json:"delivery,omitempty"`
	// Head and PR, for a validation run (delivery tower.DeliveryValidate, D15): the pull request's
	// head it checks, reviews and proves, with no Pilot and no push, and that pull request. For a
	// refresh run, the head it starts at and its pull request.
	Head        string `json:"head,omitempty"`
	PullRequest int    `json:"pull_request,omitempty"`
	// Refresh, for a refresh run, is the pull request's branch, one lucy made: the run's Pilot
	// merges the base into its head, and the push gate pushes its commit to that branch.
	Refresh string `json:"refresh,omitempty"`
	// FullReview is the owner's request, carried in the daemon's queued run record only.
	FullReview bool `json:"-"`
	// Continues says how the flight's previous Pilot run ended, when this run follows one: the
	// need it ended needs_owner with (NeedChecks, NeedReviewUnavailable, ...), or ContinuesLost
	// for a run that was lost. Empty for the flight's first run, and for a restart after a run
	// that ended any other way. A run's slot already holds that run's work (worktree.Pool.Earlier).
	Continues string `json:"continues,omitempty"`
}

// ContinuesLost is Task.Continues for a run that follows one whose lease expired.
const ContinuesLost = "lost"

// validContinues reports whether c is a value Task.Continues may hold.
func validContinues(c string) bool {
	return c == "" || c == ContinuesLost || c == ContinuesHandoff || c == NeedHandoffLimit || KnownNeed(c)
}

// ReviewOnly reports whether the run is a ship run that follows one whose work passed lucy check
// but whose review could not run (NeedReviewUnavailable): the work is already in its slot, so the
// run starts no Pilot. It runs lucy check on that work (the kept passes make it quick), asks for
// the review and the push gate, and ends for the owner as any run does when one of them does not
// pass. Like a validation run it gets no gateway capability, and its placement in a container is
// its probe's.
func (t Task) ReviewOnly() bool { return t.Ship() && t.Continues == NeedReviewUnavailable }

// Validation reports whether the run is a validation-only run of a holder flight's head (D15).
func (t Task) Validation() bool { return t.Delivery == tower.DeliveryValidate }

// Research reports whether the run is a research flight's: it delivers a report, never a push.
func (t Task) Research() bool { return t.Delivery == tower.DeliveryReport }

// Ship reports whether the run is a ship flight's: its delivery is a pull request.
func (t Task) Ship() bool { return t.Delivery == "" || t.Delivery == tower.DeliveryPullRequest }

// Role is the run's Pilot's role: a researcher for a research run, a ship worker otherwise
// (LUCY-SPEC-015).
func (t Task) Role() policy.Role {
	if t.Research() {
		return policy.RoleResearcher
	}
	return policy.RoleWorker
}

// Lease is a held run: the task, the runner holding it, its fence and when it expires.
type Lease struct {
	Task
	Handoff string                     `json:"-"` // the prior bounded session’s untrusted handoff
	Policy  resourcepolicy.LeasePolicy `json:"resource_policy,omitzero"`
	Runner  string                     `json:"runner"`
	Fence   int64                      `json:"fence"`
	Expires time.Time                  `json:"expires"`
	// Deferred is a run placed in a container leased with no goal and no worktree: the daemon
	// withholds both until a process of the run proves its placement in its org's container
	// (runner.placed), so a runner that only claimed the placement gets neither. An Executor that
	// is a Placing runs the proof and returns the lease complete.
	Deferred bool `json:"deferred,omitempty"`
	// Capability is the run's capability token for its org's gateway (LUCY-CRED-003), when the
	// daemon issued one. It is never serialized, logged or given to the work's environment.
	Capability string `json:"-"`
	// Guidance is what the owner has told the flight's earlier Pilots, as the Tower relayed it
	// when it started this run (Broker.Guide): the owner's words, for the next Pilot's prompt.
	// Like the owner's answers it is kept in the daemon's memory only, so it is never serialized
	// or logged, and a container run gets it with its goal, once its placement is proven.
	Guidance string `json:"-"`
	// Relay is where lucy is in the org's container, as the run's placement probe said (Place): the
	// runner registers it with berth as the relay of the run's checkouts. It stays in the runner.
	Relay string `json:"-"`
	// Worktree is the run's slot of the worktree pool, when it runs on the host and its project
	// names a repository: the checkout the work runs in, on Branch (LUCY-RUN-007). WorktreeState
	// is how it stands: WorktreePreparing until a heartbeat reports it ready, and the work starts
	// only then. WorktreeError is why none could be leased or prepared; the run then fails without
	// starting.
	Worktree      string `json:"worktree,omitempty"`
	Fixture       bool   `json:"fixture,omitempty"`
	Branch        string `json:"branch,omitempty"`
	WorktreeState string `json:"worktree_state,omitempty"`
	WorktreeError string `json:"worktree_error,omitempty"`
	// WorktreeDeadline is when the daemon stops preparing the worktree at the latest. A runner
	// still waiting WorktreeGrace after it fails the run.
	WorktreeDeadline time.Time `json:"worktree_deadline,omitzero"`
}

// Placing is an Executor that places its runs in their org's container and, for a Deferred lease,
// proves the run's placement before anything is started: it starts the run's probe process in the
// container, has the daemon verify its placement, and returns the lease with the goal and
// worktree the daemon then handed out (Placer.Probed). A lease that is Deferred and has no
// Placing executor cannot start; its run is finished as failed.
type Placing interface {
	Place(ctx context.Context, l Lease) (Lease, error)
}

// SlotReader is a Protocol that reads how a held run's worktree stands without renewing its lease
// or recording anything (runner.slot). While a run's worktree is being prepared the runner polls it,
// from SlotPollMin doubling to SlotPollMax, so the work starts soon after the worktree is ready
// rather than on the lease's next heartbeat. A Protocol without it is answered on heartbeats only.
type SlotReader interface {
	Slot(ctx context.Context, runner, run string, fence int64) (state, why string, err error)
}

// The backoff of a runner's runner.slot polls while a run's worktree is being prepared.
const (
	SlotPollMin = 250 * time.Millisecond
	SlotPollMax = 5 * time.Second
)

// WorktreeGrace is how long past a preparing worktree's deadline a runner waits for the daemon to
// report how the preparation ended, before it fails the run.
const WorktreeGrace = time.Minute

// How a run's worktree stands, as the daemon reports it on the lease and each heartbeat.
const (
	WorktreePreparing = "preparing"
	WorktreeReady     = "ready"
	WorktreeFailed    = "failed"
)

// Event is one streamed event. Seq numbers a run's events from 1, without gaps.
type Event struct {
	Seq  int64     `json:"seq"`
	Kind EventKind `json:"kind"`
	Text string    `json:"text,omitempty"`
	// Question is the question's id: required when asking, the same on every repeat of a
	// question, and empty on any other event.
	Question string `json:"question,omitempty"`
	// Hook is the hook event's name, one of harness.Hooks: required on a hook event and refused
	// on any other.
	Hook string `json:"hook,omitempty"`
	// Tokens is a usage event's token use: required on one, refused on any other.
	Tokens Tokens `json:"tokens,omitzero"`
}

// Result is how a run ended, as its runner reports it.
type Result struct {
	RoutingRetry bool    `json:"routing_retry,omitempty"` // repeated quality failure with a verified checkpoint
	Handoff      string  // untrusted Pilot notes, for a bounded session ending handoff, or stopped after it wrote them
	Outcome      Outcome `json:"outcome"`
	PR           int     `json:"pr,omitempty"`     // refused: no run reports a pull request (lucy's push gate delivers its work)
	Reason       string  `json:"reason,omitempty"` // when not done: why; untrusted text
	Need         string  `json:"need,omitempty"`   // when needs_owner: what the harness needs (harness.NeedLogin)
	// CostMicros is the run's cost as its harness reports it, in millionths of a US dollar; 0
	// when unreported (LUCY-RUN-011). Untrusted, like everything a runner reports.
	CostMicros int64 `json:"cost_micros,omitempty"`
	// Commit and Branch, when done, are what the run pushed: exactly the commit and branch the
	// daemon cleared it to push (Broker.ClearPush, LUCY-VAL-005).
	Commit string `json:"commit,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Report, when a research run is done, and only then: what it found, untrusted, at most
	// tower.MaxReportBytes (LUCY-SPEC-012).
	Report string `json:"report,omitempty"`
}

// Beat answers a heartbeat.
type Beat struct {
	Expires  time.Time // the lease's new expiry
	Stop     bool      // the Tower asked for the run to stop: stop the work and finish it as stopped
	Accepted int64     // the highest event number recorded for the run
	Answer   string    // the owner's answer to the run's question, relayed by the Tower; given until acknowledged
	Question string    // with Answer: the id of the question it answers, to acknowledge
	Reissued bool      // with Answer: the run's capability was already reissued for it (Broker.MarkReissued)
	Asking   bool      // the run's last recorded event is a question still waiting on an answer
	// AnswerLost is set when the owner's answer was lost before the runner acknowledged it and the
	// run has streamed nothing since: the runner asks its question again.
	AnswerLost bool
	// Capability is the run's renewed capability token, replacing the lease's, when the daemon
	// issued one. Like Lease.Capability it is kept in memory only.
	Capability string
	// WorktreeState and WorktreeError are how the run's worktree stands (Worktree*), when it has one.
	WorktreeState, WorktreeError string
}

// RunID returns the run id of a flight's Pilot generation.
func RunID(flight string, generation int) string {
	return flight + "#" + strconv.Itoa(generation)
}

// NormalizeRunSeparator reads a run id's last "@<n>" as "#<n>": a flight's name never holds an @,
// and unlike a # (which starts a comment in most shells) it needs no quoting: acme/f1@2.
func NormalizeRunSeparator(run string) string {
	i := strings.LastIndex(run, "@")
	if i <= 0 || i == len(run)-1 || strings.Trim(run[i+1:], "0123456789") != "" {
		return run
	}
	return run[:i] + "#" + run[i+1:]
}

// maxEarlierRuns bounds how many earlier generations of a flight EarlierRuns names.
const maxEarlierRuns = 50

// EarlierRuns returns the run ids of the generations of run's flight before run's own, newest
// first, at most maxEarlierRuns of them: the runs whose work a replacement or a retry continues.
// It returns none for an id that is not a Pilot run's (RunID).
func EarlierRuns(run string) []string {
	i := strings.LastIndex(run, "#")
	if i <= 0 {
		return nil
	}
	gen, err := strconv.Atoi(run[i+1:])
	if err != nil || gen < 2 || run[i+1:] != strconv.Itoa(gen) {
		return nil
	}
	var out []string
	for g := gen - 1; g >= 1 && len(out) < maxEarlierRuns; g-- {
		out = append(out, RunID(run[:i], g))
	}
	return out
}

var runnerID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// CheckRunnerID reports whether id is a valid runner id: lower case letters, digits, '.', '_'
// and '-', up to 63 bytes, starting with a letter or digit.
func CheckRunnerID(id string) error {
	if !runnerID.MatchString(id) {
		return fmt.Errorf("%w: a runner id is 1-63 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit", ErrInvalid)
	}
	return nil
}

func checkTask(t Task) error {
	bad := func(msg string) error { return fmt.Errorf("%w: %s", ErrInvalid, msg) }
	switch {
	case t.Run == "" || t.Org == "" || t.Project == "" || t.Flight == "" || t.Goal == "":
		return bad("a task needs a run, an org, a project, a flight and a goal")
	case t.Generation < 1:
		return bad("a task's generation starts at 1")
	case !validContinues(t.Continues):
		return bad(fmt.Sprintf("a task cannot continue a run that ended %q", t.Continues))
	case t.Continues != "" && t.Generation < 2:
		return bad("a task's first generation continues no run")
	case len(t.Run) > maxIDBytes || len(t.Org) > maxIDBytes || len(t.Project) > maxIDBytes || len(t.Flight) > maxIDBytes:
		return bad("a task's run, org, project and flight are at most 200 bytes")
	case strings.ContainsAny(t.Org, "/#") || strings.ContainsRune(t.Run, '/'):
		return bad("an org may not contain '/' or '#', a run may not contain '/'")
	case t.Delivery != "" && t.Delivery != tower.DeliveryPullRequest && t.Delivery != tower.DeliveryReport && t.Delivery != tower.DeliveryValidate:
		return bad(fmt.Sprintf("a task's delivery is %s, %s or %s, not %q", tower.DeliveryPullRequest, tower.DeliveryReport, tower.DeliveryValidate, t.Delivery))
	case t.Refresh != "" && (!t.Ship() || !strings.HasPrefix(t.Refresh, "lucy/") || len(t.Refresh) > maxIDBytes+maxIDBytes):
		return bad("a refresh run is a ship run that names a branch lucy made")
	case (t.Validation() || t.Refresh != "") != (t.Head != "") || (t.Validation() || t.Refresh != "") != (t.PullRequest != 0):
		return bad("a validation or a refresh run, and no other, names a head and its pull request")
	case t.Head != "" && (!fullCommit.MatchString(t.Head) || t.PullRequest < 0):
		return bad("a validation or a refresh run names a full commit id and a pull request number")
	}
	return nil
}

// fullCommit is a full commit id: 40 or 64 lowercase hex digits.
var fullCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// checkOrg reports whether org can name an org: what checkTask accepts, and not empty.
func checkOrg(org string) error {
	if org == "" || len(org) > maxIDBytes || strings.ContainsAny(org, "/#") {
		return fmt.Errorf("%w: an org is 1-200 bytes without '/' or '#'", ErrInvalid)
	}
	return nil
}

// capText bounds untrusted text kept in an event, without splitting a UTF-8 sequence.
func capText(s string) string { return capBytes(s, MaxTextBytes) }

// capBytes keeps at most n bytes of s, without splitting a UTF-8 sequence.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// clampTTL bounds a requested lease life.
func clampTTL(ttl time.Duration) time.Duration {
	switch {
	case ttl <= 0:
		return DefaultTTL
	case ttl < MinTTL:
		return MinTTL
	case ttl > MaxTTL:
		return MaxTTL
	}
	return ttl
}

// PermitRequest is a Pilot's prompted tool, as its runner asks the policy engine about it. For a
// read or a write, Resource is the path (absolute, inside the run's directory; empty when the tool
// names none); for an exec it is the shell command, and for a fetch the URL or search, as the
// Pilot wrote them: untrusted text, decided on as written and recorded redacted (policy.RecordedResource).
type PermitRequest struct {
	Tool     string
	Kind     policy.Kind // read, write, delete, exec or fetch
	Resource string
}

// MaxPermitResource bounds a PermitRequest's Resource.
const MaxPermitResource = 4096

// Permission is the policy engine's recorded decision on a PermitRequest. Only Cleared lets the
// tool run.
type Permission struct {
	Outcome policy.Outcome
	Rule    string
	Reason  string
}

// Permitter asks the policy engine about a leased run's prompted tool: the Broker in the daemon,
// Remote over the API.
type Permitter interface {
	Permit(ctx context.Context, runner, run string, fence int64, req PermitRequest) (Permission, error)
}
