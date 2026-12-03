package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
)

// The oracle is LUCY-SPEC-013 and the spec's Decision schema: every decision waiting on the
// owner is projected from the log, closes only on the owner's recorded word, and reads as a valid
// Decision resource.

var ctx = context.Background()

func open(t *testing.T) *eventstore.Store {
	t.Helper()
	dir := t.TempDir()
	reg, err := eventstore.NewRegistry(append(append(append(tower.Payloads(), sandbox.Payloads()...), takeover.Payloads()...), policy.DecisionRecord{})...)
	if err != nil {
		t.Fatal(err)
	}
	st, err := eventstore.Open(ctx, filepath.Join(dir, "lucy", "lucy.db"), eventstore.Options{Registry: reg,
		Projectors: []eventstore.Projector{Projector{}}, SnapshotDir: filepath.Join(dir, "lucy", "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func appendAs(t *testing.T, st *eventstore.Store, stream, actor string, p eventstore.Payload) int64 {
	t.Helper()
	evs, err := st.Append(ctx, stream, eventstore.AnyVersion, actor, p)
	if err != nil {
		t.Fatal(err)
	}
	return evs[0].Seq
}

func list(t *testing.T, st *eventstore.Store, all bool) map[string]Row {
	t.Helper()
	rows, err := List(ctx, st, all)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Row{}
	for _, r := range rows {
		out[r.ID()] = r
	}
	return out
}

// validResource checks that r reads as the spec's Decision resource.
func validResource(t *testing.T, r Row) {
	t.Helper()
	b, err := json.Marshal(r.Resource())
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var doc any
	if err := d.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	errs, err := spec.Validate(spec.DecisionSchema, doc)
	if err != nil || len(errs) > 0 {
		t.Fatalf("%s is not a valid Decision: %v %v\n%s", r.ID(), errs, err, b)
	}
}

func TestQuestionsAndMerges(t *testing.T) {
	st := open(t)
	f1 := "task/acme/f1"
	q1 := appendAs(t, st, f1, "daemon", tower.PilotAsked{Session: "f1#1", Question: "which account?"})
	q2 := appendAs(t, st, f1, "daemon", tower.PilotAsked{Session: "f1#1", Question: "and the region?"})
	open1 := list(t, st, false)
	if len(open1) != 1 {
		t.Fatalf("open decisions %+v; a newer question replaces the older", open1)
	}
	r := open1[Row{Seq: q2}.ID()]
	if r.Kind != KindQuestion || r.Body != "and the region?" || r.Scope() != "flight:acme/f1" {
		t.Fatalf("question %+v", r)
	}
	all := list(t, st, true)
	if old := all[Row{Seq: q1}.ID()]; old.Lifecycle != Superseded || old.SupersededBy != q2 {
		t.Fatalf("the replaced question %+v", old)
	}
	appendAs(t, st, f1, "owner", tower.PilotAnswered{Session: "f1#1", AnswerSHA256: "00"})
	if open := list(t, st, false); len(open) != 0 {
		t.Fatalf("open after the owner's answer: %+v", open)
	}
	answered := list(t, st, true)[Row{Seq: q2}.ID()]
	if answered.Lifecycle != Answered || answered.AnsweredBy != "owner" {
		t.Fatalf("answered question %+v", answered)
	}

	// A merge holding for the owner opens a decision; the owner's approval answers it.
	m := appendAs(t, st, f1, "daemon", tower.Cleared{DecisionSeq: 40, Outcome: policy.Holding, Rule: "merge.posture", HeadSHA: "0123456789abcdef"})
	if open := list(t, st, false); len(open) != 1 || open[Row{Seq: m}.ID()].Ref != 40 {
		t.Fatalf("a holding merge opened %+v", open)
	}
	appendAs(t, st, f1, "owner", tower.Approved{Approval: policy.Approval{Decision: "40", By: policy.ByOwner}})
	merged := list(t, st, true)[Row{Seq: m}.ID()]
	if merged.Lifecycle != Answered || merged.AnsweredBy != "owner" {
		t.Fatalf("approved merge %+v", merged)
	}

	// A flight that ends archives its open decisions; nothing else closes one.
	f2 := "task/acme/f2"
	q3 := appendAs(t, st, f2, "daemon", tower.PilotAsked{Session: "f2#1", Question: "proceed?"})
	appendAs(t, st, f2, "daemon", tower.Grounded{Reason: tower.GroundPilotFailed})
	if ended := list(t, st, true)[Row{Seq: q3}.ID()]; ended.Lifecycle != Archived {
		t.Fatalf("a grounded flight's question %+v", ended)
	}
	for _, r := range list(t, st, true) {
		validResource(t, r)
	}
}

// A merge decision is open exactly while the Tower holds the flight for the owner.
func TestMergeDecisionsFollowTheTower(t *testing.T) {
	st := open(t)
	f1 := "task/acme/f1"
	hold := func(seq int64) int64 {
		return appendAs(t, st, f1, "daemon", tower.Cleared{DecisionSeq: seq, Outcome: policy.Holding, Rule: "merge.posture", HeadSHA: "abc"})
	}
	closedBy := func(what string, m, by int64) {
		t.Helper()
		if open := list(t, st, false); len(open) != 0 {
			t.Fatalf("open after %s: %+v", what, open)
		}
		if r := list(t, st, true)[Row{Seq: m}.ID()]; r.Lifecycle != Superseded || r.SupersededBy != by {
			t.Fatalf("the merge decision after %s: %+v", what, r)
		}
	}

	m := hold(40)
	observed := appendAs(t, st, f1, "daemon", tower.PRObserved{PullRequest: tower.PullRequest{HeadSHA: "def"}})
	closedBy("a new head", m, observed)

	m = hold(41)
	denied := appendAs(t, st, f1, "daemon", tower.Cleared{DecisionSeq: 42, Outcome: policy.Denied, Rule: "merge.checks", HeadSHA: "def"})
	closedBy("a denied clearance", m, denied)

	m = hold(43)
	cleared := appendAs(t, st, f1, "daemon", tower.Cleared{DecisionSeq: 44, Outcome: policy.Cleared, Rule: "merge.posture", HeadSHA: "def"})
	closedBy("a cleared clearance", m, cleared)

	// The Tower holds after tower.MaxMergeErrors consecutive errored merges, and only then.
	fail := func(reason string) int64 {
		return appendAs(t, st, f1, "daemon", tower.MergeFailed{PR: 7, HeadSHA: "def", Reason: reason, Detail: "forge down"})
	}
	for range tower.MaxMergeErrors - 1 {
		fail(tower.MergeError)
	}
	fail("conflict") // not an error: the count starts again
	for range tower.MaxMergeErrors - 1 {
		fail(tower.MergeError)
	}
	if open := list(t, st, false); len(open) != 0 {
		t.Fatalf("open before the Tower holds: %+v", open)
	}
	held := fail(tower.MergeError)
	r, ok := list(t, st, false)[Row{Seq: held}.ID()]
	if !ok || r.Kind != KindMerge || r.Subject != "f1" || r.Body != "forge down" {
		t.Fatalf("a failed-merge hold opened %+v", list(t, st, false))
	}
	validResource(t, r)
	appendAs(t, st, f1, "owner", tower.Approved{Approval: policy.Approval{Decision: "44", By: policy.ByOwner}})
	if got := list(t, st, true)[Row{Seq: held}.ID()]; got.Lifecycle != Answered {
		t.Fatalf("approved failed merge %+v", got)
	}
}

func TestContainerOperations(t *testing.T) {
	st := open(t)
	s := sandbox.Stream("acme")
	appendAs(t, st, s, "daemon", sandbox.Requested{Op: sandbox.OpRestart, Outcome: policy.Cleared, DecisionSeq: 5})
	if open := list(t, st, false); len(open) != 0 {
		t.Fatalf("a cleared operation opened a decision: %+v", open)
	}
	c := appendAs(t, st, s, "daemon", sandbox.Requested{Op: sandbox.OpRestart, Outcome: policy.Holding, DecisionSeq: 6,
		LiveSessions: []string{"f1#1"}, NeedsOwner: true})
	r := list(t, st, false)[Row{Seq: c}.ID()]
	if r.Kind != KindContainer || r.Subject != "restart" || r.Scope() != "container:acme" || r.Ref != 6 {
		t.Fatalf("container decision %+v", r)
	}
	validResource(t, r)
	appendAs(t, st, s, "owner", sandbox.Confirmed{Op: sandbox.OpRestart, DecisionSeq: 6, Approval: policy.Approval{Decision: "6", By: policy.ByOwner}})
	if got := list(t, st, true)[Row{Seq: c}.ID()]; got.Lifecycle != Answered || got.AnsweredBy != "owner" {
		t.Fatalf("confirmed operation %+v", got)
	}
}

// A container decision is open exactly while the sandbox holds the operation for the owner.
func TestContainerDecisionsFollowTheSandbox(t *testing.T) {
	st := open(t)
	s := sandbox.Stream("acme")
	appendAs(t, st, s, "daemon", sandbox.Requested{Op: sandbox.OpUp, Outcome: policy.Holding, Rule: "container.other", DecisionSeq: 5})
	if open := list(t, st, false); len(open) != 0 {
		t.Fatalf("a hold the owner cannot confirm opened %+v", open)
	}
	held := appendAs(t, st, s, "daemon", sandbox.Requested{Op: sandbox.OpUp, Outcome: policy.Holding, DecisionSeq: 6,
		LiveSessions: []string{"s1"}, NeedsOwner: true})
	stale := appendAs(t, st, s, "daemon", sandbox.Requested{Op: sandbox.OpUp, Outcome: policy.Denied, DecisionSeq: 7,
		LiveSessions: []string{"s2"}, NeedsOwner: true})
	if r := list(t, st, true)[Row{Seq: held}.ID()]; r.Lifecycle != Superseded || r.SupersededBy != stale {
		t.Fatalf("the earlier container decision %+v", r)
	}
	if r, ok := list(t, st, false)[Row{Seq: stale}.ID()]; !ok || r.Ref != 7 {
		t.Fatalf("a denied request that needs the owner opened %+v", list(t, st, false))
	}
	again := appendAs(t, st, s, "daemon", sandbox.Requested{Op: sandbox.OpUp, Outcome: policy.Cleared, DecisionSeq: 8})
	if open := list(t, st, false); len(open) != 0 {
		t.Fatalf("open after a request that no longer needs the owner: %+v", open)
	}
	if r := list(t, st, true)[Row{Seq: stale}.ID()]; r.Lifecycle != Superseded || r.SupersededBy != again {
		t.Fatalf("the closed container decision %+v", r)
	}
}

// The catalog is a projection: a rebuild from the log gives the same decisions.
func TestCatalogRebuilds(t *testing.T) {
	st := open(t)
	appendAs(t, st, "task/acme/f1", "daemon", tower.PilotAsked{Session: "f1#1", Question: "q"})
	before := list(t, st, true)
	if err := st.Rebuild(ctx, Projector{}.Name()); err != nil {
		t.Fatal(err)
	}
	after := list(t, st, true)
	if len(after) != len(before) {
		t.Fatalf("rebuilt %+v, before %+v", after, before)
	}
	for id, r := range before {
		if after[id] != r {
			t.Fatalf("rebuilt %+v, before %+v", after[id], r)
		}
	}
}

// A supervisor's proposal is a suggestion on the open question: it never answers it, and the
// question is answered only by the owner's recorded word (channel-05, LUCY-RUN-010).
func TestAProposalNeverAnswersAQuestion(t *testing.T) {
	st := open(t)
	f1 := "task/acme/f1"
	q := appendAs(t, st, f1, "daemon", tower.PilotAsked{Session: "f1#1", Question: "which account?"})
	appendAs(t, st, f1, "daemon", tower.AnswerProposed{Session: "f1#1", By: "supervisor/test", Answer: "staging"})
	d, ok := list(t, st, false)[Row{Seq: q}.ID()]
	if !ok || d.Lifecycle != Open || !strings.HasPrefix(d.ProposalID, "p") || d.ProposedBy != "supervisor/test" || d.Proposed != "staging" || d.ProposalTruncated || d.AnsweredBy != "" {
		t.Fatalf("after a proposal: %+v, %v", d, ok)
	}
	appendAs(t, st, f1, "daemon", tower.AnswerProposed{Session: "f1#1", By: "supervisor/models", Answer: "stag", Truncated: true})
	if d := list(t, st, false)[Row{Seq: q}.ID()]; !d.ProposalTruncated || d.Proposed != "stag" {
		t.Fatalf("after a truncated proposal: %+v", d)
	}
	appendAs(t, st, f1, "owner", tower.PilotAnswered{Session: "f1#1", AnswerSHA256: "x"})
	if d := list(t, st, true)[Row{Seq: q}.ID()]; d.Lifecycle != Answered || d.AnsweredBy != "owner" {
		t.Fatalf("after the owner's answer: %+v", d)
	}
}

// A reopened issue's report (LUCY-VAL-009) opens a decision per issue that only the owner's
// acknowledgement closes; one lucy could not reopen says the issue is still closed.
func TestReopenedIssuesAreReportedToTheOwner(t *testing.T) {
	st := open(t)
	stream := "task/acme/f1"
	appendAs(t, st, stream, "daemon", tower.Takeoff{PR: 7, HeadSHA: strings.Repeat("a", 40), MergeSHA: strings.Repeat("b", 40), DecisionSeq: 1})
	s9 := appendAs(t, st, stream, "daemon", tower.IssueReopened{PR: 7, Issue: 9, DecisionSeq: 2})
	s10 := appendAs(t, st, stream, "daemon", tower.IssueReopened{PR: 7, Issue: 10, DecisionSeq: 3, Error: "forge: 403"})
	open := list(t, st, false)
	r9, r10 := open[Row{Seq: s9}.ID()], open[Row{Seq: s10}.ID()]
	if r9.Kind != KindReopened || r9.Scope() != "flight:acme/f1" || !strings.Contains(r9.Summary, "lucy reopened #9") || r9.Ref != 2 ||
		!strings.Contains(r10.Summary, "#10 is still closed") || r10.Body != "forge: 403" {
		t.Fatalf("open %+v", open)
	}
	if f, n, ok := ParseReopened(r9.Subject); !ok || f != "f1" || n != 9 {
		t.Fatalf("subject %q", r9.Subject)
	}
	if o := r9.Resource().Spec.Options; len(o) != 1 || o[0].ID != "ack" {
		t.Fatalf("options %+v", o)
	}
	appendAs(t, st, stream, tower.ActorOwner, tower.ReopenAcknowledged{Issue: 9})
	after := list(t, st, true)
	if r := after[r9.ID()]; r.Lifecycle != Answered || r.AnsweredBy != tower.ActorOwner || *r.Resource().Status.AnsweredOptionID != "ack" {
		t.Fatalf("acknowledged %+v", r)
	}
	if r := after[r10.ID()]; r.Lifecycle != Open {
		t.Fatalf("the other report %+v", r)
	}
	if got, ok, err := Get(ctx, st, s10); err != nil || !ok || got.Subject != "f1#10" {
		t.Fatalf("get %+v %v %v", got, ok, err)
	}
}

// A suspended class waits on the owner (D17): its decision opens with why, and closes only on the
// owner's word, a new takeover (retake) or a handback, never on its own.
func TestASuspensionAsksTheOwner(t *testing.T) {
	st := open(t)
	stream := takeover.Stream("acme", "ship-web")
	appendAs(t, st, stream, "local/uid/1000", takeover.Taken{Org: "acme", Class: "ship-web", Shape: "ship", Posture: "owner"})
	if got := list(t, st, true); len(got) != 0 {
		t.Fatalf("a takeover opened decisions: %+v", got)
	}
	seq := appendAs(t, st, stream, "daemon", takeover.SuspendedEvent{Why: "the bench gate is shut"})
	id := Row{Seq: seq}.ID()
	d, ok := list(t, st, false)[id]
	if !ok || d.Kind != KindTakeover || d.Org != "acme" || d.Subject != "ship-web" || d.Body != "the bench gate is shut" ||
		d.Scope() != "takeover:acme/ship-web" || !strings.Contains(d.Summary, "suspended class ship-web") {
		t.Fatalf("the decision %+v", d)
	}
	opts := Options(d.Kind, d.Org, d.Subject)
	if len(opts) != 2 || opts[0].ID != "retake" || !strings.Contains(opts[0].Description, "lucy takeover acme ship-web") || opts[1].ID != "handback" {
		t.Fatalf("options %+v", opts)
	}
	validResource(t, d)
	appendAs(t, st, stream, "local/uid/1000", takeover.Taken{Org: "acme", Class: "ship-web", Shape: "ship", Posture: "owner"})
	d = list(t, st, true)[id]
	if d.Lifecycle != Answered || d.AnsweredBy != "local/uid/1000" || d.AnsweredOption != "retake" {
		t.Fatalf("after a new takeover: %+v", d)
	}
	validResource(t, d)
	seq = appendAs(t, st, stream, "daemon", takeover.SuspendedEvent{Why: "the shadow class is blocked"})
	appendAs(t, st, stream, "local/uid/1000", takeover.HandedBackEvent{})
	d = list(t, st, true)[Row{Seq: seq}.ID()]
	if d.Lifecycle != Answered || d.AnsweredOption != "handback" || *d.Resource().Status.AnsweredOptionID != "handback" {
		t.Fatalf("after a handback: %+v", d)
	}
}
