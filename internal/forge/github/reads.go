package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

const (
	maxPages   = 100
	maxCommits = 250
	rulesTTL   = 10 * time.Minute
)

type pull struct {
	Number int `json:"number"`
	Head   struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Body           string `json:"body"`
	Commits        *int   `json:"commits"`
	ChangedFiles   *int   `json:"changed_files"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergeSHA       string `json:"merge_commit_sha"`
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	User           login  `json:"user"`
	MergedBy       login  `json:"merged_by"`
}

type login struct {
	Login string `json:"login"`
}

func (p pull) conflict() bool {
	return p.Mergeable != nil && p.MergeableState == "dirty"
}

func (r repository) pull(ctx context.Context, number int) (pull, error) {
	var p pull
	if number <= 0 {
		return p, errors.New("github forge: invalid pull request number")
	}
	if err := r.get(ctx, r.pullPath(number), nil, &p); err != nil {
		return p, err
	}
	if p.Number != number || !commitPattern.MatchString(p.Head.SHA) || !validRef(p.Base.Ref) {
		return pull{}, errors.New("github forge: the pull request has invalid head or base data")
	}
	return p, nil
}

// validRef reports whether ref is a branch name safe to put in a forge path.
func validRef(ref string) bool {
	return ref != "" && path.Clean(ref) == ref && !strings.Contains(ref, "...") &&
		!strings.HasPrefix(ref, "/") && !strings.ContainsAny(ref, ":\\") &&
		ref != "." && ref != ".." && !strings.HasPrefix(ref, "../")
}

// PullRequest reads the head, its checks and the rules for its base branch.
func (c *Client) PullRequest(ctx context.Context, name string, number int) (tower.PullRequest, error) {
	r, err := c.repository(name)
	if err != nil {
		return tower.PullRequest{}, err
	}
	p, err := r.pull(ctx, number)
	if err != nil {
		return tower.PullRequest{}, err
	}
	out := tower.PullRequest{
		Number: number, HeadSHA: p.Head.SHA, HeadRef: p.Head.Ref, BaseRef: p.Base.Ref, Conflict: p.conflict(),
		Author: p.User.Login, Merged: p.Merged,
		Closed: p.State == "closed" && !p.Merged,
	}
	if p.Merged {
		out.MergeSHA, out.MergedBy = p.MergeSHA, p.MergedBy.Login
	}
	var diff struct {
		Base struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		Behind *int `json:"behind_by"`
		Files  []struct {
			Name     string `json:"filename"`
			Previous string `json:"previous_filename"`
		} `json:"files"`
	}
	if err := r.get(ctx, r.path("/compare/"+p.Base.Ref+"..."+p.Head.SHA), url.Values{"per_page": {"1"}}, &diff); err != nil {
		return tower.PullRequest{}, err
	}
	if !commitPattern.MatchString(diff.Base.SHA) || diff.Behind == nil || *diff.Behind < 0 {
		return tower.PullRequest{}, errors.New("github forge: the comparison has invalid base data")
	}
	out.BaseSHA, out.Behind = diff.Base.SHA, !p.Merged && *diff.Behind > 0
	if !p.Merged {
		// GitHub caps the compare response at 300 files. If the diff cannot account for every
		// PR file, preserve the workflow approval requirement.
		out.WorkflowChanged = p.ChangedFiles == nil || len(diff.Files) != *p.ChangedFiles
		for _, f := range diff.Files {
			out.WorkflowChanged = out.WorkflowChanged || f.Name == "" ||
				strings.HasPrefix(f.Name, ".github/workflows/") || strings.HasPrefix(f.Previous, ".github/workflows/")
		}
	}
	checks, err := r.checks(ctx, p.Head.SHA)
	if err != nil {
		return tower.PullRequest{}, err
	}
	required, err := r.required(ctx, p.Base.Ref)
	if err != nil {
		return tower.PullRequest{}, err
	}
	out.Checks = checks.state
	for _, need := range required {
		if need.IntegrationID <= 0 || !checks.reported[need] {
			out.RequiredUnreported = true
			break
		}
	}
	return out, nil
}

// Texts returns the body and the complete commit list for a pull request within GitHub's cap.
func (c *Client) Texts(ctx context.Context, name string, number int) (string, []string, error) {
	r, err := c.repository(name)
	if err != nil {
		return "", nil, err
	}
	p, err := r.pull(ctx, number)
	if err != nil {
		return "", nil, err
	}
	if p.Commits == nil || *p.Commits < 0 || *p.Commits > maxCommits {
		return "", nil, errors.New("github forge: the pull request commit count is unknown or exceeds 250")
	}
	var messages []string
	err = r.pages(ctx, r.pullPath(number)+"/commits", nil, func(data []byte) error {
		var commits []struct {
			Commit struct {
				Message *string `json:"message"`
			} `json:"commit"`
		}
		if err := decode(data, &commits); err != nil {
			return err
		}
		if commits == nil || len(messages)+len(commits) > *p.Commits {
			return errors.New("github forge: the pull request commit list has an unexpected length")
		}
		for _, commit := range commits {
			if commit.Commit.Message == nil {
				return errors.New("github forge: the pull request commit is missing its message")
			}
			messages = append(messages, *commit.Commit.Message)
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if len(messages) != *p.Commits {
		return "", nil, errors.New("github forge: the pull request commit list is incomplete")
	}
	return p.Body, messages, nil
}

// pages walks only the original endpoint. An upstream Link can signal another page but cannot
// select its host, path or other parameters.
func (r repository) pages(ctx context.Context, endpoint string, query url.Values, consume func([]byte) error) error {
	if query == nil {
		query = make(url.Values)
	}
	query.Set("per_page", "100")
	for page := 1; page <= maxPages; page++ {
		query.Set("page", strconv.Itoa(page))
		res, err := r.read(ctx, call{method: http.MethodGet, path: endpoint, query: query})
		if err != nil {
			return err
		}
		if err := consume(res.body); err != nil {
			return err
		}
		if !hasNext(res.header.Values("Link")) {
			return nil
		}
	}
	return errors.New("github forge: the result has too many pages")
}

func hasNext(links []string) bool {
	for _, link := range links {
		for part := range strings.SplitSeq(link, ",") {
			_, params, ok := strings.Cut(part, ">")
			if !ok {
				continue
			}
			for param := range strings.SplitSeq(params, ";") {
				if strings.TrimSpace(param) == `rel="next"` {
					return true
				}
			}
		}
	}
	return false
}

// RequiredChecks reads, through org's gateway, the checks the forge's rules require on branch of
// the repository at remote, each once and sorted. It reads only. remote is the one a takeover
// resolved, so the read does not pass the Runway's gate: it is the evidence for opening it.
func (c *Client) RequiredChecks(ctx context.Context, org, remote, branch string) ([]string, error) {
	match := remotePattern.FindStringSubmatch(remote)
	if match == nil || match[2] == "." || match[2] == ".." {
		return nil, fmt.Errorf("%w: the remote must be https://github.com/<owner>/<name>.git", errConfig)
	}
	if !validRef(branch) {
		return nil, fmt.Errorf("%w: invalid branch", errConfig)
	}
	r, err := c.route(org)
	if err != nil {
		return nil, err
	}
	r.owner, r.name = match[1], match[2]
	required, err := r.required(ctx, branch)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, need := range required {
		if need.Context != "" && !slices.Contains(out, need.Context) {
			out = append(out, need.Context)
		}
	}
	slices.Sort(out)
	return out, nil
}

type requiredCheck struct {
	Context       string `json:"context"`
	IntegrationID int64  `json:"integration_id"`
}

type cachedRules struct {
	expires  time.Time
	required []requiredCheck
}

func (r repository) required(ctx context.Context, base string) ([]requiredCheck, error) {
	endpoint := r.path("/rules/branches/" + base)
	key := r.binding.Route + endpoint
	r.state.mu.Lock()
	entry := r.state.rules[key]
	r.state.mu.Unlock()
	if time.Now().Before(entry.expires) {
		return entry.required, nil
	}

	var required []requiredCheck
	err := r.pages(ctx, endpoint, nil, func(data []byte) error {
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Checks []requiredCheck `json:"required_status_checks"`
			} `json:"parameters"`
		}
		if err := decode(data, &rules); err != nil {
			return err
		}
		if rules == nil {
			return errors.New("github forge: the branch rules are missing")
		}
		for _, rule := range rules {
			if rule.Type != "required_status_checks" {
				continue
			}
			if len(rule.Parameters.Checks) == 0 {
				return errors.New("github forge: a required check rule is missing its checks")
			}
			required = append(required, rule.Parameters.Checks...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	r.state.mu.Lock()
	if len(r.state.rules) >= maxCachedReads {
		for old := range r.state.rules {
			delete(r.state.rules, old)
			break
		}
	}
	r.state.rules[key] = cachedRules{time.Now().Add(rulesTTL), required}
	r.state.mu.Unlock()
	return required, nil
}

type checkSummary struct {
	state    policy.CheckState
	reported map[requiredCheck]bool
}

func (s *checkSummary) add(state policy.CheckState) {
	if state == policy.ChecksRed || s.state == "" ||
		(state == policy.ChecksPending && s.state == policy.ChecksGreen) {
		s.state = state
	}
}

func (r repository) checks(ctx context.Context, head string) (checkSummary, error) {
	s := checkSummary{reported: make(map[requiredCheck]bool)}
	endpoint := r.path("/commits/" + head)
	runsSeen, runsTotal := 0, 0
	err := r.pages(ctx, endpoint+"/check-runs", url.Values{"filter": {"latest"}}, func(data []byte) error {
		var p struct {
			Total int `json:"total_count"`
			Runs  []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				App        struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := decode(data, &p); err != nil {
			return err
		}
		if p.Runs == nil {
			return errors.New("github forge: the check runs are missing")
		}
		runsTotal = max(runsTotal, p.Total)
		for _, run := range p.Runs {
			s.reported[requiredCheck{run.Name, run.App.ID}] = true
			s.add(checkRunState(run.Status, run.Conclusion))
		}
		runsSeen += len(p.Runs)
		return nil
	})
	if err != nil {
		return checkSummary{}, err
	}
	if runsSeen < runsTotal {
		return checkSummary{}, errors.New("github forge: the check run list is incomplete")
	}
	var status struct {
		State string `json:"state"`
		Total *int   `json:"total_count"`
	}
	if err := r.get(ctx, endpoint+"/status", nil, &status); err != nil {
		return checkSummary{}, err
	}
	if status.Total == nil || *status.Total < 0 {
		return checkSummary{}, errors.New("github forge: the combined status has no count")
	}
	if *status.Total > 0 {
		switch status.State {
		case "success":
			s.add(policy.ChecksGreen)
		case "error", "failure":
			s.add(policy.ChecksRed)
		default:
			s.add(policy.ChecksPending)
		}
	}
	return s, nil
}

func checkRunState(status, conclusion string) policy.CheckState {
	if status == "completed" {
		switch conclusion {
		case "success", "neutral", "skipped":
			return policy.ChecksGreen
		case "failure", "timed_out", "cancelled", "action_required", "startup_failure", "stale":
			return policy.ChecksRed
		}
	}
	return policy.ChecksPending
}
