package api

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/flows"
	"github.com/onurbaydas/virtomir/internal/ids"
)

// Attacks in the traffic of this host's bridges (internal/ids): operators see what was found,
// admins switch it on and off and make rules quiet.

type attacksAPI struct {
	s   *Server
	svc *ids.Service
	// prepare makes the host ready; tests replace it.
	prepare func(ctx context.Context, report func(string)) error
}

func newAttacksAPI(s *Server, dir string) *attacksAPI {
	svc, err := ids.Open(dir, ids.Suricata{Dir: ids.DefaultDir, URL: ids.RulesURL}, s.log)
	if err != nil {
		s.log.Warn("attacks: what was kept could not be read", "err", err)
	}
	a := &attacksAPI{s: s, svc: svc}
	a.prepare = func(ctx context.Context, report func(string)) error {
		if !s.hostSetup.Installed("ids") {
			if err := s.hostSetup.Install(ctx, "ids", report); err != nil {
				return err
			}
		}
		return ids.Prepare(ctx)
	}
	return a
}

func (a *attacksAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/traffic/attacks", a.getAttacks)
	mux.HandleFunc("POST /api/v1/traffic/attacks/on", a.watchAttacks)
	mux.HandleFunc("POST /api/v1/traffic/attacks/off", a.ignoreAttacks)
	mux.HandleFunc("PUT /api/v1/traffic/attacks/quiet", a.hushAttack)
	mux.HandleFunc("DELETE /api/v1/traffic/attacks", a.clearAttacks)
}

// attack is a finding with the machines it is about.
type attack struct {
	ids.Finding
	FromMachine *attackEnd `json:"fromMachine,omitempty"`
	ToMachine   *attackEnd `json:"toMachine,omitempty"`
}

type attackEnd struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Host string `json:"host,omitempty"` // another member of the cluster
}

type attackState struct {
	ids.State
	Installed bool     `json:"installed"`
	Found     []attack `json:"found"`
	// Findings stays empty: Found has them.
	Findings []ids.Finding `json:"findings,omitempty"`
}

func machinesByAddress(ms []flows.Machine) map[string]attackEnd {
	out := map[string]attackEnd{}
	for _, m := range ms {
		for _, n := range m.NICs {
			for _, ip := range n.Addresses {
				out[ip.Unmap().String()] = attackEnd{m.ID, m.Name, m.Host}
			}
		}
	}
	return out
}

func (a *attacksAPI) state(ctx context.Context) attackState {
	x := attackState{State: a.svc.State(), Installed: a.s.hostSetup.Installed("ids"), Found: []attack{}}
	ms, err := a.s.traffic.Machines(ctx)
	if err != nil {
		a.s.log.Warn("attacks: the machines are not known", "err", err)
	}
	at := machinesByAddress(ms)
	for _, f := range x.State.Findings {
		e := attack{Finding: f}
		if m, ok := at[f.From]; ok {
			e.FromMachine = &m
		}
		if m, ok := at[f.To]; ok {
			e.ToMachine = &m
		}
		x.Found = append(x.Found, e)
	}
	return x
}

func (a *attacksAPI) answer(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.state(r.Context()))
}

func (a *attacksAPI) getAttacks(w http.ResponseWriter, r *http.Request) {
	if a.s.traffic.allowed(w, r, auth.Operator) {
		a.answer(w, r, nil)
	}
}

// watchAttacks installs what is missing and starts to listen.
func (a *attacksAPI) watchAttacks(w http.ResponseWriter, r *http.Request) {
	if !a.s.traffic.allowed(w, r, auth.Admin) {
		return
	}
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("setup", "Look for attacks in the traffic", func(ctx context.Context, report func(string)) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		defer cancel()
		if err := a.prepare(ctx, report); err != nil {
			return "", err
		}
		report("Fetching the newest rules…")
		if err := a.svc.Fetch(ctx); err != nil {
			return "", err
		}
		return "", a.svc.Switch(true)
	}))
}

func (a *attacksAPI) ignoreAttacks(w http.ResponseWriter, r *http.Request) {
	if a.s.traffic.allowed(w, r, auth.Admin) {
		a.answer(w, r, a.svc.Switch(false))
	}
}

// hushAttack makes a rule quiet for an address or at all; {"heard": true} takes that back.
func (a *attacksAPI) hushAttack(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ids.Quiet
		Heard bool `json:"heard"`
	}
	if a.s.traffic.allowed(w, r, auth.Admin) && a.s.decode(w, r, &b) {
		a.answer(w, r, a.svc.Hush(b.Quiet, !b.Heard))
	}
}

func (a *attacksAPI) clearAttacks(w http.ResponseWriter, r *http.Request) {
	if a.s.traffic.allowed(w, r, auth.Admin) {
		a.answer(w, r, a.svc.Clear())
	}
}

// Attacks are what this host's machines did in the last hour that looks like an attack, for
// the alerts. What comes at them from outside is not in it: anything with a public address is
// tried all day long.
func (s *Server) Attacks(ctx context.Context) map[string]alerts.Attack {
	st := s.attacks.svc.State()
	if !st.On {
		return nil
	}
	recent := slices.DeleteFunc(st.Findings, func(f ids.Finding) bool { return f.Severity > 2 || time.Since(f.Last) > time.Hour })
	if len(recent) == 0 {
		return nil
	}
	ms, err := s.traffic.local(ctx)
	if err != nil {
		return nil
	}
	at := machinesByAddress(ms)
	out := map[string]alerts.Attack{}
	for _, f := range recent { // the newest first
		m, ok := at[f.From]
		if _, had := out[m.ID]; !ok || had {
			continue
		}
		to := f.To
		if x, known := at[f.To]; known {
			to = x.Name
		} else if ip, err := netip.ParseAddr(to); err == nil && ip.Is6() {
			to = "[" + to + "]"
		}
		out[m.ID] = alerts.Attack{Machine: m.Name, What: strings.TrimSpace(f.What) + " (to " + to + ")"}
	}
	return out
}
