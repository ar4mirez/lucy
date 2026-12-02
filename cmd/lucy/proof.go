package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/proof"
)

const proofUsage = `Usage:
  lucy proof show [--socket <path>] <org>/<run>
  lucy proof verify [--socket <path>] --org <org> <bundle-file>
  lucy proof key ls [--socket <path>] <org>
  lucy proof key revoke [--socket <path>] <org> <key-id> [<reason>...]

Each push lucy clears has a signed proof: an in-toto statement about the commit, made from the
daemon's own records (the checks a runner recorded, the review, the push decision and its gates),
in a DSSE envelope signed by the org's gateway with the org's Ed25519 key from its vault, as a
Sigstore bundle. No network is involved: the bundle names its key by id, with no certificate and no
transparency log entry, and verifies offline with the org's recorded public key.

  show         prints a run's latest proof's bundle, and whether it verifies now.
  verify       verifies a bundle file offline against the org's recorded keys, and prints what it
               proves.
  key ls       lists every key the org's gateway ever signed with, and whether it is revoked.
  key revoke   revokes a key (owner only): it signs no new proof, and the proofs it signed count
               for nothing. Until key rotation exists, the org's pushes then hold.
`

func runProof(args []string, stdout, stderr io.Writer) int {
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd == "key" && len(args) > 1 && (args[1] == "ls" || args[1] == "revoke") {
		cmd, args = "key "+args[1], args[1:]
	}
	switch cmd {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, proofUsage)
		return 0
	case "show", "verify", "key ls", "key revoke":
	default:
		fmt.Fprint(stderr, "error: lucy proof needs show, verify, key ls or key revoke\nhelp: run `lucy proof --help`\n")
		return 2
	}
	fs := flag.NewFlagSet("proof "+cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	org := fs.String("org", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], proofUsage, "lucy proof --help", stdout, stderr); !ok {
		return code
	}
	want := map[string]bool{"show": fs.NArg() == 1, "verify": fs.NArg() == 1 && *org != "", "key ls": fs.NArg() == 1, "key revoke": fs.NArg() >= 2}
	if !want[cmd] {
		fmt.Fprintf(stderr, "error: lucy proof %s: wrong arguments\nhelp: run `lucy proof --help`\n", cmd)
		return 2
	}
	o, run, ok := strings.Cut(fs.Arg(0), "/")
	if cmd == "show" && (!ok || o == "" || run == "") {
		fmt.Fprint(stderr, "error: name the run as <org>/<run>\nhelp: run `lucy proof --help`\n")
		return 2
	}
	var bundle []byte
	if cmd == "verify" {
		var err error
		if bundle, err = readBounded(fs.Arg(0), proof.MaxPayload*2); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	switch cmd {
	case "show":
		var p api.ProofInfo
		if err := c.Call(ctx, api.MethodProofShow, api.ProofShowParams{Org: o, Run: run}, &p); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "run: %s\ncommit: %s\nkind: %s\nkey: %s\ndecision: %d\nverified: %t\n", untrusted(p.Run), p.Commit, cmp.Or(p.Kind, "-"), p.KeyID, p.Decision, p.Verified)
		if p.Why != "" {
			fmt.Fprintf(stdout, "why: %s\n", p.Why)
		}
		fmt.Fprintf(stdout, "bundle: %s\n", p.Bundle)
	case "verify":
		var ks api.ProofKeys
		if err := c.Call(ctx, api.MethodProofKeys, api.ProofKeysParams{Org: *org}, &ks); err != nil {
			return callFailed(err, c, stderr)
		}
		keys := map[string]proof.Key{}
		for _, k := range ks.Keys {
			pub, err := base64.StdEncoding.DecodeString(k.PublicKey)
			if err != nil {
				continue
			}
			keys[k.KeyID] = proof.Key{ID: k.KeyID, Public: ed25519.PublicKey(pub), Revoked: k.Revoked}
		}
		st, err := proof.Verify(bundle, keys)
		if err != nil {
			fmt.Fprintf(stdout, "verified: false\nwhy: %v\n", err)
			return 1
		}
		p := st.Predicate
		fmt.Fprintf(stdout, "verified: true\nkind: %s\ncommit: %s\nrepo: %s\nrun: %s\nbranch: %s\nkey: %s\ndecision: %d\nreview: %d blockers, %d majors, %d minors\nsigned: %s\n",
			untrusted(p.ProofKind()), st.Commit(), untrusted(st.Subject[0].Name), untrusted(p.Run), untrusted(p.Branch), p.KeyID, p.Decision, p.Review.Blockers, p.Review.Majors, p.Review.Minors, p.Signed)
	case "key ls":
		var ks api.ProofKeys
		if err := c.Call(ctx, api.MethodProofKeys, api.ProofKeysParams{Org: fs.Arg(0)}, &ks); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "keys[%d]{key_id,public_key,revoked,reason}:\n", len(ks.Keys))
		for _, k := range ks.Keys {
			fmt.Fprintf(stdout, "  %s,%s,%t,%s\n", k.KeyID, k.PublicKey, k.Revoked, csv(untrusted(k.Reason)))
		}
	case "key revoke":
		var k api.ProofKeyInfo
		p := api.ProofRevokeParams{Org: fs.Arg(0), KeyID: fs.Arg(1), Reason: strings.Join(fs.Args()[2:], " ")}
		if err := c.Call(ctx, api.MethodProofRevoke, p, &k); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "revoked: %s\n", k.KeyID)
	}
	return 0
}

// readBounded reads a file of at most max bytes.
func readBounded(path string, max int) ([]byte, error) {
	f, err := os.Open( // #nosec G703 -- the owner names the bundle file to verify; it is only read
		path, // #nosec G304 -- the owner names the bundle file to verify; it is only read
	)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, fmt.Errorf("%s is over %d bytes: not a lucy proof bundle", path, max)
	}
	return b, nil
}
