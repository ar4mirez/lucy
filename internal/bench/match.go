package bench

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Window is how far outside a catch's site a finding can be and still be a candidate.
const Window = 10

// MaxListed bounds the misses, and the extras, a class's report lists.
const MaxListed = 20

// Unmeasurable is why a check catch counts as missed: lucy measures one only by running the
// Runway's check stages on the case, which a bench run does not do yet (they wait for runs with an
// OS boundary of their own, issue #36).
const Unmeasurable = "(not measurable until check stages run in bench)"

// Candidate reports whether the finding is near a catch's scoring site.
func Candidate(k Catch, f Finding) bool {
	if k.Check {
		return false
	}
	if len(k.Anchors) == 0 {
		return near(Anchor{File: k.File, Line: k.Line}, f)
	}
	return slices.ContainsFunc(k.Anchors, func(a Anchor) bool { return near(a, f) })
}

func near(a Anchor, f Finding) bool {
	return f.File != "" && sameFile(a.File, f.File) &&
		(a.Line == 0 || f.Line == 0 || f.Line >= a.Line-Window && f.Line <= max(a.Line, a.EndLine)+Window)
}

// sameFile reports whether file, as lucy's reviewer named it, names a catch's file: cleaned, so a
// leading "./" does not count, and with a diff header's leading "a/" or "b/" when the rest names it.
func sameFile(catch, file string) bool {
	p := path.Clean(file)
	if p == catch {
		return true
	}
	rest, ok := strings.CutPrefix(p, "a/")
	if !ok {
		rest, ok = strings.CutPrefix(p, "b/")
	}
	return ok && rest == catch
}

// listed is how a report lists a catch or a finding: "case file:line title".
func listed(id, file string, line int, title string) string {
	if line > 0 {
		file = fmt.Sprintf("%s:%d", file, line)
	}
	return fmt.Sprintf("%s %s %s", id, file, title)
}

// LowerSeverity pairs a catch with a same-issue major or minor finding.
type LowerSeverity struct {
	Catch   Catch
	Finding Finding
}

// Match assigns adjudicated findings to a case's catches. A blocking catch needs a blocker;
// same-issue major and minor findings on the remaining catches are diagnostic only.
func Match(c Case, r Replayed) (caught, missed []Catch, extra []Finding, lower []LowerSeverity) {
	blockers, below := candidates(c, r)
	hits := assign(c.Catches, blockers, len(r.Findings))
	used := make([]bool, len(r.Findings))
	for i, k := range c.Catches {
		if k.Blocking {
			if hits[i] > 0 {
				caught = append(caught, k)
				used[hits[i]-1] = true
				below[i] = nil
			} else {
				missed = append(missed, k)
			}
		}
	}
	for i, f := range r.Findings {
		if f.Severity == "blocker" && !used[i] {
			extra = append(extra, f)
		}
	}
	for i, ord := range assign(c.Catches, below, len(r.Findings)) {
		if ord > 0 {
			lower = append(lower, LowerSeverity{Catch: c.Catches[i], Finding: r.Findings[ord-1]})
		}
	}
	return caught, missed, extra, lower
}

func candidates(c Case, r Replayed) (blockers, below [][]int) {
	blockers, below = make([][]int, len(c.Catches)), make([][]int, len(c.Catches))
	if c.ID != r.Case || r.ReviewSeq <= 0 || r.Error != "" {
		return blockers, below
	}
	byKey := make(map[string]int)
	for i, k := range c.Catches {
		if k.Key != "" {
			byKey[k.Key] = i
		}
	}
	for _, a := range c.Adjudications {
		if a.Verdict != SameIssue || a.Head != c.Head || a.ReviewSeq != r.ReviewSeq ||
			a.Finding <= 0 || a.Finding > len(r.Findings) {
			continue
		}
		i, ok := byKey[a.CatchKey]
		f := r.Findings[a.Finding-1]
		if !ok || !Candidate(c.Catches[i], f) {
			continue
		}
		switch f.Severity {
		case "blocker":
			if c.Catches[i].Blocking {
				blockers[i] = append(blockers[i], a.Finding-1)
			}
		case "major", "minor":
			below[i] = append(below[i], a.Finding-1)
		}
	}
	return blockers, below
}

// assign finds a maximum one-to-one assignment, first covering as many correctness catches as
// possible. Within a kind it visits catches in import order and findings in review order.
// The result gives each catch its finding ordinal, or zero.
func assign(catches []Catch, edges [][]int, findings int) []int {
	owners := make([]int, findings) // catch index + 1 for each finding
	seen := make([]bool, findings)
	var claim func(int) bool
	claim = func(i int) bool {
		for _, f := range edges[i] {
			if seen[f] {
				continue
			}
			seen[f] = true
			if owners[f] == 0 || claim(owners[f]-1) {
				owners[f] = i + 1
				return true
			}
		}
		return false
	}
	for _, judgment := range []bool{false, true} {
		for i, k := range catches {
			if len(edges[i]) > 0 && (k.Kind == Judgment) == judgment {
				slices.Sort(edges[i])
				clear(seen)
				claim(i)
			}
		}
	}
	assigned := make([]int, len(catches))
	for f, owner := range owners {
		if owner > 0 {
			assigned[owner-1] = f + 1
		}
	}
	return assigned
}

// ClassReport is one org's task class in the benchmark's report.
type ClassReport struct {
	Org, Class   string
	Cases        int
	Replayed     int
	Failed       int
	Pending      int
	Blocking     int // the correctness blocking catches of the replayed cases
	Caught       int
	Missed       []string // each missed catch, "case file:line title", at most MaxListed
	MissedN      int      // how many were missed
	Unmeasurable int      // of the missed, how many are check catches: not measurable until check stages run in bench
	Extras       []string // each of lucy's blockers that caught no catch, as Missed, at most MaxListed
	Extra        int      // how many of lucy's blockers caught no catch
	SameFamily   int      // replays by a reviewer of the implementer's family
	Matching     bool     // some correctness blocker to measure, every one caught, every case replayed
	Why          string   // when not matching: why, in lucy's words

	JudgmentCaught        int
	JudgmentMissed        int
	JudgmentCatches       []string // listed caught judgments, at most MaxListed
	JudgmentMisses        []string // listed missed judgments, at most MaxListed
	LowerSeverity         int
	LowerSeverityFindings []string // same-issue major or minor findings, at most MaxListed
}

// Report matches every case with its replay and reports per org and class, sorted.
func Report(cases []Case, replays map[string]Replayed) []ClassReport {
	by := map[string]*ClassReport{}
	var keys []string
	for _, c := range cases {
		key := c.Org + "/" + c.Class
		cr, ok := by[key]
		if !ok {
			cr = &ClassReport{Org: c.Org, Class: c.Class}
			by[key] = cr
			keys = append(keys, key)
		}
		cr.Cases++
		r, ok := replays[c.Org+"/"+c.ID]
		switch {
		case !Current(c, r, ok):
			cr.Pending++
			continue
		case r.Error != "":
			cr.Failed++
			continue
		}
		cr.Replayed++
		if r.SameFamily {
			cr.SameFamily++
		}
		caught, missed, extra, lower := Match(c, r)
		cr.LowerSeverity += len(lower)
		for _, pair := range lower {
			if len(cr.LowerSeverityFindings) == MaxListed {
				break
			}
			k, f := pair.Catch, pair.Finding
			entry := listed(fmt.Sprintf("%s %s %s", c.ID, k.Key, f.Severity), f.File, f.Line, f.Title)
			cr.LowerSeverityFindings = append(cr.LowerSeverityFindings, entry)
		}
		cr.Extra += len(extra)
		for _, k := range caught {
			if k.Kind == Judgment {
				cr.JudgmentCaught++
				cr.JudgmentCatches = listCatch(cr.JudgmentCatches, c.ID, k)
				continue
			}
			cr.Blocking++
			cr.Caught++
		}
		for _, k := range missed {
			if k.Kind == Judgment {
				cr.JudgmentMissed++
				cr.JudgmentMisses = listCatch(cr.JudgmentMisses, c.ID, k)
				continue
			}
			cr.Blocking++
			cr.MissedN++
			if k.Check {
				cr.Unmeasurable++
			}
			cr.Missed = listCatch(cr.Missed, c.ID, k)
		}
		for _, f := range extra {
			if len(cr.Extras) < MaxListed {
				cr.Extras = append(cr.Extras, listed(c.ID, f.File, f.Line, f.Title))
			}
		}
	}
	slices.Sort(keys)
	out := make([]ClassReport, 0, len(keys))
	for _, key := range keys {
		cr := by[key]
		var why []string
		if cr.MissedN > 0 {
			why = append(why, fmt.Sprintf("%d correctness blockers missed", cr.MissedN))
		}
		if cr.Unmeasurable > 0 {
			why = append(why, fmt.Sprintf("%d of them %s", cr.Unmeasurable, Unmeasurable))
		}
		if cr.Failed > 0 {
			why = append(why, fmt.Sprintf("%d cases failed to replay and are not comparable", cr.Failed))
		}
		if cr.Pending > 0 {
			why = append(why, fmt.Sprintf("%d cases not replayed yet", cr.Pending))
		}
		if cr.Blocking == 0 {
			why = append(why, "no correctness blockers to measure")
		}
		cr.Matching, cr.Why = len(why) == 0, strings.Join(why, "; ")
		out = append(out, *cr)
	}
	return out
}

func listCatch(list []string, id string, k Catch) []string {
	if len(list) >= MaxListed {
		return list
	}
	file, line := k.File, k.Line
	if len(k.Anchors) != 0 {
		primary := k.Anchors[0]
		file, line = primary.File, primary.Line
		if primary.EndLine > line {
			file, line = fmt.Sprintf("%s:%d-%d", file, line, primary.EndLine), 0
		}
	}
	entry := listed(id, file, line, k.Title)
	if k.Check {
		entry += " " + Unmeasurable
	}
	return append(list, entry)
}
