package runner

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/ar4mirez/lucy/internal/check"
)

// Pusher is the push gate (LUCY-VAL-005): the daemon, through the API. It decides a push on facts
// it gathers itself and records the decision.
type Pusher interface {
	RequestPush(ctx context.Context, runner, run string, fence int64, commit string) (PushDecision, error)
}

// PushDecision is the push gate's answer.
type PushDecision struct {
	Cleared bool
	Branch  string   // when cleared: the run's own branch
	Commit  string   // when cleared: the full commit cleared
	Reason  string   // why, as the policy engine decided
	Failed  []string // each gate that did not pass, as "name: why"
}

// pushTurn asks the push gate to clear the work tree's HEAD and, when it does, pushes it to the
// run's own branch as a fast-forward: never with force, never to another branch. It returns
// "done" when the commit was pushed, and "held" when nothing was (the gate did not clear it, or the
// push failed), for the owner to decide.
func (pe *processExecution) pushTurn() string {
	head, err := runGit(pe.ctx, pe.work, pe.env, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return pe.held("the work tree has no commit to push: " + err.Error())
	}
	var dec PushDecision
	if err := pe.retry("asking the push gate", func() (err error) {
		dec, err = pe.pusher.RequestPush(pe.ctx, pe.runner, pe.run, pe.fence, head)
		return err
	}); err != nil {
		return pe.held("the push gate could not be asked: " + err.Error())
	}
	if !dec.Cleared {
		for _, f := range dec.Failed {
			pe.note("lucy: push gate " + f)
		}
		names := make([]string, 0, len(dec.Failed))
		for _, f := range dec.Failed {
			name, _, _ := strings.Cut(f, ":")
			names = append(names, name)
		}
		if len(names) == 0 {
			return pe.held("the push gate did not clear the commit: " + dec.Reason)
		}
		return pe.held("the push gate did not clear the commit: " + strings.Join(names, ", "))
	}
	if dec.Commit != head || dec.Branch == "" {
		return pe.held("the push gate cleared another commit than the work tree's")
	}
	// An explicit refspec without '+': git refuses anything but a fast-forward of the branch.
	if _, err := runGit(pe.ctx, pe.work, pe.env, "push", "--quiet", "--no-verify", "--", "origin", head+":refs/heads/"+dec.Branch); err != nil {
		return pe.held("the push was refused: " + err.Error())
	}
	pe.note(fmt.Sprintf("lucy: pushed %s to %s, as the push gate cleared it", head, dec.Branch))
	pe.mu.Lock()
	pe.pushedCommit, pe.pushedBranch = head, dec.Branch
	pe.mu.Unlock()
	return "done"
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
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed git subcommands; the refspec is a commit and the run's own branch
	cmd.Env = append(check.Scrubbed(env), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, capText(strings.TrimSpace(stderr.String())))
	}
	return strings.TrimSpace(string(out)), nil
}
