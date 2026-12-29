package resourcepolicy

import (
	"os"
	"path/filepath"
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
	if org != 2 || limits.Concurrency != 4 || limits.MaxTurns != 100 || limits.DailyTokens != 75 || limits.MaxSessions <= 0 {
		t.Fatalf("effective org %d, project %+v", org, limits)
	}
	_, fallback := cfg.Effective("acme", "another")
	if fallback.MaxTurns != 10 || fallback.DailyTokens != 60 {
		t.Fatalf("inherited limits %+v", fallback)
	}
	for _, risk := range []string{"security", "credentials", "isolation", "merge", "push", "migration", "billing", "auth", "production-deploy"} {
		if got := cfg.CheckLevel(limits, "docs", []string{risk}); got != Full {
			t.Fatalf("risk %q chose %q", risk, got)
		}
	}
	if cfg.CheckLevel(limits, "", nil) != Full || cfg.CheckLevel(limits, "docs", []string{"unknown"}) != Light {
		t.Fatal("unclassified or unknown-risk Flight used the wrong check level")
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
