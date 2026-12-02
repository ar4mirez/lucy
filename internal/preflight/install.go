package preflight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// Tool is one row of lucy's pinned manifest (LUCY-OPS-001, D8): what lucy installs through mise, in
// lucy's own space, at exactly this version. Raising a pin is a pull request.
type Tool struct {
	Name     string   `json:"name"`               // lucy's name for it
	Mise     string   `json:"mise"`               // mise's name for it
	Version  string   `json:"version"`            // exact
	Bins     []string `json:"bins"`               // the programs lucy links into its bin directory
	Optional bool     `json:"optional,omitempty"` // installed only when asked for
	Needs    string   `json:"needs,omitempty"`    // another tool it needs, by Name
	// Awaiting, when set, says which release lucy waits for: no version is pinned yet, so lucy
	// installs and links none and accepts none, whatever is installed.
	Awaiting string `json:"awaiting,omitempty"`
}

// BerthAwaiting is the berth release lucy waits for (D16): the first one carrying berth#216's
// supervised processes, socket mounts, tool pins and placement keys. berth 0.13.0, the latest
// release, does not carry them, so no berth version is pinned: lucy's berth contract excerpt is
// berth main's at a named commit for now.
const BerthAwaiting = "the first berth release carrying berth#216 (supervised processes, socket mounts, tool pins and placement keys); berth 0.13.0, the latest, does not"

// Manifest is lucy's pinned toolchain, in install order. OS prerequisites (git, a container
// runtime) and mise itself are checked by lucy preflight --check, never installed.
var Manifest = []Tool{
	// No berth release is pinned until one carries berth#216 (BerthAwaiting, D16).
	{Name: "berth", Mise: "github:ar4mirez/berth", Bins: []string{"berth"}, Awaiting: BerthAwaiting},
	{Name: "claude-code", Mise: "claude", Version: claudecode.Pinned, Bins: []string{"claude"}},
	{Name: "node", Mise: "node", Version: "26.13.1", Bins: []string{"node", "npm", "npx"}, Optional: true},
	{Name: "gh-axi", Mise: "npm:gh-axi", Version: "0.1.52", Bins: []string{"gh-axi"}, Optional: true, Needs: "node"},
	{Name: "chrome-devtools-axi", Mise: "npm:chrome-devtools-axi", Version: "0.1.46", Bins: []string{"chrome-devtools-axi"}, Optional: true, Needs: "node"},
	{Name: "lavish-axi", Mise: "npm:lavish-axi", Version: "0.1.98", Bins: []string{"lavish-axi"}, Optional: true, Needs: "node"},
}

// ErrUnknownTool refuses an optional tool the manifest does not name.
var ErrUnknownTool = errors.New("not an optional tool in lucy's manifest")

// Optional names the manifest's optional tools.
func Optional() []string {
	var out []string
	for _, t := range Manifest {
		if t.Optional {
			out = append(out, t.Name)
		}
	}
	return out
}

// Select returns the manifest rows to install, in manifest order: every required one, the optional
// ones named in with, and what those need.
func Select(with []string) ([]Tool, error) {
	want := map[string]bool{}
	for _, w := range with {
		w = strings.TrimSpace(w)
		if w == "" {
			continue
		}
		i := slices.IndexFunc(Manifest, func(t Tool) bool { return t.Name == w && t.Optional })
		if i < 0 {
			return nil, fmt.Errorf("%q: %w (optional tools: %s)", w, ErrUnknownTool, strings.Join(Optional(), ", "))
		}
		want[w] = true
		if n := Manifest[i].Needs; n != "" {
			want[n] = true
		}
	}
	var out []Tool
	for _, t := range Manifest {
		if !t.Optional || want[t.Name] {
			out = append(out, t)
		}
	}
	return out, nil
}

// SelectInstalled returns the manifest rows a repair keeps up: every required one, and the
// optional ones lucy's space already has some version of.
func SelectInstalled(installed map[string][]string) []Tool {
	var out []Tool
	for _, t := range Manifest {
		if !t.Optional || len(installed[t.Mise]) > 0 {
			out = append(out, t)
		}
	}
	return out
}

// Space is lucy's own mise space, under lucy's data directory: mise's data, config, cache and state
// all live there, so lucy never reads or changes the user's mise config or shell files.
type Space struct {
	Home string // <data>/mise
	Bin  string // <data>/bin: a link to each installed program
}

// SpaceIn is the space under lucy's data directory.
func SpaceIn(data string) Space {
	return Space{Home: filepath.Join(data, "mise"), Bin: filepath.Join(data, "bin")}
}

// ConfigFile is lucy's mise config: the selected pins, written by lucy.
func (s Space) ConfigFile() string { return filepath.Join(s.Home, "config", "config.toml") }

// Env is the environment mise runs in: every directory it reads or writes is in the space, it reads
// no global, system or project config, and it looks for none above the space.
func (s Space) Env(path, home string) []string {
	return []string{
		"PATH=" + filepath.Join(s.Home, "data", "shims") + string(os.PathListSeparator) + path, "HOME=" + home, "LANG=C", "LC_ALL=C",
		"MISE_DATA_DIR=" + filepath.Join(s.Home, "data"),
		"MISE_CACHE_DIR=" + filepath.Join(s.Home, "cache"),
		"MISE_STATE_DIR=" + filepath.Join(s.Home, "state"),
		"MISE_CONFIG_DIR=" + filepath.Join(s.Home, "config"),
		"MISE_GLOBAL_CONFIG_FILE=" + s.ConfigFile(),
		"MISE_SYSTEM_CONFIG_FILE=" + filepath.Join(s.Home, "config", "system.toml"),
		"MISE_CEILING_PATHS=" + s.Home,
		"MISE_YES=1",
	}
}

// Mise runs mise in lucy's space. Run executes mise with env, from dir (the space), no shell.
type Mise struct {
	Space Space
	Run   func(ctx context.Context, env []string, dir string, args ...string) (string, error)
	Path  string // the PATH mise and the installs it runs see, after the space's shims
	Home  string
}

func (m Mise) run(ctx context.Context, args ...string) (string, error) {
	return m.Run(ctx, m.Space.Env(m.Path, m.Home), m.Space.Home, args...)
}

// Installed lists the versions installed in lucy's space by mise name; empty when the space does
// not exist yet.
func (m Mise) Installed(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	if _, err := os.Stat(m.Space.Home); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	raw, err := m.run(ctx, "ls", "--installed", "--json")
	if err != nil {
		return nil, fmt.Errorf("mise ls in lucy's space: %w: %s", err, firstLine(raw))
	}
	var ls map[string][]struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(raw), &ls); err != nil {
		return nil, fmt.Errorf("mise ls in lucy's space: %w", err)
	}
	for k, vs := range ls {
		for _, v := range vs {
			out[k] = append(out[k], v.Version)
		}
	}
	return out, nil
}

// Step is one tool in the plan: "install" when lucy's space lacks its pinned version, "link" when
// the space has it but one of its programs in bin is missing or is not lucy's link to that version's
// program, "awaiting" when no version can be pinned yet (Tool.Awaiting), else "present".
type Step struct {
	Tool   Tool     `json:"tool"`
	Action string   `json:"action"`
	Have   []string `json:"have,omitempty"` // the versions the space has
}

// Plan says, for each tool, whether lucy's space has its pinned version and bin links it. It
// changes nothing.
func Plan(ctx context.Context, m Mise, tools []Tool) ([]Step, error) {
	installed, err := m.Installed(ctx)
	if err != nil {
		return nil, err
	}
	var out []Step
	for _, t := range tools {
		s := Step{Tool: t, Action: "install", Have: installed[t.Mise]}
		if t.Awaiting != "" {
			s.Action = "awaiting" // nothing to install or link until its release exists
			out = append(out, s)
			continue
		}
		if slices.Contains(s.Have, t.Version) {
			s.Action = "link"
			if m.Linked(ctx, t) {
				s.Action = "present"
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Linked reports whether each of t's programs in bin is lucy's link to that program in t's pinned
// version, and runs: the rule lucy preflight plans by and lucy preflight --check checks by.
func (m Mise) Linked(ctx context.Context, t Tool) bool {
	for _, bin := range t.Bins {
		target, err := m.which(ctx, t, bin)
		if err != nil {
			return false
		}
		p, ok := m.Space.Program(bin)
		if !ok {
			return false
		}
		if have, err := os.Readlink(p); err != nil || have != target {
			return false
		}
	}
	return true
}

// which is the path of bin in the pinned version of t in lucy's space.
func (m Mise) which(ctx context.Context, t Tool, bin string) (string, error) {
	out, err := m.run(ctx, "which", "--tool", t.Mise+"@"+t.Version, bin)
	target := strings.TrimSpace(out)
	if err != nil || !filepath.IsAbs(target) {
		return "", fmt.Errorf("finding %s in lucy's space: %v: %s", bin, err, lastLine(out))
	}
	return target, nil
}

// Program is lucy's link to name in its bin directory, when there is one to a program that runs.
func (s Space) Program(name string) (string, bool) {
	if s.Bin == "" || name == "" || name != filepath.Base(name) {
		return "", false
	}
	p := filepath.Join(s.Bin, name)
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		return "", false
	}
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	return p, true
}

// Installation records one install in lucy's preflight log.
type Installation struct {
	At      time.Time `json:"at"`
	Tool    string    `json:"tool"`
	Mise    string    `json:"mise"`
	Version string    `json:"version"`
	Result  string    `json:"result"` // "installed", or why not
}

// StepError is Apply's failure at one tool's step: its install, or linking its programs. Done
// lists the tools whose step Apply finished in that phase before it: installed, or linked.
type StepError struct {
	Tool string
	Done []string
	Err  error
}

func (e *StepError) Error() string { return e.Err.Error() }
func (e *StepError) Unwrap() error { return e.Err }

// Apply carries out a plan: it writes lucy's mise config with the plan's pins, installs each tool
// the plan marks, in order, appending each outcome to log, and links the programs of each tool it
// installed or the plan marks "link" into the space's bin directory. It stops at the first failure.
func Apply(ctx context.Context, m Mise, plan []Step, log string, now func() time.Time) error {
	for _, d := range []string{m.Space.Home, filepath.Join(m.Space.Home, "config"), m.Space.Bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil { // #nosec G302 -- lucy's own directories: 0700 is owner-only, and a directory needs x to be used
			return err
		}
	}
	var b strings.Builder
	b.WriteString("# Written by lucy preflight from lucy's pinned manifest; lucy rewrites it.\n[tools]\n")
	for _, s := range plan {
		if s.Tool.Awaiting != "" {
			continue // no version to pin yet
		}
		fmt.Fprintf(&b, "%q = %q\n", s.Tool.Mise, s.Tool.Version)
	}
	if err := os.WriteFile(m.Space.ConfigFile(), []byte(b.String()), 0o600); err != nil {
		return err
	}
	var done []string
	for _, s := range plan {
		if s.Action != "install" {
			continue
		}
		out, err := m.run(ctx, "install", s.Tool.Mise+"@"+s.Tool.Version)
		res := "installed"
		if err != nil {
			res = fmt.Sprintf("failed: %v: %s", err, lastLine(out))
		}
		if lerr := appendJSON(log, Installation{At: now().UTC(), Tool: s.Tool.Name, Mise: s.Tool.Mise, Version: s.Tool.Version, Result: res}); lerr != nil {
			return lerr
		}
		if err != nil {
			return &StepError{Tool: s.Tool.Name, Done: done, Err: fmt.Errorf("installing %s %s: %w: %s", s.Tool.Name, s.Tool.Version, err, lastLine(out))}
		}
		done = append(done, s.Tool.Name)
	}
	done = nil
	for _, s := range plan {
		if s.Action == "present" || s.Action == "awaiting" {
			continue
		}
		for _, bin := range s.Tool.Bins {
			target, err := m.which(ctx, s.Tool, bin)
			if err != nil {
				return &StepError{Tool: s.Tool.Name, Done: done, Err: err}
			}
			if err := link(m.Space.Bin, bin, target); err != nil {
				return &StepError{Tool: s.Tool.Name, Done: done, Err: err}
			}
		}
		done = append(done, s.Tool.Name)
	}
	return nil
}

// link points bin/name at target. It replaces only a link of its own, inside bin, never a file.
func link(bin, name, target string) error {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("refusing to link %q: not a plain program name", name)
	}
	p := filepath.Join(bin, name)
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSymlink == 0:
		return fmt.Errorf("%s exists and is not a link lucy made; move it away", p)
	default:
		if err := os.Remove(p); err != nil { // a link in lucy's own bin directory, checked above
			return err
		}
	}
	return os.Symlink(target, p)
}

// appendJSON appends one record, a JSON line, to lucy's preflight log (0600).
func appendJSON(path string, rec any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- preflight.log in lucy's own state directory
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close() // the write error is the one to report
		return err
	}
	return f.Close()
}

// lastLine is the last non-empty line of a program's output, where mise says why it failed.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return firstLine(lines[len(lines)-1])
}
