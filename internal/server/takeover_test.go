package server

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/shadow"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// The oracle is D17: takeover.take needs admin, which no paired device holds, while takeover.list
// follows the read scope; a takeover is refused with every failing check listed, recorded by the
// caller when taken, and listed as the versioned contract the existing supervisor reads.

// evidence records a shadow task and three bench cases of acme's ship-lucy class, each passing.
func evidence(t *testing.T, s *eventstore.Store) {
	t.Helper()
	task := shadow.Task{Org: "acme", ID: "t-1", Class: "ship-lucy", Goal: "g", Repository: "lucy", Posture: "owner",
		Actions: []shadow.Action{{Action: "dispatched"}}}
	if _, err := s.Append(ctx, shadow.Stream("acme"), eventstore.AnyVersion, "owner", shadow.Imported{Task: task, Digest: shadow.Digest(task)},
		shadow.Replayed{Task: "t-1", Digest: shadow.Digest(task), Engine: shadow.Engine, Verdict: shadow.Matching}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		c := bench.Case{Org: "acme", ID: id, Class: "ship-lucy", Runway: "lucy", Base: strings.Repeat("1", 40), Head: strings.Repeat("2", 40),
			Catches: []bench.Catch{{File: "a.go", Line: 3, Severity: "error", Title: "t", Blocking: true, Key: "issue"}},
			Adjudications: []bench.Adjudication{{Head: strings.Repeat("2", 40), CatchKey: "issue", ReviewSeq: 1, Finding: 1,
				Verdict: bench.SameIssue, Reason: "Same synthetic contract and failure."}}}
		if _, err := s.Append(ctx, bench.Stream("acme"), eventstore.AnyVersion, "owner", bench.Imported{Case: c, Digest: bench.Digest(c)},
			bench.Replayed{Case: id, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 1, Findings: []bench.Finding{{Severity: "blocker", File: "a.go", Line: 3, Title: "t"}}}); err != nil {
			t.Fatal(err)
		}
	}
}

func takeoverSources(store *eventstore.Store, checks func() []string) *takeover.Sources {
	return &takeover.Sources{Store: store, Known: func(org string) bool { return org == "acme" },
		Runway: func(org, name string) (takeover.RunwayConfig, bool) {
			return takeover.RunwayConfig{Repository: "ar4mirez/lucy", Remote: "https://github.com/ar4mirez/lucy.git", Branch: "main", Posture: "owner"},
				org == "acme" && name == "lucy"
		},
		Sandbox: func(org string) (takeover.SandboxEvidence, bool) {
			return takeover.SandboxEvidence{Binding: "acme/AdapterBinding/berth", Type: "berth"}, org == "acme"
		},
		RequiredChecks: func(context.Context, string, takeover.Runway) ([]string, error) { return checks(), nil },
	}
}

func TestTakeoverNeedsAdminWhichNoDeviceHolds(t *testing.T) {
	r := startRemote(t, nil)
	_, cred, err := remote.Register(ctx, r.store, "local/uid/1000", "phone",
		[]api.Scope{api.ScopeRead, api.ScopeDecide, api.ScopeSteer, api.ScopeAttachView, api.ScopeAttachInput})
	if err != nil {
		t.Fatal(err)
	}
	params := `{"org":"acme","class":"ship-lucy","runways":["lucy"],"reason":"go"}`
	if _, resp := r.call(t, cred, api.MethodTakeover, params); resp.Error == nil || resp.Error.Code != api.CodeForbidden ||
		!strings.Contains(resp.Error.Data.Help, "admin") {
		t.Fatalf("takeover.take from a device holding every scope it may: %+v", resp.Error)
	}
	// A device may read the record: the read scope lists it.
	_, resp := r.call(t, cred, api.MethodTakeovers, `{}`)
	var list api.TakeoverList
	if resp.Error != nil || json.Unmarshal(resp.Result, &list) != nil || list.Version != 1 || list.Takeovers == nil || len(list.Takeovers) != 0 {
		t.Fatalf("takeover.list from a device: %+v %s", resp.Error, resp.Result)
	}
	if evs, err := r.store.ReadStream(ctx, takeover.Stream("acme", "ship-lucy"), 0, 10); err != nil || len(evs) != 0 {
		t.Fatalf("a refused call recorded %+v %v", evs, err)
	}
}

func TestTakeoverOverTheAPI(t *testing.T) {
	var mu sync.Mutex
	var checks []string
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Takeovers = takeoverSources(o.Store, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return checks
		})
	})
	call := func(p api.TakeoverParams) (api.TakeoverResult, error) {
		var res api.TakeoverResult
		err := f.client.Call(ctx, api.MethodTakeover, p, &res)
		return res, err
	}
	ok := api.TakeoverParams{Org: "acme", Class: "ship-lucy", Runways: []string{"lucy"}, Reason: "the shadow and bench agree"}
	// Bad params are refused before any evidence is read.
	for name, c := range map[string]struct {
		p     func(p *api.TakeoverParams)
		field string
	}{
		"class":           {func(p *api.TakeoverParams) { p.Class = "Ship" }, "class"},
		"a Runway twice":  {func(p *api.TakeoverParams) { p.Runways = []string{"lucy", "lucy"} }, "runways"},
		"an empty Runway": {func(p *api.TakeoverParams) { p.Runways = []string{""} }, "runways"},
		"no Runway":       {func(p *api.TakeoverParams) { p.Runways = nil }, "runways"},
		"a blank reason":  {func(p *api.TakeoverParams) { p.Reason = "  " }, "reason"},
		"a credential":    {func(p *api.TakeoverParams) { p.Reason = "use ghp_" + strings.Repeat("a", 36) }, "reason"},
		"a shape":         {func(p *api.TakeoverParams) { p.Shape = "deploy" }, "shape"},
		"a posture":       {func(p *api.TakeoverParams) { p.Posture = "yolo" }, "posture"},
	} {
		p := ok
		c.p(&p)
		_, err := call(p)
		if ae := wantCode(t, err, api.CodeInvalidParams); ae.Data.Field != c.field {
			t.Errorf("%s: %+v", name, ae.Data)
		}
	}
	// With no evidence, every failing check is listed at once, and nothing is recorded.
	res, err := call(api.TakeoverParams{Org: "acme", Class: "ship-lucy", Runways: []string{"lucy", "web"}, Reason: "go", Posture: "green"})
	var got []string
	for _, r := range res.Refused {
		got = append(got, r.Check+"/"+r.Runway)
	}
	if err != nil || res.Taken || res.Takeover != nil ||
		strings.Join(got, " ") != "shadow/ bench/ posture/lucy required_checks/lucy runway/web" {
		t.Fatalf("refused %+v %v", res, err)
	}
	// A research class is refused with the reason, whatever the evidence.
	evidence(t, f.store)
	if res, err := call(api.TakeoverParams{Org: "acme", Class: "ship-lucy", Runways: []string{"lucy"}, Reason: "go", Shape: "research"}); err != nil ||
		res.Taken || len(res.Refused) != 2 || res.Refused[0].Check != "shape" || !strings.Contains(res.Refused[0].Why, "research") {
		t.Fatalf("research %+v %v", res, err)
	}
	mu.Lock()
	checks = []string{"ci"}
	mu.Unlock()
	res, err = call(ok)
	if err != nil || !res.Taken || len(res.Refused) != 0 || res.Takeover == nil || res.Takeover.State != "held" || res.Takeover.Posture != "owner" ||
		res.Takeover.Shape != "ship" || res.Takeover.TakenBy != "local/uid/"+strconv.Itoa(os.Geteuid()) || res.Takeover.Runways[0].RequiredChecks[0] != "ci" ||
		!res.Takeover.Evidence.Bench.Open || res.Takeover.Evidence.Shadow.Matching != 1 || res.Takeover.Evidence.Sandbox.Type != "berth" {
		t.Fatalf("taken %+v %v", res.Takeover, err)
	}
	var list api.TakeoverList
	if err := f.client.Call(ctx, api.MethodTakeovers, api.TakeoverListParams{Org: "acme"}, &list); err != nil || list.Version != api.TakeoverListVersion ||
		len(list.Takeovers) != 1 || list.Takeovers[0].TakenSeq != res.Takeover.TakenSeq || !list.Takeovers[0].TakenAt.Equal(res.Takeover.TakenAt) {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := f.client.Call(ctx, api.MethodTakeovers, api.TakeoverListParams{Org: "beta"}, &list); err != nil || len(list.Takeovers) != 0 {
		t.Fatalf("another org's list %+v %v", list, err)
	}
	// The call is recorded before it runs, and the takeover by the caller.
	evs, err := f.store.ReadStream(ctx, takeover.Stream("acme", "ship-lucy"), 0, 10)
	if err != nil || len(evs) != 1 || evs[0].Actor != res.Takeover.TakenBy {
		t.Fatalf("the record %+v %v", evs, err)
	}
	// With no sources, takeover.take is unavailable.
	g := start(t, os.Geteuid(), 0, nil)
	if err := g.client.Call(ctx, api.MethodTakeover, ok, &res); !api.IsCode(err, api.CodeUnavailable) {
		t.Fatalf("no sources: %v", err)
	}
}
