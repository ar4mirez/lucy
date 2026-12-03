package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/check"
)

// Pusher is the push gate (LUCY-VAL-005): the daemon, through the API. It decides a push on facts
// it gathers itself and records the decision.
type Pusher interface {
	RequestPush(ctx context.Context, runner, run string, fence int64, commit string) (PushDecision, error)
}

// Prover proves a validation run's commit with no push (D15): the daemon, through the API, on the
// gates about the commit, recorded.
type Prover interface {
	RequestProof(ctx context.Context, runner, run string, fence int64, commit string) (PushDecision, error)
}

// PushDecision is the push gate's answer.
type PushDecision struct {
	Cleared       bool
	Push          *api.PushTransport // host-only transport for a cleared GitHub push
	Branch        string             // when cleared: the run's own branch
	Commit        string             // when cleared: the full commit cleared
	FixtureRemote string             // for a cleared fixture push: the gate's checked local destination
	Reason        string             // why, as the policy engine decided
	Failed        []string           // each gate that did not pass, as "name: why"
}

// pushTurn asks the push gate to clear the work tree's HEAD and, when it does, pushes it to the
// run's own branch as a fast-forward: never with force, never to another branch. It returns
// "done" when the commit was pushed, and "held" when nothing was (the gate did not clear it, or the
// push failed), for the owner to decide.
func (pe *processExecution) pushTurn() (next string, prompt string) {
	head, err := runGit(pe.ctx, pe.work, pe.env, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return pe.held2("the work tree has no commit to push: " + err.Error())
	}
	var dec PushDecision
	if err := pe.retry("asking the push gate", func() (err error) {
		dec, err = pe.pusher.RequestPush(pe.ctx, pe.runner, pe.run, pe.fence, head)
		return err
	}); err != nil {
		return pe.held2("the push gate could not be asked: " + err.Error())
	}
	if !dec.Cleared {
		for _, f := range dec.Failed {
			pe.note("lucy: push gate " + f)
		}
		if why, ok := commitTextOnly(dec.Failed); ok {
			return pe.publicTextRound(why)
		}
		names := make([]string, 0, len(dec.Failed))
		for _, f := range dec.Failed {
			name, _, _ := strings.Cut(f, ":")
			names = append(names, name)
		}
		if len(names) == 0 {
			return pe.held2("the push gate did not clear the commit: " + dec.Reason)
		}
		return pe.held2("the push gate did not clear the commit: " + strings.Join(names, ", "))
	}
	if dec.Commit != head || dec.Branch == "" {
		return pe.held2("the push gate cleared another commit than the work tree's")
	}
	// An explicit refspec without '+': git refuses anything but a fast-forward of the branch.
	ref := "refs/heads/" + dec.Branch
	switch {
	case dec.Push != nil && (pe.fixture != nil || dec.FixtureRemote != ""):
		return pe.held2("the lease and push gate disagree about the push destination")
	case dec.Push != nil:
		err = pe.pushGitHub(dec, ref)
	case pe.fixture != nil && dec.FixtureRemote != "":
		err = pe.fixture.push(pe.ctx, dec.FixtureRemote, head, ref)
	case pe.fixture != nil:
		return pe.held2("the lease and push gate disagree about the fixture")
	case dec.FixtureRemote != "":
		err = pe.pushLocal(dec.FixtureRemote, head, ref)
	default:
		return pe.held2("the push gate returned no push destination")
	}
	if err != nil {
		return pe.held2("the push was refused: " + err.Error())
	}
	pe.note(fmt.Sprintf("lucy: pushed %s to %s, as the push gate cleared it", head, dec.Branch))
	pe.mu.Lock()
	pe.pushedCommit, pe.pushedBranch = head, dec.Branch
	pe.mu.Unlock()
	return "done", ""
}

// pushLocal pushes commit to ref of the local repository the push gate checked and returned, with
// no hooks on either side.
func (pe *processExecution) pushLocal(remote, commit, ref string) error {
	if p, err := filepath.EvalSymlinks(remote); err != nil || !filepath.IsAbs(remote) || p != remote {
		return errors.New("the cleared local destination no longer matches")
	}
	_, err := runGitWithEnv(pe.ctx, pe.work, pe.env, []string{"GIT_ALLOW_PROTOCOL=file"}, "push", "--quiet", "--no-verify",
		"--receive-pack=git -c core.hooksPath=/dev/null receive-pack", "--", remote, commit+":"+ref)
	return err
}

// held notes why nothing was pushed and keeps it as the run's reason.
func (pe *processExecution) held(why string) string {
	pe.note("lucy: nothing was pushed: " + why)
	pe.mu.Lock()
	pe.needReason = capText(why)
	pe.mu.Unlock()
	return "held"
}

// runGit runs git in dir with env scrubbed, as a check stage gets it, and no prompt.
func runGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return runGitWithEnv(ctx, dir, env, nil, args...)
}

func runGitWithEnv(ctx context.Context, dir string, env, gitEnv []string, args ...string) (string, error) {
	opts := []string{"-C", dir, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "commit.gpgSign=false", "-c", "push.gpgSign=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}
	cmd := exec.CommandContext( // #nosec G702 -- the directory, literal command and refspec come from the runner and the push gate
		ctx, "git", append(opts, args...)...) // #nosec G204 -- fixed commands with runner-owned paths and refspec
	cmd.Env = append(check.Scrubbed(env), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, gitEnv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, capText(strings.TrimSpace(stderr.String())))
	}
	return strings.TrimSpace(string(out)), nil
}

// held2 is held, for pushTurn's two results.
func (pe *processExecution) held2(why string) (string, string) { return pe.held(why), "" }

// commitTextOnly reports whether the only gate that failed is the public-text lint, and only on
// commit messages, which the Pilot can rewrite; it returns the lint's findings.
func commitTextOnly(failed []string) (string, bool) {
	if len(failed) != 1 {
		return "", false
	}
	name, why, _ := strings.Cut(failed[0], ":")
	why = strings.TrimSpace(why)
	if name != "public-text" || why == "" {
		return "", false
	}
	for _, f := range strings.Split(why, "; ") {
		if !strings.HasPrefix(f, "commit ") && !(strings.HasPrefix(f, "and ") && strings.HasSuffix(f, " more in commit messages")) {
			return "", false
		}
	}
	return why, true
}

// publicTextRound gives the public-text lint's findings on the run's commit messages back to the
// same session within the fix rounds, or ends the run for the owner after them (LUCY-VAL-011).
func (pe *processExecution) publicTextRound(why string) (string, string) {
	if pe.rounds >= MaxFixRounds {
		return pe.held2(fmt.Sprintf("the commit messages still fail the public-text lint after %d fix rounds: %s", MaxFixRounds, why))
	}
	pe.mu.Lock()
	pe.rounds++
	round := pe.rounds
	pe.mu.Unlock()
	pe.note(fmt.Sprintf("lucy: the commit messages fail the public-text lint; fix round %d of %d in the same session", round, MaxFixRounds))
	return "fix", fmt.Sprintf("lucy's push gate found text in your commit messages that must not be published. Rewrite those commit "+
		"messages (keep the changes), then end your turn as before. This is fix round %d of %d. Each finding names the commit, the "+
		"line and the rule, not the text: remove local paths, internal notes, secrets, other orgs' names and the org's denied terms, "+
		"and write an @handle in backticks.\n\n```\n%s\n```\n", round, MaxFixRounds, strings.ReplaceAll(why, "; ", "\n"))
}
