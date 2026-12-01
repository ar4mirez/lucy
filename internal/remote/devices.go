package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

// Stream is the devices' stream.
const Stream = "devices"

// CredentialPrefix starts every device credential, so a leaked one is recognisable.
const CredentialPrefix = "lucy_dev_"

// DeviceScopes are the only scopes a paired device may hold: never admin, a runner's or a
// gateway's.
var DeviceScopes = []api.Scope{api.ScopeRead, api.ScopeDecide, api.ScopeSteer, api.ScopeAttachView, api.ScopeAttachInput}

var deviceID = regexp.MustCompile(`^dev-[0-9a-f]{16}$`)

// Registered records a paired device: its id, the name the owner gave it, its scopes, and the
// SHA-256 of its credential. The credential itself is never recorded.
type Registered struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Scopes           []api.Scope `json:"scopes"`
	CredentialSHA256 string      `json:"credential_sha256"`
}

// Revoked records that the owner revoked a device: its credential no longer works.
type Revoked struct {
	ID string `json:"id"`
}

// EventType and EventVersion implement eventstore.Payload.
func (Registered) EventType() string { return "device.registered" }
func (Registered) EventVersion() int { return 1 }
func (Revoked) EventType() string    { return "device.revoked" }
func (Revoked) EventVersion() int    { return 1 }

// Payloads are the devices' event types.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Registered{}, Revoked{}} }

// Device is a paired device as the projection holds it.
type Device struct {
	ID       string
	Name     string
	Scopes   []api.Scope
	Revoked  bool
	Paired   int64 // the sequence of its registration
	revokeAt int64
}

// Projector projects the devices.
type Projector struct{}

// Name implements eventstore.Projector.
func (Projector) Name() string { return "devices" }

// Version implements eventstore.Projector.
func (Projector) Version() int { return 1 }

// Reset implements eventstore.Projector.
func (Projector) Reset(ctx context.Context, tx eventstore.Execer) error {
	for _, q := range []string{
		`DROP TABLE IF EXISTS devices`,
		`CREATE TABLE devices (id TEXT PRIMARY KEY, name TEXT NOT NULL, scopes TEXT NOT NULL,
			credential_sha256 TEXT NOT NULL UNIQUE, revoked INTEGER NOT NULL DEFAULT 0, seq INTEGER NOT NULL)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Apply implements eventstore.Projector.
func (Projector) Apply(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	if e.Stream != Stream {
		return nil
	}
	switch e.Type {
	case (Registered{}).EventType():
		var r Registered
		if err := json.Unmarshal(e.Payload, &r); err != nil {
			return err
		}
		scopes, err := json.Marshal(r.Scopes)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO devices (id, name, scopes, credential_sha256, seq) VALUES (?, ?, ?, ?, ?)`,
			r.ID, r.Name, string(scopes), r.CredentialSHA256, e.Seq)
		return err
	case (Revoked{}).EventType():
		var r Revoked
		if err := json.Unmarshal(e.Payload, &r); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE devices SET revoked = ? WHERE id = ?`, e.Seq, r.ID)
		return err
	}
	return nil
}

// Querier reads the projection.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// HashCredential is the SHA-256, in hex, of a credential: what is recorded and looked up. A
// credential is 32 random bytes, so a plain hash is enough to keep it unusable from the log.
func HashCredential(credential string) string {
	d := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(d[:])
}

// NewCredential makes a device credential and its id.
func NewCredential() (id, credential string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	var i [8]byte
	if _, err := rand.Read(i[:]); err != nil {
		return "", "", err
	}
	return "dev-" + hex.EncodeToString(i[:]), CredentialPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// ErrInvalid refuses a device's name or scopes.
var ErrInvalid = errors.New("remote: invalid device")

// ErrNoDevice is returned for a device id the projection does not hold.
var ErrNoDevice = errors.New("remote: no such device")

// Register records a device with its scopes, as actor, and returns its id and credential, which
// is shown once and never recorded.
func Register(ctx context.Context, s *eventstore.Store, actor, name string, scopes []api.Scope) (id, credential string, err error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", "", fmt.Errorf("%w: name it in 1 to 64 printable characters", ErrInvalid)
	}
	if len(scopes) == 0 {
		return "", "", fmt.Errorf("%w: give it at least one scope", ErrInvalid)
	}
	for _, sc := range scopes {
		if !slices.Contains(DeviceScopes, sc) {
			return "", "", fmt.Errorf("%w: a device may not hold the %s scope", ErrInvalid, sc)
		}
	}
	if id, credential, err = NewCredential(); err != nil {
		return "", "", err
	}
	sorted := slices.Clone(scopes)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	if _, err := s.Append(ctx, Stream, eventstore.AnyVersion, actor, Registered{ID: id, Name: name, Scopes: sorted,
		CredentialSHA256: HashCredential(credential)}); err != nil {
		return "", "", err
	}
	return id, credential, nil
}

// Revoke records that a device's credential no longer works, as actor. Revoking a revoked device
// changes nothing.
func Revoke(ctx context.Context, s *eventstore.Store, actor, id string) (already bool, err error) {
	if !deviceID.MatchString(id) {
		return false, ErrNoDevice
	}
	ds, err := List(ctx, s)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(ds, func(d Device) bool { return d.ID == id })
	if i < 0 {
		return false, ErrNoDevice
	}
	if ds[i].Revoked {
		return true, nil
	}
	_, err = s.Append(ctx, Stream, eventstore.AnyVersion, actor, Revoked{ID: id})
	return false, err
}

// Lookup returns the device whose credential this is, when it is paired and not revoked.
func Lookup(ctx context.Context, q Querier, credential string) (Device, bool, error) {
	if !strings.HasPrefix(credential, CredentialPrefix) || len(credential) > 128 {
		return Device{}, false, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id, name, scopes, seq FROM devices WHERE credential_sha256 = ? AND revoked = 0`, HashCredential(credential))
	if err != nil {
		return Device{}, false, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	if !rows.Next() {
		return Device{}, false, rows.Err()
	}
	d, err := scan(rows, false)
	return d, err == nil, err
}

// List returns every paired device, revoked ones too, in the order they were paired.
func List(ctx context.Context, q Querier) ([]Device, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, scopes, seq, revoked FROM devices ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []Device
	for rows.Next() {
		d, err := scan(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func scan(rows *sql.Rows, withRevoked bool) (Device, error) {
	var d Device
	var scopes string
	dest := []any{&d.ID, &d.Name, &scopes, &d.Paired}
	if withRevoked {
		dest = append(dest, &d.revokeAt)
	}
	if err := rows.Scan(dest...); err != nil {
		return Device{}, err
	}
	d.Revoked = d.revokeAt != 0
	return d, json.Unmarshal([]byte(scopes), &d.Scopes)
}
