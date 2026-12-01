package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/vault"
)

const vaultUsage = `Usage:
  lucy vault set [--dir <dir>] [--socket <path>] [--passphrase-file <file>] --org <org> <name>
                                                                      the value is read from stdin
  lucy vault ls  [--dir <dir>] --org <org>
  lucy vault rm  [--dir <dir>] [--socket <path>] --org <org> <name>

The per-org credential vault: credentials encrypted at rest with a key per org, read only by
that org's credential gateway (` + "`lucy gateway`" + `). A route's credential is the name it
has here.

  set   stores a credential, replacing one of the same name. Its value comes from stdin, never
        an argument or the environment, so it is in no shell history or process list; pipe it in
        (for example from your password manager). lucy refuses to read it from a terminal, where
        it would show as you type. One trailing newline is dropped.
  ls    lists the org's credentials by name and when each was set; never a value.
  rm    deletes one credential.

Every set and rm is recorded in the daemon's audit chain, by name only, before the vault is touched
and again once it is done or has failed; with no daemon running the change is refused.

The vault is vault/ in lucy's data directory by default: keys/ holds each org's key, orgs/ the
sealed credentials, all only its owner can open.

Each org's key is itself sealed under a key derived from the vault passphrase (PBKDF2-HMAC-SHA256
with a random salt), which lucy never stores: without it nothing in the vault opens. set and
lucy gateway need it; ls and rm do not. lucy reads it from --passphrase-file <file>, a file only
its owner can read (0400) outside the vault and lucy's data directory (under systemd, for
example, --passphrase-file ${CREDENTIALS_DIRECTORY}/lucy-vault); or else asks for it once on
the terminal, with echo off. Never from an argument or the environment. The
passphrase is 12 to 1024 bytes; one trailing newline in the file is dropped. The first set on a
new vault, or on one made before keys were wrapped, sets the passphrase (asked twice on a
terminal) and wraps every key there is; after that a key not wrapped is refused. A lost
passphrase cannot be recovered: keep it in your password manager.
`

// stdin and stdinIsTerminal are the command's input; tests replace them.
var (
	stdin           io.Reader = os.Stdin
	stdinIsTerminal           = func() bool {
		fi, err := os.Stdin.Stat()
		return err == nil && fi.Mode()&os.ModeCharDevice != 0
	}
)

// defaultVaultDir is vault/ in lucy's data directory.
func defaultVaultDir() (string, error) {
	data, err := eventstore.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "vault"), nil
}

// openVault opens the vault in dir (defaultVaultDir when empty) and returns it with its absolute
// directory.
func openVault(dir string) (*vault.Vault, string, error) {
	if dir == "" {
		var err error
		if dir, err = defaultVaultDir(); err != nil {
			return nil, "", err
		}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", err
	}
	v, err := vault.Open(dir)
	return v, dir, err
}

func runVault(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: lucy vault needs set, ls or rm\nhelp: run `lucy vault --help`\n")
		return 2
	}
	sub := args[0]
	switch sub {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, vaultUsage)
		return 0
	case "set", "ls", "rm":
	default:
		fmt.Fprintf(stderr, "error: unknown vault command %q\nhelp: run `lucy vault --help`\n", sub)
		return 2
	}
	fs := flag.NewFlagSet("vault "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "")
	org := fs.String("org", "", "")
	sock := fs.String("socket", "", "")
	passFile := fs.String("passphrase-file", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], vaultUsage, "lucy vault --help", stdout, stderr); !ok {
		return code
	}
	want := map[string]int{"set": 1, "ls": 0, "rm": 1}[sub]
	if *org == "" || fs.NArg() != want {
		fmt.Fprintf(stderr, "error: lucy vault %s needs --org%s\nhelp: run `lucy vault --help`\n", sub,
			map[bool]string{true: " and a credential name", false: ""}[want == 1])
		return 2
	}
	if e := vault.CheckLabel(*org); e != "" {
		fmt.Fprintf(stderr, "error: --org %q %s\nhelp: run `lucy vault --help`\n", *org, e)
		return 2
	}
	name := fs.Arg(0)
	if want == 1 {
		if e := vault.CheckLabel(name); e != "" {
			fmt.Fprintf(stderr, "error: the credential name %q %s\nhelp: run `lucy vault --help`\n", name, e)
			return 2
		}
	}
	var value []byte
	if sub == "set" {
		if stdinIsTerminal() {
			fmt.Fprint(stderr, "error: lucy vault set reads the value from stdin, not a terminal, where it would show as you type\nhelp: pipe it in, for example `<your password manager> | lucy vault set --org <org> <name>`\n")
			return 2
		}
		var err error
		if value, err = io.ReadAll(io.LimitReader(stdin, vault.MaxValueBytes+3)); err != nil {
			fmt.Fprintf(stderr, "error: reading the value: %v\n", err)
			return 1
		}
		defer clear(value)
		value = bytes.TrimSuffix(value, []byte("\n"))
		value = bytes.TrimSuffix(value, []byte("\r"))
		if len(value) == 0 || len(value) > vault.MaxValueBytes {
			fmt.Fprintf(stderr, "error: a credential is 1 to %d bytes\nhelp: pipe the value in on stdin\n", vault.MaxValueBytes)
			return 2
		}
	}
	v, vdir, err := openVault(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer v.Close()
	switch sub {
	case "set":
		// Unlocked as part of the recorded change: the first unlock of a vault sets its passphrase
		// and wraps its keys, which nothing does without a record, and a wrong passphrase is
		// recorded as a failed change.
		set := func() error {
			if err := unlockVault(v, *passFile, vdir); err != nil {
				return err
			}
			return v.Set(*org, name, value)
		}
		return recordedChange(*sock, *org, name, vault.OpSet, set,
			fmt.Sprintf("set: %s/%s\n", *org, name), stdout, stderr)
	case "ls":
		entries, err := v.Names(*org)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if len(entries) == 0 {
			fmt.Fprintf(stdout, "credentials[0]: %s holds none\n", *org)
			return 0
		}
		fmt.Fprintf(stdout, "credentials[%d]{name,updated}:\n", len(entries))
		for _, e := range entries {
			fmt.Fprintf(stdout, "  %s,%s\n", e.Name, e.Updated.Format(time.RFC3339))
		}
	case "rm":
		return recordedChange(*sock, *org, name, vault.OpRemove, func() error { return v.Remove(*org, name) },
			fmt.Sprintf("removed: %s/%s\n", *org, name), stdout, stderr)
	}
	return 0
}

// recordedChange makes one change to the vault, recorded in the daemon's audit chain before
// (requested) and after (applied, or failed with the kind of error only), by name only. When the daemon cannot record the
// request, nothing is changed.
func recordedChange(sock, org, name, op string, change func() error, done string, stdout, stderr io.Writer) int {
	c, code := dial(sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	record := func(phase, why string) error {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		_, err := c.VaultRecord(ctx, api.VaultRecordParams{Org: org, Name: name, Op: op, Phase: phase, Error: why})
		return err
	}
	if err := record(vault.PhaseRequested, ""); err != nil {
		fmt.Fprint(stderr, "error: the change was not made: lucy records every vault change in the audit chain first, and could not\n")
		return callFailed(err, c, stderr)
	}
	if err := change(); err != nil {
		if rerr := record(vault.PhaseFailed, vault.FailureReason(err)); rerr != nil {
			fmt.Fprintf(stderr, "error: %v\nerror: the failure could not be recorded either: %v\n", err, rerr)
			return 1
		}
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := record(vault.PhaseApplied, ""); err != nil {
		fmt.Fprintf(stderr, "error: the change was made, but recording it failed: %v\nhelp: its request is recorded; check `lucy events`\n", err)
		return 1
	}
	fmt.Fprint(stdout, done)
	return 0
}

// orgVault gives a gateway its own org's credentials and nobody else's.
type orgVault struct {
	v   *vault.Vault
	org string
}

func (o orgVault) Credential(ctx context.Context, org, name string) ([]byte, error) {
	if org != o.org {
		return nil, fmt.Errorf("vault: the %s gateway asked for org %s's credential", o.org, org)
	}
	return o.v.Credential(ctx, org, name)
}

// ProofKey implements gateway.Signer: only this gateway's org's key.
func (o orgVault) ProofKey(org string) (ed25519.PrivateKey, error) {
	if org != o.org {
		return nil, fmt.Errorf("vault: the %s gateway asked for org %s's proof key", o.org, org)
	}
	return o.v.ProofKey(org)
}
