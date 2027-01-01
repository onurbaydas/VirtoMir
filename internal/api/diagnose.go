package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/diagnose"
	"github.com/onurbaydas/virtomir/internal/diagnose/whatif"
	"github.com/onurbaydas/virtomir/internal/insights"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// The panel explains itself: why a machine or this host is slow, which alerts are one incident,
// and what would happen if a host, a pool or a network went away. Nothing here changes
// anything; the remedies name calls that exist anyway.

type diagnoseAPI struct {
	s     *Server
	probe diagnose.Probe

	mu  sync.Mutex
	inv diagnose.Inventory // this host's, kept for a few seconds: incidents are polled
}

func newDiagnoseAPI(s *Server) *diagnoseAPI { return &diagnoseAPI{s: s} }

func (a *diagnoseAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/domains/{uuid}/diagnosis", a.machineDiagnosis) // viewer, or can_view on the machine
	mux.HandleFunc("GET /api/v1/host/diagnosis", a.hostDiagnosis)              // viewer
	mux.HandleFunc("GET /api/v1/incidents", a.incidents)                       // viewer
	mux.HandleFunc("GET /api/v1/inventory", a.inventory)                       // viewer
	mux.HandleFunc("GET /api/v1/whatif", a.whatIf)                             // viewer
	mux.HandleFunc("GET /api/v1/whatif/capacity", a.capacity)                  // viewer
}

// ---- Why is it slow? ----------------------------------------------------------------------

// snapshots are the live view's last minute.
func (a *diagnoseAPI) snapshots() []live.Snapshot {
	backlog, _, stop := a.s.live.Subscribe()
	stop()
	out := make([]live.Snapshot, 0, len(backlog))
	for _, b := range backlog {
		var s live.Snapshot
		if json.Unmarshal(b, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// around reads the host and its running machines.
func (a *diagnoseAPI) around(ctx context.Context, uuid string, doms []virt.Domain) (diagnose.Host, []diagnose.Peer) {
	h := diagnose.Host{}
	var loads map[string]diagnose.Load
	h.Load, loads = diagnose.Average(a.snapshots())
	if i, err := a.s.backend.HostInfo(); err == nil {
		h.CPUs = i.CPUs
	}
	h.Pools = a.pools()
	for _, j := range a.s.jobs.List() {
		if j.State == jobs.Running {
			h.Jobs = append(h.Jobs, diagnose.Job{Kind: j.Kind, Title: j.Title})
		}
	}
	var peers []diagnose.Peer
	for _, d := range doms {
		if d.State != virt.StateRunning && d.State != virt.StateBlocked {
			continue
		}
		h.VCPUs += d.VCPUs
		p := diagnose.Peer{UUID: d.UUID, Name: d.Name, VCPUs: d.VCPUs, Load: loads[d.UUID]}
		if doc, err := a.s.backend.DomainXML(d.UUID, false); err == nil {
			p.Config, _ = diagnose.ParseConfig(doc)
		}
		peers = append(peers, p)
	}
	h.Sample = a.probe.Look(ctx, uuid)
	return h, peers
}

func (a *diagnoseAPI) usual(series string, floor float64, now time.Time) diagnose.Usual {
	if a.s.history == nil {
		return diagnose.Usual{}
	}
	res, err := a.s.history.Query([]string{series}, 24*time.Hour, now)
	if err != nil {
		return diagnose.Usual{}
	}
	return diagnose.UsualOf(insights.Decode(res, series), floor, now)
}

func (a *diagnoseAPI) machineDiagnosis(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	i := slices.IndexFunc(doms, func(d virt.Domain) bool { return strings.EqualFold(d.UUID, uuid) })
	if i < 0 {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such machine"})
		return
	}
	d, now := doms[i], time.Now()
	sub := diagnose.Subject{UUID: d.UUID, Name: d.Name, State: string(d.State), NamePeers: seesAll(identity(r)), HistoryLess: a.s.history == nil}
	if d.State != virt.StateRunning && d.State != virt.StateBlocked && d.State != virt.StatePaused {
		a.s.writeJSON(w, http.StatusOK, diagnose.ForMachine(sub, now))
		return
	}
	var peers []diagnose.Peer
	sub.Host, peers = a.around(r.Context(), d.UUID, doms)
	doc, err := a.s.backend.DomainXML(d.UUID, false)
	if err == nil {
		sub.Config, err = diagnose.ParseConfig(doc)
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	for _, p := range peers {
		if p.UUID == d.UUID {
			sub.Load = p.Load
		} else {
			sub.Peers = append(sub.Peers, p)
		}
	}
	if a.s.timeline != nil && d.State == virt.StatePaused {
		if list := a.s.timeline.List(strings.ToLower(d.UUID)); len(list) > 0 && list[len(list)-1].What == "paused" {
			sub.Why = list[len(list)-1].Detail
		}
	}
	sub.UsualCPU = a.usual(live.VMSeries(d.UUID, "cpu"), 20, now)
	sub.UsualDisk = a.usual(live.VMSeries(d.UUID, "disk.latency"), 10, now)
	sub.Changes = a.changes(func(c diagnose.Change) bool { return strings.EqualFold(c.Machine, d.UUID) }, d.UUID)
	a.s.writeJSON(w, http.StatusOK, diagnose.ForMachine(sub, now))
}

func (a *diagnoseAPI) hostDiagnosis(w http.ResponseWriter, r *http.Request) {
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	now := time.Now()
	h, peers := a.around(r.Context(), "", doms)
	a.s.writeJSON(w, http.StatusOK, diagnose.ForHost(h, peers, a.changes(nil), a.usual(live.SeriesHostCPU, 20, now), now))
}

// changes are the successful changes of the activity log and, for the machines named, those
// made outside VirtoMir. keep nil: all of them.
func (a *diagnoseAPI) changes(keep func(diagnose.Change) bool, machines ...string) []diagnose.Change {
	var out []diagnose.Change
	if a.s.activity != nil {
		for _, e := range a.s.activity.List(activity.Keep, activity.Filter{}) {
			if !e.OK() || strings.HasPrefix(e.Path, "/api/v1/auth/") || strings.Contains(e.Path, "/console/") || strings.HasSuffix(e.Path, "/ack") {
				continue
			}
			c := diagnose.Change{Time: e.Time, User: e.User, Method: e.Method, Path: e.Path}
			if rest, ok := strings.CutPrefix(e.Path, "/api/v1/domains/"); ok {
				c.Machine, _, _ = strings.Cut(rest, "/")
				if len(c.Machine) != 36 {
					c.Machine = ""
				}
			}
			if keep == nil || keep(c) {
				out = append(out, c)
			}
		}
	}
	if a.s.confighist != nil {
		for _, m := range machines {
			versions, _ := a.s.confighist.List(strings.ToLower(m))
			for _, v := range versions {
				if v.Source == "outside" {
					out = append(out, diagnose.Change{Time: v.Time, Machine: m, Outside: true})
				}
			}
		}
	}
	return out
}

// ---- Inventory ----------------------------------------------------------------------------

func (a *diagnoseAPI) pools() []diagnose.Pool {
	list, err := a.s.backend.ListPools()
	if err != nil {
		return nil
	}
	out := make([]diagnose.Pool, 0, len(list))
	for _, p := range list {
		x := diagnose.Pool{Name: p.Name, Type: p.Type, Path: p.Path, Source: hideLogin(p.Source), Active: p.Active, CapacityBytes: p.CapacityBytes, FreeBytes: p.AvailableBytes,
			Fills: p.Fills(), Shared: diagnose.SharedPool(p.Type, p.FileSystem)}
		if p.Thin != nil {
			x.ThinData, x.ThinMeta = p.Thin.DataPercent, p.Thin.MetaPercent
		}
		out = append(out, x)
	}
	return out
}

var loginRE = regexp.MustCompile(`//[^/@\s]*@`)

// hideLogin removes "user:password@" from an address.
func hideLogin(s string) string { return loginRE.ReplaceAllString(s, "//") }

const inventoryAge = 15 * time.Second

func (a *diagnoseAPI) local(ctx context.Context) (diagnose.Inventory, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.inv.Time.IsZero() && time.Since(a.inv.Time) < inventoryAge {
		return a.inv, nil
	}
	inv, err := a.collect(ctx)
	if err == nil {
		a.inv = inv
	}
	return inv, err
}

// collect describes this host. What cannot be read is named in Missing.
func (a *diagnoseAPI) collect(ctx context.Context) (diagnose.Inventory, error) {
	s := a.s
	h, err := s.backend.HostInfo()
	if err != nil {
		return diagnose.Inventory{}, err
	}
	doms, err := s.backend.ListDomains()
	if err != nil {
		return diagnose.Inventory{}, err
	}
	inv := diagnose.Inventory{Host: cmp.Or(s.hostName, h.Hostname), Time: time.Now().UTC(), Version: s.version, CPUModel: h.CPUModel, CPUs: h.CPUs,
		Hypervisor: h.Hypervisor + " " + h.HypervisorVersion, Libvirt: h.LibvirtVersion, MemMiB: h.MemoryKiB >> 10,
		Machines: []diagnose.Machine{}, Networks: []diagnose.Network{}, Forwards: []diagnose.Forward{}, Replications: []diagnose.Replication{}}
	if s.cluster != nil {
		inv.HostID = s.cluster.SelfID()
	}
	if snaps := a.snapshots(); len(snaps) > 0 {
		inv.MemUsedMiB = snaps[len(snaps)-1].Host.MemUsedKiB >> 10
	}
	inv.Addresses = s.hostAddresses()
	if inv.Pools = a.pools(); inv.Pools == nil {
		inv.Pools, inv.Missing = []diagnose.Pool{}, append(inv.Missing, "storage pools")
	}
	addresses := map[string][]string{}
	if b, ok := s.backend.(Addresser); ok {
		if list, err := b.MachineAddresses(ctx); err == nil {
			for _, m := range list {
				for _, n := range m.NICs {
					for _, ip := range n.Addresses {
						addresses[m.UUID+n.Network] = append(addresses[m.UUID+n.Network], ip.String())
					}
				}
			}
		} else {
			inv.Missing = append(inv.Missing, "addresses")
		}
	}
	for _, d := range doms {
		m := diagnose.Machine{UUID: d.UUID, Name: d.Name, State: string(d.State), Container: d.Kind == "container", Template: d.Template, Linked: d.LinkedFrom != "",
			Autostart: d.Autostart, VCPUs: d.VCPUs, MemMiB: d.MaxMemoryKiB >> 10, Owner: d.Owner, Project: d.Project, Disks: []diagnose.Disk{}, NICs: []diagnose.NIC{}}
		doc, err := s.backend.DomainXML(d.UUID, false)
		var c diagnose.Config
		if err == nil {
			c, err = diagnose.ParseConfig(doc)
		}
		if err != nil {
			inv.Missing = append(inv.Missing, d.Name)
		}
		m.Hostdevs = c.Hostdevs + d.GPUCount
		for _, k := range c.Disks {
			x := diagnose.Disk{Target: k.Target, Pool: k.PoolOf(inv.Pools), CDROM: k.CDROM, Shared: k.Network != ""}
			if p, ok := inv.PoolByName(x.Pool); ok && p.Shared {
				x.Shared = true
			}
			m.Disks = append(m.Disks, x)
		}
		for _, n := range c.NICs {
			m.NICs = append(m.NICs, diagnose.NIC{Network: n.Network, Bridge: n.Bridge, MAC: n.MAC, Addresses: addresses[d.UUID+n.Network]})
		}
		inv.Machines = append(inv.Machines, m)
	}
	if nets, err := s.backend.ListNetworks(); err == nil {
		for _, n := range nets {
			inv.Networks = append(inv.Networks, diagnose.Network{Name: n.Name, Mode: n.Mode, Bridge: n.Bridge, Subnet: n.Subnet, Subnet6: n.Subnet6, DHCP: n.DHCPStart != "",
				Active: n.Active, VNI: n.VNI, ClusterWide: n.ClusterWide})
		}
	} else {
		inv.Missing = append(inv.Missing, "networks")
	}
	if s.forwards != nil {
		for _, f := range s.forwards.Views() {
			inv.Forwards = append(inv.Forwards, diagnose.Forward{Protocol: f.Protocol, HostPort: f.HostPort, Address: f.HostAddress, Network: f.Network, Machine: f.Machine, To: cmp.Or(f.To, f.Address), Port: f.Port})
		}
	}
	if s.zfsRep != nil {
		for _, x := range s.zfsRep.List() {
			inv.Replications = append(inv.Replications, diagnose.Replication{Source: x.Spec.Source(), Target: x.Spec.Target(), TargetHost: x.Spec.TargetHost, Enabled: x.Spec.Enabled, Minutes: x.Spec.IntervalMinutes, LastSync: x.LastSync, Error: x.Error})
		}
	}
	if s.dnszone != nil {
		if c := s.dnszone.Config(); c.Enabled {
			inv.Zone = c.Zone
		}
	}
	inv.Backups = a.backups(&inv)
	return inv, nil
}

func (a *diagnoseAPI) backups(inv *diagnose.Inventory) diagnose.Backups {
	s, b := a.s, diagnose.Backups{Schedules: []diagnose.Schedule{}, Last: map[string]time.Time{}}
	if s.schedules == nil {
		return b
	}
	b.Dir = s.schedules.Settings().BackupDir
	b.Pool = diagnose.DiskConfig{Path: b.Dir}.PoolOf(inv.Pools)
	if mounts, err := os.ReadFile("/proc/mounts"); err == nil {
		b.Remote = diagnose.NetworkFolder(string(mounts), b.Dir)
	}
	if l, ok := s.backend.(Backupper); ok {
		if list, err := l.ListBackups(virt.BackupDir(b.Dir), ""); err == nil {
			for _, x := range list {
				if id := strings.ToLower(x.DomainUUID); x.CheckError == "" && x.Created.After(b.Last[id]) {
					b.Last[id] = x.Created
				}
			}
		} else {
			inv.Missing = append(inv.Missing, "backups")
		}
	}
	for _, x := range s.schedules.List("") {
		when := map[string]string{"hours": fmt.Sprintf("every %d h", max(x.Hours, 1)), "daily": "daily at " + x.At, "weekly": time.Weekday(x.Weekday).String() + "s at " + x.At}[x.Every]
		b.Schedules = append(b.Schedules, diagnose.Schedule{Machine: x.Domain, Kind: string(x.Kind), Enabled: x.Enabled, When: when, Failed: x.LastError})
	}
	if s.offsite != nil {
		if c := s.offsite.Config(); c.Configured() {
			b.OffsiteTool, b.Offsite = cmp.Or(c.Tool, "restic"), offsiteName(c.Repository)
		}
	}
	return b
}

// offsiteName is a repository without a login or the parameters of its address.
func offsiteName(repo string) string {
	repo, _, _ = strings.Cut(hideLogin(repo), "?")
	return repo
}

func (a *diagnoseAPI) inventory(w http.ResponseWriter, r *http.Request) {
	inv, err := a.local(r.Context())
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, inv)
}

// everywhere asks each member for path and hands its answer to got (one at a time). It returns
// the names of those that did not answer.
func (a *diagnoseAPI) everywhere(ctx context.Context, id auth.Identity, path string, fresh func() any, got func(n cluster.Node, v any)) []string {
	silent := []string{}
	if a.s.cluster == nil || !a.s.cluster.Clustered() {
		return silent
	}
	members, _ := a.s.cluster.Members()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range members {
		if n.ID == a.s.cluster.SelfID() {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			v := fresh()
			err := a.s.callHost(c, id, n.ID, http.MethodGet, path, nil, v)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				silent = append(silent, n.Name)
				return
			}
			got(n, v)
		})
	}
	wg.Wait()
	slices.Sort(silent)
	return silent
}

// all is every member's inventory, this host's first.
func (a *diagnoseAPI) all(ctx context.Context, id auth.Identity) ([]diagnose.Inventory, []string, error) {
	mine, err := a.local(ctx)
	if err != nil {
		return nil, nil, err
	}
	var others []diagnose.Inventory
	silent := a.everywhere(ctx, id, "/api/v1/inventory", func() any { return new(diagnose.Inventory) }, func(n cluster.Node, v any) {
		inv := *v.(*diagnose.Inventory)
		inv.HostID, inv.Host = n.ID, n.Name
		others = append(others, inv)
	})
	slices.SortFunc(others, func(x, y diagnose.Inventory) int { return strings.Compare(x.Host, y.Host) })
	return append([]diagnose.Inventory{mine}, others...), silent, nil
}

// ---- Incidents ----------------------------------------------------------------------------

func (a *diagnoseAPI) incidents(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), identity(r)
	list := []diagnose.HostAlert{}
	add := func(hostID, host string, as []alerts.Alert) {
		for _, x := range as {
			list = append(list, diagnose.HostAlert{Alert: x, HostID: hostID, Host: host})
		}
	}
	self := ""
	if a.s.cluster != nil {
		self = a.s.cluster.SelfID()
	}
	if a.s.alerts != nil {
		add(self, a.s.hostName, a.s.alerts.List())
	}
	type reply struct{ Alerts []alerts.Alert }
	silent := a.everywhere(ctx, id, "/api/v1/alerts", func() any { return new(reply) }, func(n cluster.Node, v any) { add(n.ID, n.Name, v.(*reply).Alerts) })
	invs := map[string]diagnose.Inventory{}
	if len(list) > 0 {
		all, _, _ := a.all(ctx, id) // without it only alerts of one subject are joined
		for _, i := range all {
			invs[i.HostID] = i
		}
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"incidents": diagnose.Incidents(list, invs, a.changes(nil), time.Now()), "silent": silent})
}

// ---- What if? -----------------------------------------------------------------------------

func (a *diagnoseAPI) world(ctx context.Context, id auth.Identity) (whatif.World, error) {
	hosts, silent, err := a.all(ctx, id)
	if err != nil {
		return whatif.World{}, err
	}
	w := whatif.World{Hosts: hosts, Silent: silent, Rules: a.s.placementView().Rules, HA: whatif.HA{Members: len(hosts) + len(silent), Fenced: map[string]bool{}}}
	if a.s.ha != nil && a.s.haMgr != nil {
		c := a.s.ha.Config()
		w.HA.On, w.HA.Policies = c.AutoFailover, c.Policies()
		st := a.s.haMgr.Status()
		w.HA.Witness = c.Witness != "" && st.Quorum.WitnessReachable
		for _, n := range st.Nodes {
			agent, ok := a.s.ha.Agent(n.ID)
			w.HA.Fenced[n.ID] = ok && agent.Driver != "manual" || n.Report != nil && n.Report.WatchdogArmed
		}
	}
	return w, nil
}

// whatIf: ?kind=host|pool|network&host=<member>&name=<pool or network>&planned=true
func (a *diagnoseAPI) whatIf(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	world, err := a.world(r.Context(), identity(r))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	t := whatif.Target{Kind: q.Get("kind"), Host: q.Get("host"), Name: q.Get("name"), Planned: q.Get("planned") == "true"}
	if t.Host == "" {
		t.Host = world.Hosts[0].HostID
	}
	res, err := whatif.Simulate(world, t)
	if errors.Is(err, whatif.ErrNotFound) {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	a.s.writeJSON(w, http.StatusOK, res)
}

func (a *diagnoseAPI) capacity(w http.ResponseWriter, r *http.Request) {
	world, err := a.world(r.Context(), identity(r))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, whatif.Enough(world))
}
