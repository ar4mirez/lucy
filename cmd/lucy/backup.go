package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const backupUsage = `Usage:
  lucy backup [--socket <path>]              take a backup now
  lucy backup ls [--socket <path>]           list the backups lucy keeps
  lucy backup --to <dir> [--socket <path>]   copy the newest backup to <dir>

lucy backs its database up once a day on its own (LUCY-OPS-003): a consistent copy taken while it
runs, into backups/ in lucy's state directory (0600 files in a 0700 directory), verified (SQLite's
integrity check and the audit chain, on the copy) and recorded. It keeps the newest 7.

--to copies the newest backup off the machine, to a directory you name: an existing directory that
only you can write, outside lucy's own directories, such as a mounted disk or share. The copy is a
new 0600 file, checked against the backup and verified there, and recorded. Paths only: lucy sends
nothing over a network.

A backup holds no credential: the vault, its keys and its passphrase are kept apart and are never in
it. Back the vault up separately (docs/runbooks/backup.md); it stays useless without its passphrase.
`

func runBackup(args []string, stdout, stderr io.Writer) int {
	cmd := "take"
	if len(args) > 0 && args[0] == "ls" {
		cmd, args = "ls", args[1:]
	}
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	to := fs.String("to", "", "")
	if code, ok := parseFlags(fs, args, backupUsage, "lucy backup --help", stdout, stderr); !ok {
		return code
	}
	if cmd == "ls" && *to != "" {
		fmt.Fprint(stderr, "error: lucy backup ls takes no --to\nhelp: run `lucy backup --help`\n")
		return 2
	}
	if *to != "" {
		abs, err := filepath.Abs(*to)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
		*to, cmd = abs, "copy"
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	wait := client.DefaultTimeout
	if cmd != "ls" {
		wait = api.BackupTimeout + client.DefaultTimeout
		c.Wait(wait)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	switch cmd {
	case "ls":
		var list api.BackupList
		if err := c.Call(ctx, api.MethodBackupList, api.NoParams{}, &list); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "dir: %s\n", list.Dir)
		if len(list.Backups) == 0 {
			fmt.Fprint(stdout, "backups[0]: none yet\n")
			return 0
		}
		fmt.Fprintf(stdout, "backups[%d]{file,at,seq,bytes}:\n", len(list.Backups))
		for _, b := range list.Backups {
			fmt.Fprintf(stdout, "  %s,%s,%d,%d\n", b.File, b.At.Format(time.RFC3339), b.Seq, b.Bytes)
		}
	case "copy":
		var res api.BackupCopyResult
		if err := c.Call(ctx, api.MethodBackupCopy, api.BackupCopyParams{To: *to}, &res); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "copied: %s\nto: %s\nverified: yes\n", res.File, res.Path)
	default:
		var b api.BackupInfo
		if err := c.Call(ctx, api.MethodBackupTake, api.NoParams{}, &b); err != nil {
			return callFailed(err, c, stderr)
		}
		fmt.Fprintf(stdout, "backup: %s\nseq: %d\nbytes: %d\nverified: yes\n", b.File, b.Seq, b.Bytes)
	}
	return 0
}
