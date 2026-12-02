package audit

import (
	"errors"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// ExportStream is where exports are recorded.
const ExportStream = "audit-export"

// ErrExportOrg refuses an export for a name that is not an org name.
var ErrExportOrg = errors.New("audit: not an org name")

// Exported records an export of the chain off the daemon (lucy audit export): the file the
// owner's directory now holds, what it covers, and the signed statement's key.
type Exported struct {
	Org        string `json:"org"`         // the org whose proof key signed it
	File       string `json:"file"`        // the export's path
	Bundle     string `json:"bundle"`      // the signed statement's path
	SHA256     string `json:"sha256"`      // the export file's digest
	Entries    int    `json:"entries"`     // how many entries it holds
	Head       string `json:"head"`        // the hash of its last entry
	ThroughSeq int64  `json:"through_seq"` // the last event it covers
	KeyID      string `json:"key_id"`
}

// EventType implements eventstore.Payload.
func (Exported) EventType() string { return "audit.exported" }

// EventVersion implements eventstore.Payload.
func (Exported) EventVersion() int { return 1 }

// Payloads returns a sample of every audit event, for an eventstore.Registry.
func Payloads() []eventstore.Payload { return []eventstore.Payload{Exported{}} }
