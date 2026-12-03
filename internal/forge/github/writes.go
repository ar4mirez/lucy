package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/ar4mirez/lucy/internal/tower"
)

// OpenPullRequest returns the open pull request for branch or creates it using the push decision.
func (c *Client) OpenPullRequest(ctx context.Context, name, branch, head, base, title, body string, decision int64) (int, error) {
	if decision <= 0 {
		return 0, tower.ErrNoDecision
	}
	r, err := c.repository(name)
	if err != nil {
		return 0, err
	}
	number, err := r.openPull(ctx, branch)
	if err != nil || number != 0 {
		return number, err
	}
	payload := struct {
		Head  string `json:"head"`
		Base  string `json:"base"`
		Title string `json:"title"`
		Body  string `json:"body"`
	}{branch, base, title, body}
	reply, err := r.write(ctx, call{
		method: http.MethodPost, path: r.path("/pulls"), body: payload, decision: decision, head: head,
	})
	if e, ok := errors.AsType[*responseError](err); ok && e.status == http.StatusUnprocessableEntity &&
		(e.mentions("already exists") || e.mentions("already_exists")) {
		number, readErr := r.openPull(ctx, branch)
		if readErr != nil || number != 0 {
			return number, readErr
		}
	}
	if err != nil {
		return 0, err
	}
	var p struct {
		Number int `json:"number"`
	}
	if err := decode(reply.body, &p); err != nil {
		return 0, err
	}
	if p.Number <= 0 {
		return 0, errors.New("github forge: the created pull request has no number")
	}
	return p.Number, nil
}

func (r repository) openPull(ctx context.Context, branch string) (int, error) {
	var pulls []struct {
		Number int `json:"number"`
	}
	if err := r.get(ctx, r.path("/pulls"), url.Values{"head": {r.owner + ":" + branch}, "state": {"open"}}, &pulls); err != nil {
		return 0, err
	}
	if pulls == nil || (len(pulls) > 0 && pulls[0].Number <= 0) {
		return 0, errors.New("github forge: invalid pull request list")
	}
	if len(pulls) > 0 {
		return pulls[0].Number, nil
	}
	return 0, nil
}

// Merge merges only the order's head. A subsequent read recovers an already completed merge
// when both the head and the configured merger match.
func (c *Client) Merge(ctx context.Context, order tower.MergeOrder) (string, error) {
	if !order.Valid() {
		return "", tower.ErrNoOrder
	}
	r, err := c.repository(order.Repo())
	if err != nil {
		return "", err
	}
	p, err := r.pull(ctx, order.Number())
	if err != nil {
		return "", err
	}
	if p.Head.SHA != order.Head() {
		return "", tower.ErrHeadMoved
	}
	if p.Merged {
		if r.binding.Identity != "" && p.MergedBy.Login == r.binding.Identity && commitPattern.MatchString(p.MergeSHA) {
			return p.MergeSHA, nil
		}
		return "", errors.New("github forge: the pull request is already merged without matching attribution")
	}
	method := r.binding.MergeMethod
	if method == "" {
		method = "squash"
	}
	if method != "merge" && method != "squash" {
		return "", errors.New("github forge: unsupported merge method")
	}
	payload := struct {
		SHA    string `json:"sha"`
		Method string `json:"merge_method"`
	}{order.Head(), method}
	reply, err := r.write(ctx, call{
		method: http.MethodPut, path: r.pullPath(order.Number()) + "/merge", body: payload, decision: order.Decision(),
	})
	if e, ok := errors.AsType[*responseError](err); ok {
		switch e.status {
		case http.StatusConflict:
			return "", tower.ErrHeadMoved
		case http.StatusMethodNotAllowed:
			if p.conflict() {
				return "", tower.ErrConflict
			}
			if current, readErr := r.pull(ctx, order.Number()); readErr == nil && current.Head.SHA == order.Head() && current.conflict() {
				return "", tower.ErrConflict
			}
		}
	}
	if err != nil {
		return "", err
	}
	var merged struct {
		Merged bool   `json:"merged"`
		SHA    string `json:"sha"`
	}
	if err := decode(reply.body, &merged); err != nil {
		return "", err
	}
	if !merged.Merged || !commitPattern.MatchString(merged.SHA) {
		return "", errors.New("github forge: the merge was not confirmed")
	}
	return merged.SHA, nil
}

// ErrUpdatePending is a transient update whose new head has yet to appear.
var ErrUpdatePending = errors.New("github forge: the branch update has not produced a new head")

// UpdateBranch requests an asynchronous update and waits at most one minute for a new head.
func (c *Client) UpdateBranch(ctx context.Context, name string, number int, head string, decision int64) (string, error) {
	if decision <= 0 {
		return "", tower.ErrNoDecision
	}
	r, err := c.repository(name)
	if err != nil {
		return "", err
	}
	p, err := r.pull(ctx, number)
	if err != nil {
		return "", err
	}
	if p.Head.SHA != head {
		return "", tower.ErrHeadMoved
	}
	payload := struct {
		Head string `json:"expected_head_sha"`
	}{head}
	reply, err := r.write(ctx, call{
		method: http.MethodPut, path: r.pullPath(number) + "/update-branch", body: payload, decision: decision,
	})
	if e, ok := errors.AsType[*responseError](err); ok && e.status == http.StatusUnprocessableEntity {
		switch {
		case e.mentions("head sha") && (e.mentions("match") || e.mentions("expected")),
			e.mentions("expected_head_sha") && e.mentions("mismatch"):
			return "", tower.ErrHeadMoved
		case e.mentions("conflict"):
			return "", tower.ErrConflict
		}
	}
	if err != nil {
		return "", err
	}
	if reply.status != http.StatusAccepted {
		return "", errors.New("github forge: the branch update was not accepted")
	}
	return r.awaitHead(ctx, number, head)
}

func (r repository) awaitHead(ctx context.Context, number int, head string) (string, error) {
	poll, cancel := context.WithTimeoutCause(ctx, time.Minute, ErrUpdatePending)
	defer cancel()
	for {
		p, err := r.pull(poll, number)
		if err == nil && p.Head.SHA != head {
			return p.Head.SHA, nil
		}
		if err == nil {
			err = wait(poll, time.Second)
		}
		if err != nil {
			if cause := context.Cause(poll); cause != nil {
				return "", cause
			}
			return "", err
		}
	}
}

// ReopenIssue reads the issue before making an idempotent state change.
func (c *Client) ReopenIssue(ctx context.Context, name string, number int, decision int64) error {
	if decision <= 0 {
		return tower.ErrNoDecision
	}
	if number <= 0 {
		return errors.New("github forge: invalid issue number")
	}
	r, err := c.repository(name)
	if err != nil {
		return err
	}
	endpoint := r.issuePath(number)
	var issue struct {
		Number      int       `json:"number"`
		State       string    `json:"state"`
		PullRequest *struct{} `json:"pull_request"`
	}
	if err := r.get(ctx, endpoint, nil, &issue); err != nil {
		return err
	}
	if issue.Number != number || issue.PullRequest != nil {
		return errors.New("github forge: the requested number does not identify an issue")
	}
	switch issue.State {
	case "open":
		return nil
	case "closed":
	default:
		return errors.New("github forge: the issue has an unknown state")
	}
	payload := struct {
		State string `json:"state"`
	}{"open"}
	_, err = r.write(ctx, call{method: http.MethodPatch, path: endpoint, body: payload, decision: decision})
	return err
}
