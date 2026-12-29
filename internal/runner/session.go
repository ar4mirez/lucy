package runner

import (
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

// NeedHandoff means the time for checkpointing a bounded session ended without a usable handoff.
const NeedHandoff = "handoff_unavailable"

// NeedHandoffLimit is what a flight needs the owner for when its sessions handed off as many times
// in a row as its policy allows: no further session starts by itself, and the work is kept.
const NeedHandoffLimit = "handoff_limit"

// ContinuesHandoff identifies a fresh session that will receive a previous Pilot's handoff.
const ContinuesHandoff = "session_handoff"

const (
	MaxHandoffBytes = 4096
	handoffMarker   = "lucy:handoff"
)

// sessionMeter counts what a bounded session uses. Its one clock runs the wall time and, once a
// limit is reached, the handoff interval, and only while the Pilot works.
type sessionMeter struct {
	limits      resourcepolicy.Session
	turns       int
	promptTurns int
	context     int64
	reason      string
	handoff     string
	clock       *time.Timer // set while the clock runs
	since       time.Time
	left        time.Duration
	busy        bool // lucy, not the Pilot, has the session's next step
	told        bool // the Pilot learned of the limit during its turn
	requested   bool // lucy asked for the handoff at the end of a turn
	settled     bool // no further turn is taken into account
	concluded   bool // lucy's gates decided how the run ends
	ended       bool
}

// sessionRole gives the worker the handoff format ahead of time. The runner enforces limits and
// still decides whether there is time left for another ordinary turn.
func sessionRole(l Lease) string {
	s := l.Policy.Session
	if !s.Active() {
		return ""
	}
	return fmt.Sprintf("\nLucy bounds this session: %d model turns, %d context tokens, %d wall seconds (zero has no limit). "+
		"Checkpoint incremental work on the run branch. In the container, send commits to the run's Git socket as you go. "+
		"Once a limit is reached lucy accepts only what a checkpoint needs, each as a Bash request of its own: %s. "+
		"If lucy asks for a handoff, return a line containing only %s followed by brief progress, the checkpoint, and remaining steps. "+
		"This handoff persists and may be read by a fresh Pilot. Keep secrets and the owner's answers out of it.\n",
		s.Turns, s.ContextTokens, s.WallSeconds, checkpointCommands, handoffMarker)
}

// checkpointCommands are the forms checkpointGit accepts, as the Pilot is told them.
const checkpointCommands = "git add -A (or literal paths), git commit -m '<message>' and git push origin HEAD"

// bound gives a limited session's harness what holds its tools once a limit is reached.
func (pe *processExecution) bound(s *harness.Session, branch string) {
	if s.Metered = pe.session.limits.Active(); !s.Metered {
		return
	}
	s.HandoffOnly = func() bool { return pe.sessionLimit() != "" }
	s.Checkpoint = func(command string) bool { return checkpointGit(command, branch) }
}

// startSessionClock is called once the Pilot's program can work.
func (pe *processExecution) startSessionClock() {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	if s := &pe.session; s.reason == "" && s.clock == nil {
		s.left = time.Duration(s.limits.WallSeconds) * time.Second
		pe.runClock()
	}
}

// runClock lets the session's clock run while the Pilot works; pe.mu is held.
func (pe *processExecution) runClock() {
	s := &pe.session
	if s.ended || s.busy || s.clock != nil || s.left <= 0 {
		return
	}
	if _, asking := pe.conn.Asking(); asking {
		return
	}
	s.since = time.Now()
	var clock *time.Timer
	clock = time.AfterFunc(s.left, func() {
		pe.mu.Lock()
		if s.clock != clock {
			pe.mu.Unlock()
			return
		}
		s.clock = nil
		if s.reason != "" {
			pe.mu.Unlock()
			if err := pe.proc.kill(); err != nil {
				pe.log.Warn("runner could not stop a Pilot at its handoff deadline", "dir", pe.dir, "err", err)
			}
			return
		}
		pe.reachSessionLimit("wall_time")
		s.told = true
		pe.runClock()
		pe.mu.Unlock()
		pe.tellLimit()
	})
	s.clock = clock
}

// pauseClock stops the session's clock, keeping what is left of it; pe.mu is held.
func (pe *processExecution) pauseClock() {
	s := &pe.session
	if s.clock == nil {
		return
	}
	s.clock.Stop()
	s.clock, s.left = nil, max(s.left-time.Since(s.since), time.Millisecond)
}

// lucyWorks pauses the session's clock while lucy takes a step the Pilot waits for, until the
// function it returns is called.
func (pe *processExecution) lucyWorks() func() {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	pe.pauseClock()
	pe.session.busy = true
	return func() {
		pe.mu.Lock()
		defer pe.mu.Unlock()
		pe.session.busy = false
		pe.runClock()
	}
}

// reachSessionLimit leaves time only for the checkpoint and handoff; pe.mu is held.
func (pe *processExecution) reachSessionLimit(reason string) {
	s := &pe.session
	if s.ended || s.reason != "" {
		return
	}
	pe.pauseClock()
	s.reason, s.handoff, s.left = reason, "", time.Duration(s.limits.HandoffSeconds)*time.Second
	pe.push(Event{Kind: KindActivity, Text: "lucy: session limit reached: " + reason + "; waiting for handoff"})
	pe.keepAsking()
}

// tellLimit tells a Pilot in the middle of a turn that its session is over.
func (pe *processExecution) tellLimit() {
	if err := pe.conn.Continue(handoffRequest); err != nil {
		pe.log.Warn("runner could not tell a Pilot its session limit was reached", "dir", pe.dir, "err", err)
	}
}

const handoffRequest = "lucy: this session reached its limit. Start no further work. Checkpoint what you have now, using only " +
	checkpointCommands + ", each as a Bash request of its own, then end your turn with the existing " + handoffMarker +
	" marker and notes about progress, the checkpoint and the remaining work."

func (pe *processExecution) observeSession(evs []harness.Event, exit *harness.Exit) {
	if pe.measureSession(evs, exit) {
		pe.tellLimit()
	}
}

// measureSession adds what the harness reported to the session's use. It reports whether the
// Pilot goes on with a turn in which a limit is reached and has not been told.
func (pe *processExecution) measureSession(evs []harness.Event, exit *harness.Exit) (tell bool) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	s := &pe.session
	if !s.limits.Active() || s.ended || s.settled {
		return false
	}
	toolUse := false
	for _, e := range evs {
		s.context = max(s.context, e.ContextTokens)
		toolUse = toolUse || e.ToolUse
		if e.ModelTurn {
			s.turns++
			s.promptTurns++
		}
	}
	if exit != nil {
		s.turns += max(0, exit.ModelTurns-s.promptTurns)
		s.promptTurns = 0
	}
	if s.limits.ContextTokens > 0 && s.context >= s.limits.ContextTokens {
		pe.reachSessionLimit("context_tokens")
	} else if s.limits.Turns > 0 && s.turns >= s.limits.Turns {
		pe.reachSessionLimit("turns")
	}
	if exit != nil && exit.OK {
		s.handoff = handoffText(exit.Report)
	}
	tell = s.reason != "" && !s.told && !s.requested && toolUse
	s.told = s.told || tell
	return tell
}

func handoffText(report string) string {
	for len(report) > 0 {
		line, rest, _ := strings.Cut(report, "\n")
		if strings.TrimSpace(line) == handoffMarker {
			return capBytes(strings.TrimSpace(rest), MaxHandoffBytes)
		}
		report = rest
	}
	return ""
}

func (pe *processExecution) sessionLimit() string {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	return pe.session.reason
}

// stopSessionClock is called once no further Pilot turn is possible; pe.mu is held.
func (pe *processExecution) stopSessionClock() {
	pe.pauseClock()
	pe.session.ended = true
}

// limitedTurn reports whether a turn that ended well belongs to the handoff and not to lucy's
// gates: the Pilot stopped for the limit. Work it finished before it knew of one goes to the gates.
func (pe *processExecution) limitedTurn() bool {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	s := &pe.session
	return s.reason != "" && (s.told || s.requested || s.handoff != "")
}

// settledSession reports whether the run's end no longer depends on the Pilot's turns.
func (pe *processExecution) settledSession() bool {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	return pe.session.settled
}

// finishLimitedTurn uses the current successful result as a handoff, or asks once for one within
// what is left of the handoff interval. remaining is the work lucy would have asked for next.
func (pe *processExecution) finishLimitedTurn(remaining string) {
	pe.mu.Lock()
	s := &pe.session
	request := s.handoff == "" && !s.requested && !pe.stopped
	s.requested = true
	pe.mu.Unlock()
	if request {
		prompt := handoffRequest
		if remaining != "" {
			prompt += "\nInclude this in the remaining work; do not start it:\n" + remaining
		}
		if pe.conn.Continue(prompt) == nil {
			return
		}
	}
	pe.mu.Lock()
	s.settled = true
	pe.mu.Unlock()
	_ = pe.conn.Close()
}

// handedOff reports whether the run ends at its session limit; pe.mu is held.
func (pe *processExecution) handedOff() bool {
	return pe.session.reason != "" && !pe.session.concluded
}

// verifyHandoff checks, once the Pilot's program has exited, that the checkpoint a handoff names
// holds all of the Pilot's work.
func (pe *processExecution) verifyHandoff() {
	pe.mu.Lock()
	verify := pe.handedOff() && !pe.stopped && pe.session.handoff != "" && pe.handoffCheckpoint != nil && !pe.handoffChecked
	pe.handoffChecked = pe.handoffChecked || verify
	pe.mu.Unlock()
	if !verify {
		return
	}
	issue := pe.handoffCheckpoint()
	pe.mu.Lock()
	pe.handoffIssue = issue
	pe.mu.Unlock()
}

func (pe *processExecution) sessionHandoffResult() *Result {
	s := &pe.session
	res := &Result{Outcome: OutcomeHandoff, Reason: s.reason, Handoff: s.handoff}
	if s.handoff == "" || pe.handoffIssue != "" {
		res.Outcome, res.Need, res.Handoff = OutcomeNeedsOwner, NeedHandoff, ""
		res.Reason += ": no usable handoff"
		if pe.handoffIssue != "" {
			res.Reason += ": " + pe.handoffIssue
		}
	}
	if pe.exit != nil {
		res.CostMicros = pe.exit.CostMicros
	}
	return res
}
