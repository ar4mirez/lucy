package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/proof"
	"github.com/ar4mirez/lucy/internal/runner"
)

// auditExports writes signed exports of the audit chain off the machine (audit.export): the chain,
// verified against the events as it is written, to a new 0600 file in a directory the owner names
// (backup.copy's rules), and beside it a Sigstore bundle of an in-toto statement about that file
// signed by an org's gateway with its proof key. One export runs at a time.
type auditExports struct {
	store  *eventstore.Store
	own    []string // lucy's own directories, where an export is refused
	proofs *proofs
	now    func() time.Time
	mu     sync.Mutex
}

// Export implements server.AuditExporter.
func (a *auditExports) Export(ctx context.Context, org, to, actor string) (audit.Exported, error) {
	if !runner.ValidOrg(org) {
		return audit.Exported{}, fmt.Errorf("%w: %q", audit.ErrExportOrg, org)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.proofs == nil {
		return audit.Exported{}, errors.New("daemon: no gateway can sign an export: this daemon signs no proofs")
	}
	dir, g, err := backup.Destination(to, a.own)
	if err != nil {
		return audit.Exported{}, err
	}
	now := a.now().UTC()
	name := "lucy-audit-" + now.Format("20060102T150405Z") + ".jsonl"
	file := filepath.Join(dir, name)
	sum, rep, through, err := writeExport(ctx, a.store, g, dir, name)
	if err != nil {
		return audit.Exported{}, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = g.RemoveAll(file) // lucy's own new export, through the guard: the export failed
		}
	}()
	raw, keyID, err := a.proofs.signStatement(ctx, org, func(keyID string) ([]byte, error) {
		return proof.AuditPayload(proof.NewAuditStatement(name, sum, proof.AuditPredicate{Org: org, Entries: rep.Entries, Head: rep.Head,
			ThroughSeq: through, KeyID: keyID, Signed: now.Format(time.RFC3339)}))
	})
	if err != nil {
		return audit.Exported{}, fmt.Errorf("daemon: the org's gateway did not sign the export: %w", err)
	}
	bundle := file + ".sigstore.json"
	bf, err := backup.CreatePrivate(g, dir, filepath.Base(bundle))
	if err != nil {
		return audit.Exported{}, err
	}
	if err := closeSynced(bf, raw); err != nil {
		_ = g.RemoveAll(bundle) // lucy's own new bundle, through the guard
		return audit.Exported{}, err
	}
	x := audit.Exported{Org: org, File: file, Bundle: bundle, SHA256: sum, Entries: rep.Entries, Head: rep.Head, ThroughSeq: through, KeyID: keyID}
	if _, err := a.store.Append(ctx, audit.ExportStream, eventstore.AnyVersion, actor, x); err != nil {
		_ = g.RemoveAll(bundle) // the export is not recorded, so it is not kept
		return audit.Exported{}, err
	}
	keep = true
	return x, nil
}

// writeExport writes the verified chain to name, a new private file in dir, and returns its
// SHA-256, the chain's report and the last event it covers. A failed export leaves nothing.
func writeExport(ctx context.Context, store *eventstore.Store, g *pathguard.Guard, dir, name string) (string, audit.Report, int64, error) {
	f, err := backup.CreatePrivate(g, dir, name)
	if err != nil {
		return "", audit.Report{}, 0, err
	}
	h := sha256.New()
	w := bufio.NewWriter(io.MultiWriter(f, h))
	rep, through, err := audit.Export(ctx, store, w)
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = closeSynced(f, nil)
	} else {
		_ = f.Close() // the export's error is the one to report
	}
	if err != nil {
		_ = g.RemoveAll(filepath.Join(dir, name)) // lucy's own new export, through the guard
		return "", audit.Report{}, 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), rep, through, nil
}

// closeSynced writes data to f, flushes it to disk and closes it.
func closeSynced(f *os.File, data []byte) error {
	if len(data) > 0 {
		if _, err := f.Write(data); err != nil {
			_ = f.Close() // the write error is the one to report
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close() // the sync error is the one to report
		return err
	}
	return f.Close()
}
