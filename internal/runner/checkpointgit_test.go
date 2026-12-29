package runner

import "testing"

func TestCheckpointGitAcceptsOnlyWholeCheckpointCommands(t *testing.T) {
	const branch = "lucy/f1-2"
	for _, command := range []string{
		"git add -A", "git add --all", "git add .", "git add -- a.go", "git add a.go 'dir/b c.go' \"d.go\"",
		"git commit -m 'keep the parser; next: tests'", `git commit -m "progress"`,
		"git push origin HEAD", "git push origin lucy/f1-2", "git push origin HEAD:lucy/f1-2", "git push origin HEAD:refs/heads/lucy/f1-2",
	} {
		if !checkpointGit(command, branch) {
			t.Errorf("refused %q", command)
		}
	}
	for _, command := range []string{
		"", "git", "git status", "git add", "git add ", " git add -A", "git add -A ", "git add -f a.go", "git add '-f'", "git add -- -f",
		"git add a.go; rm -rf .", "git add a.go && make", "git add a.go | tee x", "git add $(make)", "git add `make`", "git add a.go > x",
		"git add a.go\nmake", "git add a'b'c", "git add 'a", "git add *.go", "git add ~/x", "git add a.go &",
		"git -c core.hooksPath=x add -A", "GIT_DIR=x git add -A", "git -C /tmp add -A",
		"git commit", "git commit -m", "git commit -m ''", "git commit -am 'x'", "git commit -m 'x' --amend", "git commit --amend -m 'x'",
		`git commit -m "$(make)"`, `git commit -m "$HOME"`, "git commit -m 'x' && make", "git commit -m 'x'; make", "git commit -m two words",
		"git push", "git push origin", "git push upstream HEAD", "git push https://example.test/x HEAD", "git push -f origin HEAD",
		"git push origin +HEAD", "git push origin HEAD --force", "git push origin HEAD:main", "git push origin main",
		"git push origin HEAD:refs/heads/main", "git push origin :lucy/f1-2", "git push origin HEAD; make", "git push origin HEAD lucy/f1-2",
	} {
		if checkpointGit(command, branch) {
			t.Errorf("accepted %q", command)
		}
	}
	for _, bad := range []string{"", "-f", "a b", "$(make)"} {
		if checkpointGit("git push origin "+bad, bad) || checkpointGit("git push origin HEAD", bad) {
			t.Errorf("accepted a push for branch %q", bad)
		}
	}
}
