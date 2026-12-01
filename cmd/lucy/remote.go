package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/config"
)

const remoteUsage = `Usage:
  lucy remote add <name> <https://ip:port> --fingerprint <sha256:...> --code <code>
  lucy remote ls
  lucy --remote <name> <command> ...

Pairs this machine with a lucy daemon's remote transport (LUCY-VIEW-006) and uses it. On the
daemon's machine, lucy devices pair --name <name> prints a one-time code, where the transport
listens, and its certificate's fingerprint. Here, lucy remote add sends the code only after the
daemon's certificate matches that fingerprint, and keeps the device's credential and the pinned
fingerprint in a 0600 file under your config directory (remotes/<name>.json); the credential is
never printed. Then lucy --remote <name> runs a command that only calls the daemon's API
against that daemon, for example lucy --remote home flights, lucy --remote home questions or
lucy --remote home mcp, with the device's scopes: never admin. It refuses a command that acts on
this machine, such as status, config, runner, vault or check.
`

const devicesPairUsage = `Usage:
  lucy devices pair [--socket <path>] --name <name> [--scopes read,decide,attach-view]

Offers a one-time code that pairs one device with the remote transport: single-use, working for
5 minutes, replacing any outstanding code; 5 wrong codes cancel it. On the device, run the
lucy remote add line printed below, or enter the code in the phone page after checking that the
fingerprint it shows is the one printed here. Scopes are read, decide, steer, attach-view and
attach-input; read, decide and attach-view by default; never admin.
`

var remoteName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// savedRemote is one paired daemon, kept 0600.
type savedRemote struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint"`
	DeviceID    string `json:"device_id"`
	Credential  string `json:"credential"`
}

// remoteFile is a saved remote's path, refusing any name that could leave the remotes directory.
func remoteFile(name string) (string, error) {
	if !remoteName.MatchString(name) {
		return "", fmt.Errorf("name a remote in lower-case letters, digits and -, at most 32: %q", name)
	}
	dir, err := config.RemotesDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".json"), nil
}

func loadRemote(name string) (savedRemote, error) {
	path, err := remoteFile(name)
	if err != nil {
		return savedRemote{}, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return savedRemote{}, fmt.Errorf("no remote %q: pair it with lucy remote add", name)
	}
	if err != nil {
		return savedRemote{}, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return savedRemote{}, fmt.Errorf("%s must be a regular file only you can read (0600)", path)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- a fixed name under lucy's own config directory
	if err != nil {
		return savedRemote{}, err
	}
	var r savedRemote
	if err := json.Unmarshal(data, &r); err != nil || r.URL == "" || r.Credential == "" || r.Fingerprint == "" {
		return savedRemote{}, fmt.Errorf("%s is not a paired remote", path)
	}
	return r, nil
}

// dialRemote returns a client for a saved remote, as its paired device.
func dialRemote(name string, stderr io.Writer) (*client.Client, int) {
	r, err := loadRemote(name)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return nil, 1
	}
	return client.NewRemote(r.URL, r.Fingerprint, r.Credential, "lucy-cli", version), 0
}

func runRemote(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: lucy remote needs add or ls\nhelp: run `lucy remote --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, remoteUsage)
		return 0
	case "ls":
		return remoteLs(args[1:], stdout, stderr)
	case "add":
	default:
		fmt.Fprintf(stderr, "error: unknown remote command %q\nhelp: run `lucy remote --help`\n", args[0])
		return 2
	}
	fs := flag.NewFlagSet("remote add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fp := fs.String("fingerprint", "", "")
	code := fs.String("code", "", "")
	// The name and address come first, as the usage shows, then the flags, in any order.
	rest := args[1:]
	var pos []string
	for len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		pos, rest = append(pos, rest[0]), rest[1:]
	}
	if c, ok := parseFlagsAllowingArgs(fs, rest, remoteUsage, "lucy remote --help", stdout, stderr); !ok {
		return c
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 2 || *fp == "" || *code == "" {
		fmt.Fprint(stderr, "error: lucy remote add takes a name, the https address, --fingerprint and --code\nhelp: run `lucy remote --help`\n")
		return 2
	}
	name, base := pos[0], strings.TrimRight(pos[1], "/")
	if u, err := url.Parse(base); err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil {
		fmt.Fprint(stderr, "error: the address is https://ip:port, as lucy devices pair printed it\n")
		return 2
	}
	if !strings.HasPrefix(*fp, "sha256:") || len(*fp) != 7+64 {
		fmt.Fprint(stderr, "error: the fingerprint is sha256: and 64 hex digits, as lucy devices pair printed it\n")
		return 2
	}
	path, err := remoteFile(name)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	if _, err := os.Lstat(path); err == nil {
		fmt.Fprintf(stderr, "error: a remote named %s exists already: choose another name\n", name)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	p, err := client.Pair(ctx, base, *fp, *code)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: check the address and fingerprint against lucy devices pair, and ask for a new code if it expired\n", err)
		return 1
	}
	data, err := json.MarshalIndent(savedRemote{URL: base, Fingerprint: *fp, DeviceID: p.DeviceID, Credential: p.Credential}, "", "  ")
	if err == nil {
		err = writePrivate(path, data)
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: paired as %s, but the credential could not be kept: %v\nhelp: revoke %s on the daemon with lucy devices revoke, then pair again\n", p.DeviceID, err, p.DeviceID)
		return 1
	}
	scopes := make([]string, len(p.Scopes))
	for i, s := range p.Scopes {
		scopes[i] = string(s)
	}
	fmt.Fprintf(stdout, "paired: %s as device %s (%s)\nscopes: %s\nhelp: run `lucy --remote %s flights`\n", name, p.DeviceID, untrusted(p.Name),
		strings.Join(scopes, " "), name)
	return 0
}

// writePrivate writes data to a new file at path, 0600, in a 0700 directory, refusing to replace
// anything there.
func writePrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- a fixed name under lucy's own config directory
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close() // the write error is the one to report
		return err
	}
	return f.Close()
}

func remoteLs(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprint(stderr, "error: lucy remote ls takes no arguments\nhelp: run `lucy remote --help`\n")
		return 2
	}
	dir, err := config.RemotesDir()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	var names []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok && remoteName.MatchString(n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		fmt.Fprint(stdout, "remotes[0]: none paired\n")
		return 0
	}
	fmt.Fprintf(stdout, "remotes[%d]{name,url,device,fingerprint}:\n", len(names))
	for _, n := range names {
		r, err := loadRemote(n)
		if err != nil {
			fmt.Fprintf(stdout, "  %s,,,%s\n", n, csv(err.Error()))
			continue
		}
		fmt.Fprintf(stdout, "  %s,%s,%s,%s\n", n, csv(r.URL), r.DeviceID, r.Fingerprint)
	}
	return 0
}

// runDevicesPair offers a pairing code, as the owner on this machine.
func runDevicesPair(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("devices pair", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	name := fs.String("name", "", "")
	scopesFlag := fs.String("scopes", "", "")
	if code, ok := parseFlags(fs, args, devicesPairUsage, "lucy devices pair --help", stdout, stderr); !ok {
		return code
	}
	if *name == "" {
		fmt.Fprint(stderr, "error: lucy devices pair needs --name\nhelp: run `lucy devices pair --help`\n")
		return 2
	}
	var scopes []api.Scope
	for _, s := range strings.Split(*scopesFlag, ",") {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, api.Scope(s))
		}
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var offer api.PairOffer
	if err := c.Call(ctx, api.MethodPairOffer, api.PairOfferParams{Name: *name, Scopes: scopes}, &offer); err != nil {
		return callFailed(err, c, stderr)
	}
	ss := make([]string, len(offer.Scopes))
	for i, s := range offer.Scopes {
		ss[i] = string(s)
	}
	fmt.Fprintf(stdout, "code: %s\nexpires: %s (in %s)\nname: %s\nscopes: %s\nfingerprint: %s\nlisten: %s\n", offer.Code,
		offer.Expires.Local().Format(time.RFC3339), time.Until(offer.Expires).Round(time.Second), untrusted(offer.Name), strings.Join(ss, " "),
		offer.Fingerprint, strings.Join(offer.Listen, ", "))
	if len(offer.Listen) > 0 {
		fmt.Fprintf(stdout, "help: on the device, run `lucy remote add <name> https://%s --fingerprint %s --code %s`\n", offer.Listen[0], offer.Fingerprint, offer.Code)
	}
	fmt.Fprint(stdout, "help: in a browser, check that the page shows this fingerprint before you enter the code\n")
	return 0
}
