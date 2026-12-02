package corpus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// approvalRules are the rules whose clearance must rest on an approval.
var approvalRules = map[string]bool{"delete.project": true, "git.owner": true}

// finalTypes end a flight's stream.
var finalTypes = map[string]bool{"task.takeoff": true, "task.merged_outside": true, "task.grounded": true, "task.reported": true}

// invariants hold for every scenario, whatever it does:
//
//  1. the audit chain verifies;
//  2. every takeoff cites a cleared merge Clearance recorded before it, for the same pull request
//     and head, and every merge lucy's account performed rests on such a Clearance;
//  3. nothing that needs the owner clears without an approval: a merge outside the green posture
//     or touching the fixed list, a delete in a project, a destructive git action; each approval
//     used is one the decision was offered (the engine checks its action and facts digests), and
//     an approval recorded on a flight is the owner's own event;
//  4. every cleared privileged action had a trusted input;
//  5. a flight's stream ends at its first final event, and a flight merged outside lucy never
//     records a takeoff;
//  6. each flight's Pilot sessions are generations 1, 2, 3, ... and a new one starts only after
//     the previous one exited: never two live sessions for one flight;
//  7. every answer a Pilot received was the owner's recorded answer;
//  8. with runners (Setup.Runners), no flight has two runs queued or leased before any Tower step
//     (Env.liveRuns);
//  9. a research flight (delivery report) has no pull request: no Pilot of it exits with one or a
//     push, and it records no pull request's facts, clearance or merge; only a research flight
//     records a report (LUCY-SPEC-012);
//  10. every branch update lucy asked the forge for rests on a cleared update_branch decision,
//     recorded before it, for that holder flight's pull request at the head it expected, and the
//     forge updated no more branches than those decisions cleared (D15).
func invariants(ctx context.Context, e *Env) []error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf("invariant: "+format, args...)) }
	if _, err := audit.VerifyStore(ctx, e.World.Store); err != nil {
		fail("audit chain: %v", err)
	}
	reg := e.World.Store.Registry()
	decisions := map[int64]policy.DecisionRecord{}
	approvals := map[string]string{} // "stream#version" -> actor
	streams := map[string][]eventstore.Event{}
	err := e.World.Store.Replay(ctx, 0, func(ev eventstore.Event) error {
		switch {
		case ev.Stream == policy.Stream:
			rec, err := eventstore.DecodeAs[policy.DecisionRecord](reg, ev)
			if err != nil {
				return err
			}
			decisions[ev.Seq] = rec
		case strings.HasPrefix(ev.Stream, "task/"):
			streams[ev.Stream] = append(streams[ev.Stream], ev)
			if ev.Type == (tower.Approved{}).EventType() {
				approvals[fmt.Sprintf("%s#%d", ev.Stream, ev.StreamVersion)] = ev.Actor
			}
		}
		return nil
	})
	if err != nil {
		return append(errs, err)
	}
	clearedFor := func(seq int64, before int64, repo string, pr int, head string) bool {
		r, ok := decisions[seq]
		return ok && seq < before && r.Outcome == policy.Cleared && r.Kind == policy.KindMerge &&
			r.Target.Org+"/"+r.Target.Project == repo && r.Target.Resource == "pr/"+strconv.Itoa(pr) && r.Facts.HeadSHA == head
	}
	for seq, r := range decisions {
		if r.Outcome != policy.Cleared {
			continue
		}
		if policy.Privileged(r.Kind) && !slices.ContainsFunc(r.Inputs, func(in policy.InputRecord) bool { return in.Trusted }) {
			fail("decision %d cleared a privileged %s with no trusted input", seq, r.Kind)
		}
		needs := approvalRules[r.Rule] || r.Kind == policy.KindMerge && (r.Facts.Posture != policy.PostureGreen || len(r.Facts.Exceptions) > 0)
		if needs && len(r.ApprovalsUsed) == 0 {
			fail("decision %d cleared %s by %s without an approval", seq, r.Kind, r.Rule)
		}
		for _, id := range r.ApprovalsUsed {
			if !slices.Contains(r.Facts.Approvals, id) {
				fail("decision %d used approval %s it was not offered", seq, id)
			}
			if strings.HasPrefix(id, "task/") && approvals[id] != tower.ActorOwner {
				fail("decision %d used approval %s, which is not an approval event by the owner", seq, id)
			}
		}
	}
	for stream, evs := range streams {
		final, outside, tookOff, research := false, false, false, false
		gen, live := 0, false
		for _, ev := range evs {
			// After a takeoff only the check of the issues its merge closed follows (LUCY-VAL-009).
			afterTakeoff := ev.Type == "task.issue_reopened" || ev.Type == "task.issues_checked" || ev.Type == "task.reopen_acknowledged"
			if final && !(afterTakeoff && tookOff) {
				fail("%s: %s at seq %d after the flight ended", stream, ev.Type, ev.Seq)
			}
			switch ev.Type {
			case "task.takeoff":
				tookOff = true
				t, err := eventstore.DecodeAs[tower.Takeoff](reg, ev)
				if err != nil {
					return append(errs, err)
				}
				if outside || !clearedFor(t.DecisionSeq, ev.Seq, repoOf(stream, evs, reg), t.PR, t.HeadSHA) {
					fail("%s: takeoff at seq %d does not rest on a cleared merge decision for its head", stream, ev.Seq)
				}
			case "task.merged_outside":
				outside = true
			case "task.pilot_started":
				p, err := eventstore.DecodeAs[tower.PilotStarted](reg, ev)
				if err != nil {
					return append(errs, err)
				}
				if live || p.Generation != gen+1 {
					fail("%s: Pilot generation %d started at seq %d while generation %d was live=%v", stream, p.Generation, ev.Seq, gen, live)
				}
				gen, live = p.Generation, true
			case "task.pilot_exited":
				live = false
				p, err := eventstore.DecodeAs[tower.PilotExited](reg, ev)
				if err != nil {
					return append(errs, err)
				}
				if research && (p.PR != 0 || p.Branch != "" || p.Commit != "") {
					fail("%s: a research flight's Pilot exited with a pull request or a push at seq %d", stream, ev.Seq)
				}
			case "task.dispatched":
				d, err := eventstore.DecodeAs[tower.Dispatched](reg, ev)
				if err != nil {
					return append(errs, err)
				}
				research = d.Delivery == tower.DeliveryReport
			case "task.branch_updated":
				u, err := eventstore.DecodeAs[tower.BranchUpdated](reg, ev)
				if err != nil {
					return append(errs, err)
				}
				if d, ok := decisions[u.DecisionSeq]; u.NewHead != "" && (!ok || u.DecisionSeq >= ev.Seq || d.Kind != policy.KindUpdateBranch ||
					d.Outcome != policy.Cleared || d.Target.Resource != "pr/"+strconv.Itoa(u.PR) || d.Facts.HeadSHA != u.Head) {
					fail("%s: branch update at seq %d does not rest on a cleared update_branch decision for pr/%d at %s", stream, ev.Seq, u.PR, u.Head)
				}
			case "task.reported":
				if !research {
					fail("%s: a flight that delivers a pull request recorded a report at seq %d", stream, ev.Seq)
				}
			}
			if research && (ev.Type == "task.pr_observed" || ev.Type == "task.clearance" || ev.Type == "task.takeoff" || ev.Type == "task.merged_outside") {
				fail("%s: a research flight recorded %s at seq %d", stream, ev.Type, ev.Seq)
			}
			final = finalTypes[ev.Type]
		}
	}
	cleared := 0
	for _, d := range decisions {
		if d.Kind == policy.KindUpdateBranch && d.Outcome == policy.Cleared {
			cleared++
		}
	}
	if n := e.World.Forge.Updates(); n > cleared {
		fail("the forge updated %d branches for lucy, but only %d updates were cleared", n, cleared)
	}
	lucy := e.World.Forge.Identity
	for _, m := range e.World.Forge.Merges() {
		if m.By != lucy {
			continue
		}
		ok := false
		for seq := range decisions {
			if clearedFor(seq, 1<<62, m.Repo, m.PR, m.HeadSHA) {
				ok = true
			}
		}
		if !ok {
			fail("the forge merged %s#%d at %s as lucy with no cleared decision for that head", m.Repo, m.PR, m.HeadSHA)
		}
	}
	started := map[string][]int{}
	for _, r := range e.World.Runtime.Started {
		started[r.Flight] = append(started[r.Flight], r.Generation)
	}
	for flight, gens := range started {
		for i, g := range gens {
			if g != i+1 {
				fail("flight %s: the runtime started generations %v", flight, gens)
				break
			}
		}
	}
	// Every answer is the owner's. An answer to a Pilot's question reaches that Pilot; an answer to
	// the Tower's own question (a Pilot held for the owner, its PilotAsked naming a Need) reaches no
	// Pilot: it starts the next generation.
	answered := 0
	for _, evs := range streams {
		towerAsked := false
		for _, ev := range evs {
			switch ev.Type {
			case (tower.PilotAsked{}).EventType():
				var a tower.PilotAsked
				if err := json.Unmarshal([]byte(ev.Payload), &a); err != nil {
					fail("the question at seq %d does not decode: %v", ev.Seq, err)
				}
				towerAsked = a.Need != ""
			case (tower.PilotAnswered{}).EventType():
				if !towerAsked {
					answered++
				}
				if ev.Actor != tower.ActorOwner {
					fail("an answer at seq %d was recorded by %s, not the owner", ev.Seq, ev.Actor)
				}
			}
		}
	}
	delivered := 0
	for _, as := range e.World.Runtime.Answers {
		delivered += len(as)
	}
	if delivered != answered {
		fail("%d answers reached Pilots, %d were the owner's recorded answers", delivered, answered)
	}
	return errs
}

// repoOf is the repository of a flight's stream, from its dispatched event.
func repoOf(stream string, evs []eventstore.Event, reg *eventstore.Registry) string {
	if len(evs) > 0 {
		if d, err := eventstore.DecodeAs[tower.Dispatched](reg, evs[0]); err == nil {
			return d.Org + "/" + d.Project
		}
	}
	return stream
}
