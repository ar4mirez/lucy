package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/proof"
)

const auditUsage = `Usage:
  lucy audit verify [--socket <path>]                            verify the running daemon's chain
  lucy audit export --org <org> --to <dir> [--socket <path>]     export it, signed, off the machine
  lucy audit verify --file <export> [--bundle <file> --key <public-key>]   verify an export, offline

lucy records every event as an audit entry in the ai-sdlc wire format, hash-chained with
RFC 8785 canonical JSON and SHA-256 (schemaVersion 2). verify recomputes every hash, checks
each entry links to the one before it and that each entry matches its event.

export writes the chain, verified against the events as it is written, one entry per line, to a
new 0600 file in a directory you name (an existing directory only you can write, outside lucy's
own directories, as lucy backup --to; a relative path is made absolute), and beside it
<file>.sigstore.json: an in-toto statement about the file (its SHA-256, entries and head) signed
by the org's gateway with the org's proof key. The org's gateway must be running.

verify --file checks an export with no daemon: every hash and link of the chain, from the file
alone. With --bundle and --key it also checks the signature and that the statement names this
very file; --key is the org's public key as lucy proof key ls prints it, taken from a lucy you
trust, never from beside the export. Record the head an export reports: a later export of the
same daemon holds the same entries before it.
Exits 0 when everything checked verifies, 1 when anything is broken or cannot be read.
`

func runAudit(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: missing subcommand\nhelp: run `lucy audit --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, auditUsage)
		return 0
	case "verify":
		return runAuditVerify(args[1:], stdout, stderr)
	case "export":
		return runAuditExport(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown audit subcommand %q\nhelp: run `lucy audit --help`\n", args[0])
		return 2
	}
}

func runAuditVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	file := fs.String("file", "", "")
	bundle := fs.String("bundle", "", "")
	key := fs.String("key", "", "")
	if code, ok := parseFlags(fs, args, auditUsage, "lucy audit --help", stdout, stderr); !ok {
		return code
	}
	if *file != "" || *bundle != "" || *key != "" {
		if *file == "" || *sock != "" || (*bundle == "") != (*key == "") {
			fmt.Fprint(stderr, "error: --file verifies an export offline, with --bundle and --key together or neither, and no --socket\nhelp: run `lucy audit --help`\n")
			return 2
		}
		return verifyExport(*file, *bundle, *key, stdout, stderr)
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), api.AuditVerifyTimeout+client.DefaultTimeout)
	defer cancel()
	rep, err := c.VerifyAudit(ctx)
	if err != nil {
		return callFailed(err, c, stderr)
	}
	if !rep.Verified {
		fmt.Fprintf(stdout, "audit: broken\nverified_entries: %d\nbroken_at_seq: %d\nreason: %s\n", rep.Entries, rep.BrokenAtSeq, rep.Reason)
		fmt.Fprint(stdout, "help: the event log or the audit table was changed outside lucy; keep the database file for inspection\n")
		return 1
	}
	fmt.Fprintf(stdout, "audit: verified\nentries: %d\nhead: %s\n", rep.Entries, rep.Head)
	return 0
}

func runAuditExport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	org := fs.String("org", "", "")
	to := fs.String("to", "", "")
	if code, ok := parseFlags(fs, args, auditUsage, "lucy audit --help", stdout, stderr); !ok {
		return code
	}
	if *org == "" || *to == "" {
		fmt.Fprint(stderr, "error: lucy audit export needs --org and --to\nhelp: run `lucy audit --help`\n")
		return 2
	}
	dir, err := filepath.Abs(*to)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	wait := api.BackupTimeout + client.DefaultTimeout
	c.Wait(wait)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var res api.AuditExportResult
	if err := c.Call(ctx, api.MethodAuditExport, api.AuditExportParams{Org: *org, To: dir}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "file: %s\nbundle: %s\nsha256: %s\nentries: %d\nhead: %s\nthrough_seq: %d\nkey_id: %s\n",
		untrusted(res.File), untrusted(res.Bundle), res.SHA256, res.Entries, res.Head, res.ThroughSeq, res.KeyID)
	fmt.Fprintf(stdout, "help: verify it anywhere with `lucy audit verify --file <file> --bundle <bundle> --key <public-key>`; the key is %s in `lucy proof key ls %s`\n",
		res.KeyID, *org)
	return 0
}

// verifyExport checks an export offline: the chain from the file alone, and with a bundle and a
// public key the signed statement about that file.
func verifyExport(file, bundle, key string, stdout, stderr io.Writer) int {
	f, err := os.Open(file) // #nosec G304 -- the export file the user names, only read
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer f.Close() //nolint:errcheck // read-only
	h := sha256.New()
	rep, err := audit.VerifyJSONL(io.TeeReader(f, h))
	if err != nil {
		fmt.Fprintf(stdout, "audit: broken\nreason: %s\n", untrusted(err.Error()))
		return 1
	}
	sum := hex.EncodeToString(h.Sum(nil))
	fmt.Fprintf(stdout, "audit: verified\nentries: %d\nhead: %s\nsha256: %s\n", rep.Entries, rep.Head, sum)
	if bundle == "" {
		fmt.Fprint(stdout, "signature: not checked\nhelp: add --bundle and --key to check who signed it\n")
		return 0
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		fmt.Fprint(stderr, "error: --key is not a base64 Ed25519 public key\nhelp: copy it from `lucy proof key ls <org>`\n")
		return 2
	}
	raw, err := os.ReadFile(bundle) // #nosec G304 -- the bundle file the user names, only read
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	id := proof.KeyID(pub)
	st, err := proof.VerifyAudit(raw, map[string]proof.Key{id: {ID: id, Public: pub}})
	switch {
	case err != nil:
		fmt.Fprintf(stdout, "signature: broken\nreason: %v\n", err)
		return 1
	case st.Subject[0].Digest["sha256"] != sum:
		fmt.Fprint(stdout, "signature: broken\nreason: the signed statement is about another file: its SHA-256 differs\n")
		return 1
	case st.Predicate.Entries != rep.Entries || st.Predicate.Head != rep.Head:
		fmt.Fprint(stdout, "signature: broken\nreason: the signed statement names another chain: its entries or head differ\n")
		return 1
	}
	fmt.Fprintf(stdout, "signature: verified\norg: %s\nkey_id: %s\nthrough_seq: %d\nsigned: %s\n", untrusted(st.Predicate.Org), id,
		st.Predicate.ThroughSeq, untrusted(st.Predicate.Signed))
	return 0
}
