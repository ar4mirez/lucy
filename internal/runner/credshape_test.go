package runner

import (
	"strings"
	"testing"
)

// holdsCredential judges by shape: the tokens and keys, made up here, and never a name, a path or
// a random-looking word alone.
func TestHoldsCredential(t *testing.T) {
	long := strings.Repeat("a1B2", 10)
	for _, secret := range []string{
		"sk-ant-" + long, "sk-" + long, "sk-proj-" + long, "ghp_" + long, "github_pat_" + long, "AKIA" + strings.Repeat("Q7", 8),
		"xoxb-" + long, "glpat-" + long, "lcap_" + long + "abc", "-----BEGIN OPENSSH PRIVATE " + "KEY-----",
		"eyJ" + long + ".eyJ" + long + "." + long, "https://bot:" + long + "@example.com/repo.git",
	} {
		if !holdsCredential("use " + secret + " to push") {
			t.Errorf("%q is not seen", secret)
		}
	}
	for _, text := range []string{
		"", "socket-path-221-r2#1", "Read $XDG_RUNTIME_DIR/lucy/lucy.sock", "task-" + long, "disk-encryption-keys-rotation-plan-2026",
		"commit " + strings.Repeat("0a1b2c3d", 5), "https://user@example.com/a", "git://example.com:9418/a@b", long,
	} {
		if holdsCredential(text) {
			t.Errorf("%q is read as a credential", text)
		}
	}
}
