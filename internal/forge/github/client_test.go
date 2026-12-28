package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/forge/github"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

func TestConditionalReadsAndRulesCache(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	f.fake.edit(func(f *fakeGitHub) {
		f.open, f.dirty, f.mergeableUnknown = true, true, true
		f.body = "Echo: " + secret
	})
	ctx := t.Context()
	for range 2 {
		pr, err := f.client.PullRequest(ctx, runway, 1)
		if err != nil || pr.Conflict || pr.Checks != policy.ChecksGreen || pr.BaseSHA != baseSHA || pr.MergeSHA != "" {
			t.Fatalf("pull request = %+v, %v", pr, err)
		}
		body, msgs, err := f.client.Texts(ctx, runway, 1)
		if err != nil || body != "Echo: "+gateway.Redacted || !slices.Equal(msgs, []string{"Add example file", "Revise example file"}) {
			t.Fatalf("the conditional read or gateway scrub failed, commit count %d, error %v", len(msgs), err)
		}
	}
	if f.fake.count("304 "+pullPath) != 3 || f.fake.count("304 "+pullPath+"/commits") != 2 {
		t.Fatal("the client did not revalidate the pull request and both commit pages")
	}
	if f.fake.count("GET "+repoPath+"/rules/branches/main") != 1 {
		t.Fatal("repeated reads did not reuse the rules for main")
	}
	f.fake.edit(func(f *fakeGitHub) { f.base = "release/1.x" })
	if pr, err := f.client.PullRequest(ctx, runway, 1); err != nil || pr.BaseRef != "release/1.x" {
		t.Fatalf("reading a different base: %+v, %v", pr, err)
	}
	if f.fake.count("GET "+repoPath+"/rules/branches/release/1.x") != 1 {
		t.Fatal("rules from main were reused for a different base")
	}
	events, err := f.store.ReadStream(ctx, gateway.Stream(org), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(string(e.Payload), secret) || strings.Contains(string(e.Payload), "Echo:") {
			t.Fatalf("event %s contains response data", e.Type)
		}
	}
}

func TestOpenPullRequestRacingCreation(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	f.fake.edit(func(f *fakeGitHub) { f.openRace = true })
	decision := recordDecision(t, f.store, policy.KindPush, branch, initialHead)
	n, err := f.client.OpenPullRequest(t.Context(), runway, branch, initialHead, "main", "A change", "", decision)
	if err != nil || n != 1 || f.fake.count("GET "+repoPath+"/pulls") != 2 || f.fake.count("POST "+repoPath+"/pulls") != 1 {
		t.Fatalf("a racing creation returned pull request %d, %v", n, err)
	}
}

func TestTextsRefusesPartialResults(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		calls int
	}{
		{"above the GitHub cap", 251, 0},
		{"below the advertised count", 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startGatewayFixture(t, nil, org)
			f.fake.edit(func(f *fakeGitHub) {
				var p map[string]any
				f.decodeFixture("pull", &p)
				p["commits"] = tc.count
				f.fault["GET "+pullPath] = []fakeReply{{status: 200, body: f.encode(p)}}
			})
			body, commits, err := f.client.Texts(t.Context(), runway, 1)
			if err == nil || body != "" || commits != nil {
				t.Fatal("expected an error and no partial texts")
			}
			if n := f.fake.count("GET " + pullPath + "/commits"); n != tc.calls {
				t.Fatalf("read %d commit pages, want %d", n, tc.calls)
			}
		})
	}
}

func TestChecksAndWorkflowChanges(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	f.fake.edit(func(f *fakeGitHub) { f.open = true })
	checkPath := "GET " + repoPath + "/commits/" + initialHead + "/check-runs"
	statusPath := "GET " + repoPath + "/commits/" + initialHead + "/status"
	for _, tc := range []struct {
		conclusion string
		runStatus  string
		combined   string
		want       policy.CheckState
	}{
		{"success", "completed", "", policy.ChecksGreen},
		{"neutral", "completed", "", policy.ChecksGreen},
		{"skipped", "completed", "", policy.ChecksGreen},
		{"failure", "completed", "", policy.ChecksRed},
		{"timed_out", "completed", "", policy.ChecksRed},
		{"cancelled", "completed", "", policy.ChecksRed},
		{"action_required", "completed", "", policy.ChecksRed},
		{"startup_failure", "completed", "", policy.ChecksRed},
		{"stale", "completed", "", policy.ChecksRed},
		{"", "queued", "", policy.ChecksPending},
		{"", "in_progress", "", policy.ChecksPending},
		{"success", "completed", "failure", policy.ChecksRed},
		{"success", "completed", "error", policy.ChecksRed},
		{"success", "completed", "pending", policy.ChecksPending},
		{"success", "completed", "success", policy.ChecksGreen},
	} {
		t.Run(tc.runStatus+"_"+tc.conclusion+"_"+tc.combined, func(t *testing.T) {
			f.fake.edit(func(f *fakeGitHub) {
				f.fault[checkPath] = []fakeReply{{status: 200, body: []byte(fmt.Sprintf(
					`{"total_count":1,"check_runs":[{"name":"ci","status":%q,"conclusion":%q,"app":{"id":7}}]}`,
					tc.runStatus, tc.conclusion))}}
				if tc.combined != "" {
					f.fault[statusPath] = []fakeReply{{status: 200, body: []byte(fmt.Sprintf(`{"state":%q,"total_count":1}`, tc.combined))}}
				}
			})
			pr, err := f.client.PullRequest(t.Context(), runway, 1)
			if err != nil || pr.Checks != tc.want || pr.RequiredUnreported {
				t.Fatalf("checks = %q, required unreported = %t, error = %v", pr.Checks, pr.RequiredUnreported, err)
			}
		})
	}
	f.fake.edit(func(f *fakeGitHub) {
		f.fault[checkPath] = []fakeReply{
			{status: 200, header: nextLink(2), body: []byte(`{"total_count":2,"check_runs":[{"name":"ci","status":"completed","conclusion":"success","app":{"id":8}}]}`)},
			{status: 200, body: []byte(`{"total_count":2,"check_runs":[{"name":"ci","status":"queued","app":{"id":7}}]}`)},
		}
		var diff map[string]any
		f.decodeFixture("compare", &diff)
		diff["files"] = []map[string]string{{"filename": "moved.yml", "previous_filename": ".github/workflows/check.yml"}}
		f.fault["GET "+repoPath+"/compare/main..."+initialHead] = []fakeReply{{status: 200, body: f.encode(diff)}}
	})
	pr, err := f.client.PullRequest(t.Context(), runway, 1)
	if err != nil || pr.Checks != policy.ChecksPending || pr.RequiredUnreported || !pr.WorkflowChanged {
		t.Fatalf("the second check page or workflow rename was lost: %+v, %v", pr, err)
	}
}

func TestClosedIssuesPagesAndAttribution(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	f.fake.edit(func(f *fakeGitHub) { f.graphPages = true })
	issues, err := f.client.ClosedIssues(t.Context(), runway, 1)
	if err != nil || !slices.Equal(issues, []int{7, 10, 11}) || f.fake.count("POST /graphql") != 2 {
		t.Fatalf("closed issues = %v, %v", issues, err)
	}
	f.fake.edit(func(f *fakeGitHub) {
		f.fault["POST /graphql"] = []fakeReply{{status: 200, body: []byte(`{"data":null,"errors":[{"message":"private upstream message"}]}`)}}
	})
	if issues, err := f.client.ClosedIssues(t.Context(), runway, 1); err == nil || issues != nil || strings.Contains(err.Error(), "private upstream message") {
		t.Fatal("GraphQL errors must return no partial results and must omit the upstream message")
	}
}

func TestReadRetryBudgetAndDelay(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	get := "GET " + pullPath
	f.fake.edit(func(f *fakeGitHub) {
		f.open = true
		f.fault[get] = []fakeReply{
			{status: 503},
			{status: 429, header: http.Header{"Retry-After": {"0"}}},
		}
	})
	ctx := t.Context()
	if _, _, err := f.client.Texts(ctx, runway, 1); err != nil || f.fake.count(get) != 3 {
		t.Fatalf("read did not recover on its third attempt: %v", err)
	}
	f.fake.edit(func(f *fakeGitHub) {
		f.fault[get] = []fakeReply{{status: 502}, {status: 503}, {status: 500}, {status: 502}}
	})
	if _, _, err := f.client.Texts(ctx, runway, 1); err == nil || f.fake.count(get) != 6 {
		t.Fatalf("read exceeded its retry budget or swallowed the failure: %v", err)
	}
	f.fake.edit(func(f *fakeGitHub) {
		f.fault[get] = []fakeReply{{status: 403, header: http.Header{"Retry-After": {"1"}},
			body: []byte(`{"message":"You have exceeded a secondary rate limit."}`)}}
	})
	start := time.Now()
	if _, _, err := f.client.Texts(ctx, runway, 1); err != nil || f.fake.count(get) != 8 || time.Since(start) < time.Second {
		t.Fatalf("secondary limit did not observe Retry-After: %v", err)
	}
}

func TestPrimaryRateLimitIsPerOrg(t *testing.T) {
	const second = "fixture-secondary"
	f := startGatewayFixture(t, nil, org, second)
	reset := time.Now().Truncate(time.Second).Add(2 * time.Second)
	f.fake.edit(func(f *fakeGitHub) {
		f.open = true
		f.fault["GET "+pullPath] = []fakeReply{{
			status: 200, body: fixture("pull"),
			header: http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}},
		}}
	})
	ctx := t.Context()
	_, err := f.client.PullRequest(ctx, runway, 1)
	var limited *github.RateLimitError
	if !errors.As(err, &limited) || !limited.RetryAt.Equal(reset) {
		t.Fatalf("expected the primary rate limit to open the circuit: %v", err)
	}
	decision := recordDecision(t, f.store, policy.KindReopen, "#7", "")
	if err := f.client.ReopenIssue(ctx, runway, 7, decision); !errors.As(err, &limited) ||
		f.fake.count("GET "+repoPath+"/issues/7") != 0 {
		t.Fatalf("a call while the org's circuit was open reached the gateway: %v", err)
	}
	if _, err := f.client.PullRequest(ctx, second+"/"+project, 1); err != nil {
		t.Fatalf("the circuit stopped a different org: %v", err)
	}
	timer := time.NewTimer(time.Until(reset))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := f.client.PullRequest(ctx, runway, 1); err != nil {
		t.Fatalf("read after the reset: %v", err)
	}
}

func TestUpdateBranchErrorsAndPollingCancellation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response []byte
		want     error
	}{
		{"live head mismatch", fixture("update-branch-head-moved"), tower.ErrHeadMoved},
		{"structured head mismatch", []byte(`{"message":"Validation Failed","errors":[{"message":"Head SHA does not match the expected head SHA"}]}`), tower.ErrHeadMoved},
		{"conflict", []byte(`{"message":"There are merge conflicts"}`), tower.ErrConflict},
		{"unrelated validation", []byte(`{"message":"Private upstream validation detail"}`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startGatewayFixture(t, nil, org)
			f.fake.edit(func(f *fakeGitHub) {
				f.open = true
				f.fault["PUT "+pullPath+"/update-branch"] = []fakeReply{{status: http.StatusUnprocessableEntity, body: tc.response}}
			})
			decision := recordDecision(t, f.store, policy.KindUpdateBranch, "pr/1", initialHead)
			_, err := f.client.UpdateBranch(t.Context(), runway, 1, initialHead, decision)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || (tc.want == nil && err.Error() != "github forge: HTTP 422") {
				t.Fatalf("error = %v, want %v or a plain HTTP 422", err, tc.want)
			}
			if f.fake.count("PUT "+pullPath+"/update-branch") != 1 {
				t.Fatal("the write was retried")
			}
		})
	}
	t.Run("polling respects cancellation", func(t *testing.T) {
		f := startGatewayFixture(t, nil, org)
		f.fake.edit(func(f *fakeGitHub) {
			f.open = true
			f.fault["PUT "+pullPath+"/update-branch"] = []fakeReply{{status: 202}}
		})
		decision := recordDecision(t, f.store, policy.KindUpdateBranch, "pr/1", initialHead)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { // cancel once the client polls: its second read of the pull request, after the update
			for ctx.Err() == nil && f.fake.count("GET "+pullPath) < 2 {
				time.Sleep(time.Millisecond)
			}
			cancel()
		}()
		if head, err := f.client.UpdateBranch(ctx, runway, 1, initialHead, decision); head != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("poll returned head %q, error %v", head, err)
		}
		if f.fake.count("PUT "+pullPath+"/update-branch") != 1 {
			t.Fatal("the asynchronous update did not reach the upstream once")
		}
	})
}

func TestRemoteValidation(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	for _, remote := range []string{
		"git@github.com:fixture/repository.git",
		"https://example.com/fixture/repository.git",
		"https://github.com/fixture/repository",
		"https://github.com/fixture/repository.git?x=y",
		"https://github.com/fixture/../repository.git",
		"https://github.com/fixture/...git",
		"https://github.com:443/fixture/repository.git",
	} {
		f.source.Remote = func(string) string { return remote }
		if _, err := f.client.PullRequest(t.Context(), runway, 1); err == nil {
			t.Errorf("remote %q was accepted", remote)
		}
	}
	events, err := f.store.ReadStream(t.Context(), gateway.Stream(org), 0, 20)
	if err != nil || len(events) != 0 {
		t.Fatalf("invalid remotes reached the gateway: %v, %d events", err, len(events))
	}
}

func TestGraphQLRateLimitWithHTTP200(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	f.fake.edit(func(f *fakeGitHub) {
		f.fault["POST /graphql"] = []fakeReply{{
			status: 200, header: http.Header{"Retry-After": {"0"}},
			body: []byte(`{"errors":[{"type":"RATE_LIMITED","message":"A secondary rate limit was reached."}]}`),
		}}
	})
	if _, err := f.client.ClosedIssues(t.Context(), runway, 1); err != nil || f.fake.count("POST /graphql") != 2 {
		t.Fatalf("GraphQL did not retry after the secondary limit: %v", err)
	}
}

func TestForgeWriteDoesNotRetryOnServerError(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	f.fake.edit(func(f *fakeGitHub) {
		f.fault["POST "+repoPath+"/pulls"] = []fakeReply{{status: 503}}
	})
	decision := recordDecision(t, f.store, policy.KindPush, branch, initialHead)
	n, err := f.client.OpenPullRequest(t.Context(), runway, branch, initialHead, "main", "A change", "", decision)
	if n != 0 || err == nil || err.Error() != "github forge: HTTP 503" ||
		f.fake.count("GET "+repoPath+"/pulls") != 1 || f.fake.count("POST "+repoPath+"/pulls") != 1 {
		t.Fatalf("expected one read and one failed creation, got pull request %d, %v", n, err)
	}
}

// A takeover reads the checks the forge requires on a Runway's branch, from the remote it resolved,
// through the org's gateway; it refuses a remote or branch it would not put in a path, and an org
// with no route, before anything reaches the gateway.
func TestRequiredChecks(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	remote := "https://github.com/" + ownerRepo + ".git"
	if checks, err := f.client.RequiredChecks(t.Context(), org, remote, "main"); err != nil || !slices.Equal(checks, []string{"ci"}) {
		t.Fatalf("required checks = %v, %v", checks, err)
	}
	if f.fake.count("GET "+repoPath+"/rules/branches/main") != 1 {
		t.Fatal("the rules were not read through the gateway")
	}
	for _, c := range []struct{ org, remote, branch string }{
		{org, "git@github.com:fixture/repository.git", "main"},
		{org, "https://github.com/fixture/repository", "main"},
		{org, remote, ""},
		{org, remote, "../main"},
		{org, remote, "a:b"},
		{"other", remote, "main"},
	} {
		if checks, err := f.client.RequiredChecks(t.Context(), c.org, c.remote, c.branch); err == nil || !github.Refusal(err) {
			t.Errorf("%+v: %v, %v", c, checks, err)
		}
	}
	if n := f.fake.count("GET " + repoPath + "/rules/branches/main"); n != 1 {
		t.Fatalf("a refused read reached the gateway: %d reads", n)
	}
}

// Issue reads an issue's title, body and state through the gateway, and refuses a number that
// names a pull request or a reply for another issue.
func TestIssueReadsItsText(t *testing.T) {
	f := startGatewayFixture(t, nil, org)
	ctx := t.Context()
	iss, err := f.client.Issue(ctx, runway, 7)
	if err != nil || iss.Number != 7 || iss.Title != "Fix login" || iss.Body != "It fails.\n\n## Acceptance\n\nIt works." || !iss.Open {
		t.Fatalf("issue = %+v, %v", iss, err)
	}
	f.fake.edit(func(f *fakeGitHub) { f.closed = true })
	if iss, err := f.client.Issue(ctx, runway, 7); err != nil || iss.Open {
		t.Fatalf("a closed issue = %+v, %v", iss, err)
	}
	for name, reply := range map[string]string{
		"a pull request":   `{"number":7,"state":"open","title":"t","pull_request":{}}`,
		"another issue":    `{"number":8,"state":"open","title":"t"}`,
		"no title":         `{"number":7,"state":"open"}`,
		"an unknown state": `{"number":7,"state":"locked","title":"t"}`,
	} {
		f.fake.edit(func(f *fakeGitHub) {
			f.fault["GET "+repoPath+"/issues/7"] = []fakeReply{{status: 200, body: []byte(reply)}}
		})
		if _, err := f.client.Issue(ctx, runway, 7); err == nil {
			t.Errorf("%s was read as an issue", name)
		}
	}
	if _, err := f.client.Issue(ctx, runway, 0); err == nil {
		t.Fatal("issue 0 was read")
	}
}
