package remote

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
)

// Pairing (LUCY-VIEW-006, LUCY-SEC-006).
const (
	// OfferTTL is how long a pairing code works.
	OfferTTL = 5 * time.Minute
	// MaxPairFailures is how many wrong codes cancel an outstanding offer.
	MaxPairFailures = 5
	// codeLen is a code's length in base32 characters: 50 bits.
	codeLen = 10
)

// DefaultPairScopes are a paired device's scopes when the owner names none.
var DefaultPairScopes = []api.Scope{api.ScopeRead, api.ScopeDecide, api.ScopeAttachView}

// PairOffered records a one-time pairing code: only its SHA-256, the name and scopes the device
// will get, and when the code stops working. A new offer replaces any outstanding one.
type PairOffered struct {
	CodeSHA256 string      `json:"code_sha256"`
	Name       string      `json:"name"`
	Scopes     []api.Scope `json:"scopes"`
	Expires    time.Time   `json:"expires"`
}

// PairFailed records a wrong code tried against the outstanding offer.
type PairFailed struct {
	Offer int64 `json:"offer"`
}

// PairCancelled records that an offer stopped working before it was used: replaced by a new one,
// expired, or cancelled after MaxPairFailures wrong codes.
type PairCancelled struct {
	Offer  int64  `json:"offer"`
	Reason string `json:"reason"` // replaced, expired or failures
}

// EventType and EventVersion implement eventstore.Payload.
func (PairOffered) EventType() string   { return "device.pair_offered" }
func (PairOffered) EventVersion() int   { return 1 }
func (PairFailed) EventType() string    { return "device.pair_failed" }
func (PairFailed) EventVersion() int    { return 1 }
func (PairCancelled) EventType() string { return "device.pair_cancelled" }
func (PairCancelled) EventVersion() int { return 1 }

func applyPair(ctx context.Context, tx eventstore.Execer, e eventstore.Event) error {
	switch e.Type {
	case (PairOffered{}).EventType():
		var p PairOffered
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		scopes, err := json.Marshal(p.Scopes)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO pair_offers (seq, code_sha256, name, scopes, expires, state) VALUES (?, ?, ?, ?, ?, 'open')`,
			e.Seq, p.CodeSHA256, p.Name, string(scopes), p.Expires.UTC().Format(time.RFC3339Nano))
		return err
	case (PairFailed{}).EventType():
		var p PairFailed
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE pair_offers SET failures = failures + 1 WHERE seq = ?`, p.Offer)
		return err
	default:
		var p PairCancelled
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE pair_offers SET state = ? WHERE seq = ?`, "cancelled: "+p.Reason, p.Offer)
		return err
	}
}

// NormalizeCode reads a pairing code as a person may type it: any case, with spaces or dashes.
func NormalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
}

// FormatCode shows a code in two groups, as XXXXX-XXXXX.
func FormatCode(code string) string {
	if len(code) != codeLen {
		return code
	}
	return code[:codeLen/2] + "-" + code[codeLen/2:]
}

// Offered is an offer as recorded: the one-time code, shown once, and the trimmed name and sorted
// scopes the device will hold.
type Offered struct {
	Code    string
	Name    string
	Scopes  []api.Scope
	Expires time.Time
}

// Offer records a one-time pairing code for a device named name with scopes, as actor, replacing
// any outstanding offer, and returns the offer as recorded.
func Offer(ctx context.Context, s *eventstore.Store, actor, name string, scopes []api.Scope, now time.Time) (Offered, error) {
	if len(scopes) == 0 {
		scopes = DefaultPairScopes
	}
	name, scopes, err := checkDevice(name, scopes)
	if err != nil {
		return Offered{}, err
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Offered{}, err
	}
	code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])[:codeLen]
	expires := now.Add(OfferTTL).UTC()
	err = s.Update(ctx, func(tx *eventstore.Tx) error {
		if open, ok, err := openOffer(ctx, tx); err != nil {
			return err
		} else if ok {
			if _, err := tx.Append(ctx, Stream, eventstore.AnyVersion, actor, PairCancelled{Offer: open.seq, Reason: "replaced"}); err != nil {
				return err
			}
		}
		_, err := tx.Append(ctx, Stream, eventstore.AnyVersion, actor, PairOffered{CodeSHA256: HashCredential(code), Name: name, Scopes: scopes, Expires: expires})
		return err
	})
	if err != nil {
		return Offered{}, err
	}
	return Offered{Code: code, Name: name, Scopes: scopes, Expires: expires}, nil
}

type offer struct {
	seq        int64
	codeSHA256 string
	name       string
	scopes     []api.Scope
	expires    time.Time
	failures   int
}

func openOffer(ctx context.Context, q Querier) (offer, bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT seq, code_sha256, name, scopes, expires, failures FROM pair_offers WHERE state = 'open' ORDER BY seq DESC LIMIT 1`)
	if err != nil {
		return offer{}, false, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	if !rows.Next() {
		return offer{}, false, rows.Err()
	}
	var o offer
	var scopes, expires string
	if err := rows.Scan(&o.seq, &o.codeSHA256, &o.name, &scopes, &expires, &o.failures); err != nil {
		return offer{}, false, err
	}
	o.expires, _ = time.Parse(time.RFC3339Nano, expires) // written by applyPair in this format
	return o, true, json.Unmarshal([]byte(scopes), &o.scopes)
}

// Pairing's refusals. Each is the same to the device: the code did not pair.
var (
	ErrNoOffer   = errors.New("remote: no pairing code is outstanding")
	ErrWrongCode = errors.New("remote: wrong pairing code")
	ErrExpired   = errors.New("remote: the pairing code expired")
)

// Pair pairs a device with the outstanding offer's code, in one transaction: it registers the
// device with the offer's name and scopes, marks the offer used, and returns the device's id and
// credential, which is shown once. A wrong code is recorded, and the MaxPairFailures-th cancels the
// offer; an expired offer is cancelled.
func Pair(ctx context.Context, s *eventstore.Store, actor, code string, now time.Time) (id, credential string, err error) {
	code = NormalizeCode(code)
	var refused error
	err = s.Update(ctx, func(tx *eventstore.Tx) error {
		o, ok, err := openOffer(ctx, tx)
		if err != nil {
			return err
		}
		switch {
		case !ok:
			refused = ErrNoOffer
			return nil
		case !now.Before(o.expires):
			refused = ErrExpired
			_, err := tx.Append(ctx, Stream, eventstore.AnyVersion, actor, PairCancelled{Offer: o.seq, Reason: "expired"})
			return err
		case subtle.ConstantTimeCompare([]byte(HashCredential(code)), []byte(o.codeSHA256)) != 1:
			refused = ErrWrongCode
			events := []eventstore.Payload{PairFailed{Offer: o.seq}}
			if o.failures+1 >= MaxPairFailures {
				events = append(events, PairCancelled{Offer: o.seq, Reason: "failures"})
			}
			_, err := tx.Append(ctx, Stream, eventstore.AnyVersion, actor, events...)
			return err
		}
		if id, credential, err = NewCredential(); err != nil {
			return err
		}
		_, err = tx.Append(ctx, Stream, eventstore.AnyVersion, actor, Registered{ID: id, Name: o.name, Scopes: o.scopes,
			CredentialSHA256: HashCredential(credential), Offer: o.seq})
		return err
	})
	if err != nil {
		return "", "", err
	}
	if refused != nil {
		return "", "", fmt.Errorf("%w", refused)
	}
	return id, credential, nil
}

// MarkUsed records that a device used the API, when its last recorded use is older than an hour.
func MarkUsed(ctx context.Context, s *eventstore.Store, d Device, now time.Time) error {
	if !d.LastUsed.IsZero() && now.Sub(d.LastUsed) < time.Hour {
		return nil
	}
	_, err := s.Append(ctx, Stream, eventstore.AnyVersion, "https/device/"+d.ID, Used{ID: d.ID})
	return err
}
