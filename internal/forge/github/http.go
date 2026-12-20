package github

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/tower"
)

const (
	maxResponseBytes = 8 << 20
	maxCachedBytes   = 256 << 10
	maxCachedReads   = 128
	readAttempts     = 3
	maxRetryWait     = 5 * time.Second // a longer limit is the caller's to wait out
)

// RateLimitError is a transient refusal until the org's rate limit resets.
type RateLimitError struct {
	RetryAt time.Time
}

func (e *RateLimitError) Error() string {
	return "github forge: the org's rate limit resets at " + e.RetryAt.UTC().Format(time.RFC3339)
}

// Is lets the Tower retry a merge without spending a strike.
func (e *RateLimitError) Is(target error) bool { return target == tower.ErrMergeRetry }

type responseError struct {
	status  int
	message string
	details []string
}

func (e *responseError) Error() string {
	return fmt.Sprintf("github forge: HTTP %d", e.status)
}

// mentions examines an upstream error without exposing the upstream text in an error string.
func (e *responseError) mentions(fragment string) bool {
	if strings.Contains(e.message, fragment) {
		return true
	}
	for _, detail := range e.details {
		if strings.Contains(detail, fragment) {
			return true
		}
	}
	return false
}

type response struct {
	status int
	header http.Header
	body   []byte
}

type cachedResponse struct {
	etag string
	link []string
	body []byte
}

type call struct {
	method   string
	path     string
	query    url.Values
	body     any
	decision int64
	head     string // observed head for pull request creation
}

func (r repository) get(ctx context.Context, path string, query url.Values, out any) error {
	reply, err := r.read(ctx, call{method: http.MethodGet, path: path, query: query})
	if err != nil {
		return err
	}
	return decode(reply.body, out)
}

func decode(body []byte, out any) error {
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("github forge: invalid response JSON")
	}
	return nil
}

func (r repository) read(ctx context.Context, c call) (response, error) {
	for i := 1; ; i++ {
		reply, retryAt, err := r.request(ctx, c)
		if err == nil || retryAt.IsZero() || i == readAttempts || time.Until(retryAt) > maxRetryWait {
			return reply, err
		}
		if err := wait(ctx, max(time.Until(retryAt), (250*time.Millisecond)<<(i-1))); err != nil {
			return response{}, err
		}
	}
}

func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r repository) write(ctx context.Context, c call) (response, error) {
	reply, _, err := r.request(ctx, c)
	return reply, err
}

// request returns a retry time for failures that can be retried on reads. Exhausting an org's
// primary limit opens the circuit and returns immediately.
func (r repository) request(ctx context.Context, c call) (response, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return response{}, time.Time{}, err
	}
	if until := r.state.limited(); !until.IsZero() {
		return response{}, time.Time{}, &RateLimitError{RetryAt: until}
	}
	u := url.URL{Scheme: "http", Host: "gateway", Path: "/" + r.binding.Route + c.path, RawQuery: c.query.Encode()}
	var body io.Reader
	if c.body != nil {
		data, err := json.Marshal(c.body)
		if err != nil {
			return response{}, time.Time{}, errors.New("github forge: the request could not be encoded")
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, c.method, u.String(), body)
	if err != nil {
		return response{}, time.Time{}, errors.New("github forge: the gateway request is invalid")
	}
	token, _, err := r.client.cfg.Issuer.IssueForge(ctx, r.org, r.binding.Route)
	if err != nil {
		return response{}, time.Time{}, errors.New("github forge: the forge capability is unavailable")
	}
	req.Header.Set(gateway.CapabilityHeader, token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.decision > 0 {
		req.Header.Set(gateway.DecisionHeader, strconv.FormatInt(c.decision, 10))
		req.GetBody = nil
	}
	if c.head != "" {
		req.Header.Set(gateway.HeadSHAHeader, c.head)
	}
	key := u.RequestURI()
	var cached cachedResponse
	if c.method == http.MethodGet {
		cached = r.state.cached(key)
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
	}

	res, err := r.state.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return response{}, time.Time{}, ctx.Err()
		}
		return response{}, time.Time{}, ErrGatewayConnection
	}
	defer res.Body.Close()
	r.state.recordQuota(res.Header)
	reset := r.state.recordLimit(res.Header)
	if !reset.IsZero() && (res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusTooManyRequests) {
		return response{}, time.Time{}, &RateLimitError{RetryAt: reset}
	}
	reply := response{status: res.StatusCode, header: res.Header}
	if res.StatusCode == http.StatusNotModified && cached.etag != "" {
		reply.body = cached.body
		if reply.header.Get("Link") == "" {
			reply.header["Link"] = cached.link
		}
		return reply, time.Time{}, nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if ctx.Err() != nil {
		return response{}, time.Time{}, ctx.Err()
	}
	if err != nil || len(data) > maxResponseBytes {
		return response{}, r.retryTime(res.Header, &responseError{status: res.StatusCode}),
			errors.New("github forge: the gateway response was too large or cut off")
	}
	reply.body = data
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		// GitHub can report primary or secondary limits inside a GraphQL HTTP 200 envelope.
		if c.path == "/graphql" {
			graphErr := parseError(res.StatusCode, data)
			if graphErr.message != "" || len(graphErr.details) > 0 {
				if !reset.IsZero() {
					return response{}, time.Time{}, &RateLimitError{RetryAt: reset}
				}
				if graphErr.secondaryLimit() || graphErr.mentions("rate_limited") {
					until := r.pauseForRateLimit(res.Header)
					return response{}, until, &RateLimitError{RetryAt: until}
				}
			}
		}
		if c.method == http.MethodGet {
			r.state.cache(key, res.Header, data)
		}
		return reply, time.Time{}, nil
	}
	remoteErr := parseError(res.StatusCode, data)
	retryAt := r.retryTime(res.Header, remoteErr)
	if !retryAt.IsZero() && (res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusForbidden) {
		return response{}, retryAt, &RateLimitError{RetryAt: retryAt}
	}
	return response{}, retryAt, remoteErr
}

func parseError(status int, data []byte) *responseError {
	var p struct {
		Message string        `json:"message"`
		Errors  []errorDetail `json:"errors"`
	}
	_ = json.Unmarshal(data, &p)
	out := &responseError{status: status, message: strings.ToLower(p.Message)}
	for _, detail := range p.Errors {
		out.details = append(out.details, strings.ToLower(detail.text))
	}
	return out
}

type errorDetail struct{ text string }

// UnmarshalJSON accepts GitHub's validation errors as strings or structured entries.
func (d *errorDetail) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, &d.text)
	}
	var p struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Field   string `json:"field"`
		Type    string `json:"type"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	d.text = p.Code + " " + p.Field + " " + p.Type + " " + p.Message
	return nil
}

func (e *responseError) secondaryLimit() bool {
	return e.mentions("secondary rate limit") || e.mentions("abuse detection")
}

func (r repository) retryTime(h http.Header, e *responseError) time.Time {
	retryAt := retryAfter(h)
	switch {
	case e.status == http.StatusTooManyRequests,
		e.status == http.StatusForbidden && (e.secondaryLimit() || !retryAt.IsZero()):
		return r.pauseForRateLimit(h)
	case e.status >= 500 && e.status <= 599:
		if !retryAt.IsZero() {
			return retryAt
		}
		return time.Now()
	default:
		return time.Time{}
	}
}

func (r repository) pauseForRateLimit(h http.Header) time.Time {
	until := retryAfter(h)
	if until.IsZero() {
		until = time.Now().Add(time.Minute)
	}
	return r.state.pauseUntil(until)
}

func retryAfter(h http.Header) time.Time {
	v := h.Get("Retry-After")
	if seconds, err := strconv.ParseInt(v, 10, 64); err == nil && seconds >= 0 {
		return time.Now().Add(time.Duration(min(seconds, math.MaxInt64/int64(time.Second))) * time.Second)
	}
	date, _ := http.ParseTime(v)
	return date
}

func (s *orgState) limited() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.until) {
		return s.until
	}
	return time.Time{}
}

// quota is the primary rate limit the org's last REST answer reported.
type quota struct {
	limit, remaining int64
	reset            time.Time
}

// readsPerPoll spreads what is left of a limit near zero: a poll of one pull request takes about
// four reads, and other users of the installation need room too.
const readsPerPoll = 10

// PollDelay is how long to leave repo's forge alone before polling it again: while the org's limit
// is open, until it resets; with less than a tenth of the primary limit left, the time to its
// reset shared over the polls that are left; otherwise zero.
func (c *Client) PollDelay(repo string) time.Duration {
	org, _, _ := strings.Cut(repo, "/")
	c.mu.Lock()
	s := c.org[org]
	c.mu.Unlock()
	if s == nil {
		return 0
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.until) {
		return s.until.Sub(now)
	}
	q := s.quota
	left := q.reset.Sub(now)
	if q.limit <= 0 || q.remaining >= q.limit/10 || left <= 0 {
		return 0
	}
	if q.remaining <= readsPerPoll {
		return left
	}
	return left / time.Duration(q.remaining) * readsPerPoll
}

func (s *orgState) recordQuota(h http.Header) {
	if resource := h.Get("X-RateLimit-Resource"); resource != "" && resource != "core" {
		return
	}
	limit, errLimit := strconv.ParseInt(h.Get("X-RateLimit-Limit"), 10, 64)
	remaining, errRemaining := strconv.ParseInt(h.Get("X-RateLimit-Remaining"), 10, 64)
	reset, errReset := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if errLimit != nil || errRemaining != nil || errReset != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quota = quota{limit: limit, remaining: remaining, reset: time.Unix(reset, 0)}
}

func (s *orgState) recordLimit(h http.Header) time.Time {
	if h.Get("X-RateLimit-Remaining") != "0" {
		return time.Time{}
	}
	now := time.Now()
	sec, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	reset := time.Unix(sec, 0)
	if err != nil || sec <= 0 {
		reset = now.Add(time.Minute)
	}
	if retry := retryAfter(h); retry.After(reset) {
		reset = retry
	}
	if until := s.pauseUntil(reset); now.Before(until) {
		return until
	}
	return time.Time{}
}

func (s *orgState) pauseUntil(until time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.until.Before(until) {
		s.until = until
	}
	return s.until
}

func (s *orgState) cached(key string) cachedResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.etags[key]
}

func (s *orgState) cache(key string, header http.Header, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	etag := header.Get("ETag")
	delete(s.etags, key)
	if etag == "" || len(body) > maxCachedBytes {
		return
	}
	if len(s.etags) >= maxCachedReads {
		for old := range s.etags {
			delete(s.etags, old)
			break
		}
	}
	s.etags[key] = cachedResponse{etag, header.Values("Link"), body}
}
