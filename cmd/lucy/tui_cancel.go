package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	bkey "charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The cancel key: c on a flight in the flights view, or on a run in the runs view, asks y/n and then
// cancels the flight with flights.cancel, the call lucy cancel and the MCP cancel tool make, as the
// owner. A flight the dashboard already shows as finished, in review or holding, or not flown by the
// Tower, is refused here and nothing is sent; the daemon still decides, so a flight that changed
// state since the last refresh is refused by it, and its refusal is shown.

// tuiCancel is the flight a pending y/n would cancel. run is the run's number when the cancel was
// asked from the runs view, so the daemon cancels nothing if that run is no longer the current one.
type tuiCancel struct {
	org, flight string
	run         int
}

func (c tuiCancel) name() string {
	s := c.org + "/" + c.flight
	if c.run > 0 {
		s += "#" + strconv.Itoa(c.run)
	}
	return s
}

// tuiCancelled is what the daemon answered to a cancel.
type tuiCancelled struct {
	target tuiCancel
	res    api.CancelResult
	err    error
}

// tuiCancellable is the flight states a cancel can stop, as the Tower allows (tower.Cancel).
func tuiCancellable(state string) bool {
	return state == "dispatched" || state == "flying" || state == "asking"
}

// tuiFinished is the flight states no event can follow (tower.State.Final).
func tuiFinished(state string) bool {
	switch state {
	case "takeoff", "outside", "grounded", "reported", "pushed":
		return true
	}
	return false
}

// findFlight is the dashboard's last read of a flight.
func (m *tuiModel) findFlight(org, name string) (api.FlightInfo, bool) {
	for _, f := range m.snap.flights.Flights {
		if f.Org == org && f.Name == name {
			return f, true
		}
	}
	return api.FlightInfo{}, false
}

// cancelTarget is the flight under the cursor that c would cancel, or why it cannot be. ok is false
// when there is nothing under the cursor to cancel at all, in a view without flights.
func (m *tuiModel) cancelTarget() (target tuiCancel, refusal string, ok bool) {
	var f api.FlightInfo
	switch tuiTabs[m.tab] {
	case "flights":
		fs := m.snap.flights.Flights
		if m.cursor >= len(fs) {
			return tuiCancel{}, "", false
		}
		f = fs[m.cursor]
		target = tuiCancel{org: f.Org, flight: f.Name}
	case "runs":
		r, found := m.selectedRun()
		if !found {
			return tuiCancel{}, "", false
		}
		_, name, gen, parsed := parseFlightRef(r.Org + "/" + r.Run)
		if r.Flight != "" {
			name = r.Flight
		}
		if !parsed || name == "" {
			return tuiCancel{}, "run " + r.Org + "/" + r.Run + " names no flight lucy can cancel", true
		}
		if r.Generation > 0 {
			gen = r.Generation
		}
		target = tuiCancel{org: r.Org, flight: name, run: gen}
		if f, found = m.findFlight(r.Org, name); !found {
			return target, "flight " + r.Org + "/" + name + " is not in lucy flights: nothing to cancel", true
		}
		if _, _, cur, ok := parseFlightRef(f.LatestRun); ok && cur > 0 && gen > 0 && cur != gen {
			return target, fmt.Sprintf("run %s is not flight %s/%s's current run (run %d): nothing to cancel", target.name(), r.Org, name, cur), true
		}
	default:
		return tuiCancel{}, "", false
	}
	name := f.Org + "/" + f.Name
	switch {
	case tuiCancellable(f.State):
		return target, "", true
	case tuiFinished(f.State):
		return target, "flight " + name + " has already finished (" + f.State + "): nothing to cancel", true
	case f.State == "review" || f.State == "holding":
		return target, "flight " + name + " has a pull request " + f.State + ", no run to cancel: lucy approve or lucy merge decides it", true
	case f.State == "":
		return target, "flight " + name + " is not flown by the Tower: nothing to cancel", true
	}
	return target, "flight " + name + " is " + f.State + ": nothing to cancel", true
}

// askCancel is the c key: it opens the y/n for the flight under the cursor, or says why not.
func (m *tuiModel) askCancel() {
	target, refusal, ok := m.cancelTarget()
	switch {
	case !ok:
		m.note = "c cancels a flight: pick one in the flights or runs view"
	case refusal != "":
		m.note = "not cancelled: " + refusal
	default:
		m.confirm = &target
		m.note = ""
	}
}

// confirmKey answers the open y/n: y sends the cancel, n, q or esc drop it, ctrl+c quits; any other
// key leaves the question open.
func (m *tuiModel) confirmKey(k tea.KeyPressMsg) tea.Cmd {
	target := *m.confirm
	switch {
	case bkey.Matches(k, m.keys.Interrupt):
		return tea.Quit
	case bkey.Matches(k, m.keys.CancelYes):
		if _, fits := m.frame(); !fits {
			return nil
		}
		m.confirm = nil
		m.note = "cancelling " + target.name() + m.theme.ellipsis()
		return m.sendCancel(target)
	case bkey.Matches(k, m.keys.CancelNo):
		m.confirm = nil
		m.note = "not cancelled: " + target.name()
	}
	return nil
}

// sendCancel calls flights.cancel, as lucy cancel does.
func (m *tuiModel) sendCancel(t tuiCancel) tea.Cmd {
	c := m.c
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		var res api.CancelResult
		err := c.Call(ctx, api.MethodCancel, api.CancelParams{Org: t.org, Flight: t.flight, Run: t.run}, &res)
		return tuiCancelled{target: t, res: res, err: err}
	}
}

// cancelledNote says what a cancel did, as lucy cancel prints it, on one line.
func cancelledNote(msg tuiCancelled) string {
	if msg.err != nil {
		why := msg.err.Error()
		var apiErr *api.Error
		if errors.As(msg.err, &apiErr) { // the daemon's refusal, as lucy cancel prints it, on one line
			why = apiErr.Message
			if apiErr.Data != nil && apiErr.Data.Help != "" {
				why += ": " + apiErr.Data.Help
			}
		}
		return "not cancelled: " + msg.target.name() + ": " + why
	}
	s := fmt.Sprintf("cancelled %s/%s: %s", msg.res.Org, msg.res.Flight, msg.res.State)
	if msg.res.Stopped {
		return s + "; run " + msg.res.Run + " told to stop, its runner kills the Pilot on its next heartbeat"
	}
	return s + "; no run was live"
}

// prompt is the y/n the footer shows while a cancel waits on it.
func (c tuiCancel) prompt() string {
	return "cancel flight " + c.name() + "? its live run is stopped and the flight grounded as cancelled  y/n"
}
