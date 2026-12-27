package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
)

// Pack is the review's context: the task, the diff, linked passages, full changed files, regions
// of changed files that did not fit, referenced unchanged files, and repository instructions. Everything is redacted untrusted data.
type Pack struct {
	Goal, Acceptance string
	Mode             Mode
	comparisons      []comparison
	refresh          []comparison // a refresh pack's comparisons, for its docs check
	Diff             string
	Linked           []LinkedPassage
	Files            []File   // changed files included in full
	DiffOnly         []string // changed paths whose full text is not included
	Regions          []Region // excerpts of DiffOnly source files: what their changed lines depend on
	References       []File   // unchanged files included in full
	Omitted          []string // "omitted: secret-like file <path>", or a cap reached
	Instructions     string
	Security         bool      // the diff touches a security-sensitive path: the security lens applies
	SecurityPaths    []string  // the touched paths that did
	Changed          []string  // every path the diff touches
	Docs             *DocsPack // the touched documented surfaces, for the docs check; nil when none
	omissionBytes    int       // space left for omission notices in the prompt
}

// File is a file's text at the commit.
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
// object ids the daemon resolved). Only the mandatory task sections can exceed maxBytes.
func BuildPack(ctx context.Context, dir, base, commit, goal, acceptance string, extraSecurity []string, maxBytes int) (Pack, error) {
	changed, err := changedPaths(ctx, dir, base, commit)
	if err != nil {
		return Pack{}, err
	}
	p := Pack{Mode: Full, Changed: changed}
	return buildPack(ctx, dir, commit, goal, acceptance, extraSecurity, maxBytes, p,
		[]comparison{{title: diffSection, from: base, to: commit, paths: changed}})
}

func changedPaths(ctx context.Context, dir, from, to string) ([]string, error) {
	names, err := gitText(ctx, dir, "diff", "--name-only", "--no-renames", "-z", "--end-of-options", from, to, "--")
	if err != nil {
		return nil, err
	}
	var paths []string
	for name := range strings.SplitSeq(names, "\x00") {
		if name != "" {
			paths = append(paths, name)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

type comparison struct {
	title, from, to string
	paths           []string
	whole           bool // the pack is refused rather than show only part of this comparison
	text            string
}

// diffOf names the comparison's diff of a path in an omission notice.
func (c comparison) diffOf(name string) string {
	if c.title == diffSection {
		return "the diff of " + name
	}
	return "the diff of " + name + " in the " + c.title
}

// errPartial refuses a refresh pack that would hide part of what the refresh changed.
var errPartial = errors.New("review: the refresh's changes do not fit the context cap")

// buildPack gives the whole comparisons, which come first, all the room they need. The others share
// what is left.
func buildPack(ctx context.Context, dir, commit, goal, acceptance string, extraSecurity []string, maxBytes int, p Pack, comparisons []comparison) (Pack, error) {
	p.Goal, p.Acceptance = policy.Redact(goal), policy.Redact(acceptance)
	for _, name := range p.Changed {
		secret := SecretLike(name)
		if secret || matchAny(securitySensitive, name) || matchAny(extraSecurity, name) {
			p.Security = true
			p.SecurityPaths = append(p.SecurityPaths, name)
		}
		if secret {
			p.Omitted = append(p.Omitted, "omitted: secret-like file "+name)
		}
	}
	budget := maxBytes - sectionBytes(goalSection, p.Goal) - sectionBytes(acceptanceSection, p.Acceptance)
	patches := make(map[string]string)
	changes := make(map[string]lineChanges)
	for i, comp := range comparisons {
		room := budget
		if !comp.whole {
			room /= len(comparisons) - i
		}
		room -= sectionBytes(comp.title, "")
		var diff strings.Builder
		for _, name := range comp.paths {
			if SecretLike(name) {
				continue
			}
			if room <= 0 {
				if comp.whole {
					return Pack{}, errPartial
				}
				p.Omitted = append(p.Omitted, "omitted: "+comp.diffOf(name)+" (the context cap was reached)")
				continue
			}
			raw, err := pathPatch(ctx, dir, comp.from, comp.to, name)
			if err != nil {
				return Pack{}, err
			}
			redacted := policy.Redact(raw)
			patch := fitPatch(redacted, room)
			c := changedLines(raw)
			c.trimmed = len(patch) < len(redacted)
			if c.trimmed {
				if comp.whole {
					return Pack{}, errPartial
				}
				p.Omitted = append(p.Omitted, "omitted: part or all of "+comp.diffOf(name)+" (the context cap was reached)")
			}
			// Only comparisons ending at the candidate describe line numbers in its tree.
			if comp.to == commit {
				if _, ok := changes[name]; !ok {
					changes[name], patches[name] = c, patch
				}
			}
			diff.WriteString(patch)
			room -= len(patch)
		}
		if diff.Len() != 0 {
			comp.text = diff.String()
			budget -= sectionBytes(comp.title, comp.text)
			if p.Mode == Full {
				p.Diff = comp.text
			} else {
				p.comparisons = append(p.comparisons, comp)
			}
		}
	}
	var tree map[string]int
	var err error
	if budget > 0 {
		tree, err = reviewTree(ctx, dir, commit)
		if err != nil {
			return Pack{}, err
		}
	}
	p.Linked, budget = linkedPassages(ctx, dir, commit, p, tree, budget)
	// Hold room for each source file's regions before any whole file takes it, so a file that
	// does not fit still shows what its changes depend on.
	regions := changedRegions(ctx, dir, commit, tree, changes, budget)
	held := 0
	for _, r := range regions {
		held += regionBytes(r)
	}
	for _, name := range p.Changed {
		own := regions[name]
		held -= regionBytes(own)
		if size, ok := tree[name]; ok {
			room := budget - held - sectionBytes(fileSection(name), "")
			if size <= room {
				if body, ok := readReviewFile(ctx, dir, commit, name); ok {
					body = policy.Redact(body)
					if size = len(body); size <= room {
						p.Files = append(p.Files, File{Path: name, Text: body})
						budget -= sectionBytes(fileSection(name), body)
						continue
					}
				}
			}
			if size > room {
				p.Omitted = append(p.Omitted, "omitted: the text of "+name+" (the context cap was reached)")
			}
		}
		p.Regions = append(p.Regions, own...)
		budget -= regionBytes(own)
		if patches[name] != "" {
			p.DiffOnly = append(p.DiffOnly, name)
		}
	}
	p.References, budget = referencedFiles(ctx, dir, commit, p, tree, patches, budget)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if size, ok := tree[name]; ok {
			if size <= budget-sectionBytes(instructionsSection, "") &&
				!slices.ContainsFunc(p.Files, func(f File) bool { return f.Path == name }) &&
				!slices.ContainsFunc(p.References, func(f File) bool { return f.Path == name }) {
				if body, ok := readReviewFile(ctx, dir, commit, name); ok {
					body = policy.Redact(body)
					if cost := sectionBytes(instructionsSection, body); cost <= budget {
						p.Instructions = body
						budget -= cost
					}
				}
			}
			break
		}
	}
	p.omissionBytes = budget
	if err := ctx.Err(); err != nil {
		return Pack{}, err
	}
	return p, nil
}

// pathPatch excludes descendants when a file became a directory or the reverse. Git otherwise
// expands even literal directory pathspecs to include their contents.
func pathPatch(ctx context.Context, dir, from, to, name string) (string, error) {
	return gitText(ctx, dir, "--no-literal-pathspecs", "diff", "--no-color", "--full-index", "--no-ext-diff",
		"--no-textconv", "--no-renames", "--end-of-options", from, to, "--",
		":(literal)"+name, ":(exclude,literal)"+name+"/")
}

// included is the record of which paths p holds, for review.completed; nil when it holds none.
func (p Pack) included() *PackFiles {
	var pf PackFiles
	list := func(paths []string) []string {
		var out []string
		for _, name := range paths {
			if len(out) == maxPackPaths {
				pf.Unlisted++
				continue
			}
			out = append(out, capText(policy.Redact(name), maxFile))
		}
		return out
	}
	pf.Full, pf.DiffOnly, pf.Referenced = list(filePathsOf(p.Files)), list(p.DiffOnly), list(filePathsOf(p.References))
	var linked []string
	for _, passage := range p.Linked {
		if !slices.Contains(linked, passage.Path) {
			linked = append(linked, passage.Path)
		}
	}
	pf.Linked = list(linked)
	if pf.Full == nil && pf.DiffOnly == nil && pf.Referenced == nil && pf.Linked == nil {
		return nil
	}
	return &pf
}

func filePathsOf(files []File) []string {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return paths
}

// fitPatch keeps the file header and as many complete hunks as fit.
func fitPatch(patch string, room int) string {
	if len(patch) <= room {
		return patch
	}
	header, hunks, ok := strings.Cut(patch, "\n@@ ")
	if !ok {
		return ""
	}
	var kept strings.Builder
	for hunk := range strings.SplitSeq(hunks, "\n@@ ") {
		hunk = strings.TrimSuffix(hunk, "\n")
		cost := len("@@ ") + len(hunk) + 1
		if kept.Len() == 0 {
			cost += len(header) + 1
		}
		if cost > room-kept.Len() {
			continue
		}
		if kept.Len() == 0 {
			kept.WriteString(header + "\n")
		}
		kept.WriteString("@@ ")
		kept.WriteString(hunk)
		kept.WriteByte('\n')
	}
	return kept.String()
}

// reviewTree lists regular, non-secret blobs by path and byte size. Reading the tree and blobs
// from Git keeps the pack independent of the checkout and also works for the bench's bare clone.
func reviewTree(ctx context.Context, dir, commit string) (map[string]int, error) {
	out, err := gitText(ctx, dir, "ls-tree", "-rlz", "--end-of-options", commit)
	if err != nil {
		return nil, err
	}
	tree := make(map[string]int)
	for entry := range strings.SplitSeq(out, "\x00") {
		info, name, ok := strings.Cut(entry, "\t")
		if !ok || SecretLike(name) {
			continue
		}
		fields := strings.Fields(info)
		if len(fields) != 4 || (fields[0] != "100644" && fields[0] != "100755") {
			continue
		}
		if size, err := strconv.Atoi(fields[3]); err == nil && size >= 0 {
			tree[name] = size
		}
	}
	return tree, nil
}

func readReviewFile(ctx context.Context, dir, commit, name string) (string, bool) {
	text, err := gitText(ctx, dir, "cat-file", "blob", commit+":"+name)
	return text, err == nil && !strings.ContainsRune(text, 0) && utf8.ValidString(text)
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
