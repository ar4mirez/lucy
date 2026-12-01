package review

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
)

// Pack is the context a review sees: the diff of the run's commit from its base, the touched files'
// text up to the binding's cap, the repository's agent instructions, and the flight's goal and
// acceptance test. Everything in it is untrusted data; secrets are redacted (policy.Redact), and a
// secret-like file is never included, only named as omitted.
type Pack struct {
	Goal, Acceptance string
	Diff             string
	Files            []File
	Omitted          []string // "omitted: secret-like file <path>", or a cap reached
	Instructions     string
	Security         bool      // the diff touches a security-sensitive path: the security lens applies
	SecurityPaths    []string  // the touched paths that did
	Changed          []string  // every path the diff touches
	Docs             *DocsPack // the touched documented surfaces, for the docs check; nil when none
}

// File is one touched file's text at the commit.
type File struct {
	Path, Text string
}

// secretLike are files that are never sent, whatever they hold: only named.
var secretLike = []string{"**/.env*", "**/*.pem", "**/*.key", "**/id_*", "**/*.p12", "**/*.pfx", "**/.netrc", "**/credentials*"}

// securitySensitive are the built-in security-sensitive paths, besides the binding's own.
var securitySensitive = []string{"**/auth/**", "**/*auth*", "**/crypto/**", "**/*crypt*", "**/secrets/**", "**/*secret*",
	"**/.github/workflows/**", "**/go.mod", "**/go.sum", "**/package.json", "**/package-lock.json", "**/pnpm-lock.yaml",
	"**/yarn.lock", "**/requirements*.txt", "**/Pipfile*", "**/poetry.lock", "**/Cargo.toml", "**/Cargo.lock", "**/Gemfile*",
	"**/Dockerfile*", "**/*policy*", "**/*permission*"}

func matchAny(globs []string, p string) bool {
	for _, g := range globs {
		if pathguard.MatchGlob(g, p) || pathguard.MatchGlob(g, path.Base(p)) {
			return true
		}
	}
	return false
}

// SecretLike reports whether p is a file a review never sees.
func SecretLike(p string) bool { return matchAny(secretLike, p) }

// BuildPack builds a review's pack from the git work tree at dir, from base to commit (both full
// object ids the daemon resolved), within maxBytes.
func BuildPack(ctx context.Context, dir, base, commit, goal, acceptance string, extraSecurity []string, maxBytes int) (Pack, error) {
	p := Pack{Goal: policy.Redact(goal), Acceptance: policy.Redact(acceptance)}
	names, err := gitText(ctx, dir, "diff", "--name-only", "--no-renames", "-z", "--end-of-options", base, commit, "--")
	if err != nil {
		return Pack{}, err
	}
	budget := maxBytes
	take := func(s string) (string, bool) {
		if len(s) > budget {
			return "", false
		}
		budget -= len(s)
		return s, true
	}
	var diffs []string
	for _, name := range strings.Split(strings.TrimRight(names, "\x00"), "\x00") {
		if name == "" {
			continue
		}
		p.Changed = append(p.Changed, name)
		if SecretLike(name) || matchAny(securitySensitive, name) || matchAny(extraSecurity, name) {
			p.Security = true
			p.SecurityPaths = append(p.SecurityPaths, name)
		}
		if SecretLike(name) {
			p.Omitted = append(p.Omitted, "omitted: secret-like file "+name)
			continue
		}
		d, err := gitText(ctx, dir, "diff", "--no-color", "--no-ext-diff", "--no-renames", "--end-of-options", base, commit, "--", name)
		if err != nil {
			return Pack{}, err
		}
		if d, ok := take(policy.Redact(d)); ok {
			diffs = append(diffs, d)
		} else {
			p.Omitted = append(p.Omitted, "omitted: the diff of "+name+" (the context cap was reached)")
		}
	}
	p.Diff = strings.Join(diffs, "\n")
	for _, name := range strings.Split(strings.TrimRight(names, "\x00"), "\x00") {
		if name == "" || SecretLike(name) {
			continue
		}
		text, err := gitText(ctx, dir, "show", "--end-of-options", commit+":"+name)
		if err != nil || strings.ContainsRune(text, 0) {
			continue // deleted, or binary
		}
		if t, ok := take(policy.Redact(text)); ok {
			p.Files = append(p.Files, File{Path: name, Text: t})
		} else {
			p.Omitted = append(p.Omitted, "omitted: the text of "+name+" (the context cap was reached)")
		}
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if text, err := gitText(ctx, dir, "show", "--end-of-options", commit+":"+name); err == nil {
			if t, ok := take(policy.Redact(text)); ok {
				p.Instructions = t
			}
			break
		}
	}
	return p, nil
}

func gitText(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixed git subcommands; revisions after --end-of-options are full object ids the daemon resolved
	cmd.Env = append(check.Scrubbed(os.Environ()), "GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("review: git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
