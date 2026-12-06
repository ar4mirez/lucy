package bench_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
)

func TestCandidate(t *testing.T) {
	k := bench.Catch{File: "a.go", Line: 40, Blocking: true}
	for name, c := range map[string]struct {
		f    bench.Finding
		want bool
	}{
		"same line":          {bench.Finding{Severity: "blocker", File: "a.go", Line: 40}, true},
		"10 lines after":     {bench.Finding{Severity: "blocker", File: "a.go", Line: 50}, true},
		"10 lines before":    {bench.Finding{Severity: "blocker", File: "a.go", Line: 30}, true},
		"11 lines after":     {bench.Finding{Severity: "blocker", File: "a.go", Line: 51}, false},
		"no line":            {bench.Finding{Severity: "blocker", File: "a.go"}, true},
		"another file":       {bench.Finding{Severity: "blocker", File: "b.go", Line: 40}, false},
		"a major":            {bench.Finding{Severity: "major", File: "a.go", Line: 40}, true},
		"a path that starts": {bench.Finding{Severity: "blocker", File: "a.go.bak", Line: 40}, false},
		"a leading ./":       {bench.Finding{Severity: "blocker", File: "./a.go", Line: 40}, true},
		"a diff's b/":        {bench.Finding{Severity: "blocker", File: "b/a.go", Line: 40}, true},
		"a diff's a/":        {bench.Finding{Severity: "blocker", File: "a/a.go", Line: 40}, true},
		"another directory":  {bench.Finding{Severity: "blocker", File: "c/a.go", Line: 40}, false},
		"a parent directory": {bench.Finding{Severity: "blocker", File: "../a.go", Line: 40}, false},
	} {
		if got := bench.Candidate(k, c.f); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if !bench.Candidate(bench.Catch{File: "a.go"}, bench.Finding{Severity: "blocker", File: "a.go", Line: 900}) {
		t.Error("a catch with no line admits candidates anywhere in its file")
	}
	x := bench.Catch{File: "internal/x.go", Line: 40, Blocking: true}
	for _, file := range []string{"./internal/x.go", "b/internal/x.go", "a/internal/x.go", "internal/./x.go"} {
		if !bench.Candidate(x, bench.Finding{Severity: "blocker", File: file, Line: 40}) {
			t.Errorf("%s does not catch internal/x.go", file)
		}
	}
	if !bench.Candidate(bench.Catch{File: "b/x.go", Line: 1}, bench.Finding{Severity: "blocker", File: "b/x.go", Line: 1}) {
		t.Error("a catch in a directory named b is not caught by its own path")
	}
	if bench.Candidate(bench.Catch{File: "x.go", Line: 1}, bench.Finding{Severity: "blocker", File: "b/c/x.go", Line: 1}) {
		t.Error("a diff prefix is removed only when the rest names the catch's file")
	}
}

func replayed(c bench.Case, fs ...bench.Finding) bench.Replayed {
	return bench.Replayed{Case: c.ID, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 1, Findings: fs}
}

// adjudicate configures positive evidence for a synthetic replay, keyed by finding order.
func adjudicate(c *bench.Case, catchIndexes ...int) {
	for ordinal, i := range catchIndexes {
		k := &c.Catches[i]
		k.Key = strings.ToLower(strings.ReplaceAll(k.Title, " ", "-"))
		c.Adjudications = append(c.Adjudications, bench.Adjudication{
			Head: c.Head, CatchKey: k.Key, ReviewSeq: 1, Finding: ordinal + 1,
			Verdict: bench.SameIssue, Reason: "Same synthetic contract and failure.",
		})
	}
}

func TestReport(t *testing.T) {
	mk := func(id, class string, catches ...bench.Catch) bench.Case {
		return bench.Case{Org: "acme", ID: id, Class: class, Runway: "web", Base: base, Head: head, Catches: catches}
	}
	block := func(file string, line int) bench.Catch {
		return bench.Catch{File: file, Line: line, Severity: "error", Title: "t-" + file, Blocking: true}
	}
	fix := mk("c1", "bugfix", block("a.go", 10), bench.Catch{File: "a.go", Line: 90, Severity: "info", Title: "nit"})
	fix2 := mk("c2", "bugfix", block("b.go", 5))
	feat := mk("c3", "feature", block("c.go", 1))
	feat2 := mk("c4", "feature")
	feat3 := mk("c5", "feature", block("d.go", 1))
	adjudicate(&fix, 0)
	adjudicate(&fix2, 0)
	adjudicate(&feat, 0)
	replays := map[string]bench.Replayed{
		"acme/c1": replayed(fix, bench.Finding{Severity: "blocker", File: "a.go", Line: 12}, bench.Finding{Severity: "blocker", File: "z.go", Title: "extra"}),
		"acme/c2": replayed(fix2, bench.Finding{Severity: "major", File: "b.go", Line: 5, Title: "x"}),
		"acme/c3": replayed(feat, bench.Finding{Severity: "blocker", File: "c.go", Line: 1}),
		"acme/c4": {Case: "c4", Digest: bench.Digest(feat2), Engine: bench.Engine, Error: "the review could not run", Failure: bench.Transient},
	}
	rs := bench.Report([]bench.Case{fix, fix2, feat, feat2, feat3}, replays)
	if len(rs) != 2 || rs[0].Class != "bugfix" || rs[1].Class != "feature" {
		t.Fatalf("%+v", rs)
	}
	b := rs[0]
	if b.Cases != 2 || b.Replayed != 2 || b.Blocking != 2 || b.Caught != 1 || b.MissedN != 1 || b.Extra != 1 || b.Matching || b.LowerSeverity != 1 ||
		len(b.LowerSeverityFindings) != 1 || b.LowerSeverityFindings[0] != "c2 t-b.go major b.go:5 x" ||
		len(b.Extras) != 1 || b.Extras[0] != "c1 z.go extra" ||
		len(b.Missed) != 1 || !strings.HasPrefix(b.Missed[0], "c2 b.go:5 ") || !strings.Contains(b.Why, "1 correctness blockers missed") {
		t.Fatalf("bugfix %+v", b)
	}
	f := rs[1]
	if f.Cases != 3 || f.Replayed != 1 || f.Failed != 1 || f.Pending != 1 || f.Caught != 1 || f.MissedN != 0 || f.Matching ||
		!strings.Contains(f.Why, "1 cases failed") || !strings.Contains(f.Why, "1 cases not replayed yet") {
		t.Fatalf("feature %+v", f)
	}
	// Every case replayed and every blocking catch caught: the class matches.
	only := bench.Report([]bench.Case{feat}, replays)
	if len(only) != 1 || !only[0].Matching || only[0].Why != "" {
		t.Fatalf("a matching class %+v", only)
	}
	// Every case replayed, but none holds a blocking catch: nothing measured, so not matching.
	feat2ok := map[string]bench.Replayed{"acme/c4": replayed(feat2, bench.Finding{Severity: "blocker", File: "e.go", Line: 3, Title: "x"})}
	if r := bench.Report([]bench.Case{feat2}, feat2ok); len(r) != 1 || r[0].Replayed != 1 || r[0].Blocking != 0 || r[0].Matching ||
		r[0].Why != "no correctness blockers to measure" || len(r[0].Extras) != 1 || r[0].Extras[0] != "c4 e.go:3 x" {
		t.Fatalf("a class with no blocking catch %+v", r)
	}
	// A replay of an older case's contents does not count.
	stale := map[string]bench.Replayed{"acme/c3": {Case: "c3", Digest: "old", Engine: bench.Engine}}
	if r := bench.Report([]bench.Case{feat}, stale); r[0].Pending != 1 || r[0].Matching {
		t.Fatalf("a stale replay %+v", r)
	}
}

// A check catch (no-mistakes found it by running the code) is read from the file, kept with its
// case, and counts as missed with its reason: lucy measures it only by running check stages, which
// a bench run does not do yet, so a class whose blocking catches come from tests cannot pass the
// takeover gate early (LUCY-VAL-008).
func TestACheckCatchCountsAsMissed(t *testing.T) {
	file := caseLine("pr-12") + "\n" + strings.Replace(catchLine, `"blocking":true`, `"blocking":true,"check":true`, 1)
	cs, err := bench.Parse(strings.NewReader(file))
	if err != nil || len(cs) != 1 || !cs[0].Catches[0].Check {
		t.Fatalf("%+v %v", cs, err)
	}
	if _, err := bench.Parse(strings.NewReader(caseLine("pr-12") + "\n" + strings.Replace(catchLine, `"blocking":true`, `"blocking":true,"check":"yes"`, 1))); !errors.Is(err, bench.ErrRefused) {
		t.Fatalf("a check that is not a boolean: %v", err)
	}
	c := cs[0]
	c.Catches = append(c.Catches, bench.Catch{File: "b.go", Line: 5, Severity: "error", Title: "t", Blocking: true},
		bench.Catch{File: "c.go", Line: 1, Severity: "error", Title: "u", Blocking: true},
		bench.Catch{File: "d.go", Line: 1, Severity: "error", Title: "w", Blocking: true})
	// Even an explicit verdict on the check catch cannot make a review measure a check.
	adjudicate(&c, 0, 1, 2, 3)
	r := replayed(c, bench.Finding{Severity: "blocker", File: "internal/auth/login.go", Line: 42},
		bench.Finding{Severity: "blocker", File: "b.go", Line: 5}, bench.Finding{Severity: "blocker", File: "c.go", Line: 1},
		bench.Finding{Severity: "blocker", File: "d.go", Line: 1})
	rs := bench.Report([]bench.Case{c}, map[string]bench.Replayed{"acme/pr-12": r})
	k := rs[0]
	if k.Blocking != 4 || k.Caught != 3 || k.MissedN != 1 || k.Unmeasurable != 1 || k.Matching ||
		len(k.Missed) != 1 || !strings.HasSuffix(k.Missed[0], "(not measurable until check stages run in bench)") ||
		!strings.Contains(k.Why, "not measurable until check stages run in bench") {
		t.Fatalf("%+v", k)
	}
	if open, why := bench.Judge(k, bench.DefaultGate); open || !strings.Contains(why, "1 correctness blockers (not measurable") {
		t.Fatalf("the gate %v %q", open, why)
	}
	// Even an org that lowered its share to let one miss through keeps the class closed.
	if open, _ := bench.Judge(k, bench.Gate{CaughtPercent: 50, MinCaught: 1}); open {
		t.Fatal("a lowered share opened a class with a check catch")
	}
	// A catch without the field keeps the digest it had before the field existed.
	plain := bench.Case{Org: "acme", ID: "x", Class: "c", Runway: "web", Base: base, Head: head,
		Catches: []bench.Catch{{File: "a.go", Severity: "error", Title: "t", Blocking: true}}}
	b, _ := json.Marshal(plain)
	if strings.Contains(string(b), `"check"`) {
		t.Fatalf("a plain catch records a check field: %s", b)
	}
}

func TestIssueScoringOnReviewedSites(t *testing.T) {
	for _, tc := range []struct {
		name    string
		file    string
		line    int
		anchors []bench.Anchor
		finding bench.Finding
		verdict string
		want    bool
	}{
		{"C01 local harness state outside acceptance scope", ".no-mistakes.yaml", 1, nil,
			bench.Finding{File: ".no-mistakes.yaml", Line: 1}, bench.SameIssue, true},
		{"C04 check can reuse an existing parent", "internal/check/fresh.go", 152,
			[]bench.Anchor{{File: "internal/check/fresh.go", Line: 97, EndLine: 105}},
			bench.Finding{File: "internal/check/fresh.go", Line: 101}, bench.SameIssue, true},
		{"C05 lease error omits promised holder identifiers", "internal/api/methods.go", 109,
			[]bench.Anchor{{File: "internal/api/methods.go", Line: 109}, {File: "internal/server/runner.go", Line: 45}},
			bench.Finding{File: "internal/server/runner.go", Line: 45}, bench.SameIssue, true},
		{"C08 neighboring issue does not describe the reservation leak", "internal/server/runner.go", 99, nil,
			bench.Finding{File: "internal/server/runner.go", Line: 94}, bench.DifferentIssue, false},
		{"C09 verified live gate", "internal/daemon/daemon.go", 95,
			[]bench.Anchor{{File: "internal/daemon/daemon.go", Line: 337, EndLine: 355}},
			bench.Finding{File: "internal/daemon/daemon.go", Line: 355}, bench.SameIssue, true},
		{"C09 historic blank line is provenance only", "internal/daemon/daemon.go", 95,
			[]bench.Anchor{{File: "internal/daemon/daemon.go", Line: 337, EndLine: 355}},
			bench.Finding{File: "internal/daemon/daemon.go", Line: 95}, bench.SameIssue, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := bench.Case{ID: "case", Head: head, Catches: []bench.Catch{{
				File: tc.file, Line: tc.line, Key: "issue", Blocking: true, Anchors: tc.anchors,
			}}}
			c.Adjudications = []bench.Adjudication{{Head: c.Head, CatchKey: "issue", ReviewSeq: 1, Finding: 1,
				Verdict: tc.verdict, Reason: tc.name}}
			f := tc.finding
			f.Severity = "blocker" // counterfactual promotion of the historical minor
			caught, missed, extra, lower := bench.Match(c, replayed(c, f))
			if (len(caught) == 1) != tc.want || len(caught)+len(missed) != 1 || len(caught)+len(extra) != 1 || len(lower) != 0 {
				t.Fatalf("caught %v, missed %v, extra %v, lower %v", caught, missed, extra, lower)
			}
			if !tc.want && len(tc.anchors) > 0 {
				r := bench.Report([]bench.Case{c}, map[string]bench.Replayed{"/case": replayed(c, f)})[0]
				if len(r.Missed) != 1 || !strings.HasPrefix(r.Missed[0], "case internal/daemon/daemon.go:337-355 ") {
					t.Fatalf("report did not use the corrected scoring site: %+v", r)
				}
			}
		})
	}
}

func TestAssignmentUsesOnlyCurrentAdjudications(t *testing.T) {
	c := bench.Case{ID: "case", Head: head, Catches: []bench.Catch{
		{File: "a.go", Key: "judgment", Kind: bench.Judgment, Blocking: true},
		{File: "a.go", Key: "first", Blocking: true},
		{File: "a.go", Key: "second", Blocking: true},
	}}
	pair := func(key string, ord int) bench.Adjudication {
		return bench.Adjudication{Head: c.Head, CatchKey: key, ReviewSeq: 1, Finding: ord,
			Verdict: bench.SameIssue, Reason: "Same synthetic contract and failure."}
	}
	wrongHead, stale := pair("second", 3), pair("judgment", 2)
	wrongHead.Head, stale.ReviewSeq = base, 2
	c.Adjudications = []bench.Adjudication{pair("judgment", 1), pair("second", 1), pair("first", 1), stale, wrongHead}
	r := replayed(c, bench.Finding{File: "a.go", Line: 900, Severity: "blocker"},
		bench.Finding{File: "a.go", Line: 40, Severity: "blocker"}, bench.Finding{File: "a.go", Line: 900, Severity: "blocker"})
	caught, missed, extra, _ := bench.Match(c, r)
	if len(caught) != 1 || caught[0].Key != "first" || len(missed) != 2 || len(extra) != 2 {
		t.Fatalf("caught %v, missed %v, extra %v", caught, missed, extra)
	}
	// The first catch can move to finding 2, allowing the second catch to use finding 1.
	c.Adjudications = append(c.Adjudications, pair("first", 2))
	caught, missed, extra, _ = bench.Match(c, r)
	if len(caught) != 2 || len(missed) != 1 || missed[0].Key != "judgment" || len(extra) != 1 {
		t.Fatalf("caught %v, missed %v, extra %v", caught, missed, extra)
	}
	// Evidence from one case cannot be borrowed by another case with the same head.
	r.Case = "another"
	caught, _, _, _ = bench.Match(c, r)
	if len(caught) != 0 {
		t.Fatalf("wrong case caught %v", caught)
	}
}

func TestLegacyImportNeedsIssueEvidence(t *testing.T) {
	cases, err := bench.Parse(strings.NewReader(caseLine("pr-12") + "\n" + catchLine))
	if err != nil {
		t.Fatal(err)
	}
	c := cases[0]
	k := c.Catches[0]
	r := replayed(c, bench.Finding{File: k.File, Line: k.Line, Severity: "blocker"})
	report := bench.Report(cases, map[string]bench.Replayed{c.Org + "/" + c.ID: r})[0]
	if report.Blocking != 1 || report.Caught != 0 || report.MissedN != 1 || report.Extra != 1 {
		t.Fatalf("unadjudicated exact-location match: %+v", report)
	}
}
