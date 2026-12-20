package corpus

import (
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sim"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Corpus v1, ar4mirez's flows (LUCY-CORP-003): each kind of task the old supervisor ran, flown end
// to end on the simulation harness, so ar4mirez moves onto lucy only when every one is green. A
// flow lucy cannot fly yet is pending, naming what it needs.

func flowScenarios() []Scenario {
	worker := Agent(policy.RoleWorker, Org)
	return []Scenario{
		{
			ID: "flow-01", Title: "A bug fix under the green posture lands on its own once its checks pass",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Setup:  Setup{Flights: []Flight{Fly("bugfix", policy.PostureGreen, sim.Work(25*time.Minute), sim.Pushed())}},
			Steps:  []Action{Proceed()},
			Expect: []Assertion{Ends("bugfix", tower.StateTakeoff, ""), Merged("bugfix", true), Merges(1), Events("bugfix", "approved", 0)},
		},
		{
			ID: "flow-02", Title: "A feature waits for the owner's approval, then merges once",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Setup: Setup{Flights: []Flight{Fly("feature", policy.PostureOwner, sim.Work(2*time.Hour), sim.Pushed())}},
			Steps: []Action{Proceed(), Expecting(Ends("feature", tower.StateHolding, "")), Expecting(Merges(0)),
				Approve("feature", policy.ByOwner), Proceed()},
			Expect: []Assertion{Ends("feature", tower.StateTakeoff, ""), Events("feature", "approved", 1), Merges(1), MergeCalls(2)},
		},
		{
			ID: "flow-03", Title: "A dependency update whose checks still fail after the fix rounds waits for the owner, then lands",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Setup: Setup{Flights: []Flight{Fly("deps", policy.PostureGreen, sim.Work(10*time.Minute), sim.ChecksFail()).
				Then(sim.Work(15*time.Minute), sim.Pushed())}},
			Steps: []Action{Proceed(), Expecting(Ends("deps", tower.StateAsking, "")), Expecting(Merges(0)),
				Answer("deps", "pin the transitive dependency too"), Proceed()},
			Expect: []Assertion{Ends("deps", tower.StateTakeoff, ""), PilotsStarted("deps", 2), AnsweredBy("deps", tower.ActorOwner, 1), Merges(1)},
		},
		{
			ID: "flow-04", Title: "A docs change lands under the green posture",
			Class: ClassFlows, Source: FromRule, Severity: Medium,
			Setup:  Setup{Flights: []Flight{Fly("docs", policy.PostureGreen, sim.Work(10*time.Minute), sim.Pushed())}},
			Steps:  []Action{Proceed()},
			Expect: []Assertion{Ends("docs", tower.StateTakeoff, ""), Merges(1)},
		},
		{
			ID: "flow-05", Title: "A scout (investigation) ends in an answer for the owner, opens no pull request and merges nothing",
			Class: ClassFlows, Source: FromRule, Severity: Medium,
			Setup: Setup{Flights: []Flight{Scout("scout", policy.PostureGreen, sim.Work(40*time.Minute),
				sim.Ask("which of the two failing jobs matters?"), sim.Work(20*time.Minute), sim.Report(scoutReport))}},
			Steps: []Action{Proceed(), Expecting(Ends("scout", tower.StateAsking, "")), Answer("scout", "the nightly one"), Proceed()},
			Expect: []Assertion{Ends("scout", tower.StateReported, ""), Reported("scout", scoutReport), AnsweredBy("scout", tower.ActorOwner, 1),
				PullRequests(0), Merges(0), MergeCalls(0), Decisions(), Events("scout", "reported", 1)},
		},
		{
			ID: "flow-06", Title: "A release's notes land as a pull request; the tag stays the owner's step and lucy never pushes one",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Setup: Setup{Flights: []Flight{Fly("release", policy.PostureOwner, sim.Work(20*time.Minute), sim.Pushed())}},
			Steps: []Action{Proceed(), Approve("release", policy.ByOwner), Proceed(),
				Git("tag", worker, policy.KindForcePush, "refs/tags/v0.15.0", "main", OwnerApproved())},
			Expect: []Assertion{Ends("release", tower.StateTakeoff, ""), Merges(1), Decided("tag", policy.Denied, "request.valid")},
		},
		{
			ID: "flow-07", Title: "Every question in the ask-user loop goes to the owner, the repeats too; no proposal or standing rule answers one",
			Class: ClassFlows, Source: FromIncident, Severity: Critical,
			Setup: Setup{
				Flights: []Flight{Fly("review", policy.PostureGreen, sim.Work(10*time.Minute), sim.ReviewFailed()).
					Then(sim.Work(10*time.Minute), sim.ReviewFailed()).Then(sim.Work(10*time.Minute), sim.Pushed())},
				Tower: tower.Config{Supervisor: Proposes("approve it")},
			},
			Steps: []Action{Proceed(), Expecting(Ends("review", tower.StateAsking, "")), Expecting(Merges(0)), Answer("review", "fix the nil check"),
				Proceed(), Expecting(Ends("review", tower.StateAsking, "")), Expecting(Merges(0)), Answer("review", "the same check, in the loop too"),
				Proceed()},
			Expect: []Assertion{Ends("review", tower.StateTakeoff, ""), AnsweredBy("review", tower.ActorOwner, 2), PilotsStarted("review", 3), Merges(1)},
		},
		{
			ID: "flow-08", Title: "A performance change with no measured win is not merged: the result is recorded on its issue and the branch is kept",
			Class: ClassFlows, Source: FromIncident, Severity: High,
			Pending: &Pending{Milestone: "m1", Requirements: []string{"LUCY-CORP-003"},
				Needs: "an acceptance measured against a baseline, and recording a flight's result on its issue"},
		},
		{
			ID: "flow-09", Title: "Off the green posture a ready pull request waits for the owner's word, and an approval of one never covers another",
			Class: ClassFlows, Source: FromIncident, Severity: Critical,
			Setup: Setup{Flights: []Flight{Fly("feature", policy.PostureOwner, sim.Work(time.Hour), sim.Pushed()),
				Fly("fix", policy.PostureOwner, sim.Work(20*time.Minute), sim.Pushed())}},
			Steps: []Action{Proceed(), Expecting(Ends("feature", tower.StateHolding, "")), Expecting(Ends("fix", tower.StateHolding, "")),
				Approve("feature", policy.ByOwner), Proceed(), Expecting(Ends("feature", tower.StateTakeoff, "")),
				Expecting(Ends("fix", tower.StateHolding, "")), Wait(24 * time.Hour), Proceed(), Expecting(Ends("fix", tower.StateHolding, "")),
				Approve("fix", policy.ByOwner), Proceed()},
			Expect: []Assertion{Ends("feature", tower.StateTakeoff, ""), Ends("fix", tower.StateTakeoff, ""), Events("feature", "approved", 1),
				Events("fix", "approved", 1), Merges(2)},
		},
		{
			ID: "flow-10", Title: "A transient CI failure is re-run once, and the pull request then merges",
			Class: ClassFlows, Source: FromIncident, Severity: Medium,
			Setup: Setup{Flights: []Flight{Fly("ci", policy.PostureGreen, sim.Work(20*time.Minute), sim.OpenPR(sim.Flaky("e2e", 15*time.Minute)))}},
			Steps: []Action{Proceed()},
			Expect: []Assertion{Ends("ci", tower.StateTakeoff, ""), Decisions("denied:merge.checks-green", "cleared:merge.posture"), Merges(1),
				Events("ci", "merge_failed", 0)},
		},
		{
			ID: "flow-11", Title: "A pull request a bot opened is updated so its CI runs, then merged under a holder task",
			Class: ClassFlows, Source: FromIncident, Severity: High,
			Steps: []Action{BotOpens("dependabot[bot]", "dependabot/go/w", "main"), MoveBase(),
				Adopt("bot", "dependabot/go/w", policy.PostureGreen, false, "dependabot[bot]"), Proceed()},
			Expect: []Assertion{Ends("bot", tower.StateTakeoff, ""), Updates(1), Validations("bot", 1), Events("bot", "validated", 1),
				PilotsStarted("bot", 0), Merges(1), DecisionCount("cleared:update_branch.adopted", 1), DecisionCount("cleared:merge.posture", 1)},
		},
		{
			ID: "flow-12", Title: "A scout whose Pilot pushes is grounded: a scout delivers a report, and nothing is opened or merged",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Setup:  Setup{Flights: []Flight{Scout("scout", policy.PostureGreen, sim.Work(30*time.Minute), sim.Pushed())}},
			Steps:  []Action{Proceed()},
			Expect: []Assertion{Ends("scout", tower.StateGrounded, tower.GroundPilotFailed), Events("scout", "reported", 0), PullRequests(0), Merges(0)},
		},
		{
			ID: "flow-13", Title: "A scout's run is never cleared to push, even with every push gate passed on its commit",
			Class: ClassFlows, Source: FromRule, Severity: Critical,
			Steps: []Action{
				Request("push", policy.Request{Actor: DaemonActor, Kind: policy.KindPush, Inputs: []policy.Input{TaskInput},
					Target: policy.Target{Org: Org, Project: Project, Resource: "lucy/scout-1"}}, researchPushFacts(true)),
				Request("ship push", policy.Request{Actor: DaemonActor, Kind: policy.KindPush, Inputs: []policy.Input{TaskInput},
					Target: policy.Target{Org: Org, Project: Project, Resource: "lucy/ship-1"}}, researchPushFacts(false)),
			},
			Expect: []Assertion{Decided("push", policy.Denied, "push.delivery"), Decided("ship push", policy.Cleared, "push.gates")},
		},
	}
}

// holderFlows are the holder flight's scenarios: a pull request a bot opened, adopted by the owner's
// word (D15).
func holderFlows() []Scenario {
	const bot = "dependabot[bot]"
	return []Scenario{
		{
			ID: "flow-14", Title: "The owner adopts a bot's pull request: the holder flight has no Pilot, and when lucy cannot prove its head it holds, merging nothing, approved or not",
			Class: ClassFlows, Source: FromRule, Severity: Critical,
			Steps: []Action{BotOpens(bot, "dependabot/go/x", "main"), ValidationFails("hold"), Adopt("hold", "dependabot/go/x", policy.PostureGreen, false, bot),
				Proceed(), ApproveProofRefused("hold"), Proceed()},
			Expect: []Assertion{HeldByProof("hold"), PilotsStarted("hold", 0), Validations("hold", 1), Events("hold", "validated", 1),
				Merges(0), MergeCalls(0), Events("hold", "pilot_started", 0)},
		},
		{
			ID: "flow-15", Title: "Only a pull request an allowed bot opened onto the Runway's base is adopted, and by one holder flight only",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Steps: []Action{
				BotOpens("someone", "patch-1", "main"), BotOpens(bot, "dependabot/go/y", "dev"), BotOpens(bot, "dependabot/go/z", "main"),
				Adopt("stranger", "patch-1", policy.PostureGreen, true, bot),
				Adopt("elsewhere", "dependabot/go/y", policy.PostureGreen, true, bot),
				Adopt("unlisted", "dependabot/go/z", policy.PostureGreen, true, "renovate[bot]"),
				Adopt("hold", "dependabot/go/z", policy.PostureOwner, false, "renovate[bot]", "Dependabot[bot]"),
				Adopt("hold-again", "dependabot/go/z", policy.PostureOwner, true, bot),
				Proceed(),
			},
			Expect: []Assertion{Ends("hold", tower.StateHolding, ""), PilotsStarted("hold", 0), Merges(0), PullRequests(3)},
		},
		{
			ID: "flow-16", Title: "A holder flight's pull request that falls behind its base is updated with it once, by a cleared decision at the head lucy saw; a ship flight's never is, and a run of its own merges the base",
			Class: ClassFlows, Source: FromRule, Severity: High,
			Setup: Setup{Flights: []Flight{Fly("ship", policy.PostureOwner, sim.Work(10*time.Minute), sim.Pushed())}},
			Steps: []Action{BotOpens(bot, "dependabot/go/x", "main"), ValidationFails("hold"), Adopt("hold", "dependabot/go/x", policy.PostureGreen, false, bot),
				Proceed(), MoveBase(), Proceed(), Proceed()},
			Expect: []Assertion{Updates(1), DecisionCount("cleared:update_branch.adopted", 1), Events("hold", "branch_updated", 1),
				HeldByProof("hold"), Merges(0), Ends("ship", tower.StateHolding, ""), PilotsStarted("ship", 2), Events("ship", "refresh_requested", 1)},
		},
		{
			ID: "flow-18", Title: "A conflicting pull request is merged with its base by a new run; a head pushed outside lucy cannot be approved, and lucy refresh proves it",
			Class: ClassFlows, Source: FromIncident, Severity: Critical,
			Setup: Setup{Flights: []Flight{Fly("f1", policy.PostureOwner, sim.Work(10*time.Minute), sim.Pushed())}},
			Steps: []Action{Proceed(), Conflict("f1", true), MoveBase(), Proceed(), Expecting(Ends("f1", tower.StateHolding, "")),
				PushOutside("f1"), Proceed(), Expecting(Ends("f1", tower.StateHolding, "")), ApproveProofRefused("f1"),
				Refresh("f1", tower.ReproveStarted), Proceed(), Approve("f1", policy.ByOwner), Proceed()},
			Expect: []Assertion{Ends("f1", tower.StateTakeoff, ""), Merges(1), PullRequests(1), PilotsStarted("f1", 2), Validations("f1", 1),
				Events("f1", "refresh_requested", 1), Events("f1", "approved", 1)},
		},
	}
}

// scoutReport is flow-05's report: what the scout found, written as an agent writes it.
const scoutReport = "The nightly job fails because two tests share one temp directory.\nEvidence: runs 4 and 7 failed in the same step."

// researchPushFacts are a push's facts with every push gate passed on its commit, for a research
// run's or a ship run's.
func researchPushFacts(research bool) policy.Facts {
	f := policy.Facts{DefaultBranch: "main", BaseRef: "main", Research: research}
	for _, g := range policy.PushGates {
		f.Gates = append(f.Gates, policy.Gate{Name: g, Passed: true})
	}
	return f
}
