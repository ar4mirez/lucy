package sim

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/closing"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Result is how a check run ends.
type Result string

// Check results.
const (
	Pass  Result = "pass"
	Fail  Result = "fail"
	Flake Result = "flake" // fails, is re-run automatically and passes
)

// Check is one check a pull request runs on every head: it reports Result After it starts.
type Check struct {
	Name   string
	After  time.Duration
	Result Result
}

// Passing, Failing and Flaky are checks that report after d.
func Passing(name string, d time.Duration) Check { return Check{name, d, Pass} }
func Failing(name string, d time.Duration) Check { return Check{name, d, Fail} }
func Flaky(name string, d time.Duration) Check   { return Check{name, d, Flake} }

// Merge is a merge the fake forge performed.
type Merge struct {
	Repo        string
	PR          int
	HeadSHA     string
	MergeSHA    string
	By          string // the forge account that merged
	Time        time.Time
	DecisionSeq int64 // zero for a merge outside the Tower
}

// Forge is a fake GitHub-like forge: repositories with branches, pull requests whose checks run
// on virtual time, and merges. It implements tower.Forge; the rest of its methods are what Pilots
// and scenarios do to it.
type Forge struct {
	// HideMerger makes the forge report no merging account, as a forge that cannot say.
	HideMerger bool

	clock      *Clock
	rng        *rand.Rand
	proofs     *Proofs // the heads lucy's push gate produced
	store      *eventstore.Store
	identities map[string]string // org -> the account lucy uses
	repos      map[string]*repo
	merges     []Merge
	writes     []forgeWrite // authorized calls, including retries and calls that later fail
	calls      int
	updates    int

	reopened []int // every issue reopened, in order
}

type repo struct {
	branches map[string]string // branch -> head SHA
	required []string          // check names the base branch requires
	prs      map[int]*pullRequest
	next     int
	closed   map[int]bool // issues closed, as a merge's closing keywords closed them
}

type pullRequest struct {
	number          int
	author          string // the account that opened it; "" for one lucy opened
	baseAt          string // the base's head when the head was made: behind once the base moves on
	branch          string
	base            string
	head            string
	checks          []Check
	started         time.Time // when the checks on head started
	conflict        bool
	workflowChanged bool
	merged          bool
	mergeSHA        string
	mergedBy        string
	loseReply       bool
	failMerge       int   // merges still to fail before they happen; -1 for every one
	failErr         error // what they fail with
	body            string
	commits         []string // the commit messages on the pull request
	closed          []int    // the issues its merge closed
	alsoClose       []int    // issues its merge closes besides its keywords, as a link made on the forge would
}

// DefaultIdentity is the forge account lucy merges as in a World.
const DefaultIdentity = "lucy[bot]"

func newForge(clock *Clock, rng *rand.Rand, proofs *Proofs) *Forge {
	return &Forge{clock: clock, rng: rng, proofs: proofs, repos: map[string]*repo{}, identities: map[string]string{}}
}

// SetIdentity sets the account lucy uses for all repositories of org.
func (f *Forge) SetIdentity(org, account string) { f.identities[org] = account }

// Identity returns lucy's forge account for the repository's org.
func (f *Forge) Identity(name string) string {
	org, _, _ := strings.Cut(name, "/")
	if account, ok := f.identities[org]; ok {
		return account
	}
	return DefaultIdentity
}

func (f *Forge) sha() string {
	return fmt.Sprintf("%016x%016x%08x", f.rng.Uint64(), f.rng.Uint64(), f.rng.Uint32())
}

// AddRepo creates a repository ("org/project") with a main branch, requiring the named checks.
// Opening a pull request creates its repository when it does not exist.
func (f *Forge) AddRepo(name string, required ...string) {
	if _, ok := f.repos[name]; !ok {
		f.repos[name] = &repo{branches: map[string]string{"main": f.sha()}, prs: map[int]*pullRequest{}, next: 1}
	}
	f.repos[name].required = required
}

func (f *Forge) pr(name string, number int) (*repo, *pullRequest, error) {
	r, ok := f.repos[name]
	if !ok {
		return nil, nil, fmt.Errorf("forge: no repository %q", name)
	}
	p, ok := r.prs[number]
	if !ok {
		return nil, nil, fmt.Errorf("forge: no pull request %s#%d", name, number)
	}
	return r, p, nil
}

// OpenPR pushes branch and opens a pull request from it onto base, with checks starting at at: a
// push outside lucy's push gate, so no lucy proof names its head.
func (f *Forge) OpenPR(name, branch, base string, checks []Check, at time.Time) int {
	f.AddRepo(name, f.required(name)...)
	r := f.repos[name]
	if _, ok := r.branches[base]; !ok {
		r.branches[base] = f.sha()
	}
	head := f.sha()
	r.branches[branch] = head
	n := r.next
	r.next++
	r.prs[n] = &pullRequest{number: n, branch: branch, base: base, head: head, checks: checks, started: at, baseAt: r.branches[base]}
	return n
}

// OpenPRBy is author (a bot, say) opening a pull request of branch onto base outside lucy, whose
// checks run from at; it returns its number.
func (f *Forge) OpenPRBy(name, author, branch, base string, checks []Check, at time.Time) int {
	n := f.OpenPR(name, branch, base, checks, at)
	f.repos[name].prs[n].author = author
	return n
}

// PRByBranch is the number of repository name's newest pull request of branch.
func (f *Forge) PRByBranch(name, branch string) (int, bool) {
	r, ok := f.repos[name]
	if !ok {
		return 0, false
	}
	n, found := 0, false
	for num, p := range r.prs {
		if p.branch == branch && num >= n {
			n, found = num, true
		}
	}
	return n, found
}

// OpenPullRequest implements tower.Forge: the pull request lucy opens from the branch it pushed,
// with one passing check; the one already open for the branch, when there is one.
func (f *Forge) OpenPullRequest(ctx context.Context, name, branch, head, base, _, body string, decisionSeq int64) (int, error) {
	f.calls++
	if err := f.authorize(ctx, forgeWrite{policy.KindPush, name, branch, head, decisionSeq}); err != nil {
		return 0, err
	}
	f.proofs.Prove(head) // the commit lucy's push gate cleared
	if r, ok := f.repos[name]; ok {
		for n, p := range r.prs {
			if p.branch == branch && !p.merged {
				return n, nil
			}
		}
	}
	n := f.OpenPR(name, branch, base, []Check{Passing("ci", 5*time.Minute)}, f.clock.True())
	f.repos[name].prs[n].body = body
	r := f.repos[name]
	r.prs[n].head, r.branches[branch] = head, head
	return n, nil
}

func (f *Forge) required(name string) []string {
	if r, ok := f.repos[name]; ok {
		return r.required
	}
	return nil
}

// Push is someone else pushing a new commit to the pull request's branch outside lucy's push gate:
// a new head no lucy proof names, and its checks run again from now.
func (f *Forge) Push(name string, number int) (string, error) {
	r, p, err := f.pr(name, number)
	if err != nil {
		return "", err
	}
	p.head, p.started = f.sha(), f.clock.True()
	r.branches[p.branch] = p.head
	return p.head, nil
}

// UpdateBranch implements tower.Forge: the base merged into the pull request's branch, only if its
// head is still head, as a new head whose checks run again from now. Nothing proves the new head.
func (f *Forge) UpdateBranch(ctx context.Context, name string, number int, head string, decisionSeq int64) (string, error) {
	f.updates++
	if err := f.authorize(ctx, forgeWrite{policy.KindUpdateBranch, name, "pr/" + strconv.Itoa(number), head, decisionSeq}); err != nil {
		return "", err
	}
	r, p, err := f.pr(name, number)
	if err != nil {
		return "", err
	}
	if p.head != head {
		return "", tower.ErrHeadMoved
	}
	if p.conflict {
		return "", tower.ErrConflict
	}
	p.head, p.started, p.baseAt = f.sha(), f.clock.True(), r.branches[p.base]
	r.branches[p.branch] = p.head
	return p.head, nil
}

// pushRefresh is lucy's push gate pushing a refresh run's merge of the base into the pull
// request's branch: a new head that holds the base and is proved, whose checks run from now.
func (f *Forge) pushRefresh(name string, number int, head string) (string, error) {
	r, p, err := f.pr(name, number)
	if err != nil {
		return "", err
	}
	if p.head != head {
		return "", tower.ErrHeadMoved
	}
	p.head, p.started, p.baseAt, p.conflict = f.sha(), f.clock.True(), r.branches[p.base], false
	r.branches[p.branch] = p.head
	f.proofs.Prove(p.head)
	return p.head, nil
}

// Updates is how many times lucy asked the forge to update a pull request's branch.
func (f *Forge) Updates() int { return f.updates }

// MoveBase is someone else landing a change on the base branch: its SHA changes.
func (f *Forge) MoveBase(name, base string) (string, error) {
	r, ok := f.repos[name]
	if !ok {
		return "", fmt.Errorf("forge: no repository %q", name)
	}
	r.branches[base] = f.sha()
	return r.branches[base], nil
}

// SetConflict makes the pull request merge cleanly or not.
func (f *Forge) SetConflict(name string, number int, conflict bool) error {
	_, p, err := f.pr(name, number)
	if err == nil {
		p.conflict = conflict
	}
	return err
}

// SetWorkflowChanged marks whether the pull request changes a path under .github/workflows.
func (f *Forge) SetWorkflowChanged(name string, number int, changed bool) error {
	_, p, err := f.pr(name, number)
	if err == nil {
		p.workflowChanged = changed
	}
	return err
}

// LoseMergeReply is a fault: the next merge of the pull request happens, but its caller gets an
// error instead of the reply, as when the connection or the daemon dies mid-merge.
func (f *Forge) LoseMergeReply(name string, number int) error {
	_, p, err := f.pr(name, number)
	if err == nil {
		p.loseReply = true
	}
	return err
}

// FailMerge is a fault: the next times merges of the pull request (every one when times is -1)
// fail with mergeErr before they happen, as when the forge answers 5xx, or refuses with a 405
// from branch protection or a 403 for a missing token scope.
func (f *Forge) FailMerge(name string, number, times int, mergeErr error) error {
	_, p, err := f.pr(name, number)
	if err == nil {
		p.failMerge, p.failErr = times, mergeErr
	}
	return err
}

// MergeCalls returns how many times Merge was called.
func (f *Forge) MergeCalls() int { return f.calls }

// PullRequests is how many pull requests repository name has had, open, merged or closed.
func (f *Forge) PullRequests(name string) int {
	if r, ok := f.repos[name]; ok {
		return len(r.prs)
	}
	return 0
}

// Merges returns every merge the forge performed, in order.
func (f *Forge) Merges() []Merge { return append([]Merge(nil), f.merges...) }

// checkState is one check's state now: pending, or its latest result.
func (p *pullRequest) checkState(c Check, now time.Time) policy.CheckState {
	done := p.started.Add(c.After)
	switch {
	case now.Before(done):
		return policy.ChecksPending
	case c.Result == Pass:
		return policy.ChecksGreen
	case c.Result == Fail:
		return policy.ChecksRed
	case now.Before(done.Add(c.After)): // a flake: red until its re-run reports
		return policy.ChecksRed
	}
	return policy.ChecksGreen
}

// PullRequest implements tower.Forge. A required check that never reported leaves Checks the
// state of the checks that did, with RequiredUnreported set, as GitHub reports one that never
// started.
func (f *Forge) PullRequest(_ context.Context, name string, number int) (tower.PullRequest, error) {
	r, p, err := f.pr(name, number)
	if err != nil {
		return tower.PullRequest{}, err
	}
	now := f.clock.True()
	out := tower.PullRequest{Number: p.number, HeadRef: p.branch, HeadSHA: p.head, BaseRef: p.base, BaseSHA: r.branches[p.base],
		Conflict: p.conflict, Merged: p.merged, MergeSHA: p.mergeSHA, Author: p.author,
		Behind: !p.merged && p.baseAt != r.branches[p.base], WorkflowChanged: p.workflowChanged}
	if p.author == "" {
		out.Author = f.Identity(name) // one lucy opened from the branch it pushed
	}
	if !f.HideMerger {
		out.MergedBy = p.mergedBy
	}
	reported := map[string]bool{}
	var red, pending bool
	for _, c := range p.checks {
		reported[c.Name] = true
		switch p.checkState(c, now) {
		case policy.ChecksRed:
			red = true
		case policy.ChecksPending:
			pending = true
		}
	}
	for _, name := range r.required {
		if !reported[name] {
			out.RequiredUnreported = true
		}
	}
	switch {
	case red:
		out.Checks = policy.ChecksRed
	case pending:
		out.Checks = policy.ChecksPending
	case len(p.checks) > 0:
		out.Checks = policy.ChecksGreen
	}
	return out, nil
}

// errReplyLost is what a merge whose reply was lost returns.
var errReplyLost = errors.New("forge: the connection closed before the merge's reply")

// Merge implements tower.Forge: it merges only the head it is given, and only cleanly.
func (f *Forge) Merge(ctx context.Context, o tower.MergeOrder) (string, error) {
	f.calls++
	if !o.Valid() {
		return "", tower.ErrNoOrder
	}
	name, number, head := o.Repo(), o.Number(), o.Head()
	if err := f.authorize(ctx, forgeWrite{policy.KindMerge, name, "pr/" + strconv.Itoa(number), head, o.Decision()}); err != nil {
		return "", err
	}
	r, p, err := f.pr(name, number)
	if err != nil {
		return "", err
	}
	switch {
	case p.head != head:
		return "", tower.ErrHeadMoved
	case p.merged && !f.HideMerger && p.mergedBy == f.Identity(name):
		return p.mergeSHA, nil
	case p.merged:
		return "", fmt.Errorf("forge: %s#%d is already merged", name, number)
	case p.conflict:
		return "", tower.ErrConflict
	case p.failMerge != 0:
		if p.failMerge > 0 {
			p.failMerge--
		}
		return "", p.failErr
	}
	f.land(name, r, p, f.Identity(name), o.Decision())
	if p.loseReply {
		p.loseReply = false
		return "", errReplyLost
	}
	return p.mergeSHA, nil
}

// MergeAs is someone else merging the pull request on the forge, at its current head, as account.
func (f *Forge) MergeAs(name string, number int, account string) error {
	r, p, err := f.pr(name, number)
	if err != nil {
		return err
	}
	if p.merged {
		return fmt.Errorf("forge: %s#%d is already merged", name, number)
	}
	f.land(name, r, p, account, 0)
	return nil
}

func (f *Forge) land(name string, r *repo, p *pullRequest, account string, decisionSeq int64) {
	p.merged, p.mergeSHA, p.mergedBy = true, f.sha(), account
	// As the forge does: every closing keyword in the body or a commit closes its issue.
	for _, ref := range closing.Refs(name, append([]string{p.body}, p.commits...)...) {
		if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil && strings.HasPrefix(ref, "#") {
			if r.closed == nil {
				r.closed = map[int]bool{}
			}
			r.closed[n] = true
			p.closed = append(p.closed, n)
		}
	}
	for _, n := range p.alsoClose {
		if r.closed == nil {
			r.closed = map[int]bool{}
		}
		r.closed[n] = true
		p.closed = append(p.closed, n)
	}
	r.branches[p.base] = p.mergeSHA
	f.merges = append(f.merges, Merge{Repo: name, PR: p.number, HeadSHA: p.head, MergeSHA: p.mergeSHA, By: account,
		Time: f.clock.True(), DecisionSeq: decisionSeq})
}

// SetText sets the pull request's body and its commits' messages, as a Pilot or a person wrote them.
func (f *Forge) SetText(name string, number int, body string, commits ...string) error {
	_, p, err := f.pr(name, number)
	if err != nil {
		return err
	}
	p.body, p.commits = body, append([]string(nil), commits...)
	return nil
}

// Texts implements tower.Forge.
func (f *Forge) Texts(_ context.Context, name string, number int) (string, []string, error) {
	_, p, err := f.pr(name, number)
	if err != nil {
		return "", nil, err
	}
	return p.body, append([]string(nil), p.commits...), nil
}

// ClosedIssues implements tower.Forge.
func (f *Forge) ClosedIssues(_ context.Context, name string, number int) ([]int, error) {
	_, p, err := f.pr(name, number)
	if err != nil {
		return nil, err
	}
	return append([]int(nil), p.closed...), nil
}

// ReopenIssue implements tower.Forge.
func (f *Forge) ReopenIssue(ctx context.Context, name string, issue int, decisionSeq int64) error {
	if err := f.authorize(ctx, forgeWrite{policy.KindReopen, name, "#" + strconv.Itoa(issue), "", decisionSeq}); err != nil {
		return err
	}
	r, ok := f.repos[name]
	if !ok {
		return fmt.Errorf("forge: no repository %q", name)
	}
	delete(r.closed, issue)
	f.reopened = append(f.reopened, issue)
	return nil
}

// Closed reports whether the repository's issue is closed.
func (f *Forge) Closed(name string, issue int) bool {
	r, ok := f.repos[name]
	return ok && r.closed[issue]
}

// Reopened returns every issue reopened, in order.
func (f *Forge) Reopened() []int { return append([]int(nil), f.reopened...) }

// AlsoCloses makes the pull request's merge close issues besides those its closing keywords name,
// as an issue someone linked to it on the forge would be.
func (f *Forge) AlsoCloses(name string, number int, issues ...int) error {
	_, p, err := f.pr(name, number)
	if err != nil {
		return err
	}
	p.alsoClose = append(p.alsoClose, issues...)
	return nil
}
