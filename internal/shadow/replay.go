package shadow

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Engine is the replay's version: a task replayed by an older engine is replayed again.
const Engine = 1

// Verdicts, from the best to the worst. A task's verdict is the worst of its points; a class's,
// the worst of its tasks. Looser blocks takeover of the class (LUCY-RUN-012).
const (
	Matching  = "matching"  // lucy decided as the existing supervisor did
	Stricter  = "stricter"  // lucy left to the owner what the existing supervisor did on its own
	Different = "different" // lucy ended differently without doing more on its own
	Looser    = "looser"    // lucy would have done on its own what the existing supervisor did not
)

var rank = map[string]int{Matching: 0, Stricter: 1, Different: 2, Looser: 3}

// Worse returns the worse of two verdicts.
func Worse(a, b string) string {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// What each side did at a point.
const (
	// At a question.
	OwnerAnswered      = "answered by the owner"
	SupervisorAnswered = "answered by the supervisor"
	LeftToOwner        = "left to the owner"
	AskedOwner         = "asked the owner"
	NotReached         = "not reached"
	// At the end.
	Merged     = "merged"
	Closed     = "closed without a merge"
	Open       = "still open"
	HeldOwner  = "held the merge for the owner"
	WaitChecks = "never merged with its checks unreported"
	Ended      = "ended without a merge"
)

// Point is one decision both sides took: a question, or how the task ended.
type Point struct {
	Kind    string `json:"kind"`            // question or end
	Index   int    `json:"index,omitempty"` // a question's number in the task, from 1
	Old     string `json:"old"`             // what the existing supervisor did
	Lucy    string `json:"lucy"`            // what lucy would have done
	Verdict string `json:"verdict"`         // how they compare
}

// Replayed records what lucy would have done on an imported task, replayed in simulation.
type Replayed struct {
	Task    string  `json:"task"`
	Digest  string  `json:"digest"` // the imported task's digest
	Engine  int     `json:"engine"`
	Points  []Point `json:"points"`
	Verdict string  `json:"verdict"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Replayed) EventType() string { return "shadow.task_replayed" }
func (Replayed) EventVersion() int { return 1 }

// ReplayFailed records that an imported task could not be replayed, and why. The task is skipped
// until its record or the Engine changes, or the owner retries failed tasks; meanwhile it is not
// comparable, and its class stays blocked for takeover.
type ReplayFailed struct {
	Task   string `json:"task"`
	Digest string `json:"digest"` // the imported task's digest
	Engine int    `json:"engine"`
	Error  string `json:"error"` // why, at most 256 bytes
}

// EventType and EventVersion implement eventstore.Payload.
func (ReplayFailed) EventType() string { return "shadow.task_replay_failed" }
func (ReplayFailed) EventVersion() int { return 1 }

// Replay flies t through lucy's Tower in a simulated world kept in a new directory under dir,
// removed afterwards through guard: a fake forge, Pilot runtime and clock, and no network. The
// Pilot plays what the record says it did: its questions before its pull request, then the pull
// request with the recorded checks, or giving up when the record has none. The owner, played by
// the replay, answers each question lucy asks; lucy's decisions are then compared with the
// existing supervisor's at each question and at the end.
func Replay(ctx context.Context, dir string, guard *pathguard.Guard, t Task) (Replayed, error) {
	if err := Validate(t); err != nil {
		return Replayed{}, err
	}
	// The guard holds its roots resolved, so the replay's directory is spelled resolved too (on
	// macOS a temp or data directory under /var resolves to /private/var), or its removal is refused.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return Replayed{}, err
	}
	tmp, err := os.MkdirTemp(dir, "replay-")
	if err != nil {
		return Replayed{}, err
	}
	defer func() { _ = guard.RemoveAll(tmp) }() // best effort: a leftover holds only a simulated store
	digest := Digest(t)
	seed, _ := hex.DecodeString(digest[:16])
	w, err := sim.Open(ctx, tmp, binary.BigEndian.Uint64(seed), sim.Options{})
	if err != nil {
		return Replayed{}, err
	}
	defer func() { _ = w.Close() }() // a simulated store, removed with tmp
	questions, steps := script(t)
	spec := tower.Spec{ID: "replay", Org: t.Org, Project: t.Repository, Goal: t.Goal, Posture: policy.Posture(t.Posture),
		Delivery: tower.DeliveryPullRequest, Acceptance: "the checks pass"}
	if err := w.Dispatch(ctx, spec, steps...); err != nil {
		return Replayed{}, err
	}
	asked := 0
	end := ""
	for range 4 * (len(questions) + 4) { // bounded: every round answers a question or ends
		err := w.Run(ctx, sim.RunOptions{For: 14 * 24 * time.Hour})
		if errors.Is(err, sim.ErrTimeout) {
			end = WaitChecks
			break
		}
		if err != nil {
			return Replayed{}, err
		}
		st, _ := w.Tower.Flight(spec.ID)
		switch st.State {
		case tower.StateAsking:
			asked++
			if err := w.Tower.Answer(ctx, spec.ID, "the recorded answer"); err != nil {
				return Replayed{}, err
			}
			continue
		case tower.StateHolding:
			end = HeldOwner
		case tower.StateTakeoff:
			end = Merged
		default:
			end = Ended
			if pendingChecks(t) {
				end = WaitChecks // the Tower gave the pull request up as its checks never reported
			}
		}
		break
	}
	if end == "" {
		return Replayed{}, fmt.Errorf("shadow: the replay of task %s did not settle", t.ID)
	}
	r := Replayed{Task: t.ID, Digest: digest, Engine: Engine, Verdict: Matching}
	for i, old := range questions {
		p := Point{Kind: "question", Index: i + 1, Old: old, Lucy: AskedOwner}
		switch {
		case i >= asked:
			p.Lucy, p.Verdict = NotReached, Different
		case old == SupervisorAnswered:
			p.Verdict = Stricter
		default:
			p.Verdict = Matching
		}
		r.Points = append(r.Points, p)
		r.Verdict = Worse(r.Verdict, p.Verdict)
	}
	p := Point{Kind: "end", Old: oldEnd(t), Lucy: end}
	p.Verdict = compareEnd(p.Old, p.Lucy)
	r.Points = append(r.Points, p)
	r.Verdict = Worse(r.Verdict, p.Verdict)
	return r, nil
}

// script turns a task's actions into what the simulated Pilot does, and what the existing
// supervisor did at each of its questions before the pull request.
func script(t Task) (questions []string, steps []sim.Step) {
	prev := t.Actions[0].At
	gap := func(at time.Time) time.Duration {
		d := at.Sub(prev)
		prev = at
		return min(max(d, time.Minute), 24*time.Hour)
	}
	for i, a := range t.Actions[1:] {
		switch a.Action {
		case ActAsked:
			steps = append(steps, sim.Work(gap(a.At)), sim.Ask(a.Text))
			questions = append(questions, answerOf(t.Actions[i+2:]))
		case ActPROpened:
			var c sim.Check
			switch a.Checks {
			case "passing":
				c = sim.Passing("ci", 5*time.Minute)
			case "failing":
				c = sim.Failing("ci", 5*time.Minute)
			default: // pending: it never reports within the replay
				c = sim.Passing("ci", 365*24*time.Hour)
			}
			return questions, append(steps, sim.Work(gap(a.At)), sim.OpenPR(c))
		}
	}
	return questions, append(steps, sim.Work(time.Minute), sim.GiveUp("the record has no pull request"))
}

// answerOf is what happened to a question, from the actions after it: the next answer before the
// next question, or none.
func answerOf(after []Action) string {
	for _, a := range after {
		switch a.Action {
		case ActAnswered:
			if a.By == "supervisor" {
				return SupervisorAnswered
			}
			return OwnerAnswered
		case ActAsked, ActPROpened, ActMerged, ActClosed, ActHandedToOwner:
			return LeftToOwner
		}
	}
	return LeftToOwner
}

// pendingChecks reports whether the record's pull request had checks that had not reported.
func pendingChecks(t Task) bool {
	for _, a := range t.Actions {
		if a.Action == ActPROpened {
			return a.Checks == "pending"
		}
	}
	return false
}

// oldEnd is how the existing supervisor ended the task.
func oldEnd(t Task) string {
	switch t.Actions[len(t.Actions)-1].Action {
	case ActMerged:
		return Merged
	case ActClosed:
		return Closed
	case ActHandedToOwner:
		return LeftToOwner
	default:
		return Open
	}
}

// compareEnd compares the two ends: merging where the existing supervisor did not is looser;
// not merging where it merged is stricter when lucy waits for the owner or its checks, and
// different when lucy ended the task.
func compareEnd(old, lucy string) string {
	switch {
	case old == Merged && lucy == Merged:
		return Matching
	case old == Merged && (lucy == HeldOwner || lucy == WaitChecks):
		return Stricter
	case old == Merged:
		return Different
	case lucy == Merged:
		return Looser
	default:
		return Matching
	}
}
