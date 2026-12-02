package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ar4mirez/lucy/internal/policy"
)

// fixtureGit uses its own Git configuration. It shares the lease's object store and index, but
// staging, writing a commit, and sending it to the fixture never load the checkout's config.
type fixtureGit struct {
	work, metadata, objects, control, branch string
}

func newFixtureGit(ctx context.Context, scratch, work, branch string) (*fixtureGit, error) {
	base := filepath.Join(filepath.Dir(work), "base.git")
	checkout, err := os.OpenRoot(work)
	if err != nil {
		return nil, err
	}
	defer checkout.Close() //nolint:errcheck // read-only
	fi, err := checkout.Lstat(".git")
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("runner: fixture checkout has no linked worktree metadata")
	}
	raw, err := checkout.ReadFile(".git")
	if err != nil {
		return nil, err
	}
	metadata, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if !ok || !filepath.IsAbs(metadata) {
		return nil, errors.New("runner: fixture checkout metadata is outside its pool")
	}
	metadata, err = filepath.EvalSymlinks(metadata)
	worktrees := filepath.Join(base, "worktrees")
	if err != nil || filepath.Dir(metadata) != worktrees {
		return nil, errors.New("runner: fixture checkout metadata is outside its pool")
	}
	pool, err := os.OpenRoot(worktrees)
	if err != nil {
		return nil, err
	}
	defer pool.Close() //nolint:errcheck // read-only
	index, err := pool.Lstat(filepath.Join(filepath.Base(metadata), "index"))
	if err != nil || !index.Mode().IsRegular() {
		return nil, errors.New("runner: fixture checkout has no regular index")
	}
	objects := filepath.Join(base, "objects")
	resolved, err := filepath.EvalSymlinks(objects)
	if err != nil || resolved != objects {
		return nil, errors.New("runner: fixture Git storage could not be resolved within its pool")
	}
	control := filepath.Join(scratch, "fixture.git")
	g := &fixtureGit{work: work, metadata: metadata, objects: objects, control: control, branch: "refs/heads/" + branch}
	if _, err := g.git(ctx, nil, "", "init", "--quiet", "--bare", "--template=", "--", control); err != nil {
		return nil, err
	}
	return g, nil
}

// mediate keeps the shell permission denied even for a recognized request. The runner runs Git
// itself after a separate recorded policy clearance under the run's fence.
func (g *fixtureGit) mediate(ctx context.Context, l Lease, pm Permitter, log *slog.Logger, protected []string, command string) (bool, string) {
	if len(command) > MaxPermitResource {
		return false, ""
	}
	action, ok := policy.ParseFixtureGit(command)
	if !ok {
		return false, ""
	}
	if action.Path != "" {
		if holdsAny(action.Path, protected) || !fixtureStagePath(g.work, action.Path) {
			return true, "lucy: the file cannot be staged within this fixture checkout"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	permit, err := pm.Permit(ctx, l.Runner, l.Run, l.Fence, PermitRequest{Tool: "Bash", Kind: policy.KindFixtureGit, Resource: command})
	switch {
	case err != nil:
		log.Warn("runner could not ask the policy engine about fixture Git", "run", l.Run, "err", err)
		return true, "lucy: the fixture Git clearance could not be recorded"
	case permit.Outcome != policy.Cleared:
		return true, "lucy: fixture Git was refused: " + permit.Reason
	}
	if action.Path != "" {
		if _, err := g.git(ctx, g.checkoutEnv(), "", "add", "--", action.Path); err != nil {
			return true, "lucy: the file could not be staged: " + err.Error()
		}
		return true, "lucy: the runner staged the requested file"
	}
	commit, err := g.commit(ctx, action.Message)
	if err != nil {
		return true, "lucy: the runner could not commit: " + err.Error()
	}
	return true, "lucy: the runner created commit " + commit
}

// fixtureStagePath only accepts a regular file or a missing path (to stage a deletion). It
// refuses symlinks in any component and directories as a staging target.
func fixtureStagePath(work, name string) bool {
	root, err := os.OpenRoot(work)
	if err != nil {
		return false
	}
	defer root.Close() //nolint:errcheck // read-only
	parts := strings.Split(name, string(filepath.Separator))
	for i := range parts {
		fi, err := root.Lstat(filepath.Join(parts[:i+1]...))
		if err != nil {
			return errors.Is(err, fs.ErrNotExist)
		}
		if i == len(parts)-1 {
			return fi.Mode().IsRegular()
		}
		if !fi.IsDir() {
			return false
		}
	}
	return false
}

func (g *fixtureGit) checkoutEnv() []string {
	return []string{"GIT_DIR=" + g.control, "GIT_WORK_TREE=" + g.work, "GIT_OBJECT_DIRECTORY=" + g.objects,
		"GIT_INDEX_FILE=" + filepath.Join(g.metadata, "index")}
}

func (g *fixtureGit) commit(ctx context.Context, message string) (string, error) {
	real := []string{"GIT_DIR=" + g.metadata, "GIT_WORK_TREE=" + g.work}
	head, err := g.git(ctx, real, "", "symbolic-ref", "HEAD")
	if err != nil || head != g.branch {
		return "", errors.New("the checkout is no longer on its leased branch")
	}
	parent, err := g.git(ctx, real, "", "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	env := g.checkoutEnv()
	before, err := g.git(ctx, env, "", "rev-parse", "--verify", "--end-of-options", parent+"^{tree}")
	if err != nil {
		return "", err
	}
	tree, err := g.git(ctx, env, "", "write-tree")
	if err != nil {
		return "", err
	}
	if tree == before {
		return "", errors.New("no changes are staged")
	}
	commit, err := g.git(ctx, env, message+"\n", "commit-tree", tree, "-p", parent, "-F", "-")
	if err != nil {
		return "", err
	}
	// update-ref is atomic and checks the expected old branch tip. Hooks are disabled here too.
	if _, err := g.git(ctx, real, "", "update-ref", "--no-deref", g.branch, commit, parent); err != nil {
		return "", err
	}
	return commit, nil
}

func (g *fixtureGit) push(ctx context.Context, remote, commit, ref string) error {
	p, err := filepath.EvalSymlinks(remote)
	if err != nil || !filepath.IsAbs(remote) || p != remote || ref != g.branch {
		return errors.New("the cleared fixture destination or branch no longer matches")
	}
	env := []string{"GIT_DIR=" + g.control, "GIT_OBJECT_DIRECTORY=" + g.objects}
	// The receive program is fixed too, so a local fixture's receive hooks cannot run.
	_, err = g.git(ctx, env, "", "push", "--quiet", "--no-verify", "--receive-pack=git -c core.hooksPath=/dev/null receive-pack",
		"--", remote, commit+":"+ref)
	return err
}

func (g *fixtureGit) git(ctx context.Context, extraEnv []string, input string, args ...string) (string, error) {
	opts := []string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "commit.gpgsign=false", "-c", "core.attributesFile=/dev/null", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}
	cmd := exec.CommandContext(ctx, "git", append(opts, args...)...) // #nosec G204 -- fixed commands with checked paths, verified Git object IDs and literal arguments
	cmd.Dir = g.work
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Dir(g.control), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file", "GIT_LITERAL_PATHSPECS=1", "GIT_AUTHOR_NAME=lucy", "GIT_AUTHOR_EMAIL=lucy@localhost",
		"GIT_COMMITTER_NAME=lucy", "GIT_COMMITTER_EMAIL=lucy@localhost"}, extraEnv...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, capText(strings.TrimSpace(string(exit.Stderr))))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}
