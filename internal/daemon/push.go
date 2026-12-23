package daemon

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/publictext"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/server"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// pushGate gathers the facts a push decision needs, itself, from the run's own worktree slot and
// the daemon's records (LUCY-VAL-005): never from what a runner or a Pilot says.
type pushGate struct {
	public    func(org string) publictext.Org // the org's public-text lint config
	prText    func(ri runner.RunInfo, commit string) (title, body string)
	proofs    *proofs
	reviews   *reviews
	store     *eventstore.Store
	worktrees *worktree.Source
	checks    *checkSet
	blocked   func(org string) []string // the worker role's blocked paths
	gates     *takeoverGates            // the takeover gate (D17)
}

// Facts checks every push gate for ri's commit and returns the branch to push to and the facts.
func (g *pushGate) Facts(ctx context.Context, ri runner.RunInfo, commit string) (server.PushTarget, policy.Facts, error) {
	gates := map[string]policy.Gate{}
	set := func(name string, passed bool, why string) {
		if passed {
			why = ""
		}
		gates[name] = policy.Gate{Name: name, Passed: passed, Why: why}
	}
	slot, defaultBranch, remote, fixture, ok := g.worktrees.SlotRemote(ctx, ri.Org, ri.Project, ri.Run)
	f := policy.Facts{HeadSHA: commit, BaseRef: ri.Base, DefaultBranch: defaultBranch}
	if !ok {
		for _, name := range policy.PushGates {
			set(name, false, "the run holds no worktree checkout")
		}
		f.Gates = gateList(gates)
		return server.PushTarget{}, f, nil
	}
	dir, err := filepath.EvalSymlinks(slot.Path)
	if err != nil {
		return server.PushTarget{}, policy.Facts{}, err
	}
	if f.BaseRef == "" {
		f.BaseRef = slot.Base
	}
	git := func(args ...string) (string, error) { return gitOut(ctx, dir, args...) }

	// The commit is the work tree's HEAD, and the work tree is exactly the commit's tree. Only the
	// commit git resolved is passed to git from here on; the gates that need it fail when it did not.
	head, _ := git("rev-parse", "--verify", "HEAD^{commit}")
	full, err := git("rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	resolved := err == nil && full == commit && full == head
	const unresolved = "the commit is not the work tree's HEAD"
	tree := ""
	if !resolved {
		set(policy.GateTreeExact, false, unresolved)
	} else {
		tree, _ = git("rev-parse", "--verify", "--end-of-options", full+"^{tree}")
		wt, terr := check.TreeHash(ctx, dir)
		set(policy.GateTreeExact, terr == nil && tree != "" && wt == tree, "the work tree holds changes the commit does not")
	}

	cfg, configured := g.checks.get(ri.Org, ri.Project)
	set(policy.GateChecksConfigured, configured, "the Runway has no lucy-check binding")
	kinds := map[string]bool{}
	for _, s := range cfg.Stages {
		kinds[s.Kind] = true
	}
	set(policy.GateScansConfigured, kinds[check.KindSAST] && kinds[check.KindDependencies],
		"the Runway's checks need a stage of kind sast and one of kind dependencies")
	if !resolved {
		set(policy.GateChecksPassed, false, unresolved)
	} else if !configured || tree == "" {
		set(policy.GateChecksPassed, false, "no checks passed on the commit's tree")
	} else {
		var keys []string
		for _, s := range cfg.Stages {
			keys = append(keys, s.Key(tree))
		}
		kept, err := check.Lookup(ctx, g.store, ri.Org, keys)
		if err != nil {
			return server.PushTarget{}, policy.Facts{}, err
		}
		var missing []string
		for _, s := range cfg.Stages {
			r, ok := kept[s.Key(tree)]
			if s.Enforcement == check.Hard && (!ok || r.Outcome != check.Pass || !strings.HasPrefix(r.Actor, "runner/")) {
				missing = append(missing, s.Name)
			}
		}
		set(policy.GateChecksPassed, len(missing) == 0, "no pass a runner recorded on this tree for: "+strings.Join(missing, ", "))
	}

	uncovered, err := check.Uncovered(ctx, dir)
	set(policy.GateTreeCovered, err == nil && len(uncovered) == 0, "not covered by the tree hash: "+strings.Join(uncovered, "; "))

	if !resolved {
		set(policy.GateBlockedPaths, false, unresolved)
	} else if changed, err := git("diff", "--name-only", "--no-renames", "-z", "--end-of-options", slot.BaseSHA, full, "--"); err != nil {
		set(policy.GateBlockedPaths, false, "the final diff could not be read")
	} else {
		var hit []string
		globs := g.blocked(ri.Org)
		for _, name := range strings.Split(strings.TrimRight(changed, "\x00"), "\x00") {
			if name == "" {
				continue
			}
			if glob, ok := pathguard.BlockedBy(dir, filepath.Join(dir, name), globs); ok {
				hit = append(hit, name+" ("+glob+")")
			}
		}
		set(policy.GateBlockedPaths, len(hit) == 0, "the diff changes blocked paths: "+strings.Join(hit, ", "))
	}

	if !resolved {
		set(policy.GatePublicText, false, unresolved)
	} else if why, err := g.publicText(ctx, dir, ri, slot.BaseSHA, g.startOf(ctx, dir, slot, full), full); err != nil {
		set(policy.GatePublicText, false, "the commit messages could not be read")
	} else {
		set(policy.GatePublicText, why == "", why)
	}

	if !resolved {
		set(policy.GateFastForward, false, unresolved)
	} else {
		_, err = git("merge-base", "--is-ancestor", "--end-of-options", slot.BaseSHA, full)
		set(policy.GateFastForward, err == nil && slot.BaseSHA != "", "the commit does not descend from the run's base")
	}

	switch {
	case !resolved:
		set(policy.GateReviewPassed, false, unresolved)
	case g.reviews == nil:
		set(policy.GateReviewPassed, false, "this daemon reviews nothing")
	default:
		c, done, err := review.Latest(ctx, g.store, ri.Org, ri.Run, full)
		switch {
		case err != nil:
			return server.PushTarget{}, policy.Facts{}, err
		case !done:
			set(policy.GateReviewPassed, false, "no review of the commit is recorded")
		case c.Error != "":
			set(policy.GateReviewPassed, false, "the review failed: "+c.Error)
		default:
			set(policy.GateReviewPassed, c.Blockers == 0, fmt.Sprintf("the review found %d blockers", c.Blockers))
		}
	}

	// A refresh run pushes to its pull request's branch, one an earlier run of the flight was
	// cleared to push (the daemon's record of the task, never a runner's word).
	branch := cmp.Or(ri.Refresh, slot.Branch)
	own := branch != "" && !strings.EqualFold(branch, f.BaseRef) && !strings.EqualFold(branch, defaultBranch)
	set(policy.GateOwnBranch, own, "the run's branch is the base or the default branch")

	// The takeover gate (D17): a push, or a validation run's proof, of a flight in flight.
	stage := takeover.StagePush
	if ri.Validation() {
		stage = takeover.StageProof
	}
	closed := errors.New("this daemon has no takeover gate")
	if g.gates != nil {
		closed = g.gates.run(ctx, ri.Org, ri.Project, ri.Flight, remote, stage)
	}
	switch {
	case closed != nil:
		set(policy.GateTakeover, false, strings.TrimPrefix(closed.Error(), ErrTakeoverGate.Error()+": "))
	default:
		set(policy.GateTakeover, ri.Placement != runner.PlacementContainer || ri.Placed != "", "the Pilot has not proven container placement")
	}
	if g.proofs == nil {
		set(policy.GateProofSignable, false, "this daemon signs no proofs")
	} else {
		why := g.proofs.signable(ctx, ri.Org)
		set(policy.GateProofSignable, why == "", why)
	}
	target := server.PushTarget{Branch: branch}
	switch {
	case fixture:
		target.FixtureRemote = remote
	case resolved && own && gates[policy.GateTakeover].Passed && !ri.Validation():
		// Embedded daemons can point a Runway's repository at a local test fixture; the runner pushes
		// to this checked path itself, as for a fixture lease.
		if local, err := fixturePath(remote); err == nil {
			target.FixtureRemote = local
			break
		}
		repo, ok := strings.CutPrefix(remote, "https://github.com/")
		repo, gitURL := strings.CutSuffix(repo, ".git")
		if !ok || !gitURL || !gitpush.Repository(repo) {
			set(policy.GateTakeover, false, "the Runway remote is not a GitHub repository")
			break
		}
		target.Repository = repo
		ref := "refs/remotes/origin/" + branch
		old, err := git("for-each-ref", "--format=%(objectname) %(refname)", "--", ref)
		switch {
		case err != nil:
			set(policy.GateFastForward, false, "the last fetched tip of the run branch could not be read")
		case old == "":
			target.OldSHA = strings.Repeat("0", len(full))
		default:
			sha, matched := strings.CutSuffix(old, " "+ref)
			if !matched || !gitpush.ValidUpdate("refs/heads/"+branch, sha, full) {
				set(policy.GateFastForward, false, "the last fetched tip does not identify a branch update")
				break
			}
			target.OldSHA = sha
			_, err = git("merge-base", "--is-ancestor", "--end-of-options", sha, full)
			if err != nil {
				set(policy.GateFastForward, false, "the commit does not descend from the last fetched tip")
			}
		}
	}
	f.Gates = gateList(gates)
	return target, f, nil
}

func gateList(m map[string]policy.Gate) []policy.Gate {
	var out []policy.Gate
	for _, name := range policy.PushGates {
		if g, ok := m[name]; ok {
			g.Why = capWhy(g.Why)
			out = append(out, g)
		}
	}
	return out
}

func capWhy(s string) string {
	const n = 512
	if len(s) <= n {
		return s
	}
	for i := n; i > 0; i-- {
		if s[i]&0xC0 != 0x80 {
			return s[:i]
		}
	}
	return ""
}

// gitOut runs git in dir with a scrubbed environment and returns its trimmed output.
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed git subcommands; every revision is passed after --end-of-options
	cmd.Env = append(check.Scrubbed(os.Environ()), "GIT_OPTIONAL_LOCKS=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// startOf is the commit the run started at, when that is a commit the push builds on: a refresh
// run's slot starts at its pull request's head, whose commits an earlier run already pushed and
// the run does not add. It is "" for any other run, or when the head is not an ancestor of the
// commit (a rewrite), so that every commit beyond the base is linted then.
func (g *pushGate) startOf(ctx context.Context, dir string, slot worktree.SlotInfo, commit string) string {
	if slot.Refresh == "" {
		return ""
	}
	if _, err := gitOut(ctx, dir, "merge-base", "--is-ancestor", "--end-of-options", slot.Refresh, commit); err != nil {
		return ""
	}
	return slot.Refresh
}

// publicText lints the text lucy publishes for the push (LUCY-VAL-011): each commit message the run
// adds, those reachable from the commit and from neither the run's base nor the commit it started
// at (start, when set), and the pull request's title and body as the Tower opens it. It
// returns the findings, each naming where and the rule, or "" when there is none.
func (g *pushGate) publicText(ctx context.Context, dir string, ri runner.RunInfo, base, start, commit string) (string, error) {
	var org publictext.Org
	if g.public != nil {
		org = g.public(ri.Org)
	}
	commits, err := lintCommits(ctx, dir, base, commit, org, start)
	if err != nil {
		return "", err
	}
	org.Commit = commitResolver(ctx, dir)
	var findings []string
	if g.prText != nil {
		title, body := g.prText(ri, commit)
		for _, f := range append(publictext.Lint(PullRequestTitle, title, org), publictext.Lint(PullRequestBody, body, org)...) {
			findings = append(findings, f.String())
		}
	}
	prFindings := len(findings)
	for _, f := range commits {
		findings = append(findings, f.String())
	}
	return listFindings(findings, prFindings), nil
}

// commitResolver reports whether a full lowercase hex object ID names a commit in the repository
// at dir, so that the public-text lint does not take a commit's ID for a secret.
func commitResolver(ctx context.Context, dir string) func(string) bool {
	return func(id string) bool {
		got, err := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", id+"^{commit}")
		return err == nil && got == id
	}
}

// lintCommits lints each commit message that is reachable from commit and not from base, nor from
// any of also (the commit a run started at, whose commits it does not add), read from the git
// repository at dir (a work tree or a bare clone), for org (LUCY-VAL-011).
func lintCommits(ctx context.Context, dir, base, commit string, org publictext.Org, also ...string) ([]publictext.Finding, error) {
	org.Commit = commitResolver(ctx, dir)
	args := []string{"log", "--format=%H%x00%B%x1e", "--end-of-options", commit, "^" + base}
	for _, a := range also {
		if a != "" {
			args = append(args, "^"+a)
		}
	}
	out, err := gitOut(ctx, dir, append(args, "--")...)
	if err != nil {
		return nil, err
	}
	var findings []publictext.Finding
	for _, entry := range strings.Split(out, "\x1e") {
		sha, msg, ok := strings.Cut(strings.TrimLeft(entry, "\n"), "\x00")
		if !ok || len(sha) < 7 {
			continue
		}
		findings = append(findings, publictext.Lint("commit "+sha[:7], msg, org)...)
	}
	return findings, nil
}

// publicTextRoom is how much of the gate's reason the listed findings may take, leaving room for
// the "and K more" tail within capWhy's limit.
const publicTextRoom = 448

// listFindings joins the findings, the pull request's own (its first pr) before the commits', up to
// publicTextRoom bytes, then "and K more", which says "in commit messages" only when every
// pull request finding was listed.
func listFindings(findings []string, pr int) string {
	var listed []string
	n := 0
	for _, f := range findings {
		if n+len(f)+2 > publicTextRoom {
			break
		}
		listed = append(listed, f)
		n += len(f) + 2
	}
	if k := len(findings) - len(listed); k > 0 {
		tail := fmt.Sprintf("and %d more", k)
		if len(listed) >= pr {
			tail += " in commit messages"
		}
		listed = append(listed, tail)
	}
	return strings.Join(listed, "; ")
}

// Where the public-text lint names the pull request's own text.
const (
	PullRequestTitle = "pull request title"
	PullRequestBody  = "pull request body"
)
