package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

func runFlightsShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("flights show", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	asJSON := fs.Bool("json", false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args, flightsUsage, "lucy flights --help", stdout, stderr); !ok {
		return code
	}
	org, name, ok := strings.Cut(fs.Arg(0), "/")
	if fs.NArg() != 1 || !ok || org == "" || name == "" || strings.Contains(name, "/") {
		fmt.Fprintln(stderr, "error: name a Flight as org/name")
		fmt.Fprintln(stderr, "help: run `lucy flights` to list Flights")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var list api.FlightList
	if err := c.Call(ctx, api.MethodFlights, api.NoParams{}, &list); err != nil {
		return callFailed(err, c, stderr)
	}
	var flight api.FlightInfo
	for _, f := range list.Flights {
		if f.Org == org && f.Name == name {
			flight = f
			break
		}
	}
	if flight.Name == "" {
		fmt.Fprintf(stderr, "error: no Flight %s\n", untrusted(fs.Arg(0)))
		return 1
	}
	runs := []api.RunInfo{}
	query := api.RunsParams{Flight: fs.Arg(0), Limit: 500}
	for {
		page, err := c.Runs(ctx, query)
		if err != nil {
			return callFailed(err, c, stderr)
		}
		runs = append(runs, page.Runs...)
		if !page.More {
			break
		}
		query.After = page.Next
	}
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(struct {
			Flight api.FlightInfo `json:"flight"`
			Runs   []api.RunInfo  `json:"runs"`
		}{flight, runs}); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}
	writeFlights(stdout, api.FlightList{Flights: []api.FlightInfo{flight}})
	fmt.Fprintf(stdout, "runs[%d]{run,state,harness,version,model,effort,routing,escalated}:\n", len(runs))
	for _, run := range runs {
		setting := run.Routing.Setting
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s,%s,%t\n", csv(run.Run), run.State,
			csv(setting.Harness), csv(setting.Version), csv(setting.Model), csv(setting.Effort),
			csv(run.Routing.Reason), run.Escalated)
	}
	return 0
}
