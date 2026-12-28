package berth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	"github.com/ar4mirez/lucy/internal/sandbox"
)

const schemaEgress = "berth.egress/v1"

var (
	_ sandbox.Egress       = (*Client)(nil)
	_ sandbox.EgressReader = (*Client)(nil)

	egressHolder = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// NarrowEgress holds the org to hosts until holder lifts it and verifies berth's statement of
// what is enforced. The response's top-level hosts expand presets, so compare narrowing.entries.
func (c *Client) NarrowEgress(ctx context.Context, org, holder string, hosts []string) error {
	if !egressHolder.MatchString(holder) {
		return fmt.Errorf("berth: invalid egress holder %q", holder)
	}
	body := struct {
		Hosts []string `json:"hosts"`
	}{Hosts: append([]string{}, hosts...)}
	status, err := c.egress(ctx, http.MethodPut, org, holder, body)
	if err != nil {
		return err
	}
	n := status.Narrowing
	if status.State != "narrowed" || status.Supported == nil || !*status.Supported || n == nil ||
		!n.Applied || n.Holder != holder || n.Entries == nil ||
		!slices.Equal(slices.Sorted(slices.Values(n.Entries)), slices.Sorted(slices.Values(hosts))) {
		return fmt.Errorf("%w: org %s did not confirm egress held by %s to %s", ErrContract, org, holder, sandbox.EgressSummary(hosts))
	}
	return nil
}

// LiftEgress lifts only holder's narrowing. Berth returns 200 for a no-op, including when
// another holder's narrowing remains. If ours is still reported, the lift is unconfirmed.
func (c *Client) LiftEgress(ctx context.Context, org, holder string) error {
	if !egressHolder.MatchString(holder) {
		return fmt.Errorf("berth: invalid egress holder %q", holder)
	}
	status, err := c.egress(ctx, http.MethodDelete, org, holder, nil)
	if err != nil {
		return err
	}
	if n := status.Narrowing; n != nil && n.Holder == holder {
		return fmt.Errorf("%w: org %s still reports egress held by %s", ErrContract, org, holder)
	}
	return nil
}

// EgressStatus reads what the org's container can reach and whether a narrowing is held.
func (c *Client) EgressStatus(ctx context.Context, org string) (sandbox.EgressStatus, error) {
	return c.egress(ctx, http.MethodGet, org, "", nil)
}

func (c *Client) egress(ctx context.Context, method, org, holder string, body any) (sandbox.EgressStatus, error) {
	path := orgPath(org, "egress")
	if holder != "" {
		path += "/" + holder // the holder has been checked against berth's name rule
	}
	var doc struct {
		Schema    string          `json:"schema"`
		Org       string          `json:"org"`
		State     string          `json:"state"`
		Supported *bool           `json:"supported"`
		Narrowing json.RawMessage `json:"narrowing"`
	}
	if err := c.call(ctx, method, path, body, &doc); err != nil {
		var e *Error
		if errors.As(err, &e) {
			switch {
			case e.Status == http.StatusNotFound && e.Kind == "not-found" && e.Message == "no "+method+" "+path+" in this API":
				return sandbox.EgressStatus{}, fmt.Errorf("%w: berth does not serve the egress endpoint", sandbox.ErrUnsupported)
			case e.Status == http.StatusNotImplemented && e.Kind == "unsupported" && method == http.MethodPut:
				return sandbox.EgressStatus{}, fmt.Errorf("%w: %w", sandbox.ErrUnsupported, err)
			}
		}
		return sandbox.EgressStatus{}, err
	}
	if doc.Schema != schemaEgress || doc.Org != org {
		return sandbox.EgressStatus{}, fmt.Errorf("%w: asked for org %s's egress, answered %s for %q", ErrContract, org, doc.Schema, doc.Org)
	}
	switch doc.State {
	case "narrowed", "allowlist", "off", "down", "unknown":
	default:
		return sandbox.EgressStatus{}, fmt.Errorf("%w: org %s's egress state is %q", ErrContract, org, doc.State)
	}
	out := sandbox.EgressStatus{State: doc.State, Supported: doc.Supported}
	if err := json.Unmarshal(doc.Narrowing, &out.Narrowing); err != nil {
		return sandbox.EgressStatus{}, fmt.Errorf("%w: org %s's egress narrowing: %v", ErrContract, org, err)
	}
	return out, nil
}
