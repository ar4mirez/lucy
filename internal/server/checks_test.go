package server

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/check"
)

// checks.record keeps only results the daemon can vouch for the shape of: a pass or a fail, for a
// stage the Runway's checks name with that exact config, its key matching its tree and config
// (LUCY-VAL-006); checks.lookup returns them with who recorded them.
func TestChecksRecordAndLookup(t *testing.T) {
	stage := check.Stage{Name: "test", Run: []string{"go", "test", "./..."}, Timeout: time.Minute, Enforcement: check.Hard}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Checks = func(org, runway string) (check.Config, bool) {
			return check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{stage}}, org == "acme" && runway == "web"
		}
	})
	ctx := context.Background()
	tree := strings.Repeat("a", 40)
	good := CheckResultOf(check.Result{Stage: "test", Enforcement: check.Hard, Tree: tree, Config: stage.ConfigHash(), Key: stage.Key(tree),
		Outcome: check.Fail, Exit: 2, Tail: "TestLogin failed"})
	bad := func(edit func(*api.CheckResult)) api.CheckResult { r := good; edit(&r); return r }
	for name, r := range map[string]api.CheckResult{
		"a timeout":             bad(func(r *api.CheckResult) { r.Outcome = check.Timeout }),
		"a key of another tree": bad(func(r *api.CheckResult) { r.Key = stage.Key(strings.Repeat("b", 40)) }),
		"another stage config": bad(func(r *api.CheckResult) {
			other := stage
			other.Run = []string{"true"}
			r.Config, r.Key = other.ConfigHash(), other.Key(tree)
		}),
		"another enforcement": bad(func(r *api.CheckResult) { r.Enforcement = check.Soft }),
		"an unknown stage":    bad(func(r *api.CheckResult) { r.Stage = "deploy" }),
	} {
		var ae *api.Error
		err := f.client.Call(ctx, api.MethodChRecord, api.ChecksRecordParams{Org: "acme", Runway: "web", Results: []api.CheckResult{r}}, &api.ChecksRecorded{})
		if !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams {
			t.Errorf("%s: %v, want invalid_params", name, err)
		}
	}
	var ae *api.Error
	if err := f.client.Call(ctx, api.MethodChRecord, api.ChecksRecordParams{Org: "acme", Runway: "api", Results: []api.CheckResult{good}}, &api.ChecksRecorded{}); !errors.As(err, &ae) {
		t.Fatalf("a Runway with no checks: %v", err)
	}
	var rec api.ChecksRecorded
	if err := f.client.Call(ctx, api.MethodChRecord, api.ChecksRecordParams{Org: "acme", Runway: "web", Results: []api.CheckResult{good}}, &rec); err != nil || rec.Recorded != 1 {
		t.Fatalf("record: %+v, %v", rec, err)
	}
	var got api.ChecksResults
	if err := f.client.Call(ctx, api.MethodChLookup, api.ChecksLookupParams{Org: "acme", Runway: "web", Keys: []string{good.Key, strings.Repeat("c", 64)}}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Results) != 1 || got.Results[0].Tail != "TestLogin failed" || got.Results[0].Actor == "" || got.Results[0].Exit != 2 {
		t.Fatalf("lookup %+v", got)
	}
	var cfg api.ChecksConfig
	if err := f.client.Call(ctx, api.MethodChConfig, api.ChecksParams{Org: "acme", Runway: "web"}, &cfg); err != nil ||
		len(cfg.Stages) != 1 || cfg.Stages[0].TimeoutSeconds != 60 || strings.Join(cfg.Stages[0].Run, " ") != "go test ./..." {
		t.Fatalf("config %+v, %v", cfg, err)
	}
}
