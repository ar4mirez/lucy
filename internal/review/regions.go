package review

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/policy"
)

// A changed source file that does not fit whole is still shown in part: the code its changed lines
// depend on. Regions share the pack budget and also have their own per-file and total byte caps.
const (
	maxRegionFileBytes = 16_000 // rendered, for one file
	maxRegionBytes     = 96_000 // rendered, for all files
	maxRegionScanBytes = 2_000_000
	regionLineRadius   = 20 // lines around a change, where there is no declaration to show
)

// Region is an excerpt of a changed file at the reviewed commit, with inclusive source lines.
type Region struct {
	Path                string
	FirstLine, LastLine int
	Text                string
}

func (r Region) title() string {
	return fmt.Sprintf("changed file region %s:%d-%d", policy.Redact(r.Path), r.FirstLine, r.LastLine)
}

func regionBytes(regions []Region) int {
	n := 0
	for _, r := range regions {
		n += sectionBytes(r.title(), r.Text)
	}
	return n
}

// lineChanges are the lines of a file's new text that its diff touches: added lines, and for a
// removal the line that now stands where the removed text was.
type lineChanges struct {
	added, touched map[int]bool
	trimmed        bool // the pack's diff does not hold all of them
}

func changedLines(patch string) lineChanges {
	c := lineChanges{added: make(map[int]bool), touched: make(map[int]bool)}
	line := 0 // the next line of the new text; 0 before the first hunk
	for text := range strings.SplitSeq(patch, "\n") {
		if header, ok := strings.CutPrefix(text, "@@ "); ok {
			_, after, _ := strings.Cut(header, "+")
			after, _, _ = strings.Cut(after, " ")
			start, count, _ := strings.Cut(after, ",")
			line, _ = strconv.Atoi(start)
			if count == "0" {
				line++ // an empty new range names the line before it
			}
			continue
		}
		if line == 0 || text == "" {
			continue
		}
		switch text[0] {
		case '+':
			c.added[line], c.touched[line] = true, true
			line++
		case '-':
			c.touched[line] = true
		case ' ':
			line++
		}
	}
	return c
}

// span is an inclusive range of 1-based lines.
type span struct{ first, last int }

// wanted is one range a file would show, with narrower ranges to try when it does not fit.
type wanted struct {
	span
	narrower []span
}

type regionFile struct {
	name  string
	lines []string     // redacted, numbered as in the commit
	shown map[int]bool // lines the pack's diff already holds
	want  []wanted     // most useful first
}

// regionSource reports whether a changed file is code whose surroundings help a review. Documents,
// tests and lock files are shown whole or by their diff.
func regionSource(name string) bool {
	lower := strings.ToLower(name)
	base := path.Base(lower)
	switch path.Ext(base) {
	case ".md", ".markdown", ".rst", ".adoc", ".txt", ".sum", ".lock":
		return false
	}
	for _, dir := range strings.Split(path.Dir(lower), "/") {
		if dir == "test" || dir == "tests" || dir == "testdata" || dir == "__tests__" {
			return false
		}
	}
	return !strings.HasSuffix(base, "_test.go") && !strings.HasPrefix(base, "test_") &&
		!strings.Contains(base, ".test.") && !strings.Contains(base, ".spec.") &&
		!strings.HasSuffix(base, "-lock.json") && !strings.HasSuffix(base, "-lock.yaml")
}

// changedRegions picks, for each changed source file, the regions to show if it does not fit
// whole. Together they fit in budget.
func changedRegions(ctx context.Context, dir, commit string, tree map[string]int, changes map[string]lineChanges, budget int) map[string][]Region {
	var files []regionFile
	scan := maxRegionScanBytes
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		size, ok := tree[name]
		if !ok || size > scan || !regionSource(name) {
			continue
		}
		scan -= size
		raw, ok := readReviewFile(ctx, dir, commit, name)
		if !ok || raw == "" {
			continue
		}
		// Redact before slicing so a credential that spans lines stays masked. If redaction
		// folded lines, this blob cannot supply a region with accurate source line numbers.
		text := policy.Redact(raw)
		if strings.Count(text, "\n") != strings.Count(raw, "\n") {
			continue
		}
		f := regionFile{name: name, lines: strings.Split(strings.TrimSuffix(text, "\n"), "\n")}
		if !changes[name].trimmed {
			f.shown = changes[name].added
		}
		f.want = wantedRanges(name, raw, len(f.lines), changes[name])
		files = append(files, f)
	}

	regions := make(map[string][]Region, len(files))
	total := 0
	for _, f := range files {
		regions[f.name] = f.pick(maxRegionFileBytes)
		total += regionBytes(regions[f.name])
	}
	room := max(0, min(budget, maxRegionBytes))
	if total <= room {
		return regions
	}
	// Share the room fairly: the files that want least are served first, and what they leave
	// goes to the rest.
	slices.SortStableFunc(files, func(a, b regionFile) int {
		return cmp.Compare(regionBytes(regions[a.name]), regionBytes(regions[b.name]))
	})
	for i, f := range files {
		if share := room / (len(files) - i); regionBytes(regions[f.name]) > share {
			regions[f.name] = f.pick(share)
		}
		room -= regionBytes(regions[f.name])
	}
	return regions
}

// pick takes the wanted ranges in order while their merged regions fit in limit bytes.
func (f regionFile) pick(limit int) []Region {
	var spans []span
	var regions []Region
	try := func(s span) bool {
		// A range the diff already shows line for line adds nothing.
		shown := true
		for line := s.first; line <= s.last && shown; line++ {
			shown = f.shown[line] || strings.TrimSpace(f.lines[line-1]) == ""
		}
		if shown {
			return true
		}
		merged := mergeSpans(append(slices.Clone(spans), s))
		next := make([]Region, 0, len(merged))
		for _, m := range merged {
			next = append(next, Region{Path: f.name, FirstLine: m.first, LastLine: m.last,
				Text: strings.Join(f.lines[m.first-1:m.last], "\n")})
		}
		if regionBytes(next) > limit {
			return false
		}
		spans, regions = merged, next
		return true
	}
	for _, w := range f.want {
		if !try(w.span) {
			for _, s := range w.narrower {
				try(s)
			}
		}
	}
	return regions
}

// mergeSpans sorts spans and joins those that overlap or have at most one line between them.
func mergeSpans(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.first, b.first) })
	out := spans[:1]
	for _, s := range spans[1:] {
		if last := &out[len(out)-1]; s.first <= last.last+2 {
			last.last = max(last.last, s.last)
		} else {
			out = append(out, s)
		}
	}
	return out
}

// windows are the lines around each touched line within s.
func windows(touched []int, s span) []span {
	var out []span
	for _, line := range touched {
		if line >= s.first && line <= s.last {
			out = append(out, span{max(s.first, line-regionLineRadius), min(s.last, line+regionLineRadius)})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return mergeSpans(out)
}

func wantedRanges(name, raw string, count int, c lineChanges) []wanted {
	touched := slices.Sorted(maps.Keys(c.touched))
	if path.Ext(name) == ".go" {
		fset := token.NewFileSet()
		if source, err := parser.ParseFile(fset, name, raw, parser.ParseComments|parser.SkipObjectResolution); err == nil {
			return goRanges(fset, source, count, touched, c.added)
		}
	}
	var out []wanted
	// A removal at the end of the file stands one past its last line.
	if n := len(touched); n > 0 && touched[n-1] > count {
		touched[n-1] = count
	}
	for _, s := range windows(touched, span{1, count}) {
		out = append(out, wanted{span: s})
	}
	return out
}

// goRanges are, most useful first: the declarations that hold a change; the file's functions that
// the changed lines name; those the changed functions name elsewhere; and the functions that build
// the file's own types which any of these take. Names are matched without type checking.
func goRanges(fset *token.FileSet, source *ast.File, count int, touched []int, added map[int]bool) []wanted {
	lineOf := func(pos token.Pos) int { return fset.PositionFor(pos, false).Line }
	rangeOf := func(decl ast.Decl) span {
		start := decl.Pos()
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Doc != nil {
				start = d.Doc.Pos()
			}
		case *ast.GenDecl:
			if d.Doc != nil {
				start = d.Doc.Pos()
			}
		}
		return span{lineOf(start), min(count, lineOf(decl.End()))}
	}

	imports := make(map[string]bool)
	for _, imp := range source.Imports {
		if imp.Name != nil {
			imports[imp.Name.Name] = true
		} else if p, err := strconv.Unquote(imp.Path.Value); err == nil {
			imports[path.Base(p)] = true
		}
	}
	funcs := make(map[string][]*ast.FuncDecl)
	methods := make(map[string][]*ast.FuncDecl)
	types := make(map[string]bool)
	var enclosing []ast.Decl
	for _, decl := range source.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil {
				methods[d.Name.Name] = append(methods[d.Name.Name], d)
			} else {
				funcs[d.Name.Name] = append(funcs[d.Name.Name], d)
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, spec := range d.Specs {
				if t, ok := spec.(*ast.TypeSpec); ok {
					types[t.Name.Name] = true
				}
			}
		}
		s := rangeOf(decl)
		if slices.ContainsFunc(touched, func(line int) bool { return line >= s.first && line <= s.last }) {
			enclosing = append(enclosing, decl)
		}
	}

	var out []wanted
	var chosen []*ast.FuncDecl
	seen := make(map[ast.Decl]bool)
	add := func(decl ast.Decl, narrower []span) {
		if seen[decl] {
			return
		}
		seen[decl] = true
		out = append(out, wanted{span: rangeOf(decl), narrower: narrower})
		if fn, ok := decl.(*ast.FuncDecl); ok {
			chosen = append(chosen, fn)
		}
	}
	for _, decl := range enclosing {
		add(decl, windows(touched, rangeOf(decl)))
	}
	// referenced adds the file's functions named in node on a line that keep accepts.
	referenced := func(node ast.Node, keep func(line int) bool) {
		var visit func(ast.Node) bool
		named := func(decls []*ast.FuncDecl, pos token.Pos) {
			if keep(lineOf(pos)) {
				for _, fn := range decls {
					add(fn, nil)
				}
			}
		}
		visit = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok && imports[x.Name] {
					return false
				}
				named(methods[n.Sel.Name], n.Sel.Pos())
				ast.Inspect(n.X, visit)
				return false
			case *ast.Ident:
				named(funcs[n.Name], n.Pos())
			}
			return true
		}
		ast.Inspect(node, visit)
	}
	for _, decl := range enclosing {
		referenced(decl, func(line int) bool { return added[line] })
	}
	for _, decl := range enclosing {
		referenced(decl, func(int) bool { return true })
	}

	taken := make(map[string]bool)
	for _, fn := range chosen {
		for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params} {
			addFieldTypes(taken, types, list)
		}
	}
	for _, decl := range source.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			built := make(map[string]bool)
			addFieldTypes(built, taken, fn.Type.Results)
			if len(built) > 0 {
				add(fn, nil)
			}
		}
	}
	return out
}

// addFieldTypes records which of the known type names the fields' types mention.
func addFieldTypes(into, known map[string]bool, fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		ast.Inspect(field.Type, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && known[id.Name] {
				into[id.Name] = true
			}
			return true
		})
	}
}
