package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/ceph"
	"github.com/onurbaydas/virtomir/internal/flows"
	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/sdn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// The Traffic page: who talks to whom, rules proposed from it, segments by tag and the answer
// to "why does this not get through?". Who talks to whom is not for everybody: operators look,
// admins change.

type flowsAPI struct {
	s *Server
	m *flows.Manager
	// server finds the way into a machine or this host; tests replace it.
	server func(id string) (admin.Host, error)

	mu    sync.Mutex
	peers map[string][]flows.Machine // of the other members, as last heard
}

// newFlowsAPI opens the traffic kept under dir ("" keeps nothing).
func newFlowsAPI(s *Server, dir string) *flowsAPI {
	a := &flowsAPI{s: s, server: s.serverByID, peers: map[string][]flows.Machine{}}
	if dir != "" {
		dir = filepath.Join(dir, "traffic")
	}
	m, err := flows.Open(dir, a, ceph.Exec{}, s.log)
	if err != nil {
		s.log.Warn("traffic: some of what was kept could not be read", "err", err)
	}
	id := s.hostName
	if s.cluster != nil {
		id = s.cluster.SelfID()
	}
	sum := sha256.Sum256([]byte(id))
	m.Mark = hex.EncodeToString(sum[:2])
	a.m = m
	return a
}

func (a *flowsAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/traffic", a.getTraffic)
	mux.HandleFunc("GET /api/v1/traffic/flows", a.listFlows)
	mux.HandleFunc("GET /api/v1/traffic/machines", a.trafficMachines)
	mux.HandleFunc("PUT /api/v1/traffic/settings", a.putTrafficSettings)
	mux.HandleFunc("POST /api/v1/traffic/count-bytes", a.countBytes)
	mux.HandleFunc("GET /api/v1/traffic/proposals/{uuid}", a.proposeRules)
	mux.HandleFunc("POST /api/v1/traffic/proposals/{uuid}/apply", a.applyProposal)
	mux.HandleFunc("PUT /api/v1/traffic/tags/{id}", a.putTrafficTag)
	mux.HandleFunc("DELETE /api/v1/traffic/tags/{id}", a.deleteTrafficTag)
	mux.HandleFunc("GET /api/v1/traffic/tags/{id}/proposal", a.proposeSegment)
	mux.HandleFunc("PUT /api/v1/traffic/segments/{tag}", a.putSegment)
	mux.HandleFunc("DELETE /api/v1/traffic/segments/{tag}", a.deleteSegment)
	mux.HandleFunc("GET /api/v1/traffic/segments/{tag}/blocked", a.segmentBlocked)
	mux.HandleFunc("POST /api/v1/traffic/segments/{tag}/enforce", a.enforceSegment)
	mux.HandleFunc("POST /api/v1/traffic/segments/{tag}/watch", a.watchSegment)
	mux.HandleFunc("POST /api/v1/traffic/trial/keep", a.keepTrial)
	mux.HandleFunc("POST /api/v1/traffic/trial/undo", a.undoTrial)
	mux.HandleFunc("GET /api/v1/traffic/explain", a.explainPacket)
}

// allowed checks the role here as well, whatever the table of roles says.
func (a *flowsAPI) allowed(w http.ResponseWriter, r *http.Request, role auth.Role) bool {
	if identity(r).Role >= role {
		return true
	}
	a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "this needs the " + role.String() + " role"})
	return false
}

func daysOf(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil {
		return 7
	}
	return min(max(n, 1), 90)
}

func (a *flowsAPI) getTraffic(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Operator) {
		a.s.writeJSON(w, http.StatusOK, a.m.Overview())
	}
}

func (a *flowsAPI) listFlows(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(w, r, auth.Operator) {
		return
	}
	fs, names := a.m.Flows(daysOf(r))
	a.s.writeJSON(w, http.StatusOK, map[string]any{"flows": fs, "names": names})
}

// trafficMachines are this host's machines with their addresses, for the other members.
func (a *flowsAPI) trafficMachines(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(w, r, auth.Operator) {
		return
	}
	ms, err := a.local(r.Context())
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"machines": ms})
}

func (a *flowsAPI) putTrafficSettings(w http.ResponseWriter, r *http.Request) {
	var x flows.Settings
	if a.allowed(w, r, auth.Admin) && a.s.decode(w, r, &x) {
		a.answer(w, a.m.SetSettings(x))
	}
}

func (a *flowsAPI) countBytes(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Admin) {
		a.answer(w, flows.CountBytes(r.Context(), a.m.Runner, ""))
	}
}

// answer sends the page's new state, so the UI does not have to ask again.
func (a *flowsAPI) answer(w http.ResponseWriter, err error) {
	var would *flows.WouldBlockError
	switch {
	case errors.As(err, &would):
		a.s.writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "blocked": would.Blocked})
	case err != nil:
		a.s.writeError(w, err)
	default:
		a.s.writeJSON(w, http.StatusOK, a.m.Overview())
	}
}

func (a *flowsAPI) proposeRules(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(w, r, auth.Operator) {
		return
	}
	p, err := a.m.Propose(r.PathValue("uuid"), daysOf(r))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, p)
}

func (a *flowsAPI) applyProposal(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Rules []virt.FirewallRule `json:"rules"`
		// Port is an adapter on a software-defined network ("" = the machine's firewall).
		Port string `json:"port"`
	}
	if a.allowed(w, r, auth.Admin) && a.s.decode(w, r, &b) {
		a.answer(w, a.m.Apply(r.Context(), r.PathValue("uuid"), b.Rules, b.Port))
	}
}

func (a *flowsAPI) putTrafficTag(w http.ResponseWriter, r *http.Request) {
	var t flows.Tag
	if a.allowed(w, r, auth.Admin) && a.s.decode(w, r, &t) {
		t.ID = r.PathValue("id")
		a.answer(w, a.m.SaveTag(r.Context(), t))
	}
}

func (a *flowsAPI) deleteTrafficTag(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Admin) {
		a.answer(w, a.m.DeleteTag(r.PathValue("id")))
	}
}

func (a *flowsAPI) proposeSegment(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(w, r, auth.Operator) {
		return
	}
	d, err := a.m.ProposeSegment(r.PathValue("id"), daysOf(r))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, d)
}

// putSegment saves a segment; {"confirmed": true} says that what it would block was seen.
func (a *flowsAPI) putSegment(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Allow     []flows.Allow `json:"allow"`
		Ping      bool          `json:"ping"`
		Confirmed bool          `json:"confirmed"`
	}
	if a.allowed(w, r, auth.Admin) && a.s.decode(w, r, &b) {
		a.answer(w, a.m.SaveSegment(r.Context(), flows.Segment{Tag: r.PathValue("tag"), Allow: b.Allow, Ping: b.Ping}, b.Confirmed))
	}
}

func (a *flowsAPI) deleteSegment(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Admin) {
		a.answer(w, a.m.DeleteSegment(r.Context(), r.PathValue("tag")))
	}
}

func (a *flowsAPI) segmentBlocked(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(w, r, auth.Operator) {
		return
	}
	bs, err := a.m.Blocked(r.PathValue("tag"))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"blocked": bs})
}

func (a *flowsAPI) enforceSegment(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Confirmed bool `json:"confirmed"`
	}
	if a.allowed(w, r, auth.Admin) && a.s.decode(w, r, &b) {
		a.answer(w, a.m.Enforce(r.Context(), r.PathValue("tag"), b.Confirmed))
	}
}

func (a *flowsAPI) watchSegment(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Admin) {
		a.answer(w, a.m.Watch(r.Context(), r.PathValue("tag")))
	}
}

func (a *flowsAPI) keepTrial(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Admin) {
		a.answer(w, a.m.EndTrial(r.Context(), true))
	}
}

func (a *flowsAPI) undoTrial(w http.ResponseWriter, r *http.Request) {
	if a.allowed(w, r, auth.Admin) {
		a.answer(w, a.m.EndTrial(r.Context(), false))
	}
}

func (a *flowsAPI) explainPacket(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(w, r, auth.Operator) {
		return
	}
	v := r.URL.Query()
	q := flows.Question{From: v.Get("from"), To: v.Get("to"), Protocol: v.Get("protocol")}
	q.Port, _ = strconv.Atoi(v.Get("port"))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	f := flows.Facts{Firewalls: map[string]virt.Firewall{}, Sets: map[string][]virt.FirewallRule{}, SetNames: map[string]string{}, Now: time.Now()}
	var err error
	if f.Machines, err = a.Machines(ctx); err != nil {
		a.s.writeError(w, err)
		return
	}
	if f.Networks, _, err = a.s.lookNetworks(ctx); err != nil {
		a.s.writeError(w, err)
		return
	}
	for _, x := range a.Sets() {
		f.Sets[x.ID], f.SetNames[x.ID] = x.Rules, x.Name
	}
	for _, id := range []string{q.From, q.To} {
		if slices.ContainsFunc(f.Machines, func(m flows.Machine) bool { return m.ID == id && m.Host == "" }) {
			if fw, err := a.Firewall(id); err == nil {
				f.Firewalls[id] = fw
			}
		}
	}
	if a.s.forwards != nil {
		f.Forwards = a.s.forwards.Views()
	}
	// The firewalls inside are only read, and only for those who may administer them.
	read := func(id string) (*admin.Firewall, string) {
		if identity(r).Role < auth.Admin {
			return nil, "only admins see it"
		}
		h, err := a.server(id)
		if err != nil {
			return nil, err.Error()
		}
		if _, windows := h.(admin.Windows); windows {
			return nil, "Windows keeps its own; look at it under Servers"
		}
		c, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		fw, err := admin.FirewallOf(c, h)
		if err != nil {
			return nil, err.Error()
		}
		return &fw, ""
	}
	f.Host, f.HostWhy = read("host")
	if i := slices.IndexFunc(f.Machines, func(m flows.Machine) bool { return m.ID == q.To }); i >= 0 {
		switch m := f.Machines[i]; {
		case m.Host != "":
			f.GuestWhy = "it runs on " + m.Host
		case m.On:
			f.Guest, f.GuestWhy = read("vm-" + q.To)
		}
	}
	f.Seen = a.m.Seen(q)
	ans, err := flows.Explain(q, f)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, ans)
}

// ---- What the manager asks for (flows.World) ---------------------------------------------------

func (a *flowsAPI) local(ctx context.Context) ([]flows.Machine, error) {
	x, ok := a.s.backend.(Addresser)
	if !ok {
		return nil, errors.New("machines' addresses are not available")
	}
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		return nil, err
	}
	as, err := x.MachineAddresses(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]flows.Machine, 0, len(doms))
	for _, d := range doms {
		if d.Template {
			continue
		}
		m := flows.Machine{ID: d.UUID, Name: d.Name, On: d.State == virt.StateRunning, NICs: []flows.NIC{}, Profiles: d.Profiles, Project: d.Project}
		for _, y := range as {
			if y.UUID == d.UUID {
				for _, n := range y.NICs {
					m.NICs = append(m.NICs, flows.NIC{Network: n.Network, Bridge: n.Bridge, MAC: n.MAC, Addresses: n.Addresses})
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// Machines are this host's and those of the other members; a member that does not answer
// counts with what it said last, so its machines are not shut out.
func (a *flowsAPI) Machines(ctx context.Context) ([]flows.Machine, error) {
	out, err := a.local(ctx)
	if err != nil || a.s.cluster == nil || !a.s.cluster.Clustered() {
		return out, err
	}
	members, _ := a.s.cluster.Members()
	var wg sync.WaitGroup
	for _, n := range members {
		if n.ID == a.s.cluster.SelfID() {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var v struct{ Machines []flows.Machine }
			if a.s.peer(n).As("traffic", auth.Operator.String(), "").Call(c, http.MethodGet, "/api/v1/traffic/machines", nil, &v) != nil {
				return
			}
			for i := range v.Machines {
				v.Machines[i].Host = n.Name
			}
			a.mu.Lock()
			a.peers[n.ID] = v.Machines
			a.mu.Unlock()
		})
	}
	wg.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, n := range members {
		for _, m := range a.peers[n.ID] {
			if !slices.ContainsFunc(out, func(o flows.Machine) bool { return o.ID == m.ID }) { // it moved here
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// HostAddresses are all of this host's, the gateways of its networks included: that is where
// a machine sees the host come from.
func (a *flowsAPI) HostAddresses() []netip.Addr {
	var out []netip.Addr
	for _, s := range a.s.hostAddresses() {
		if x, err := netip.ParseAddr(s); err == nil {
			out = append(out, x)
		}
	}
	if nets, err := a.s.backend.ListNetworks(); err == nil {
		for _, n := range nets {
			for _, s := range []string{n.Subnet, n.Subnet6} {
				if p, err := netip.ParsePrefix(s); err == nil && n.Mode != "bridge" {
					out = append(out, p.Addr())
				}
			}
		}
	}
	return out
}

// Counters are what each machine sent and received, for hosts without a connection table.
func (a *flowsAPI) Counters(context.Context) ([]flows.Counter, error) {
	b, ok := a.s.backend.(interface {
		DomainStats() ([]virt.DomainStats, error)
	})
	if !ok {
		return nil, nil
	}
	st, err := b.DomainStats()
	if err != nil {
		return nil, err
	}
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		return nil, err
	}
	var out []flows.Counter
	for _, d := range st {
		c := flows.Counter{Machine: d.UUID, Name: d.UUID}
		if i := slices.IndexFunc(doms, func(x virt.Domain) bool { return x.UUID == d.UUID }); i >= 0 {
			c.Name = doms[i].Name
		}
		for _, n := range d.Nets { // the host's side of the adapter: libvirt already turns it round
			c.In += n.RxBytes
			c.Out += n.TxBytes
		}
		out = append(out, c)
	}
	return out, nil
}

var errNoFirewall = &httpError{http.StatusNotImplemented, "firewalls are not available"}

// Firewall reads a machine's firewall.
func (a *flowsAPI) Firewall(uuid string) (virt.Firewall, error) {
	f, ok := a.s.backend.(Firewaller)
	if !ok {
		return virt.Firewall{}, errNoFirewall
	}
	return f.Firewall(uuid)
}

// SetFirewall writes a machine's firewall; the sets it follows are defined first.
func (a *flowsAPI) SetFirewall(uuid string, fw virt.Firewall) (virt.FirewallResult, error) {
	f, ok := a.s.backend.(Firewaller)
	if !ok {
		return virt.FirewallResult{}, errNoFirewall
	}
	if fw.Enabled && len(fw.ACLs) > 0 {
		if err := a.s.defineACLs(fw.ACLs); err != nil {
			return virt.FirewallResult{}, err
		}
	}
	return f.SetFirewall(uuid, fw)
}

// Sets are the shared rule sets.
func (a *flowsAPI) Sets() []netacl.ACL {
	if a.s.netacls == nil {
		return nil
	}
	return a.s.netacls.List()
}

// SaveSet writes a segment's rule set; the other members take it over by themselves.
func (a *flowsAPI) SaveSet(x netacl.ACL) error {
	if a.s.netacls == nil {
		return &httpError{http.StatusNotImplemented, "shared rule sets are not available on this host"}
	}
	save := a.s.netacls.Create
	if _, ok := a.s.netacls.Get(x.ID); ok {
		save = a.s.netacls.Update
	}
	if err := save(x); err != nil {
		return err
	}
	return a.s.defineACLs([]string{x.ID})
}

// DropSet deletes a set no machine of any member follows. When a member cannot be asked, the
// set stays: a machine whose filter is missing does not start.
func (a *flowsAPI) DropSet(ctx context.Context, id string) error {
	if a.s.netacls == nil {
		return nil
	}
	if len(a.s.aclUsers()[id]) > 0 {
		return fmt.Errorf("machines of this host follow it")
	}
	if a.s.cluster != nil && a.s.cluster.Clustered() {
		members, _ := a.s.cluster.Members()
		for _, n := range members {
			if n.ID == a.s.cluster.SelfID() {
				continue
			}
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			var v struct{ ACLs []NetACLView }
			err := a.s.peer(n).As("traffic", auth.Operator.String(), "").Call(c, http.MethodGet, "/api/v1/network-acls", nil, &v)
			cancel()
			if err != nil {
				return fmt.Errorf("%s does not answer: %w", n.Name, err)
			}
			if slices.ContainsFunc(v.ACLs, func(x NetACLView) bool { return x.ID == id && len(x.Machines) > 0 }) {
				return fmt.Errorf("machines on %s follow it", n.Name)
			}
		}
	}
	if err := a.s.netacls.Delete(id); err != nil {
		return err
	}
	if x, ok := a.s.backend.(ACLer); ok {
		return x.RemoveACL(id)
	}
	return nil
}

// Ports are a machine's adapters on software-defined networks.
func (a *flowsAPI) Ports(uuid string) []sdn.Port {
	if a.s.sdn == nil {
		return nil
	}
	return a.s.sdn.PortsOf(uuid)
}

// AddGroup makes a security group with the port in it.
func (a *flowsAPI) AddGroup(ctx context.Context, g sdn.SecurityGroup, port string) error {
	if a.s.sdn == nil {
		return &httpError{http.StatusNotFound, "SDN is not available on this host"}
	}
	p, ok := a.s.sdn.GetPort(port)
	if !ok {
		return fmt.Errorf("%w: no port %s", sdn.ErrNotFound, port)
	}
	sub, ok := a.s.sdn.GetSubnet(p.SubnetID)
	if !ok {
		return fmt.Errorf("%w: no subnet %s", sdn.ErrNotFound, p.SubnetID)
	}
	g.VPCID = sub.VPCID
	made, err := a.s.sdn.CreateSecurityGroup(g)
	if err != nil {
		return err
	}
	if err := a.s.sdn.BindPortToSecurityGroup(made.ID, port); err != nil {
		return err
	}
	made, _ = a.s.sdn.GetSecurityGroup(made.ID)
	defer a.s.pushSDN(ctx)
	if err := sdn.ReconcileSecurityGroup(ctx, a.s.nb(), made); err != nil {
		return fmt.Errorf("OVN did not take the security group: %s", ovnError(err))
	}
	return nil
}

// DropGroup takes the port out of the group and deletes it; one that is gone is fine.
func (a *flowsAPI) DropGroup(ctx context.Context, id, port string) error {
	if a.s.sdn == nil {
		return nil
	}
	if _, ok := a.s.sdn.GetSecurityGroup(id); !ok {
		return nil
	}
	// OVN first: when it does not answer, the group stays listed and this is tried again.
	if err := sdn.DeleteSecurityGroupResources(ctx, a.s.nb(), id); err != nil {
		return err
	}
	defer a.s.pushSDN(ctx)
	if err := a.s.sdn.UnbindPortFromSecurityGroup(id, port); err != nil {
		return err
	}
	return a.s.sdn.DeleteSecurityGroup(id)
}
