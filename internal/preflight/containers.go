package preflight

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sandbox"
)

// Containers are the org containers lucy holds a Sandbox binding for, from the resources the daemon
// loads.
type Containers struct {
	Dir  string // the resources directory they were read from
	Orgs []Container
	// Refused is how many resources in Dir were refused: a binding among them is not in Orgs.
	Refused int
}

// Container is one org's container and how to inspect it.
type Container struct {
	Org string
	// Inspector is the org's provider; nil when Problem says why there is none.
	Inspector sandbox.Inspector
	Problem   string
	Egress    sandbox.EgressReader
	// Secrets are the vault entries the org's gateway binding names. A variable named like one is a
	// finding. SecretsUnread says its gateway binding could not be read, so they are not known.
	Secrets       []string
	SecretsUnread bool
	// Runways are the org's Runways that name a repository, and Checkouts the org's provider as
	// their managed checkouts are read from it: nil when it has none.
	Runways   []ContainerRunway
	Checkouts sandbox.Checkouts
}

// berthTokenVariables are the token variables berth gives an org itself, empty ones included;
// berth env unset refuses them.
var berthTokenVariables = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "GH_TOKEN"}

// berthModeVariable is berth's own credential-mode setting (0.16.0): its value is the word mediated
// or stored, not a credential, but its name reads as one. berth's inspect answers names and value
// kinds, never values, so the exemption is this exact name only: it lifts the credential-like-name
// finding and nothing else. A value kind other than none, a gateway-binding name or any other
// variable still fails.
const berthModeVariable = "BERTH_CREDENTIALS"

// inspectTimeout bounds one org's inspection.
const inspectTimeout = 30 * time.Second

// containers checks that no org container holds a token or credential (LUCY-CRED-005): one result
// per org. It only reads. A finding is a fail; anything not seen is unknown, never a pass. No value
// is ever read: the provider answers names, kinds, targets and flags.
func containers(ctx context.Context, env Env) []Result {
	if env.Containers == nil {
		return nil
	}
	one := func(id string, st Status, detail, fix string) Result {
		return Result{Area: "containers", ID: id, Status: st, Detail: detail, Fix: fix}
	}
	cs, err := env.Containers()
	if err != nil {
		return []Result{one("bindings", Unknown, "the Sandbox bindings could not be read, so no container was checked: "+policy.Redact(err.Error()),
			"run lucy config validate")}
	}
	var out []Result
	if cs.Refused > 0 {
		out = append(out, one("resources", Unknown, "resources were refused in "+cs.Dir+": a container bound by one of them was not checked",
			"run lucy config validate"))
	}
	if len(cs.Orgs) == 0 {
		return append(out, one("bindings", Unknown, "no Sandbox binding in "+cs.Dir+": no container was inspected",
			"when the daemon loads another directory, name it with --resources"))
	}
	for _, c := range cs.Orgs {
		out = append(out, container(ctx, env, c))
		if c.Egress != nil {
			out = append(out, containerEgress(ctx, c))
		}
	}
	return out
}

// containerEgress brings held narrowings to the owner's attention, including when the org is
// down. Preflight has no authority to decide whether one is stale or to lift it.
func containerEgress(ctx context.Context, c Container) Result {
	r := Result{Area: "egress", ID: c.Org}
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	status, err := c.Egress.EgressStatus(ctx, c.Org)
	if err != nil {
		if errors.Is(err, sandbox.ErrUnsupported) {
			r.Status, r.Detail = Warn, "berth does not serve held egress narrowings"
		} else {
			r.Status, r.Detail = Unknown, "could not read egress: "+policy.Redact(err.Error())
		}
		return r
	}
	if n := status.Narrowing; n != nil && n.Holder != "" {
		r.Status = Warn
		r.Detail = "egress held by " + n.Holder + " to " + policy.Redact(sandbox.EgressReach(n.Entries))
		r.Fix = "check berth fw show " + c.Org + "; a hold survives restarts and can outlast its run"
		switch {
		case status.Unrestricted():
			r.Detail += ", but it is not enforced and the firewall is off: the container has unrestricted outbound network"
			r.Fix = "berth fw on " + c.Org + "; then " + r.Fix
		case status.State == "off":
			r.Detail += ", still enforced while the firewall is off"
			r.Fix = "berth fw on " + c.Org + "; then " + r.Fix
		case !n.Applied, !status.Known():
			r.Detail += " (enforcement unconfirmed, container state: " + policy.Redact(status.State) + ")"
		}
		return r
	}
	switch {
	case !status.Known():
		r.Status, r.Detail = Warn, "berth reports an egress state lucy does not know: "+strconv.Quote(policy.Redact(status.State))
	case status.State == "off":
		r.Status, r.Detail, r.Fix = Warn, "the firewall is off", "berth fw on "+c.Org
		if status.Unrestricted() {
			r.Detail += ": the container has unrestricted outbound network"
		}
	case status.Supported == nil:
		r.Status, r.Detail = Unknown, "container is "+status.State+"; support for held egress is unknown"
	case !*status.Supported:
		r.Status, r.Detail = Warn, "the running image does not support held egress narrowings"
	case status.State == "unknown":
		r.Status, r.Detail = Unknown, "berth could not confirm what egress is in force"
	default:
		r.Status, r.Detail = Pass, "container supports held egress narrowings; egress state is "+status.State
	}
	return r
}

// container judges one org's container.
func container(ctx context.Context, env Env, c Container) Result {
	r := Result{Area: "containers", ID: c.Org}
	if c.Inspector == nil {
		r.Status, r.Detail, r.Fix = Unknown, "not checked: "+policy.Redact(c.Problem), "fix the org's Sandbox binding (lucy config validate)"
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	in, err := c.Inspector.Inspect(ctx, c.Org)
	if err != nil {
		r.Status, r.Detail = Unknown, "not checked: "+policy.Redact(err.Error())
		r.Fix = "check that berth serves its API and is " + Manifest[0].Version + " or newer"
		return r
	}
	if !in.Inspected || in.State != "running" {
		reason := in.Reason
		if reason == "" {
			reason = "the container is " + in.State
		}
		r.Status, r.Detail = Unknown, "not checked: "+policy.Redact(reason)
		r.Fix = "with the org's container running (lucy sandbox up " + c.Org + "), check again"
		return r
	}
	var found, unseen []string
	berthTokens := false
	for _, s := range in.Sources {
		if s.Status != "inspected" {
			unseen = append(unseen, "the "+s.Name+" variables ("+policy.Redact(s.Reason)+")")
		}
	}
	for _, name := range []string{"image", "compose", "org", "processes"} {
		if !slices.ContainsFunc(in.Sources, func(s sandbox.InspectedSource) bool { return s.Name == name }) {
			unseen = append(unseen, "the "+name+" variables (not reported)")
		}
	}
	for _, v := range in.Environment {
		where := v.Source
		if v.Process != "" {
			where = "process " + v.Process
		}
		var kinds []string
		switch v.Kind {
		case "none":
		case "unknown":
			unseen = append(unseen, "the value of "+policy.Redact(v.Name)+" ("+where+")")
		default: // any other kind, one added later included, is a token or a secret
			kinds = append(kinds, v.Kind)
		}
		berthTokens = berthTokens || slices.Contains(berthTokenVariables, v.Name)
		if credentialName(v.Name) && v.Name != berthModeVariable {
			kinds = append(kinds, "credential-like name")
		}
		if namesSecret(v.Name, c.Secrets) {
			kinds = append(kinds, "named in the gateway binding")
		}
		if len(kinds) > 0 {
			found = append(found, "variable "+policy.Redact(v.Name)+" ("+strings.Join(kinds, ", ")+"; "+where+")")
		}
	}
	if c.SecretsUnread {
		unseen = append(unseen, "the secrets the org's gateway binding names (it was refused)")
	}

	// The socket mounts berth lists are the only ones whose host path lucy learns.
	listed, _, err := c.Inspector.Mounts(ctx, c.Org)
	if err != nil {
		unseen = append(unseen, "the socket mounts' host paths ("+policy.Redact(err.Error())+")")
	}
	accounted := map[string]bool{}
	for _, m := range listed {
		accounted[path.Dir(path.Clean(m.Target))] = true
		if what := exposes(env, m.Source); what != "" {
			found = append(found, "mount "+m.Name+" ("+what+")")
		}
	}
	for _, m := range in.Mounts {
		var kinds []string
		for _, f := range m.Flags {
			switch f {
			case "credentials", "daemon-socket", "host-root":
				kinds = append(kinds, f)
			default: // unknown, and a flag lucy does not know
				unseen = append(unseen, "what mount "+redactPath(m.Target)+" holds (flag "+f+")")
			}
		}
		if len(kinds) > 0 {
			found = append(found, "mount "+redactPath(m.Target)+" ("+strings.Join(kinds, ", ")+")")
		}
		if m.Kind == "socket" && !accounted[path.Clean(m.Target)] && len(kinds) == 0 {
			unseen = append(unseen, "which socket mount "+redactPath(m.Target)+" holds")
		}
	}

	notSeen := ""
	if len(unseen) > 0 {
		notSeen = "not seen: " + strings.Join(unseen, "; ")
	}
	switch {
	case len(found) > 0:
		r.Status = Fail
		r.Detail = strings.Join(found, "; ")
		if notSeen != "" {
			r.Detail += "; " + notSeen
		}
		r.Fix = "take each credential and socket out of the org's container, restart it and check again; services are reached through the org's gateway"
		if berthTokens {
			r.Fix += ". For berth's token variables: empty their values in the org's org.env (or delete their files in its config/secrets/env), then run berth env migrate " +
				c.Org + " to drop the empty lines, and berth restart " + c.Org
		}
	case notSeen != "":
		r.Status, r.Detail, r.Fix = Unknown, notSeen, "restart the org's container, or see berth's inspect of it, and check again"
	default:
		r.Status, r.Detail = Pass, "no credential in its variables' names and value kinds or its mounts, as berth inspects them"
	}
	return r
}

// redactPath redacts a secret-looking component of a path, keeping the rest to name the mount.
func redactPath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = policy.Redact(parts[i])
	}
	return strings.Join(parts, "/")
}

// credentialName reports whether a variable's name says it holds a credential.
func credentialName(name string) bool {
	parts := strings.FieldsFunc(strings.ToUpper(name), func(r rune) bool { return r == '_' || r == '-' || r == '.' })
	for i, p := range parts {
		switch p {
		case "TOKEN", "KEY", "SECRET", "SECRETS", "PASS", "PASSWORD", "PASSWD", "PASSPHRASE", "CREDENTIAL", "CREDENTIALS",
			"PAT", "AUTH", "COOKIE", "DSN":
			return true
		case "KEYS":
			if i > 0 && parts[i-1] == "API" {
				return true
			}
		}
		for _, suffix := range []string{"TOKEN", "SECRET", "PASSWORD", "APIKEY", "APIKEYS"} {
			if strings.HasSuffix(p, suffix) {
				return true
			}
		}
	}
	return false
}

// namesSecret reports whether a variable is named like one of the gateway's vault entries, ignoring
// case and the difference between - . and _.
func namesSecret(name string, secrets []string) bool {
	norm := strings.NewReplacer("-", "_", ".", "_")
	return slices.ContainsFunc(secrets, func(s string) bool { return s != "" && strings.EqualFold(norm.Replace(name), norm.Replace(s)) })
}

// exposes says what of lucy's a socket mount puts in the container, or "". berth mounts the
// directory of the socket source names, so everything in that directory crosses.
func exposes(env Env, source string) string {
	resolve := func(p string) string {
		p = filepath.Clean(p)
		if env.Resolve != nil {
			p = env.Resolve(p)
		}
		return p
	}
	within := func(p, dir string) bool {
		rel, err := filepath.Rel(dir, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	dir := filepath.Dir(resolve(source))
	d := env.Dirs
	for _, p := range []struct {
		path, what string
		whole      bool // nothing inside it may cross either
	}{
		{d.Vault, "lucy's vault", true},
		{d.Remotes, "lucy's remote credentials", true},
		{d.Backups, "lucy's backups", true},
		{d.Socket, "lucy's daemon socket", false},
		{d.DB, "lucy's database", false},
		{d.Data, "lucy's data directory", false},
		{d.State, "lucy's state directory", false},
		{d.Config, "lucy's config directory", false},
	} {
		if p.path == "" {
			continue
		}
		at := resolve(p.path)
		if within(at, dir) || p.whole && within(dir, at) {
			return p.what
		}
	}
	return ""
}
