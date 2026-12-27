package runner

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/pilotio"
)

// berth 0.16.0's check of a variable a supervised process of a mediated org is started with
// (internal/ops/classify.go and credentials.go there), without its token shapes, none of which
// lucy's own values have: the name, or a word of the value that looks random.
var (
	berthCredentialNames = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}
	berthCredentialWords = regexp.MustCompile(`(?i)(^|_)(API_?KEY|SECRET|PASSWORD|PASSWD)S?(_|$)`)
	berthUUID            = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	berthHex             = regexp.MustCompile(`^[0-9a-fA-F]{32,}$`)
	berthAddress         = regexp.MustCompile(`^([A-Za-z0-9._%+-]+@)?([a-z0-9-]+\.)+[a-z]{2,}$`)
	berthWord            = regexp.MustCompile(`^([a-z]+|[A-Z]+|[A-Z][a-z]+|[0-9]+|v[0-9]+|[A-Za-z]{1,6}[0-9]{1,3})$`)
	berthWordRun         = regexp.MustCompile(`^[A-Za-z0-9+/=_.~!@#$%^&*-]+$`)
)

func berthCredentialVar(name, value string) bool {
	if slices.Contains(berthCredentialNames, name) || berthCredentialWords.MatchString(name) {
		return true
	}
	return slices.ContainsFunc(strings.FieldsFunc(value, func(r rune) bool {
		return strings.ContainsRune(" \t\r\n,;:\"'`()[]{}<>|", r)
	}), berthHighEntropy)
}

func berthHighEntropy(s string) bool {
	if _, v, ok := strings.Cut(s, "="); ok && strings.Trim(v, "=") != "" {
		s = v
	}
	if len(s) < 20 || !berthWordRun.MatchString(s) || strings.Contains(s, "//") {
		return false
	}
	if strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "~/") ||
		(strings.HasPrefix(s, "/") && strings.Count(s, "/") > 1) {
		return false
	}
	if berthUUID.MatchString(s) || berthHex.MatchString(s) {
		return true
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("-_./", r) })
	if berthAddress.MatchString(s) || len(parts) >= 2 && !slices.ContainsFunc(parts, func(p string) bool { return !berthWord.MatchString(p) }) {
		return false
	}
	var lower, upper, digit int
	count := map[rune]int{}
	for _, r := range s {
		count[r]++
		switch {
		case r >= 'a' && r <= 'z':
			lower = 1
		case r >= 'A' && r <= 'Z':
			upper = 1
		case r >= '0' && r <= '9':
			digit = 1
		}
	}
	bits := 0.0
	for _, n := range count {
		p := float64(n) / float64(len(s))
		bits -= p * math.Log2(p)
	}
	return lower+upper+digit >= 2 && bits >= 3.5
}

// A flight whose name is long and whose goal names "$VAR/path" reads to a mediated berth as a
// credential, so none of the run's variables is one berth starts a process with: they reach the
// Pilot, exactly, over the run's I/O socket once its placement is proven, and the run is placed.
func TestAMediatedBerthPlacesARunWithALongNameAndAPathInItsGoal(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	out := filepath.Join(t.TempDir(), "run")
	fc.env = map[string]string{"LUCY_TEST_RUN_OUT": out}
	l := procLease("")
	l.Flight = "socket-path-placement-221-r2"
	l.Run, l.Base = l.Flight+"#1", strings.Repeat("0a1b2c3d", 5)
	goal := "harness-id - " + transcript(t, "done") + "\nRead the socket at $XDG_RUNTIME_DIR/lucy/lucy.sock when it is set."
	// What berth refused when these were the process's variables.
	for name, value := range map[string]string{"LUCY_RUN": l.Run, "LUCY_RUN_BASE": l.Base,
		"LUCY_RUN_GOAL": "when $XDG_RUNTIME_DIR/lucy/lucy.sock is set"} {
		if !berthCredentialVar(name, value) {
			t.Fatalf("the test's berth accepts %s=%q", name, value)
		}
	}
	p := &fakePlacer{c: pf.ex.Container, goal: goal}
	pf.ex.Container.Placer = p
	l.Deferred = true
	l, err := pf.ex.Place(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	if lines, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"LUCY_RUN=" + l.Run, "LUCY_RUN_ORG=acme", "LUCY_RUN_PROJECT=web", "LUCY_RUN_FLIGHT=" + l.Flight,
		"LUCY_RUN_GENERATION=2", "LUCY_RUN_GOAL=" + goal, "LUCY_RUN_BASE=" + l.Base}
	if have := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00"); !slices.Equal(have, want) {
		t.Errorf("the Pilot got %q, want %q", have, want)
	}
	if len(fc.started) != 2 {
		t.Fatalf("started %+v, want the probe and the Pilot", fc.started)
	}
	for _, spec := range fc.started {
		for _, name := range pilotio.RunEnvNames {
			if v, ok := spec.Env[name]; ok {
				t.Errorf("berth is given %s=%q", name, v)
			}
		}
	}
}

// What berth would no longer see, lucy refuses itself: a goal that holds a token starts nothing,
// and the error does not repeat it.
func TestAContainerRunRefusesAGoalThatHoldsAToken(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	token := "ghp_" + strings.Repeat("a1B2", 9) // made up
	_, err := pf.ex.Start(context.Background(), procLease("push with "+token))
	if err == nil || !strings.Contains(err.Error(), "LUCY_RUN_GOAL holds") || strings.Contains(err.Error(), token) {
		t.Fatalf("a goal with a token: %v", err)
	}
	if len(fc.started) != 0 {
		t.Fatalf("started %+v", fc.started)
	}
	if left := scratchLeft(t, pf.root); len(left) != 0 {
		t.Fatalf("scratch left: %v", left)
	}
}
