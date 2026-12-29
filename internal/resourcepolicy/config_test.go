package resourcepolicy

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/spec"
)

func TestResourcePolicyOverridesAndRisk(t *testing.T) {
	dir := t.TempDir()
	policy := `apiVersion: lucy/v1alpha1
kind: ResourcePolicy
metadata: { name: policy, namespace: machine }
spec:
  machine: { concurrency: 4, maxTurns: 100 }
  defaults: { concurrency: 3, maxTurns: 20, dailyTokens: 50, checksByClass: { docs: light } }
  orgs:
    acme:
      limits: { concurrency: 2, maxTurns: 10, dailyTokens: 60 }
      projects:
        web: { concurrency: 5, maxTurns: 200, dailyTokens: 75 }
`
	if err := os.WriteFile(filepath.Join(dir, spec.ResourcePolicyFile), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(res)
	if err != nil || cfg == nil {
		t.Fatalf("load policy: %v", err)
	}
	org, limits := cfg.Effective("acme", "web")
	if org != 2 || limits.Concurrency != 4 || limits.MaxTurns != 100 || limits.DailyTokens != 75 || limits.MaxHandoffs != 8 {
		t.Fatalf("effective org %d, project %+v", org, limits)
	}
	_, fallback := cfg.Effective("acme", "another")
	if fallback.MaxTurns != 10 || fallback.DailyTokens != 60 {
		t.Fatalf("inherited limits %+v", fallback)
	}
	for _, risk := range []string{"security", "credential", "credentials", "isolation", "merge", "merge-path", "push", "push-path",
		"migration", "migrations", "billing", "auth", "production-deploy", "production-deploys"} {
		if got := cfg.CheckLevel(limits, "docs", []string{risk}); got != Full {
			t.Fatalf("risk %q chose %q", risk, got)
		}
	}
	if cfg.CheckLevel(limits, "", nil) != Full || cfg.CheckLevel(limits, "docs", []string{"unknown"}) != Light {
		t.Fatal("unclassified or unknown-risk Flight used the wrong check level")
	}
	if cfg.CheckLevel(limits, "chores", nil) != Full {
		t.Fatal("a class with no entry did not use full checks")
	}
	for _, class := range []string{"", "docs"} {
		if got := cfg.CheckLevel(Settings{Concurrency: 1}, class, []string{"unknown"}); got != "" {
			t.Fatalf("a policy without checksByClass chose %q for class %q", got, class)
		}
	}
	if cfg.CheckLevel(Settings{}, "", []string{"auth"}) != Full {
		t.Fatal("a risk did not choose full checks without checksByClass")
	}
}

func TestRiskLabelsHaveTwoForms(t *testing.T) {
	for _, tc := range []struct {
		labels map[string]string
		level  string
		warned string
	}{
		{map[string]string{"risk": "security"}, Full, ""},
		{map[string]string{"risk/billing": "yes"}, Full, ""},
		{map[string]string{"risk": "securty"}, Light, "securty"},
		{map[string]string{"risk/migratoin": "yes"}, Light, "migratoin"},
		{map[string]string{"risk": "security, billing"}, Light, "security, billing"},
		{map[string]string{"risk/securty": "", "risk": "auth"}, Full, "securty"},
		{map[string]string{"risk.security": "yes", "security": "yes", "auth": "", "team": "web"}, Light, ""},
	} {
		_, risks := FlightLabels(tc.labels)
		if got := (&Config{}).CheckLevel(Settings{ChecksByClass: map[string]string{"docs": Light}}, "docs", risks); got != tc.level {
			t.Errorf("%v chose %q, want %q", tc.labels, got, tc.level)
		}
		warnings := RiskWarnings(tc.labels)
		if (tc.warned == "") != (len(warnings) == 0) || tc.warned != "" && !strings.Contains(warnings[0], strconv.Quote(tc.warned)) {
			t.Errorf("%v warned %q", tc.labels, warnings)
		}
	}
}

func TestInvalidPolicyDoesNotDisableLimits(t *testing.T) {
	dir := t.TempDir()
	for _, contents := range []string{
		"apiVersion: [`",
		"apiVersion: lucy/v1alpha1\nkind: ResourcePolicy\nmetadata: { name: policy, namespace: machine }\nspec: { machine: { concurrency: 0 } }",
		"apiVersion: lucy/v1alpha1\nkind: ResourcePolicy\nmetadata: { name: policy, namespace: machine }\nspec: { defaults: { maxTurms: 3 } }",
	} {
		if err := os.WriteFile(filepath.Join(dir, spec.ResourcePolicyFile), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := spec.LoadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err := Load(res); cfg != nil || err == nil || res.Invalid() == 0 {
			t.Fatalf("invalid policy was accepted: %+v, %v", cfg, err)
		}
	}
}

func TestResourcePolicyPacingSteps(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	limits := Settings{DailyTokens: 100, WeeklyTokens: 1000}
	for _, tc := range []struct {
		used            int64
		deferWork, pace bool
		hard            string
	}{
		{25, false, false, ""},
		{55, true, false, ""},
		{75, true, true, ""},
		{100, false, false, "daily_budget"},
	} {
		u := Project(now, tc.used, tc.used, limits)
		deferWork, pace := u.Pacing(now, 50)
		if deferWork != tc.deferWork || pace != tc.pace || u.StopReason() != tc.hard {
			t.Fatalf("usage %d: defer %t pace %t stop %q", tc.used, deferWork, pace, u.StopReason())
		}
	}
}
