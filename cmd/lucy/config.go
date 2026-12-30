package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/spec"
)

const configUsage = `Usage:
  lucy config validate [<dir>]        validate the spec resources in a directory
  lucy config status [--socket <path>] show the resources the running daemon loaded, with status,
                                       and the documents it refused that name no resource
  lucy config reload [--socket <path>] make the running daemon load its config again, without a
                                       restart (as SIGHUP does)

validate reads every .yaml, .yml and .json file under <dir> ($XDG_CONFIG_HOME/lucy/resources
by default) the way the daemon does: each document must be an ai-sdlc.io/v1alpha1 or
lucy/v1alpha1 resource with metadata.namespace (its airspace), valid against its schema, and
without status, which lucy keeps in its database. It prints each resource's Valid condition and
every schema violation, and warns of a Flight's unrecognized risk label. It needs no daemon and changes no file. Exits 0 when every resource is
valid, 1 when any is refused, 2 when the directory cannot be read.

reload re-runs admission on the running daemon. A config with no refused resource replaces the
one it runs on: Ready Flights are dispatched (when it dispatches) and flights in flight move to a
stricter posture their config now asks for; a promotion applies only to later dispatches. A
config with refused resources is not applied: the daemon keeps its last good config, but still
tightens, and moves to owner every flight in flight whose Runway or AutonomyPolicy became
invalid or vanished. A config directory that cannot be read, or no longer exists, fails the
reload: the daemon keeps its last good config whole and changes no flight. Exits 0 when applied,
1 when refused (it lists why) or failed (it says why); config status shows the last reload that
was not applied.
`

func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: missing subcommand\nhelp: run `lucy config --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, configUsage)
		return 0
	case "validate":
		return runConfigValidate(args[1:], stdout, stderr)
	case "status":
		return runConfigStatus(args[1:], stdout, stderr)
	case "reload":
		return runConfigReload(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown config subcommand %q\nhelp: run `lucy config --help`\n", args[0])
		return 2
	}
}

func runConfigValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, configUsage)
			return 0
		}
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy config --help`\n", err)
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintf(stderr, "error: unexpected argument %q\nhelp: run `lucy config --help`\n", fs.Arg(1))
		return 2
	}
	dir := fs.Arg(0)
	if dir == "" {
		var err error
		if dir, err = config.ResourcesDir(); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
	}
	set, err := spec.LoadDir(dir)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: pass the directory that holds your resources: `lucy config validate <dir>`\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "config: %s\n", dir)
	if len(set.Results) == 0 {
		fmt.Fprintf(stdout, "resources[0]: no .yaml, .yml or .json files in %s\n", dir)
		return 0
	}
	fmt.Fprintf(stdout, "resources[%d]{source,kind,namespace,name,valid,reason}:\n", len(set.Results))
	for _, r := range set.Results {
		c, _ := r.Condition(spec.ConditionValid)
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s\n", csv(r.Source.String()), csv(r.Kind), csv(r.Namespace), csv(r.Name), c.Status, c.Reason)
	}
	var warnings [][2]string
	for _, r := range set.Admitted() {
		if r.Kind == "Runway" {
			if table, err := spec.ReadRouting(r); err == nil && table != nil {
				fmt.Fprintf(stdout, "routing %s/%s: %s (%s)\n", untrusted(r.Metadata.Namespace), untrusted(r.Metadata.Name),
					untrusted(table.Default), untrusted(table.Settings[0].Selection.String()))
			}
		}
		if r.Kind != "Flight" {
			continue
		}
		for _, w := range resourcepolicy.RiskWarnings(r.Metadata.Labels) {
			warnings = append(warnings, [2]string{r.Metadata.Namespace + "/" + r.Metadata.Name, w})
		}
	}
	if len(warnings) > 0 {
		fmt.Fprintf(stdout, "warnings[%d]{flight,warning}:\n", len(warnings))
		for _, w := range warnings {
			fmt.Fprintf(stdout, "  %s,%s\n", csv(w[0]), csv(w[1]))
		}
	}
	refused := set.Invalid()
	if refused == 0 {
		fmt.Fprintf(stdout, "result: all %d valid\n", len(set.Results))
		return 0
	}
	fmt.Fprintf(stdout, "conditions[%d]{source,type,status,reason,message}:\n", refused)
	var violations [][2]string
	for _, r := range set.Results {
		if r.Valid() {
			continue
		}
		c, _ := r.Condition(spec.ConditionValid)
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s\n", csv(r.Source.String()), c.Type, c.Status, c.Reason, csv(c.Message))
		for _, e := range r.Errors {
			violations = append(violations, [2]string{r.Source.String(), e.String()})
		}
	}
	if len(violations) > 0 {
		fmt.Fprintf(stdout, "violations[%d]{source,violation}:\n", len(violations))
		for _, v := range violations {
			fmt.Fprintf(stdout, "  %s,%s\n", csv(v[0]), csv(v[1]))
		}
	}
	fmt.Fprintf(stdout, "result: %d of %d refused\nhelp: fix the files above, then run `lucy config validate %s` again\n", refused, len(set.Results), dir)
	return 1
}

func runConfigStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlags(fs, args, configUsage, "lucy config --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var all []api.ResourceInfo
	var refused []api.RefusedInfo
	var truncated int
	var last api.ReloadOutcome
	for offset := 0; ; {
		page, err := c.Resources(ctx, api.ResourcesParams{Offset: offset, Limit: 500})
		if err != nil {
			return callFailed(err, c, stderr)
		}
		if offset == 0 {
			refused, truncated, last = page.Refused, page.RefusedTruncated, page.LastReload
		}
		all = append(all, page.Resources...)
		if !page.More {
			break
		}
		offset = page.Next
	}
	switch last.Outcome {
	case "failed":
		fmt.Fprintf(stdout, "last_reload: failed at %s; the daemon keeps its last good config whole\nreason: %s\nhelp: restore the config directory, then run `lucy config reload`\n",
			untrusted(last.At), untrusted(last.Reason))
	case "refused":
		fmt.Fprintf(stdout, "last_reload: refused at %s (%d resources); the daemon keeps its last good config, but for the tightening\nhelp: fix them (`lucy config validate`), then run `lucy config reload`\n",
			untrusted(last.At), last.Refused)
	}
	if len(all) == 0 && len(refused) == 0 {
		fmt.Fprint(stdout, "resources[0]: the daemon has loaded none\nhelp: add resources to the config directory, then run `lucy config reload` (or send the daemon SIGHUP)\n")
		return 0
	}
	fmt.Fprintf(stdout, "resources[%d]{namespace,kind,name,source,type,status,reason,message,since}:\n", len(all))
	for _, r := range all {
		for _, cond := range r.Conditions {
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s,%s,%s,%s\n", csv(r.Namespace), csv(r.Kind), csv(r.Name), csv(r.Source),
				cond.Type, cond.Status, cond.Reason, csv(cond.Message), cond.LastTransitionTime)
		}
	}
	if len(refused) == 0 {
		return 0
	}
	fmt.Fprintf(stdout, "refused[%d]{source,type,status,reason,message,since}:\n", len(refused))
	for _, r := range refused {
		for _, cond := range r.Conditions {
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s\n", csv(r.Source), cond.Type, cond.Status, cond.Reason, csv(cond.Message), cond.LastTransitionTime)
		}
	}
	if truncated > 0 {
		fmt.Fprintf(stdout, "refused_truncated: %d\n", truncated)
	}
	fmt.Fprint(stdout, "help: these name no resource, so they carry no status of their own; run `lucy config validate` for details, fix them, then run `lucy config reload` (or send the daemon SIGHUP)\n")
	return 0
}

func runConfigReload(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config reload", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlags(fs, args, configUsage, "lucy config --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var r api.ReloadResult
	if err := c.Call(ctx, api.MethodReload, api.NoParams{}, &r); err != nil {
		return callFailed(err, c, stderr)
	}
	if r.Applied {
		fmt.Fprintf(stdout, "reload: applied\ntightened: %d\n", r.Tightened)
		return 0
	}
	if r.Failed != "" {
		fmt.Fprintf(stdout, "reload: failed; the daemon keeps its last good config whole\nreason: %s\nhelp: restore the config directory, then run `lucy config reload` again\n", untrusted(r.Failed))
		return 1
	}
	fmt.Fprintf(stdout, "reload: refused; the daemon keeps its last good config\ntightened: %d\nrefused[%d]:\n", r.Tightened, len(r.Refused))
	for _, why := range r.Refused {
		fmt.Fprintf(stdout, "  %s\n", untrusted(why))
	}
	return 1
}
