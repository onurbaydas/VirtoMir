package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/onurbaydas/virtomir/internal/energy"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/resilience/shared"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Electricity of this host and its machines (ADR-0105): a step every minute. Prices and CO2
// are the same on every member; each counts its own kWh.

const energyEvery = time.Minute

type energyAPI struct {
	s     *Server
	doc   *shared.Doc[energy.Settings]
	meter *energy.Meter
	probe *energy.Probe
}

func newEnergyAPI(s *Server, dir string) *energyAPI {
	a := &energyAPI{s: s}
	file := ""
	if dir != "" {
		file = filepath.Join(dir, "energy-settings.json")
		dir = filepath.Join(dir, "energy")
	}
	a.meter = energy.NewMeter(dir)
	var err error
	if a.doc, err = shared.Open("energy settings", file, energy.Check); err != nil {
		s.log.Warn("energy settings", "err", err)
	}
	if a.doc == nil {
		a.doc, _ = shared.Open("energy settings", "", energy.Check)
	}
	a.doc.OnChange(func(e shared.Envelope) { go a.push(e) })
	a.probe = energy.NewProbe(func() float64 {
		if s.hostinfo == nil {
			return 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sum := 0.0
		for _, g := range s.hostinfo.GPUs(ctx) {
			if g.PowerW != nil {
				sum += *g.PowerW
			}
		}
		return sum
	})
	return a
}

func (a *energyAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/resilience/energy", a.getEnergy)
	mux.HandleFunc("GET /api/v1/resilience/energy/settings", a.getEnergySettings)
	mux.HandleFunc("PUT /api/v1/resilience/energy/settings", a.setEnergySettings)
	mux.HandleFunc("GET /api/v1/cluster/peer/resilience/energy", a.peerSettings)
	mux.HandleFunc("PUT /api/v1/cluster/peer/resilience/energy", a.peerSetSettings)
}

// Run steps every minute and catches up with the members' settings.
func (a *energyAPI) Run(ctx context.Context) {
	t := time.NewTicker(energyEvery)
	defer t.Stop()
	for n := 0; ; n++ {
		if n%5 == 0 {
			a.sync(ctx)
		}
		if err := a.meter.Step(time.Now(), a.probe.Read(ctx, time.Now()), a.doc.Get().Hosts[a.selfID()], a.load()); err != nil {
			a.s.log.Warn("energy is not counted right", "err", err)
		}
		select {
		case <-ctx.Done():
			if err := a.meter.Save(); err != nil {
				a.s.log.Warn("energy not saved", "err", err)
			}
			return
		case <-t.C:
		}
	}
}

func (a *energyAPI) selfID() string { return haTransport{a.s}.SelfID() }

// load is the last minute: the hub keeps one sample per second of it.
func (a *energyAPI) load() energy.Load {
	backlog, _, stop := a.s.live.Subscribe()
	stop()
	snaps := make([]live.Snapshot, 0, len(backlog))
	for _, raw := range backlog {
		var s live.Snapshot
		if json.Unmarshal(raw, &s) == nil && s.Connected {
			snaps = append(snaps, s)
		}
	}
	return meanLoad(snaps, runtime.NumCPU())
}

func meanLoad(snaps []live.Snapshot, cpus int) energy.Load {
	l := energy.Load{CPUs: cpus}
	at := map[string]int{}
	for _, s := range snaps {
		l.CPUPct += s.Host.CPUPercent / float64(len(snaps))
		l.MemKiB = s.Host.MemTotalKiB
		for _, d := range s.Domains {
			if d.State != virt.StateRunning && d.State != virt.StateBlocked && d.State != virt.StateShuttingDown {
				continue
			}
			i, ok := at[d.UUID]
			if !ok {
				i = len(l.Machines)
				at[d.UUID] = i
				l.Machines = append(l.Machines, energy.MachineLoad{UUID: d.UUID})
			}
			m := &l.Machines[i]
			m.Name = d.Name
			m.MemKiB = d.MemoryKiB
			m.Cores += d.CPUPercent / 100 * float64(d.VCPUs) / float64(len(snaps))
		}
	}
	return l
}

// EnergyMachine is one machine's part of a month.
type EnergyMachine struct {
	UUID  string  `json:"uuid"`
	Name  string  `json:"name"`
	Gone  bool    `json:"gone,omitempty"` // deleted, or on another host by now
	Watts float64 `json:"watts"`          // now
	KWh   float64 `json:"kWh"`
}

// EnergyDay is one day of the host.
type EnergyDay struct {
	Date  string  `json:"date"`
	KWh   float64 `json:"kWh"`
	Low   float64 `json:"lowW"`
	High  float64 `json:"highW"`
	Hours float64 `json:"hours"` // measured
}

// EnergyView is a month of this host, without the overhead of its room: price, overhead and
// CO2 are in the settings.
type EnergyView struct {
	Host     string          `json:"host"`
	HostID   string          `json:"hostId"`
	Watts    float64         `json:"watts"`
	Source   string          `json:"source"`
	Whole    bool            `json:"whole"`
	Month    string          `json:"month"`
	Months   []string        `json:"months"`
	KWh      float64         `json:"kWh"`
	Hours    float64         `json:"hours"`
	Sources  []string        `json:"sources"`
	Days     []EnergyDay     `json:"days"`
	Machines []EnergyMachine `json:"machines"`
}

func (a *energyAPI) getEnergy(w http.ResponseWriter, r *http.Request) {
	month := r.URL.Query().Get("month")
	if month == "" {
		month = time.Now().Format("2006-01")
	}
	days, names, err := a.meter.Month(month)
	if err != nil {
		a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	now := a.meter.Current()
	v := EnergyView{Host: a.s.hostName, HostID: a.selfID(), Watts: now.Watts, Source: now.Source, Whole: now.Whole(), Month: month, Months: a.meter.Months(),
		Sources: []string{}, Days: []EnergyDay{}, Machines: []EnergyMachine{}}
	wh := map[string]float64{}
	for _, d := range days {
		v.KWh += d.Wh / 1000
		v.Hours += d.Minutes / 60
		v.Days = append(v.Days, EnergyDay{d.Date, d.Wh / 1000, d.LowW, d.HighW, d.Minutes / 60})
		for id, x := range d.Machines {
			wh[id] += x
		}
		for _, s := range d.Sources {
			if !slices.Contains(v.Sources, s) {
				v.Sources = append(v.Sources, s)
			}
		}
	}
	here := map[string]virt.Domain{}
	if doms, err := a.s.backend.ListDomains(); err == nil {
		for _, d := range doms {
			here[d.UUID] = d
			if _, ok := wh[d.UUID]; !ok && now.Machines[d.UUID] > 0 && month == time.Now().Format("2006-01") {
				wh[d.UUID] = 0
			}
		}
	}
	id := identity(r)
	sees := a.s.view(id)
	for uuid, x := range wh {
		d, ok := here[uuid]
		if !ok {
			d = virt.Domain{UUID: uuid, Name: names[uuid]}
		}
		if _, may := sees(d); !may {
			continue
		}
		v.Machines = append(v.Machines, EnergyMachine{UUID: uuid, Name: d.Name, Gone: !ok, Watts: now.Machines[uuid], KWh: x / 1000})
	}
	slices.SortFunc(v.Machines, func(x, y EnergyMachine) int {
		switch {
		case x.KWh > y.KWh:
			return -1
		case x.KWh < y.KWh:
			return 1
		case x.Name < y.Name:
			return -1
		}
		return 1
	})
	a.s.writeJSON(w, http.StatusOK, v)
}

// EnergySettingsView is the settings with the grams that come out of them.
type EnergySettingsView struct {
	energy.Settings
	Grams     float64          `json:"grams"`
	Countries []energy.Country `json:"countries"`
}

func (a *energyAPI) settingsView() EnergySettingsView {
	s := a.doc.Get()
	return EnergySettingsView{s, s.Grams(), energy.Countries}
}

func (a *energyAPI) getEnergySettings(w http.ResponseWriter, _ *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.settingsView())
}

func (a *energyAPI) setEnergySettings(w http.ResponseWriter, r *http.Request) {
	var b energy.Settings
	if !a.s.decode(w, r, &b) {
		return
	}
	for id := range b.Hosts {
		if id != a.selfID() && !a.s.isKnownHost(id) {
			a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": id + " is not a member of this cluster"})
			return
		}
	}
	if _, err := a.doc.Change(func(s *energy.Settings) error { *s = b; return nil }); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, shared.ErrInvalid) {
			code = http.StatusUnprocessableEntity
		}
		a.s.writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.settingsView())
}

func (a *energyAPI) push(e shared.Envelope) {
	for _, n := range a.s.resilience.apps.others() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := a.s.peer(n).Call(ctx, http.MethodPut, "/api/v1/cluster/peer/resilience/energy", e, nil); err != nil {
			a.s.log.Debug("energy settings not copied to a member", "member", n.Name, "err", err)
		}
		cancel()
	}
}

func (a *energyAPI) sync(ctx context.Context) {
	for _, n := range a.s.resilience.apps.others() {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		var e shared.Envelope
		err := a.s.peer(n).Call(c, http.MethodGet, "/api/v1/cluster/peer/resilience/energy", nil, &e)
		cancel()
		if err != nil {
			continue
		}
		if _, err := a.doc.Adopt(e); err != nil {
			a.s.log.Warn("energy settings", "member", n.Name, "err", err)
		}
	}
}

func (a *energyAPI) peerSettings(w http.ResponseWriter, r *http.Request) {
	if !a.s.notPeer(w, r) {
		a.s.writeJSON(w, http.StatusOK, a.doc.Envelope())
	}
}

func (a *energyAPI) peerSetSettings(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	var e shared.Envelope
	if !a.s.decode(w, r, &e) {
		return
	}
	if _, err := a.doc.Adopt(e); err != nil {
		a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// metrics adds what is drawn now.
func (a *energyAPI) metrics(m *metricWriter) {
	now := a.meter.Current()
	if now.Source == "" {
		return
	}
	m.gauge("virtomir_host_electricity_watts", "What this host draws; the source says how much of it is covered.", now.Watts, "source", now.Source)
	for id, x := range now.Machines {
		m.gauge("virtomir_domain_electricity_watts", "The machine's part of what its host draws.", x, "uuid", id)
	}
}
