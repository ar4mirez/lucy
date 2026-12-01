package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// pushGate gathers the facts a push decision needs, itself, from the run's own worktree slot and
// the daemon's records (LUCY-VAL-005): never from what a runner or a Pilot says.
type pushGate struct {
	store     *eventstore.Store
	worktrees *worktree.Source
	checks    *checkSet
	blocked   func(org string) []string // the worker role's blocked paths
	takeover  func(remote string) error
}

// Facts checks every push gate for ri's commit and returns the branch to push to and the facts.
func (g *pushGate) Facts(ctx context.Context, ri runner.RunInfo, commit string) (string, policy.Facts, error) {
	gates := map[string]policy.Gate{}
	set := func(name string, passed bool, why string) {
		if passed {
			why = ""
		}
		gates[name] = policy.Gate{Name: name, Passed: passed, Why: why}
	}
	slot, defaultBranch, ok := g.worktrees.Slot(ctx, ri.Org, ri.Project, ri.Run)
	f := policy.Facts{HeadSHA: commit, BaseRef: ri.Base, DefaultBranch: defaultBranch}
	if !ok {
		for _, name := range policy.PushGates {
			set(name, false, "the run holds no worktree checkout")
		}
		f.Gates = gateList(gates)
		return "", f, nil
	}
	dir, err := filepath.EvalSymlinks(slot.Path)
	if err != nil {
		return "", policy.Facts{}, err
	}
	if f.BaseRef == "" {
		f.BaseRef = slot.Base
	}
	git := func(args ...string) (string, error) { return gitOut(ctx, dir, args...) }

	// The commit is the work tree's HEAD, and the work tree is exactly the commit's tree.
	head, _ := git("rev-parse", "--verify", "HEAD^{commit}")
	full, err := git("rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	if err != nil || full != head || len(commit) < 7 || !strings.HasPrefix(full, commit) {
		set(policy.GateTreeExact, false, "the commit is not the work tree's HEAD")
	} else {
		f.HeadSHA = full
		commitTree, _ := git("rev-parse", full+"^{tree}")
		tree, terr := check.TreeHash(ctx, dir)
		set(policy.GateTreeExact, terr == nil && tree == commitTree, "the work tree holds changes the commit does not")
	}
	tree, _ := git("rev-parse", f.HeadSHA+"^{tree}")

	cfg, configured := g.checks.get(ri.Org, ri.Project)
	set(policy.GateChecksConfigured, configured, "the Runway has no lucy-check binding")
	if !configured || tree == "" {
		set(policy.GateChecksPassed, false, "no checks passed on the commit's tree")
	} else {
		var keys []string
		for _, s := range cfg.Stages {
			keys = append(keys, s.Key(tree))
		}
		kept, err := check.Lookup(ctx, g.store, ri.Org, keys)
		if err != nil {
			return "", policy.Facts{}, err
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

	changed, err := git("diff", "--name-only", "--no-renames", "-z", slot.BaseSHA, f.HeadSHA, "--")
	if err != nil {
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

	_, err = git("merge-base", "--is-ancestor", slot.BaseSHA, f.HeadSHA)
	set(policy.GateFastForward, err == nil && slot.BaseSHA != "", "the commit does not descend from the run's base")

	own := slot.Branch != "" && !strings.EqualFold(slot.Branch, f.BaseRef) && !strings.EqualFold(slot.Branch, defaultBranch)
	set(policy.GateOwnBranch, own, "the run's branch is the base or the default branch")

	remote, ok, err := g.worktrees.RemoteOf(ri.Org, ri.Project)
	switch {
	case err != nil || !ok:
		set(policy.GateTakeover, false, "the Runway names no repository")
	default:
		terr := g.takeover(remote)
		set(policy.GateTakeover, terr == nil, "the takeover gate is closed for the Runway's remote")
	}
	f.Gates = gateList(gates)
	return slot.Branch, f, nil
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
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed git subcommands; the commit is passed after --end-of-options
	cmd.Env = append(check.Scrubbed(os.Environ()), "GIT_OPTIONAL_LOCKS=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}
