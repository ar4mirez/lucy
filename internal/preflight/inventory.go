package preflight

import (
	"context"
	"fmt"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// Minimum versions (TECH.md section 7).
var (
	minGit  = [3]int{2, 38, 0} // worktree features lucy's pool uses
	minMise = [3]int{2024, 12, 0}
)

// optional tools: checked when present, never required.
var optional = []string{"herdr", "tmux", "tailscale", "node"}

func inventory(ctx context.Context, env Env) []Result {
	var out []Result
	out = append(out, versioned(ctx, env, "git", minGit, "install git "+vstr(minGit)+" or newer with your OS package manager"))
	out = append(out, versioned(ctx, env, "mise", minMise, "install or update mise: https://mise.jdx.dev"))
	// A container runtime and berth: by their binaries only, never run, so no daemon or container is touched.
	rt := Result{Area: "inventory", ID: "container-runtime", Status: Fail, Detail: "no container runtime found (docker, podman or Apple container)",
		Fix: "install Docker, Podman or, on macOS, Apple's container"}
	for _, name := range []string{"docker", "podman", "container"} {
		if p, err := env.LookPath(name); err == nil {
			rt.Status, rt.Detail, rt.Fix = Pass, name+" at "+p, ""
			break
		}
	}
	out = append(out, rt)
	if p, err := env.LookPath("berth"); err == nil {
		out = append(out, Result{Area: "inventory", ID: "berth", Status: Pass, Detail: "berth at " + p + " (its pinned version is checked by lucy preflight's manifest)"})
	} else {
		out = append(out, Result{Area: "inventory", ID: "berth", Status: Fail, Detail: "berth is not on PATH", Fix: "install berth; lucy preflight will install its pinned version"})
	}
	out = append(out, claude(ctx, env))
	for _, name := range optional {
		r := Result{Area: "inventory", ID: name, Status: Pass, Detail: "optional; not installed"}
		if p, err := env.LookPath(name); err == nil {
			r.Detail = "optional; at " + p
		}
		out = append(out, r)
	}
	return out
}

// versioned checks that a program is on PATH and at least min.
func versioned(ctx context.Context, env Env, name string, min [3]int, fix string) Result {
	r := Result{Area: "inventory", ID: name}
	if _, err := env.LookPath(name); err != nil {
		r.Status, r.Detail, r.Fix = Fail, name+" is not on PATH", fix
		return r
	}
	out, err := env.Run(ctx, name, "--version")
	v, ok := parseVersion(out)
	switch {
	case err != nil || !ok:
		r.Status, r.Detail, r.Fix = Unknown, fmt.Sprintf("%s --version did not report a version: %s", name, firstLine(out)), fix
	case !atLeast(v, min):
		r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("%s %s is older than the %s lucy needs", name, vstr(v), vstr(min)), fix
	default:
		r.Status, r.Detail = Pass, name+" "+vstr(v)
	}
	return r
}

// claude checks Claude Code, the one harness, against the version lucy is pinned to.
func claude(ctx context.Context, env Env) Result {
	r := Result{Area: "inventory", ID: "claude-code"}
	if _, err := env.LookPath("claude"); err != nil {
		r.Status, r.Detail, r.Fix = Fail, "Claude Code (claude) is not on PATH", "lucy preflight will install claude-code "+claudecode.Pinned
		return r
	}
	out, err := env.Run(ctx, "claude", claudecode.Adapter{}.VersionArgs()...)
	if err != nil {
		r.Status, r.Detail = Unknown, "claude --version failed: "+firstLine(out)
		return r
	}
	v, err := claudecode.Adapter{}.CheckVersion([]byte(out))
	if v == "" && err != nil {
		r.Status, r.Detail = Unknown, "claude --version did not report a version: "+firstLine(out)
		return r
	}
	if err != nil {
		r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("claude-code %s is installed; lucy runs only %s", v, claudecode.Pinned),
			"lucy preflight will install claude-code "+claudecode.Pinned
		return r
	}
	r.Status, r.Detail = Pass, "claude-code "+v
	return r
}
