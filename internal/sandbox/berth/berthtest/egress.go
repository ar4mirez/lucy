package berthtest

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

var validHolder = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type egressOrg struct {
	supported bool
	allowlist []string
	holder    string
	hosts     []string
	failure   string
	off       bool
}

// SetEgress enables the egress endpoints and configures an org's image and allowlist.
// The fake treats fixtures' configured hosts and presets as the allowlist entries.
func (s *Server) SetEgress(org string, supported bool, allowlist ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.egress == nil {
		s.egress = map[string]*egressOrg{}
	}
	if s.egress[org] == nil {
		s.egress[org] = &egressOrg{}
	}
	e := s.egress[org]
	e.supported, e.allowlist = supported, slices.Clone(allowlist)
}

// SetFirewall turns the org's firewall on or off, as berth fw does. A held narrowing stays enforced
// while it is off, and berth then still reports the state as narrowed.
func (s *Server) SetFirewall(org string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.egress[org].off = !on
}

// FailNextEgress makes the next egress write fail with berth's state or command error.
func (s *Server) FailNextEgress(org, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.egress[org].failure = kind
}

// serveEgress runs with the fake's mutex held, like its other endpoints.
func (s *Server) serveEgress(w http.ResponseWriter, method, org, holder string, known, running bool, body []byte) {
	if !known {
		fail(w, http.StatusNotFound, "not-found", "unknown org '"+org+"'", "run: berth org create "+org)
		return
	}
	e := s.egress[org]
	if e == nil {
		e = &egressOrg{}
	}
	if method == http.MethodGet {
		e.write(w, org, running)
		return
	}
	if s.readOnly {
		fail(w, http.StatusForbidden, "forbidden", "this caller may only read", "")
		return
	}
	if !validHolder.MatchString(holder) {
		fail(w, http.StatusBadRequest, "usage", "invalid holder name", "")
		return
	}
	if e.failure != "" {
		kind := e.failure
		e.failure = ""
		if kind == "state" {
			fail(w, http.StatusConflict, kind, "nothing changed: another change to what holds "+org+"'s egress is in progress; try again", "")
		} else {
			fail(w, http.StatusInternalServerError, kind, org+"'s firewall didn't apply", "")
		}
		return
	}
	if method == http.MethodDelete {
		if e.holder == holder {
			e.holder, e.hosts = "", nil
		}
		e.write(w, org, running)
		return
	}
	var req struct {
		Hosts []string `json:"hosts"`
	}
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil || req.Hosts == nil || len(req.Hosts) > 256 {
		fail(w, http.StatusBadRequest, "usage", "expected an array of at most 256 hosts", "")
		return
	}
	if !running {
		fail(w, http.StatusConflict, "not-running", org+" is not running", "run: berth up "+org)
		return
	}
	if !e.supported {
		fail(w, http.StatusNotImplemented, "unsupported", "nothing changed: "+org+"'s container is from before held narrowings, and can't hold one",
			"berth restart "+org+" updates it, and stops the work running in it")
		return
	}
	var refused []string
	for _, h := range req.Hosts {
		if !slices.Contains(e.allowlist, h) {
			refused = append(refused, h)
		}
	}
	if len(refused) > 0 {
		fail(w, http.StatusBadRequest, "usage", "nothing changed: "+org+"'s allowlist doesn't have "+strings.Join(refused, ", ")+": a held narrowing takes only what is allowed already", "")
		return
	}
	e.holder, e.hosts = holder, req.Hosts
	e.write(w, org, running)
}

func (e *egressOrg) write(w http.ResponseWriter, org string, running bool) {
	var narrowing map[string]any
	if e.holder != "" {
		narrowing = map[string]any{"holder": e.holder, "provider": "anthropic", "entries": e.hosts,
			"dropped": []string{}, "owner_list": false, "applied": running && e.supported}
	}
	state, hosts := "down", []string{}
	var supported, live any
	if running {
		state, supported, live = "allowlist", e.supported, "on 1"
		switch {
		case e.supported && e.holder != "":
			state, hosts, live = "narrowed", e.hosts, "on 1 narrowed"
		case e.off:
			state, live = "off", "off"
		case e.supported:
			hosts = append(hosts, e.allowlist...)
		}
	}
	writeJSON(w, map[string]any{"schema": "berth.egress/v1", "org": org, "state": state, "supported": supported,
		"narrowing": narrowing, "hosts": hosts, "live": live})
}
