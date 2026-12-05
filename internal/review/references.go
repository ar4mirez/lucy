package review

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/policy"
)

// References share the pack budget and also have their own file count and rendered byte caps.
// The scan has separate bounds so finding a few useful Go files stays cheap in a large repo.
const (
	maxReferenceFiles     = 8
	maxReferenceBytes     = 32_000
	maxReferenceScanFiles = 128
	maxReferenceScanBytes = 2_000_000
)

var (
	docPathPattern = regexp.MustCompile(`[[:alnum:]_./-]+`)
	goCallPattern  = regexp.MustCompile(`([\pL_][\pL\pN_]*)[ \t]*(?:\[[^\]\n]*\][ \t]*)?\(`)
)

// goReferenceScope tracks calls and package names for one directory. An imported directory is
// only eligible for definitions. Peers must declare a package name seen in a changed file there.
type goReferenceScope struct {
	calls, packages map[string]bool
	imported        bool
}

func referencedFiles(ctx context.Context, dir, commit string, p Pack, tree map[string]int, patches map[string]string, budget int) ([]File, int) {
	room := min(budget, maxReferenceBytes)
	if room <= sectionBytes(referenceSection(""), "") {
		return nil, budget
	}
	changed := make(map[string]bool, len(p.Changed))
	for _, name := range p.Changed {
		changed[name] = true
	}
	bodies := make(map[string]string, len(p.Files))
	for _, f := range p.Files {
		bodies[f.Path] = f.Text
	}
	scanFiles, scanBytes := maxReferenceScanFiles, maxReferenceScanBytes
	scan := func(name string) (string, bool) {
		if text, ok := bodies[name]; ok {
			return text, true
		}
		size, ok := tree[name]
		if !ok || scanFiles == 0 || size > scanBytes {
			return "", false
		}
		scanFiles--
		scanBytes -= size
		text, ok := readReviewFile(ctx, dir, commit, name)
		if ok {
			bodies[name] = text
		}
		return text, ok
	}

	// Explicit documentation paths come first, then Go definitions, then package peers.
	explicit := make(map[string]bool)
	scopes := make(map[string]*goReferenceScope)
	var module string
	for _, name := range p.Changed {
		if SecretLike(name) {
			continue
		}
		switch strings.ToLower(path.Ext(name)) {
		case ".md", ".rst", ".adoc", ".txt":
			body, _ := scan(name)
			for _, text := range []string{body, patchText(patches[name])} {
				addDocPaths(explicit, tree, changed, name, text)
			}
		case ".go":
			if module == "" {
				goMod, _ := scan("go.mod")
				module = goModule(goMod)
			}
			body, _ := scan(name)
			addGoScopes(scopes, name, body, patchText(patches[name]), module)
		}
	}
	var files []File
	include := func(names []string) {
		for _, name := range names {
			if len(files) == maxReferenceFiles {
				return
			}
			title := referenceSection(name)
			if tree[name] > room-sectionBytes(title, "") {
				continue
			}
			if text, ok := scan(name); ok {
				text = policy.Redact(text)
				if cost := sectionBytes(title, text); cost <= room {
					files = append(files, File{Path: name, Text: text})
					room -= cost
					budget -= cost
				}
			}
		}
	}
	include(slices.Sorted(maps.Keys(explicit)))
	if len(scopes) > 0 && len(files) < maxReferenceFiles && room > sectionBytes(referenceSection(""), "") {
		definitions, peers := goReferenceFiles(tree, changed, explicit, scopes, room, scan)
		include(definitions)
		include(peers)
	}
	return files, budget
}

func addDocPaths(explicit map[string]bool, tree map[string]int, changed map[string]bool, name, text string) {
	for _, ref := range docPathPattern.FindAllString(text, -1) {
		ref = strings.TrimRight(ref, "./")
		if ref == "" || path.IsAbs(ref) {
			continue
		}
		for _, candidate := range []string{path.Clean(ref), path.Join(path.Dir(name), ref)} {
			if _, ok := tree[candidate]; ok && !changed[candidate] {
				explicit[candidate] = true
			}
		}
	}
}

func goReferenceFiles(tree map[string]int, changed, explicit map[string]bool, scopes map[string]*goReferenceScope, room int, scan func(string) (string, bool)) (definitions, peers []string) {
	for _, name := range slices.Sorted(maps.Keys(tree)) {
		scope := scopes[path.Dir(name)]
		if scope == nil || path.Ext(name) != ".go" || changed[name] || explicit[name] ||
			tree[name] > room-sectionBytes(referenceSection(name), "") {
			continue
		}
		text, ok := scan(name)
		if !ok {
			continue
		}
		source, err := parser.ParseFile(token.NewFileSet(), name, text, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		peer := scope.packages[source.Name.Name]
		if (peer || scope.imported && !strings.HasSuffix(name, "_test.go")) && definesCall(source, scope.calls) {
			definitions = append(definitions, name)
		} else if peer {
			peers = append(peers, name)
		}
	}
	return definitions, peers
}

// patchText strips diff metadata, leaving only lines from the retained hunks.
func patchText(patch string) string {
	var b strings.Builder
	inHunk := false
	for line := range strings.SplitAfterSeq(patch, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			inHunk = true
		} else if inHunk && line != "" && strings.ContainsRune(" +-", rune(line[0])) {
			b.WriteString(line[1:])
		}
	}
	return b.String()
}

func goModule(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			if name, err := strconv.Unquote(fields[1]); err == nil {
				return name
			}
			return fields[1]
		}
	}
	return ""
}

func addGoScopes(scopes map[string]*goReferenceScope, name, text, hunks, module string) {
	source, err := parser.ParseFile(token.NewFileSet(), name, text, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return
	}
	calls := goCallPattern.FindAllStringSubmatch(hunks, -1)
	add := func(dir string) *goReferenceScope {
		s := scopes[dir]
		if s == nil {
			s = &goReferenceScope{calls: make(map[string]bool), packages: make(map[string]bool)}
			scopes[dir] = s
		}
		for _, call := range calls {
			s.calls[call[1]] = true
		}
		return s
	}
	add(path.Dir(name)).packages[source.Name.Name] = true
	if module != "" && len(calls) > 0 {
		for _, imp := range source.Imports {
			if importPath, err := strconv.Unquote(imp.Path.Value); err == nil {
				if rel, ok := strings.CutPrefix(importPath, module+"/"); ok {
					add(rel).imported = true
				} else if importPath == module {
					add(".").imported = true
				}
			}
		}
	}
}

func definesCall(source *ast.File, calls map[string]bool) bool {
	for _, decl := range source.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && calls[fn.Name.Name] {
			return true
		}
	}
	return false
}
