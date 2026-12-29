package runner

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

// NeedHandoff means the time for checkpointing a bounded session ended without a usable handoff.
const NeedHandoff = "handoff_unavailable"

// ContinuesHandoff identifies a fresh session that will receive a previous Pilot's handoff.
const ContinuesHandoff = "session_handoff"

var errSessionLimit = errors.New("the Pilot reached its session limit")

const (
	MaxHandoffBytes = 4096
	handoffMarker   = "lucy:handoff"
)

type sessionMeter struct {
	limits      resourcepolicy.Session
	turns       int
	promptTurns int
	context     int64
	reason      string
	handoff     string
	wall        *time.Timer
	grace       *time.Timer
	ended       bool
	requested   bool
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
		"If lucy asks for a handoff, return a line containing only %s followed by brief progress, the checkpoint, and remaining steps. "+
		"This handoff persists and may be read by a fresh Pilot. Keep secrets and the owner's answers out of it.\n",
		s.Turns, s.ContextTokens, s.WallSeconds, handoffMarker)
}

func (pe *processExecution) startSessionClock() {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	if s := &pe.session; !s.ended && s.reason == "" && s.limits.WallSeconds > 0 {
		s.wall = time.AfterFunc(time.Duration(s.limits.WallSeconds)*time.Second, func() {
			pe.mu.Lock()
			defer pe.mu.Unlock()
			pe.reachSessionLimit("wall_time")
		})
	}
}

// reachSessionLimit allows time only for the handoff. It must be called under pe.mu.
func (pe *processExecution) reachSessionLimit(reason string) {
	s := &pe.session
	if s.ended || s.reason != "" {
		return
	}
	s.reason = reason
	pe.push(Event{Kind: KindActivity, Text: "lucy: session limit reached: " + reason + "; waiting for handoff"})
	s.grace = time.AfterFunc(time.Duration(s.limits.HandoffSeconds)*time.Second, func() {
		pe.mu.Lock()
		ended := s.ended
		pe.mu.Unlock()
		if !ended {
			if err := pe.proc.kill(); err != nil {
				pe.log.Warn("runner could not stop a Pilot at its handoff deadline", "dir", pe.dir, "err", err)
			}
		}
	})
}

func (pe *processExecution) observeSession(evs []harness.Event, exit *harness.Exit) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	s := &pe.session
	if !s.limits.Active() || s.ended {
		return
	}
	for _, e := range evs {
		s.context = max(s.context, e.ContextTokens)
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

// stopSessionClock is called only once no further Pilot turn is possible. It leaves a limit
// already reached visible to wait, so the result can never turn a handoff into a delivery.
func (pe *processExecution) stopSessionClock() {
	pe.session.ended = true
	if pe.session.wall != nil {
		pe.session.wall.Stop()
	}
	if pe.session.grace != nil {
		pe.session.grace.Stop()
	}
}

// finishLimitedTurn uses the current successful result as a handoff, or asks once for one
// under the existing handoff timer. It never issues another ordinary work turn.
func (pe *processExecution) finishLimitedTurn(taken string) {
	pe.mu.Lock()
	request := pe.session.handoff == "" && !pe.session.requested && !pe.stopped
	pe.session.requested = true
	pe.handoffIssue = taken
	pe.mu.Unlock()
	if request {
		if err := pe.conn.Continue("The session limit was reached. Return only the existing lucy:handoff marker and notes about the checkpoint and remaining work."); err == nil {
			return
		}
	}
	if taken == "" && pe.handoffCheckpoint != nil {
		issue := pe.handoffCheckpoint()
		pe.mu.Lock()
		pe.handoffIssue = issue
		pe.mu.Unlock()
	}
	_ = pe.conn.Close()
}

// continueWork starts a regular fix turn with no stale handoff from the preceding turn.
func (pe *processExecution) continueWork(prompt string) error {
	pe.mu.Lock()
	if pe.session.reason != "" {
		pe.mu.Unlock()
		return errSessionLimit
	}
	pe.session.handoff = ""
	pe.mu.Unlock()
	return pe.conn.Continue(prompt)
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
