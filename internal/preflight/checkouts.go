package preflight

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sandbox"
)

// ContainerRunway is a Runway of a container's org that names a repository: its runs' checkouts
// are made in the container.
type ContainerRunway struct {
	Name       string
	Repository string // owner/name
}

// minCheckouts is the first berth with managed checkouts.
var minCheckouts = [3]int{0, 17, 0}

// checkouts checks, one result per container Runway, that the org's container will leave the
// Runway's checkouts be: berth serves managed checkouts, the Runway's repository is registered for
// the org, and the Runway's entry is there and valid. It only reads: lucy runner registers the
// entry, and the owner registers repositories.
func checkouts(ctx context.Context, env Env) []Result {
	if env.Containers == nil {
		return nil
	}
	cs, err := env.Containers()
	if err != nil {
		return nil // the containers area reports it
	}
	var out []Result
	for _, c := range cs.Orgs {
		out = append(out, orgCheckouts(ctx, c)...)
	}
	return out
}

func orgCheckouts(ctx context.Context, c Container) []Result {
	if len(c.Runways) == 0 || c.Checkouts == nil {
		return nil // nothing to register, or no provider, which the containers area reports
	}
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	all := func(st Status, detail, fix string) []Result {
		var out []Result
		for _, rw := range c.Runways {
			out = append(out, Result{Area: "checkouts", ID: c.Org + "/" + rw.Name, Status: st, Detail: detail, Fix: fix})
		}
		return out
	}
	upgrade := "run lucy preflight, restart berth serve with its berth " + Manifest[0].Version + ", then recreate the container (lucy sandbox restart " + c.Org + ")"
	version, err := c.Checkouts.Version(ctx)
	if err != nil {
		return all(Unknown, "not checked: "+policy.Redact(err.Error()), "check that berth serves its API")
	}
	v, ok := parseVersion(version)
	switch {
	case !ok:
		return all(Unknown, "not checked: berth reports version "+policy.Redact(firstLine(version)), "serve the API with a released berth")
	case !atLeast(v, minCheckouts):
		return all(Fail, "berth "+vstr(v)+" serves the org; managed checkouts need "+vstr(minCheckouts)+" or newer, "+
			"and without them its container quarantines lucy's checkouts", upgrade)
	}
	repos, err := c.Checkouts.Repos(ctx, c.Org)
	if err != nil {
		return all(Unknown, "not checked: the org's repositories: "+policy.Redact(err.Error()), "check berth's repo ls of "+c.Org)
	}
	have, err := c.Checkouts.Checkouts(ctx, c.Org)
	if err != nil {
		return all(Unknown, "not checked: the org's managed checkouts: "+policy.Redact(err.Error()), "check berth's repo checkouts of "+c.Org)
	}
	// The directories of the org's socket mounts in its container: an entry's relay sockets are in one.
	var dirs []string
	var mountsErr error
	if c.Inspector != nil {
		var mounts []sandbox.Mount
		mounts, _, mountsErr = c.Inspector.Mounts(ctx, c.Org)
		for _, m := range mounts {
			dirs = append(dirs, path.Dir(path.Clean(m.Target)))
		}
	}
	var out []Result
	for _, rw := range c.Runways {
		r := Result{Area: "checkouts", ID: c.Org + "/" + rw.Name}
		repo := sandbox.GitHubRepo(rw.Repository)
		prefix := sandbox.CheckoutPrefix(c.Org, rw.Name)
		folder := "/workspace/" + prefix + "*"
		i := slices.IndexFunc(have, func(h sandbox.Checkout) bool { return h.Prefix == prefix })
		switch {
		case !slices.ContainsFunc(repos, func(s string) bool { return strings.EqualFold(s, repo) }):
			r.Status = Fail
			r.Detail = policy.Redact(repo) + " is not a registered repo of " + c.Org + ": lucy's checkouts of it would be quarantined"
			r.Fix = "berth repo add " + c.Org + " " + policy.Redact(repo) + " --no-clone"
		case i < 0:
			r.Status = Warn
			r.Detail = "no managed checkout " + folder + " yet"
			r.Fix = "lucy runner --placement container registers it before the Runway's next run with a checkout; check again after one"
		case !strings.EqualFold(have[i].Repo, repo):
			r.Status = Fail
			r.Detail = "the managed checkout " + folder + " is of " + policy.Redact(have[i].Repo) + ", not the Runway's " + policy.Redact(repo)
			r.Fix = "berth repo checkouts " + c.Org + " rm " + prefix + "; lucy runner registers it again at the Runway's next run"
		case !have[i].Active:
			r.Status = Fail
			r.Detail = "the managed checkout " + folder + " allows nothing: " + policy.Redact(repo) + " is not registered"
			r.Fix = "berth repo add " + c.Org + " " + policy.Redact(repo) + " --no-clone"
		case mountsErr != nil:
			r.Status = Unknown
			r.Detail = "the org's socket mounts: " + policy.Redact(mountsErr.Error())
			r.Fix = "check berth's mount ls of " + c.Org
		case !slices.ContainsFunc(dirs, func(d string) bool { return have[i].SocketDir == d || strings.HasPrefix(have[i].SocketDir, d+"/") }):
			r.Status = Fail
			r.Detail = "the managed checkout " + folder + " names the socket directory " + redactPath(have[i].SocketDir) + ", which is in none of the org's socket mounts"
			r.Fix = "mount lucy's runs directory in the org's container, at the lucy runner's --mount-dir (docs/runbooks/containers.md)"
		default:
			r.Status = Pass
			r.Detail = folder + " is a managed checkout of " + policy.Redact(repo) + ", with the relay " + redactPath(have[i].Relay)
		}
		out = append(out, r)
	}
	return out
}
