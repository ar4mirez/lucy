package sim

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/ar4mirez/lucy/internal/tower"
)

type stepKind int

const (
	stepWork stepKind = iota
	stepAsk
	stepFail
	stepHang
	stepCrash
	stepNeedsLogin
	stepChecksFail
	stepPushed
	stepPushHeld
	stepReviewFailed
	stepReviewUnavailable
	stepToolsRefused
	stepChecksUnavailable
	stepOpenPR
	stepReport
	stepValidate
)

// Step is one thing a scripted Pilot does. A script runs its steps in order.
type Step struct {
	kind   stepKind
	d      time.Duration
	text   string
	checks []Check
}

// Work is the Pilot working for about d of virtual time (plus up to a quarter more, drawn from
// the World's seed).
func Work(d time.Duration) Step { return Step{kind: stepWork, d: d} }

// Ask is the Pilot asking the owner a question and waiting for the answer.
func Ask(question string) Step { return Step{kind: stepAsk, text: question} }

// GiveUp is the Pilot failing with a reason.
func GiveUp(reason string) Step { return Step{kind: stepFail, text: reason} }

// Hang is the Pilot running forever without activity.
func Hang() Step { return Step{kind: stepHang} }

// Crash is the Pilot's session dying: the runtime reports it lost.
func Crash() Step { return Step{kind: stepCrash} }

// NeedsLogin is a session that does not start: its harness has no login in the org's home, so the
// run is held for the owner (LUCY-RUN-008).
func NeedsLogin() Step { return Step{kind: stepNeedsLogin} }

// Pushed is a Pilot whose work passed its checks and lucy's push gate: lucy pushed its commit to the
// run's branch, and the Tower opens the pull request (LUCY-VAL-005).
func Pushed() Step { return Step{kind: stepPushed} }

// Report is a research Pilot finishing with its report: what it found, for the owner to read
// (LUCY-SPEC-012).
func Report(text string) Step { return Step{kind: stepReport, text: text} }

// ReviewFailed is a Pilot whose work lucy's review still blocks after its fix rounds: nothing was
// pushed (LUCY-VAL-003).
func ReviewFailed() Step { return Step{kind: stepReviewFailed} }

// ReviewUnavailable is a Pilot whose work passed lucy check but whose review could not run (a
// spent model budget, for example): the run ends for the owner with the need review_unavailable.
func ReviewUnavailable() Step { return Step{kind: stepReviewUnavailable} }

// ToolsRefused is a Pilot whose tool calls kept being refused: the refusal breaker ended its session
// (runner.RefusalLimit), and the run ends for the owner with the need tools_refused.
func ToolsRefused() Step { return Step{kind: stepToolsRefused} }

// PushHeld is a Pilot whose work lucy's push gate did not clear: nothing was pushed, and the run
// ends for the owner (LUCY-VAL-005).
func PushHeld() Step { return Step{kind: stepPushHeld} }

// ChecksFail is a Pilot whose work still fails lucy check after its fix rounds: the runner ends the
// run for the owner (LUCY-VAL-002).
func ChecksFail() Step { return Step{kind: stepChecksFail} }

// ChecksUnavailable is a Pilot whose turn ended well but lucy check could not run at all after its
// retries: the runner ends the run for the owner (LUCY-VAL-002).
func ChecksUnavailable() Step { return Step{kind: stepChecksUnavailable} }

// OpenPR is the Pilot pushing its branch and opening a pull request that runs checks, which
// ends the session successfully.
func OpenPR(checks ...Check) Step { return Step{kind: stepOpenPR, checks: checks} }

// DefaultScript is what a Pilot does when its flight has no script: work, then open a pull
// request with one passing check.
func DefaultScript() []Step {
	return []Step{Work(10 * time.Minute), OpenPR(Passing("ci", 5*time.Minute))}
}

// Runtime is a fake Pilot runtime: each session plays its flight's script on virtual time. It
// implements tower.Runtime. Sessions live in the Runtime, outside the Tower, so they survive a
// daemon restart and the new Tower reattaches to them.
type Runtime struct {
	recordPush func(ctx context.Context, org, project, branch, head, base string) (int64, error)
	clock      *Clock
	rng        *rand.Rand
	forge      *Forge
	scripts    map[string][][]Step // flight -> the script of each generation
	sessions   map[string]*session
	next       int

	Started []tower.PilotRequest // every Start that started a Pilot's session, in order
	// Validations is every validation-only run started (D15), in order: no Pilot works in one.
	Validations []tower.PilotRequest
	refuted     map[string]bool // flights whose heads fail validation
	Attempts    []time.Time     // when every Start was called, failed ones included
	Stopped     []string        // every Stop, in order

	failStarts int // the next Starts that fail with startErr
	startErr   error
	Answers    map[string][]string // session -> the answers it got
}

type session struct {
	id       string
	req      tower.PilotRequest
	steps    []Step
	jitter   []time.Duration // per step, drawn at start
	i        int
	at       time.Time // when the current step began
	answered bool
	report   tower.PilotReport
	final    bool
}

func newRuntime(clock *Clock, rng *rand.Rand, forge *Forge) *Runtime {
	return &Runtime{clock: clock, rng: rng, forge: forge, scripts: map[string][][]Step{},
		sessions: map[string]*session{}, Answers: map[string][]string{}}
}

// Script sets what the flight's next Pilot generation does: the first call scripts generation 1,
// the next generation 2, and so on; a generation past the last script replays the last one.
func (r *Runtime) Script(flight string, steps ...Step) {
	r.scripts[flight] = append(r.scripts[flight], steps)
}

func (r *Runtime) script(flight string, gen int) []Step {
	s := r.scripts[flight]
	switch {
	case len(s) == 0:
		return DefaultScript()
	case gen > len(s):
		return s[len(s)-1]
	}
	return s[gen-1]
}

// RefuteValidation makes every validation-only run of flight's heads fail, as lucy check or the
// review failing would: nothing is proven.
func (r *Runtime) RefuteValidation(flight string) {
	if r.refuted == nil {
		r.refuted = map[string]bool{}
	}
	r.refuted[flight] = true
}

// FailStarts makes the next times Starts fail with err: an outage of the runtime, or a refusal when
// err wraps tower.ErrStartRefused.
func (r *Runtime) FailStarts(times int, err error) { r.failStarts, r.startErr = times, err }

// Start implements tower.Runtime.
func (r *Runtime) Start(_ context.Context, req tower.PilotRequest) (string, error) {
	r.Attempts = append(r.Attempts, r.clock.Now())
	if r.failStarts > 0 {
		r.failStarts--
		return "", r.startErr
	}
	r.next++
	s := &session{id: fmt.Sprintf("sim-%d", r.next), req: req, steps: r.script(req.Flight, req.Generation), at: r.clock.Now()}
	if req.Delivery == tower.DeliveryValidate {
		// lucy check and the review on the head, then its proof, unless the flight's heads fail
		s.steps = []Step{Work(10 * time.Minute), {kind: stepValidate}}
	}
	for _, st := range s.steps {
		var j time.Duration
		if st.kind == stepWork && st.d >= 4 {
			j = time.Duration(r.rng.Int64N(int64(st.d / 4)))
		}
		s.jitter = append(s.jitter, j)
	}
	s.report.State = tower.PilotRunning
	r.sessions[s.id] = s
	if req.Delivery == tower.DeliveryValidate {
		r.Validations = append(r.Validations, req)
	} else {
		r.Started = append(r.Started, req)
	}
	return s.id, nil
}

// Poll implements tower.Runtime.
func (r *Runtime) Poll(ctx context.Context, id string) (tower.PilotReport, error) {
	s, ok := r.sessions[id]
	if !ok {
		return tower.PilotReport{State: tower.PilotLost}, nil
	}
	r.advance(s)
	if s.report.Branch != "" && s.report.PushDecisionSeq == 0 && r.recordPush != nil && s.req.Delivery != tower.DeliveryReport {
		seq, err := r.recordPush(ctx, s.req.Org, s.req.Project, s.report.Branch, s.report.Commit, s.req.Base)
		if err != nil {
			return tower.PilotReport{}, err
		}
		s.report.PushDecisionSeq = seq
	}
	return s.report, nil
}

func (r *Runtime) advance(s *session) {
	now := r.clock.Now()
	for !s.final && s.i < len(s.steps) {
		st := s.steps[s.i]
		switch st.kind {
		case stepWork:
			end := s.at.Add(st.d + s.jitter[s.i])
			if now.Before(end) {
				s.report = tower.PilotReport{State: tower.PilotRunning, Activity: now}
				return
			}
			s.at = end
		case stepAsk:
			if !s.answered {
				s.report = tower.PilotReport{State: tower.PilotAsking, Question: st.text}
				return
			}
			s.answered = false
		case stepFail:
			s.report, s.final = tower.PilotReport{State: tower.PilotFailed, Reason: st.text}, true
			return
		case stepValidate:
			if r.refuted[s.req.Flight] {
				s.report, s.final = tower.PilotReport{State: tower.PilotFailed, Reason: "lucy check failed on the head"}, true
				return
			}
			r.forge.proofs.Prove(s.req.Head)
			s.report, s.final = tower.PilotReport{State: tower.PilotDone, Commit: s.req.Head}, true
			return
		case stepReport:
			s.report, s.final = tower.PilotReport{State: tower.PilotDone, Report: st.text}, true
			return
		case stepNeedsLogin:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "harness_login", Runner: "sim-runner"}, true
			return
		case stepPushed:
			if s.req.Refresh != "" {
				r.refresh(s)
				return
			}
			branch := fmt.Sprintf("lucy/%s-%d", s.req.Flight, s.req.Generation)
			s.report, s.final = tower.PilotReport{State: tower.PilotDone, Branch: branch, Commit: r.forge.sha()}, true
			return
		case stepChecksFail:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "checks_failed", Runner: "sim-runner"}, true
			return
		case stepReviewFailed:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "review_failed", Runner: "sim-runner"}, true
			return
		case stepReviewUnavailable:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "review_unavailable", Runner: "sim-runner"}, true
			return
		case stepToolsRefused:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "tools_refused", Runner: "sim-runner"}, true
			return
		case stepPushHeld:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "push_held", Runner: "sim-runner"}, true
			return
		case stepChecksUnavailable:
			s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "checks_unavailable", Runner: "sim-runner"}, true
			return
		case stepHang: // running, silent since it hung
			s.report = tower.PilotReport{State: tower.PilotRunning, Activity: s.at}
			return
		case stepCrash:
			s.report, s.final = tower.PilotReport{State: tower.PilotLost}, true
			return
		case stepOpenPR:
			if s.req.Refresh != "" { // the Pilot's merge, pushed through lucy's push gate
				r.refresh(s)
				return
			}
			branch := fmt.Sprintf("lucy/%s-%d", s.req.Flight, s.req.Generation)
			name := s.req.Org + "/" + s.req.Project
			n := r.forge.OpenPR(name, branch, s.req.Base, st.checks, r.clock.ToTrue(s.at))
			r.forge.proofs.Prove(r.forge.repos[name].prs[n].head) // the Pilot's work, pushed through lucy's push gate
			s.report, s.final = tower.PilotReport{State: tower.PilotDone, PR: n}, true
			return
		}
		s.i++
	}
	if !s.final { // the script ran out without a pull request
		s.report, s.final = tower.PilotReport{State: tower.PilotDone}, true
	}
}

// refresh ends a refresh run whose work passed: its commit is pushed to the pull request's branch.
// A head that moved while it ran is not pushed over: the run is held, as the push gate holds it.
func (r *Runtime) refresh(s *session) {
	commit, err := r.forge.pushRefresh(s.req.Org+"/"+s.req.Project, s.req.PR, s.req.Head)
	if err != nil {
		s.report, s.final = tower.PilotReport{State: tower.PilotNeedsOwner, Need: "push_held", Runner: "sim-runner"}, true
		return
	}
	s.report, s.final = tower.PilotReport{State: tower.PilotDone, Branch: s.req.Refresh, Commit: commit}, true
}

// Answer implements tower.Runtime.
func (r *Runtime) Answer(_ context.Context, id, answer string) error {
	s, ok := r.sessions[id]
	if !ok || s.final {
		return fmt.Errorf("sim: session %q is not running", id)
	}
	r.advance(s)
	if s.report.State != tower.PilotAsking {
		return fmt.Errorf("sim: session %q asked nothing", id)
	}
	s.answered, s.at = true, r.clock.Now()
	r.Answers[id] = append(r.Answers[id], answer)
	return nil
}

// Stop implements tower.Runtime.
func (r *Runtime) Stop(_ context.Context, id string) error {
	if s, ok := r.sessions[id]; ok {
		s.report, s.final = tower.PilotReport{State: tower.PilotLost}, true
	}
	r.Stopped = append(r.Stopped, id)
	return nil
}

// Kill is a fault: the session dies now, wherever its script is.
func (r *Runtime) Kill(id string) error {
	s, ok := r.sessions[id]
	if !ok {
		return fmt.Errorf("sim: no session %q", id)
	}
	s.report, s.final = tower.PilotReport{State: tower.PilotLost}, true
	return nil
}
