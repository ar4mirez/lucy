package capability

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/runner"
)

// PushPrefix starts the principal for a cleared Git push, push/<org>.
const PushPrefix = "push/"

const pushTTL = 2 * time.Minute

// PushBinding is the immutable scope of one recorded push clearance.
type PushBinding struct {
	Run        string `json:"run"`
	Fence      int64  `json:"fence"`
	Decision   int64  `json:"decision"`
	Repository string `json:"repository"`
	Upstream   string `json:"upstream"`
	Ref        string `json:"ref"`
	OldSHA     string `json:"old_sha"`
	NewSHA     string `json:"new_sha"`
}

// IsPush reports whether c authorizes a single cleared Git push.
func (c Capability) IsPush() bool {
	return c.Org != "" && c.Run == PushPrefix+c.Org && c.Fence == 0 && c.Push != nil
}

// IssuePush mints a token once per recorded clearance of a live container run.
func (i *Issuer) IssuePush(ctx context.Context, tx *eventstore.Tx, org, route string, p PushBinding) (string, error) {
	if org == "" || route == "" || p.Run == "" || p.Upstream == "" || p.Fence <= 0 || p.Decision <= 0 ||
		!gitpush.Repository(p.Repository) || !gitpush.ValidUpdate(p.Ref, p.OldSHA, p.NewSHA) {
		return "", ErrScope
	}
	now := i.now().UTC()
	token, c, ev, err := mint(Capability{Org: org, Run: PushPrefix + org, Routes: []string{route},
		Issued: now, Start: now, Expires: now.Add(pushTTL), Push: &p})
	if err != nil {
		return "", err
	}
	ri, err := runner.ReadRun(ctx, tx, p.Run)
	if err := checkPushRun(c, ri, i.now(), err); err != nil {
		return "", err
	}
	if _, err := tx.Append(ctx, Stream(org), eventstore.AnyVersion, "daemon", PushIssued{Issued: ev, Push: p}); err != nil {
		return "", err
	}
	return token, nil
}

// ConsumePush spends the token in the same transaction as the recorded credential decision. The
// recheck under the write lock orders the push against revocation, lease changes and other uses.
func (i *Issuer) ConsumePush(ctx context.Context, tx *eventstore.Tx, c Capability) error {
	if !c.IsPush() {
		return ErrScope
	}
	var revoked bool
	var expires int64
	if err := tx.QueryRowContext(ctx, `SELECT revoked, expires_ns FROM capabilities WHERE id = ? AND org = ?`,
		c.ID, c.Org).Scan(&revoked, &expires); err != nil {
		return err
	}
	now := i.now()
	if revoked {
		return ErrRevoked
	}
	if now.UnixNano() >= expires {
		return ErrExpired
	}
	ri, err := runner.ReadRun(ctx, tx, c.Push.Run)
	if err := checkPushRun(c, ri, now, err); err != nil {
		return err
	}
	if i.Handback != nil {
		closed, err := i.Handback(ctx, tx, ri)
		if err != nil {
			return err
		}
		if closed {
			return ErrRunEnded
		}
	}
	_, err = tx.Append(ctx, Stream(c.Org), eventstore.AnyVersion, "daemon", Revoked{ID: c.ID, Reason: "push used"})
	return err
}

func checkPushRun(c Capability, ri runner.RunInfo, now time.Time, err error) error {
	if errors.Is(err, runner.ErrNoRun) {
		return ErrRunEnded
	}
	if err != nil {
		return err
	}
	p := c.Push
	if ri.Org != c.Org || ri.State != runner.StateLeased || ri.Fence != p.Fence || ri.Stop || ri.PushWithdrawn ||
		ri.Placement != runner.PlacementContainer || ri.Placed == "" || !now.Before(ri.Earned) {
		return ErrRunEnded
	}
	if ri.PushDecisionSeq != p.Decision || ri.PushCommit != p.NewSHA || ri.PushBranch != strings.TrimPrefix(p.Ref, "refs/heads/") {
		return ErrScope
	}
	return nil
}
