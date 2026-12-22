package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/dnszone"
	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/netfwd"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Extras of ordinary networks (#62): port forwards and a DNS server per host, and rule sets
// that many machines' firewalls share, the same on every member.

func (s *Server) netExtraRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/port-forwards", s.listForwards)
	mux.HandleFunc("POST /api/v1/port-forwards", s.saveForward)
	mux.HandleFunc("PUT /api/v1/port-forwards/{id}", s.updateForward)
	mux.HandleFunc("DELETE /api/v1/port-forwards/{id}", s.deleteForward)
	mux.HandleFunc("GET /api/v1/dns-zone", s.getDNSZone)
	mux.HandleFunc("PUT /api/v1/dns-zone", s.putDNSZone)
	mux.HandleFunc("GET /api/v1/dns-zone/names", s.dnsZoneNames)
	mux.HandleFunc("GET /api/v1/network-acls", s.listNetACLs)
	mux.HandleFunc("POST /api/v1/network-acls", s.saveNetACL)
	mux.HandleFunc("PUT /api/v1/network-acls/{id}", s.updateNetACL)
	mux.HandleFunc("DELETE /api/v1/network-acls/{id}", s.deleteNetACL)
	mux.HandleFunc("PUT /api/v1/network-acls/{id}/machines/{uuid}", s.followNetACL)
	mux.HandleFunc("DELETE /api/v1/network-acls/{id}/machines/{uuid}", s.unfollowNetACL)
	mux.HandleFunc("PUT /api/v1/cluster/peer/firewall/{uuid}", s.peerFirewall)
	mux.HandleFunc("GET /api/v1/cluster/peer/overlay", s.peerOverlay)
	if s.forwards != nil {
		s.forwards.Look = s.lookNetworks
	}
	if s.dnszone != nil {
		s.dnszone.Hosts = s.dnsHosts
	}
}

// Addresser lists the machines' adapters and addresses.
type Addresser interface {
	MachineAddresses(ctx context.Context) ([]virt.MachineAddresses, error)
}

func (s *Server) absent(w http.ResponseWriter, missing bool, what string) bool {
	if missing {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": what + " are not available on this host"})
	}
	return missing
}

// ---- Port forwards ------------------------------------------------------------------------

func (s *Server) lookNetworks(ctx context.Context) ([]netfwd.Net, []netfwd.NIC, error) {
	a, ok := s.backend.(Addresser)
	if !ok {
		return nil, nil, fmt.Errorf("machines' addresses are not available")
	}
	list, err := s.backend.ListNetworks()
	if err != nil {
		return nil, nil, err
	}
	ms, err := a.MachineAddresses(ctx)
	if err != nil {
		return nil, nil, err
	}
	nets := make([]netfwd.Net, 0, len(list))
	for _, n := range list {
		x := netfwd.Net{Name: n.Name, Bridge: n.Bridge, Mode: n.Mode, Active: n.Active}
		for _, sub := range []string{n.Subnet, n.Subnet6} {
			if p, err := netip.ParsePrefix(sub); err == nil {
				x.Subnets = append(x.Subnets, p.Masked())
			}
		}
		nets = append(nets, x)
	}
	var nics []netfwd.NIC
	for _, m := range ms {
		for _, n := range m.NICs {
			nics = append(nics, netfwd.NIC{Machine: m.UUID, Network: n.Network, Addresses: n.Addresses})
		}
	}
	return nets, nics, nil
}

// hostAddresses are this host's own addresses, without loopback and the gateways of its
// virtual networks.
func (s *Server) hostAddresses() []string {
	var skip []string
	if nets, err := s.backend.ListNetworks(); err == nil {
		for _, n := range nets {
			if n.Mode != "bridge" && n.Bridge != "" {
				skip = append(skip, n.Bridge)
			}
		}
	}
	out := []string{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || i.Flags&net.FlagUp == 0 || slices.Contains(skip, i.Name) || strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "podman") {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if p, err := netip.ParsePrefix(a.String()); err == nil && !p.Addr().IsLinkLocalUnicast() {
				out = append(out, p.Addr().String())
			}
		}
	}
	return out
}

func (s *Server) listForwards(w http.ResponseWriter, _ *http.Request) {
	if s.absent(w, s.forwards == nil, "port forwards") {
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"forwards": s.forwards.Views(), "hostAddresses": s.hostAddresses()})
}

func (s *Server) saveForward(w http.ResponseWriter, r *http.Request) {
	var f netfwd.Forward
	if s.absent(w, s.forwards == nil, "port forwards") || !s.decode(w, r, &f) {
		return
	}
	id := r.PathValue("id")
	old, found := s.forwards.Store.Get(id)
	if id != "" && !found {
		s.writeError(w, fmt.Errorf("%w: no port forward %s", sharedstore.ErrNotFound, id))
		return
	}
	f.ID, f.Created = id, old.Created
	if id == "" {
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		f.ID, f.Created = hex.EncodeToString(b), time.Now().UTC()
	}
	if err := s.checkForward(&f, old); err != nil {
		s.writeError(w, err)
		return
	}
	save, status := s.forwards.Store.Update, http.StatusOK
	if id == "" {
		save, status = s.forwards.Store.Create, http.StatusCreated
	}
	if err := save(f); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.forwards.Refresh(r.Context()); err != nil {
		// Nothing half done: the forward goes again, or is as it was.
		if id == "" {
			_ = s.forwards.Store.Delete(f.ID)
		} else {
			_ = s.forwards.Store.Update(old)
		}
		_ = s.forwards.Refresh(r.Context())
		s.writeError(w, err)
		return
	}
	for _, v := range s.forwards.Views() {
		if v.ID == f.ID {
			s.writeJSON(w, status, v)
			return
		}
	}
	s.writeJSON(w, status, netfwd.View{Forward: f})
}

func (s *Server) checkForward(f *netfwd.Forward, old netfwd.Forward) error {
	if err := f.Validate(); err != nil {
		return err
	}
	nets, err := s.backend.ListNetworks()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(nets, func(n virt.VNetwork) bool { return n.Name == f.Network })
	if i < 0 {
		return sharedstore.Invalidf("this host has no network %s", f.Network)
	}
	if m := nets[i].Mode; m != "nat" && m != "route" && m != "open" {
		return sharedstore.Invalidf("machines on %s are not behind this host: they need no port forward", f.Network)
	}
	if f.HostAddress != "" && !slices.Contains(s.hostAddresses(), f.HostAddress) {
		return sharedstore.Invalidf("%s is not an address of this host", f.HostAddress)
	}
	if f.Machine != "" {
		if _, err := s.backend.DomainDetail(f.Machine); err != nil {
			return err
		}
	}
	if o, taken := netfwd.Clash(s.forwards.Store.List(), *f); taken {
		return fmt.Errorf("%w: %s port %s is forwarded on network %s", sharedstore.ErrExists, strings.ToUpper(o.Protocol), o.HostPort, o.Network)
	}
	if from, to, _ := netfwd.Ports(f.HostPort); f.HostPort != old.HostPort || f.Protocol != old.Protocol {
		if p := netfwd.Listening(f.Protocol, from, to); p != 0 {
			return fmt.Errorf("%w: a program of this host uses %s port %d; choose another host port", sharedstore.ErrExists, strings.ToUpper(f.Protocol), p)
		}
	}
	return nil
}

func (s *Server) deleteForward(w http.ResponseWriter, r *http.Request) {
	if s.absent(w, s.forwards == nil, "port forwards") {
		return
	}
	if err := s.forwards.Store.Delete(r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.forwards.Refresh(r.Context()); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- DNS server ---------------------------------------------------------------------------

// DNSZoneView is the DNS server's settings and what it does now.
type DNSZoneView struct {
	Config    dnszone.Config `json:"config"`
	Status    dnszone.Status `json:"status"`
	Addresses []string       `json:"addresses"` // this host's, to choose from
}

func (s *Server) getDNSZone(w http.ResponseWriter, _ *http.Request) {
	if s.absent(w, s.dnszone == nil, "DNS zones") {
		return
	}
	s.writeJSON(w, http.StatusOK, DNSZoneView{s.dnszone.Config(), s.dnszone.Status(), s.hostAddresses()})
}

func (s *Server) putDNSZone(w http.ResponseWriter, r *http.Request) {
	var c dnszone.Config
	if s.absent(w, s.dnszone == nil, "DNS zones") || !s.decode(w, r, &c) {
		return
	}
	if err := s.dnszone.SetConfig(r.Context(), c); err != nil {
		s.writeError(w, err)
		return
	}
	s.getDNSZone(w, r)
}

func (s *Server) localNames(ctx context.Context, networks []string) ([]dnszone.Host, error) {
	a, ok := s.backend.(Addresser)
	if !ok {
		return []dnszone.Host{}, nil
	}
	ms, err := a.MachineAddresses(ctx)
	if err != nil {
		return nil, err
	}
	out := []dnszone.Host{}
	for _, m := range ms {
		h := dnszone.Host{Name: m.Name, Addresses: []netip.Addr{}}
		for _, n := range m.NICs {
			if len(networks) == 0 || slices.Contains(networks, n.Network) {
				h.Addresses = append(h.Addresses, n.Addresses...)
			}
		}
		if len(h.Addresses) > 0 {
			out = append(out, h)
		}
	}
	return out, nil
}

// dnsHosts collects the names of every member's machines.
func (s *Server) dnsHosts(ctx context.Context, c dnszone.Config) ([]dnszone.Host, error) {
	out, err := s.localNames(ctx, c.Networks)
	if err != nil || s.cluster == nil || !s.cluster.Clustered() {
		return out, err
	}
	members, _ := s.cluster.Members()
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range members {
		if n.ID == s.cluster.SelfID() {
			continue
		}
		wg.Add(1)
		go func(n cluster.Node) {
			defer wg.Done()
			c2, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var v struct{ Names []dnszone.Host }
			if err := s.peer(n).As("dns", auth.Viewer.String(), "").Call(c2, http.MethodGet, "/api/v1/dns-zone/names?local=1"+networkQuery(c.Networks), nil, &v); err != nil {
				return // its machines are away with it
			}
			mu.Lock()
			out = append(out, v.Names...)
			mu.Unlock()
		}(n)
	}
	wg.Wait()
	slices.SortStableFunc(out, func(a, b dnszone.Host) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// dnsZoneNames lists the names the server gives out; ?local=1 only this host's machines.
func (s *Server) dnsZoneNames(w http.ResponseWriter, r *http.Request) {
	var names []dnszone.Host
	var err error
	if r.URL.Query().Get("local") != "" {
		names, err = s.localNames(r.Context(), r.URL.Query()["network"])
	} else {
		var c dnszone.Config
		if s.dnszone != nil {
			c = s.dnszone.Config()
		}
		names, err = s.dnsHosts(r.Context(), c)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	for i := range names {
		names[i].Name = dnszone.Name(names[i].Name)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"names": names})
}

// ---- Shared rule sets ---------------------------------------------------------------------

// ACLer writes rule sets into libvirt.
type ACLer interface {
	DefineACL(id string, rules []virt.FirewallRule) error
	RemoveACL(id string) error
	ACLUsers() (map[string][]string, error)
	DefineFirewall(uuid string, fw virt.Firewall) error
}

// NetACLView is a rule set with the machines of this host that follow it.
type NetACLView struct {
	netacl.ACL
	Machines []string `json:"machines"`
}

// defineACLs writes the sets ids into libvirt before a machine refers to them (nil = all).
func (s *Server) defineACLs(ids []string) error {
	a, ok := s.backend.(ACLer)
	if s.netacls == nil || !ok {
		if len(ids) > 0 {
			return sharedstore.Invalidf("shared rule sets are not available on this host")
		}
		return nil
	}
	if ids == nil {
		for _, x := range s.netacls.List() {
			if err := a.DefineACL(x.ID, x.Rules); err != nil {
				return err
			}
		}
		return nil
	}
	for _, id := range ids {
		x, ok := s.netacls.Get(id)
		if !ok {
			return fmt.Errorf("%w: no rule set %s", sharedstore.ErrNotFound, id)
		}
		if err := a.DefineACL(id, x.Rules); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) aclUsers() map[string][]string {
	if a, ok := s.backend.(ACLer); ok {
		if u, err := a.ACLUsers(); err == nil {
			return u
		}
	}
	return nil
}

func (s *Server) listNetACLs(w http.ResponseWriter, _ *http.Request) {
	if s.absent(w, s.netacls == nil, "shared rule sets") {
		return
	}
	users := s.aclUsers()
	out := []NetACLView{}
	for _, a := range s.netacls.List() {
		v := NetACLView{a, users[a.ID]}
		if v.Machines == nil {
			v.Machines = []string{}
		}
		out = append(out, v)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"acls": out})
}

func (s *Server) saveNetACL(w http.ResponseWriter, r *http.Request) {
	var a netacl.ACL
	if s.absent(w, s.netacls == nil, "shared rule sets") || !s.decode(w, r, &a) {
		return
	}
	method, path, status, save := http.MethodPost, "/api/v1/network-acls", http.StatusCreated, s.netacls.Create
	if id := r.PathValue("id"); id != "" {
		a.ID, method, path, status, save = id, http.MethodPut, "/api/v1/network-acls/"+id, http.StatusOK, s.netacls.Update
	}
	if a.Rules == nil {
		a.Rules = []virt.FirewallRule{}
	}
	if r.URL.Query().Get("local") == "" {
		a.Updated = time.Now().UTC()
	}
	err := a.Validate()
	if err == nil {
		err = save(a)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := s.defineACLs([]string{a.ID}); err != nil {
		s.writeError(w, err)
		return
	}
	s.replicateToMembers(r, method, path, a)
	s.writeJSON(w, status, a)
}

func (s *Server) deleteNetACL(w http.ResponseWriter, r *http.Request) {
	if s.absent(w, s.netacls == nil, "shared rule sets") {
		return
	}
	id := r.PathValue("id")
	if r.URL.Query().Get("local") == "" {
		if where := s.aclInUse(r, id); where != "" {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "machines on " + where + " follow this rule set: take it off them first"})
			return
		}
	}
	if err := s.netacls.Delete(id); err != nil {
		s.writeError(w, err)
		return
	}
	if a, ok := s.backend.(ACLer); ok {
		if err := a.RemoveACL(id); err != nil {
			s.log.Warn("rule set", "id", id, "err", err)
		}
	}
	s.replicateToMembers(r, http.MethodDelete, "/api/v1/network-acls/"+id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// aclInUse names the hosts whose machines follow a set.
func (s *Server) aclInUse(r *http.Request, id string) string {
	var hosts []string
	if len(s.aclUsers()[id]) > 0 {
		hosts = append(hosts, cmpOrStr(s.hostName, "this host"))
	}
	if s.cluster != nil && s.cluster.Clustered() {
		members, _ := s.cluster.Members()
		for _, n := range members {
			if n.ID == s.cluster.SelfID() {
				continue
			}
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			var v struct{ ACLs []NetACLView }
			if s.callHost(ctx, identity(r), n.ID, http.MethodGet, "/api/v1/network-acls", nil, &v) == nil &&
				slices.ContainsFunc(v.ACLs, func(a NetACLView) bool { return a.ID == id && len(a.Machines) > 0 }) {
				hosts = append(hosts, n.Name)
			}
			cancel()
		}
	}
	return strings.Join(hosts, ", ")
}

// followNetACL adds a set to a machine's firewall (switching it on) or takes it off.
func (s *Server) followNetACL(w http.ResponseWriter, r *http.Request) {
	f, ok := s.firewaller(w)
	if !ok || s.absent(w, s.netacls == nil, "shared rule sets") {
		return
	}
	id, uuid := r.PathValue("id"), r.PathValue("uuid")
	fw, err := f.Firewall(uuid)
	if err != nil {
		s.writeError(w, err)
		return
	}
	fw.ACLs = slices.DeleteFunc(fw.ACLs, func(x string) bool { return x == id })
	if r.Method == http.MethodPut {
		if len(fw.Adapters) == 0 {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "the machine has no adapter a firewall can apply to"})
			return
		}
		if err := s.defineACLs([]string{id}); err != nil {
			s.writeError(w, err)
			return
		}
		fw.Enabled = true
		fw.ACLs = append(fw.ACLs, id)
	} else if len(fw.ACLs) == 0 && len(fw.Rules) == 0 && !fw.AntiSpoof && fw.DefaultIn != "drop" && fw.DefaultOut != "drop" {
		fw.Enabled = false // nothing is left that it would do
	}
	res, err := f.SetFirewall(uuid, fw)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.done(w, http.StatusOK, res)
}

// sendFirewall gives the target host of a move the machine's filter: its definition refers
// to it, and libvirt does not start a machine whose filter is missing.
func (s *Server) sendFirewall(ctx context.Context, p *cluster.Peer, uuid string) error {
	f, ok := s.backend.(Firewaller)
	if !ok {
		return nil
	}
	fw, err := f.Firewall(uuid)
	if err != nil || !fw.Enabled {
		return nil
	}
	if err := s.peer(p.Node).Call(ctx, http.MethodPut, "/api/v1/cluster/peer/firewall/"+uuid, fw, nil); err != nil {
		return fmt.Errorf("the firewall could not be set up on %s: %w", p.Node.Name, err)
	}
	return nil
}

func (s *Server) peerFirewall(w http.ResponseWriter, r *http.Request) {
	var fw virt.Firewall
	if s.notPeer(w, r) || !s.decode(w, r, &fw) {
		return
	}
	a, ok := s.backend.(ACLer)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "firewalls are not available"})
		return
	}
	if err := s.defineACLs(fw.ACLs); err != nil {
		s.writeError(w, err)
		return
	}
	if err := a.DefineFirewall(r.PathValue("uuid"), fw); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func networkQuery(networks []string) string {
	q := url.Values{"network": networks}.Encode()
	if q == "" {
		return ""
	}
	return "&" + q
}

// The same with an ID in the path; names of their own for the API's clients.
func (s *Server) updateForward(w http.ResponseWriter, r *http.Request)  { s.saveForward(w, r) }
func (s *Server) updateNetACL(w http.ResponseWriter, r *http.Request)   { s.saveNetACL(w, r) }
func (s *Server) unfollowNetACL(w http.ResponseWriter, r *http.Request) { s.followNetACL(w, r) }
