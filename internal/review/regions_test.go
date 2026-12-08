package review_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/review"
)

// filler is n declarations that nothing refers to, so a file is too large to fit whole.
func filler(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "\nfunc %s%d() string { return \"unrelated filler text that only takes room\" }\n", prefix, i)
	}
	return b.String()
}

// regionsOf checks every region of name against the file's lines and returns their joined text.
func regionsOf(t *testing.T, pack review.Pack, name, text string) string {
	t.Helper()
	lines := strings.Split(strings.ReplaceAll(text, fakeToken, "<redacted>"), "\n")
	var all strings.Builder
	last := 0
	for _, r := range pack.Regions {
		if r.Path != name {
			continue
		}
		if r.FirstLine <= last+1 || r.LastLine < r.FirstLine || r.Text != strings.Join(lines[r.FirstLine-1:r.LastLine], "\n") {
			t.Fatalf("region %s:%d-%d is unmerged or does not match its lines:\n%s", name, r.FirstLine, r.LastLine, r.Text)
		}
		last = r.LastLine
		header := fmt.Sprintf("=== changed file region %s:%d-%d ", name, r.FirstLine, r.LastLine)
		if !strings.Contains(review.Prompt(pack), header) {
			t.Fatalf("the prompt lacks %q", header)
		}
		all.WriteString(r.Text + "\n")
	}
	return all.String()
}

func TestReviewPackShowsWhatADiffOnlyFilesChangesDependOn(t *testing.T) {
	before := "package gate\n\nimport \"strings\"\n\n" +
		"type route struct{ base string }\n\n" +
		"// newRoute keeps the upstream's base path.\n" +
		"func newRoute(base string) route {\n\treturn route{base: strings.TrimSuffix(base, \"/\")}\n}\n" +
		filler("early", 40) +
		"\n// Serve forwards a path.\n" +
		"func Serve(rt route, p string) string {\n" +
		"\tif p == \"\" {\n\t\treturn \"\"\n\t}\n" +
		"\t// 1\n\t// 2\n\t// 3\n\t// 4\n\t// 5\n" +
		"\treturn forward(rt, p)\n}\n" +
		filler("middle", 40) +
		"\n// forward builds the forwarded path.\n" + strings.Repeat("// padding\n", 270) +
		"func forward(rt route, p string) string {\n\treturn rt.base + p // " + fakeToken + "\n}\n" +
		filler("late", 40)
	after := strings.Replace(before, "if p == \"\" {", "if refused(p) {", 1) +
		"\nfunc refused(p string) bool { return p == \"\" || strings.HasSuffix(p, \"/merge\") }\n"
	doc := strings.Repeat("a changed document that sorts first\n", 160)
	test := "package gate\n" + filler("check", 100)
	dir, base, head := packRepo(t,
		map[string]string{"docs/a.md": doc, "gate/gate.go": before, "gate/gate_test.go": test},
		map[string]string{"docs/a.md": doc + "more\n", "gate/gate.go": after, "gate/gate_test.go": test + "// more\n"})

	const limit = 10_000
	pack, err := review.BuildPack(ctx, dir, base, head, "goal", "accept", nil, limit)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pack.DiffOnly, []string{"docs/a.md", "gate/gate.go", "gate/gate_test.go"}) {
		t.Fatalf("diff only %v, full %v", pack.DiffOnly, filePaths(pack.Files))
	}
	got := regionsOf(t, pack, "gate/gate.go", after)
	for _, want := range []string{
		"// Serve forwards a path.", "return forward(rt, p)", // the changed hunk's whole function
		"// forward builds the forwarded path.",       // a function it calls
		"// newRoute keeps the upstream's base path.", // what builds a value it takes
		"return route{base: strings.TrimSuffix(base, \"/\")}",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the regions lack %q:\n%s", want, got)
		}
	}
	prompt := review.Prompt(pack)
	for _, forbidden := range []string{"func early20", "func middle20", "func late20", "func check20", fakeToken} {
		if strings.Contains(prompt, forbidden) {
			t.Errorf("the prompt includes %q", forbidden)
		}
	}
	// The added function is already whole in the diff.
	if strings.Contains(got, "func refused") {
		t.Errorf("a wholly added function was repeated:\n%s", got)
	}
	if len(prompt) > limit || slices.ContainsFunc(pack.Regions, func(r review.Region) bool { return r.Path != "gate/gate.go" }) {
		t.Errorf("%d bytes, regions %v", len(prompt), pack.Regions)
	}
}

func TestReviewPackRegionsStayWithinTheirBounds(t *testing.T) {
	before, after := map[string]string{}, map[string]string{}
	var names []string
	for i := range 9 {
		name := fmt.Sprintf("p%d/big.go", i)
		names = append(names, name)
		body := fmt.Sprintf("package p%d\n\nfunc Long() {\n", i) +
			strings.Repeat("\t_ = \"a line of a function far longer than a file's region cap allows\"\n", 300) +
			"\t_ = \"MARK\"\n" +
			strings.Repeat("\t_ = \"a line of a function far longer than a file's region cap allows\"\n", 300) +
			"}\n"
		for j := range 8 {
			body += fmt.Sprintf("\nfunc F%d() {\n%s\t_ = \"MARK%d\"\n}\n", j, strings.Repeat("\t_ = \"padding the changed function out\"\n", 60), j)
		}
		before[name] = body
		after[name] = strings.ReplaceAll(body, "MARK", "CHANGED")
	}
	dir, base, head := packRepo(t, before, after)
	for _, limit := range []int{review.DefaultContextBytes, 40_000, 4_000} {
		pack, err := review.BuildPack(ctx, dir, base, head, "goal", "accept", nil, limit)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(review.Prompt(pack)); got > limit {
			t.Fatalf("cap %d: the prompt has %d bytes", limit, got)
		}
		perFile := map[string]int{}
		total := 0
		for _, r := range pack.Regions {
			perFile[r.Path] += len(r.Text)
			total += len(r.Text)
		}
		for name, n := range perFile {
			if n > 16_000 {
				t.Errorf("cap %d: %s has %d bytes of regions", limit, name, n)
			}
		}
		if total > 96_000 {
			t.Errorf("cap %d: %d bytes of regions", limit, total)
		}
		if limit != review.DefaultContextBytes {
			continue
		}
		// Every file that did not fit whole gets a share, and the oversized function is
		// shown around its change.
		for _, name := range names {
			if !slices.Contains(pack.DiffOnly, name) {
				continue
			}
			if got := regionsOf(t, pack, name, after[name]); !strings.Contains(got, "\"CHANGED\"") {
				t.Errorf("%s: no region around the change in the long function", name)
			}
		}
		if len(pack.DiffOnly) == 0 {
			t.Fatal("every file fit whole: the fixture is too small")
		}
	}
}

func TestReviewPackRegionsOfOtherFiles(t *testing.T) {
	numbered := func(prefix string) string {
		var b strings.Builder
		for i := 1; i <= 400; i++ {
			fmt.Fprintf(&b, "%s line %03d of the file\n", prefix, i)
		}
		return b.String()
	}
	before := map[string]string{
		"app/tail.sh": numbered("sh") + "removed last line\n",
		"app/run.py":  numbered("py"), "app/test_run.py": numbered("test"), "go.sum": numbered("sum"),
		"gate/gate.go": "package gate\n\nfunc Check(p string) bool {\n\tif p == \"\" {\n\t\treturn false\n\t}\n\treturn true\n}\n" + filler("f", 100),
	}
	after := map[string]string{
		"app/tail.sh":     numbered("sh"),
		"app/run.py":      strings.Replace(numbered("py"), "py line 200 of", "changed", 1),
		"app/test_run.py": strings.Replace(numbered("test"), "line 200", "changed", 1),
		"go.sum":          strings.Replace(numbered("sum"), "line 200", "changed", 1),
		// Only lines are removed.
		"gate/gate.go": strings.Replace(before["gate/gate.go"], "\tif p == \"\" {\n\t\treturn false\n\t}\n", "", 1),
	}
	dir, base, head := packRepo(t, before, after)
	pack, err := review.BuildPack(ctx, dir, base, head, "goal", "accept", nil, 8_000)
	if err != nil {
		t.Fatal(err)
	}
	window := regionsOf(t, pack, "app/run.py", after["app/run.py"])
	if !strings.HasPrefix(window, "py line 180 ") || !strings.HasSuffix(window, "py line 220 of the file\n") {
		t.Errorf("window:\n%s", window)
	}
	if got := regionsOf(t, pack, "app/tail.sh", after["app/tail.sh"]); !strings.HasPrefix(got, "sh line 380 ") {
		t.Errorf("the lines before a removal at the end:\n%s", got)
	}
	if got := regionsOf(t, pack, "gate/gate.go", after["gate/gate.go"]); got != "func Check(p string) bool {\n\treturn true\n}\n" {
		t.Errorf("the function around a removal:\n%s", got)
	}
	for _, r := range pack.Regions {
		if r.Path != "app/run.py" && r.Path != "app/tail.sh" && r.Path != "gate/gate.go" {
			t.Errorf("a test or lock file has a region: %s", r.Path)
		}
	}
}
