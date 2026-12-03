package gateway

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/policy"
)

// DecisionHeader names the policy decision for a forge write. HeadSHAHeader carries the
// daemon's observed head for pull request creation, which names a branch in the forge body.
// Both headers are consumed by the gateway.
const (
	DecisionHeader = "X-Lucy-Decision"
	HeadSHAHeader  = "X-Lucy-Head-Sha"
)

// ForgeUse is request metadata the gateway has checked for a daemon-only route.
// It is used for the decision check and never written to the log.
type ForgeUse struct {
	Path       string
	Decision   int64
	HeadSHA    string
	Branch     string
	repository string // installation scope, derived from the request checked by the gateway
}

const (
	maxForgePath = 512
	maxBranch    = 255
	forgeRepo    = `^/repos/([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)`
)

var (
	forgePulls       = regexp.MustCompile(forgeRepo + `/pulls$`)
	forgePullAction  = regexp.MustCompile(forgeRepo + `/pulls/([1-9][0-9]*)/(merge|update-branch)$`)
	forgeIssue       = regexp.MustCompile(forgeRepo + `/issues/([1-9][0-9]*)$`)
	pullUpdateBranch = regexp.MustCompile(`(?i)/pulls/[0-9]+/update-branch/?$`)
	forgeSHA         = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	graphWrite       = regexp.MustCompile(`\b(mutation|subscription)\b`)
)

// ForgeIdentityQuery checks the installation token's authenticated viewer.
const ForgeIdentityQuery = `query ForgeIdentity { viewer { login } }`

// ForgeClosedIssuesQuery lists the closing issue references of one pull request.
const ForgeClosedIssuesQuery = `query ClosedIssues($owner: String!, $repo: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      id
      mergeCommit { oid }
      closingIssuesReferences(first: 50, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          number
          repository { nameWithOwner }
          timelineItems(last: 1, itemTypes: [CLOSED_EVENT]) {
            nodes {
              ... on ClosedEvent {
                closer {
                  ... on PullRequest { id }
                  ... on Commit { oid }
                }
              }
            }
          }
        }
      }
    }
  }
}`

type forgeOperation struct {
	kind       policy.Kind // empty for a read
	repository string
	resource   string
}

func readMethod(method string) bool { return method == http.MethodGet || method == http.MethodHead }

func forgeClass(method, p string) (forgeOperation, bool) {
	switch method {
	case http.MethodGet, http.MethodHead:
		return forgeOperation{}, true
	case http.MethodPost:
		if p == "/graphql" {
			return forgeOperation{}, true
		}
		if m := forgePulls.FindStringSubmatch(p); m != nil {
			return forgeOperation{kind: policy.KindPush, repository: m[1]}, true
		}
	case http.MethodPut:
		if m := forgePullAction.FindStringSubmatch(p); m != nil {
			kind := policy.KindMerge
			if m[3] == "update-branch" {
				kind = policy.KindUpdateBranch
			}
			return forgeOperation{kind: kind, repository: m[1], resource: "pr/" + m[2]}, true
		}
	case http.MethodPatch:
		if m := forgeIssue.FindStringSubmatch(p); m != nil {
			return forgeOperation{kind: policy.KindReopen, repository: m[1], resource: "#" + m[2]}, true
		}
	}
	return forgeOperation{}, false
}

// forgeUse inspects the request that will go upstream. It buffers only bounded JSON bodies and
// restores the checked bytes before forwarding.
func forgeUse(r *http.Request, upstreamPath string, rt route) (*ForgeUse, string) {
	op, ok := forgeClass(r.Method, upstreamPath)
	if !ok || len(upstreamPath) > maxForgePath {
		return nil, "the method and path are not a supported forge operation"
	}
	u := &ForgeUse{Path: upstreamPath}
	if rt.GitHubApp != nil && upstreamPath != "/graphql" {
		u.repository = appRESTRepository(upstreamPath)
		if u.repository == "" {
			return nil, "the GitHub App request needs a repository path"
		}
	}
	if readMethod(r.Method) {
		if (r.Body != nil && r.Body != http.NoBody) || (strings.EqualFold(upstreamPath, "/graphql") && r.URL.RawQuery != "") {
			return nil, "forge reads carry no body and GraphQL queries use POST"
		}
		if rt.GitHubApp != nil && u.repository == "" {
			return nil, "the GitHub App GraphQL request needs a POST"
		}
		return u, ""
	}
	if op.kind != "" {
		values := r.Header.Values(DecisionHeader)
		if len(values) == 1 {
			u.Decision, _ = strconv.ParseInt(values[0], 10, 64)
			if strconv.FormatInt(u.Decision, 10) != values[0] {
				u.Decision = 0
			}
		}
		if u.Decision <= 0 {
			return nil, "the forge write needs one policy decision"
		}
	}
	if r.URL.RawQuery != "" || r.Body == nil || encoded(r.Header) {
		return nil, "the forge request needs a JSON body and no URL query"
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxInspectedBody+1))
	_ = r.Body.Close()
	if err != nil || len(body) > maxInspectedBody || !forgeBody(r, u, op.kind, body, rt) {
		return nil, "the forge request has an invalid or unsupported body"
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	r.Header.Set("Content-Type", "application/json")
	r.Header.Del("Content-Encoding")
	return u, ""
}

func forgeBody(r *http.Request, u *ForgeUse, kind policy.Kind, body []byte, rt route) bool {
	opts := json.RejectUnknownMembers(true)
	switch kind {
	case "":
		var p struct {
			Query         string         `json:"query"`
			OperationName string         `json:"operationName"`
			Variables     jsontext.Value `json:"variables"`
		}
		if json.Unmarshal(body, &p, opts) != nil || strings.TrimSpace(p.Query) == "" || graphWrite.MatchString(p.Query) {
			return false
		}
		if rt.GitHubApp == nil {
			return true
		}
		u.repository = appGraphRepository(rt, p.Query, p.OperationName, p.Variables)
		return u.repository != ""
	case policy.KindPush:
		var p struct {
			Head                string `json:"head"`
			Base                string `json:"base"`
			Title               string `json:"title"`
			Body                string `json:"body"`
			Draft               bool   `json:"draft"`
			MaintainerCanModify bool   `json:"maintainer_can_modify"`
		}
		head := r.Header.Values(HeadSHAHeader)
		if json.Unmarshal(body, &p, opts) != nil || p.Head == "" || len(p.Head) > maxBranch ||
			strings.Contains(p.Head, ":") || len(head) != 1 || !forgeSHA.MatchString(head[0]) {
			return false
		}
		u.Branch, u.HeadSHA = p.Head, head[0]
	case policy.KindMerge:
		var p struct {
			SHA         string `json:"sha"`
			MergeMethod string `json:"merge_method"`
		}
		if json.Unmarshal(body, &p, opts) != nil || !forgeSHA.MatchString(p.SHA) ||
			(p.MergeMethod != "" && p.MergeMethod != "merge" && p.MergeMethod != "squash") {
			return false
		}
		u.HeadSHA = p.SHA
	case policy.KindUpdateBranch:
		var p struct {
			Head string `json:"expected_head_sha"`
		}
		if json.Unmarshal(body, &p, opts) != nil || !forgeSHA.MatchString(p.Head) {
			return false
		}
		u.HeadSHA = p.Head
	case policy.KindReopen:
		var p struct {
			State string `json:"state"`
		}
		return json.Unmarshal(body, &p, opts) == nil && p.State == "open"
	}
	return true
}

// appGraphRepository admits the two forge queries with a repository scope that matches their
// actual GraphQL target. The viewer query uses the binding's configured probe repository.
func appGraphRepository(rt route, query, operation string, variables jsontext.Value) string {
	switch query {
	case ForgeIdentityQuery:
		if operation == "" || operation == "ForgeIdentity" {
			return rt.GitHubApp.IdentityRepository
		}
	case ForgeClosedIssuesQuery:
		var repo struct {
			Owner  string `json:"owner"`
			Name   string `json:"repo"`
			Number int    `json:"number"`
			After  string `json:"after"`
		}
		if (operation != "" && operation != "ClosedIssues") ||
			json.Unmarshal(variables, &repo, json.RejectUnknownMembers(true)) != nil {
			return ""
		}
		full := repo.Owner + "/" + repo.Name
		if gitpush.Repository(full) && repo.Number > 0 && rt.allowed(http.MethodGet, "/repos/"+full) {
			return full
		}
	}
	return ""
}

// forgeDecision verifies a forge request using the daemon's route and policy records.
func (s *StoreRecorder) forgeDecision(ctx context.Context, org string, rt route, u Use) (string, error) {
	f := u.Forge
	if f == nil || len(f.Path) > maxForgePath {
		return "the forge request has no checked path", nil
	}
	rest, ok := strings.CutPrefix(f.Path, rt.upstream.Path)
	if !ok || !strings.HasPrefix(rest, "/") || path.Clean(rest) != rest || !rt.allowed(u.Method, rest) {
		return "the daemon's route does not allow this forge path", nil
	}
	op, ok := forgeClass(u.Method, f.Path)
	if !ok {
		return "the method and path are not a supported forge operation", nil
	}
	if op.kind == "" {
		if f.Decision != 0 || f.Branch != "" || f.HeadSHA != "" {
			return "a forge read carries no write decision", nil
		}
		return "", nil
	}
	if f.Decision <= 0 {
		return "the forge write needs a policy decision", nil
	}
	events, err := s.Store.ReadStreamAfter(ctx, policy.Stream, f.Decision-1, 1)
	if err != nil {
		return "", err
	}
	const mismatch = "the forge write has no matching cleared decision"
	if len(events) == 0 || events[0].Seq != f.Decision || events[0].Type != (policy.DecisionRecord{}).EventType() {
		return mismatch, nil
	}
	d, err := eventstore.DecodeAs[policy.DecisionRecord](s.Store.Registry(), events[0])
	if err != nil {
		return "", err
	}
	if d.Outcome != policy.Cleared || d.Kind != op.kind || d.Target.Org != org || d.Target.Project == "" {
		return mismatch, nil
	}
	if op.kind == policy.KindPush {
		op.resource = f.Branch
		if f.Branch == "" || len(f.Branch) > maxBranch || strings.Contains(f.Branch, ":") {
			return mismatch, nil
		}
	}
	if d.Target.Resource != op.resource || (op.kind != policy.KindReopen && (!forgeSHA.MatchString(f.HeadSHA) || d.Facts.HeadSHA != f.HeadSHA)) {
		return mismatch, nil
	}
	if s.ForgeRepository == nil {
		return mismatch, nil
	}
	repo, ok := s.ForgeRepository(org, d.Target.Project)
	if !ok || !strings.EqualFold(repo, op.repository) {
		return mismatch, nil
	}
	return "", nil
}
