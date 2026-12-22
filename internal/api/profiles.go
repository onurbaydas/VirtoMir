package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/ha"
	"github.com/onurbaydas/virtomir/internal/profile"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Profiles (#60). The store is cluster-wide; which profiles a machine has stands in its
// <metadata>. Applying compares the machine with its profiles and changes what differs, on
// a running machine where it can: the rest counts from its next start.

func (s *Server) profileRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/profiles", s.listProfiles)
	mux.HandleFunc("POST /api/v1/profiles", s.createProfile)
	mux.HandleFunc("PUT /api/v1/profiles/{id}", s.updateProfile)
	mux.HandleFunc("DELETE /api/v1/profiles/{id}", s.deleteProfile)
	mux.HandleFunc("GET /api/v1/profiles/{id}/machines", s.profileMachines)
	mux.HandleFunc("POST /api/v1/profiles/{id}/apply", s.applyProfile)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/profiles/preview", s.previewMachineProfiles)
	mux.HandleFunc("PUT /api/v1/domains/{uuid}/profiles", s.putMachineProfiles)
}

// Profiled is the part of the backend that records a machine's profiles.
type Profiled interface {
	SetProfiles(uuid string, ids []string) error
}

// ProfileChange is one thing a machine differs in from its profiles.
type ProfileChange struct {
	Kind string `json:"kind"` // vcpus, memory, cpuWeight, cpuLimit, autostart, network, networkRemoved, disk, firewall, ha
	Name string `json:"name,omitempty"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// ProfileResult is what a machine's profiles (would) change.
type ProfileResult struct {
	UUID              string          `json:"uuid"`
	Name              string          `json:"name"`
	Host              string          `json:"host,omitempty"`
	Running           bool            `json:"running"`
	Changes           []ProfileChange `json:"changes"`
	AppliesOnNextBoot bool            `json:"appliesOnNextBoot,omitempty"`
	Errors            []string        `json:"errors,omitempty"`
}

func (r ProfileResult) failed() error {
	if len(r.Errors) == 0 {
		return nil
	}
	return errors.New(strings.Join(r.Errors, "; "))
}

type profileStep struct {
	changes []ProfileChange
	do      func(res *ProfileResult) error
}

func (s *Server) noProfiles(w http.ResponseWriter) bool {
	if s.profiles == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "profiles are not available on this host"})
		return true
	}
	return false
}

func (s *Server) profilesByID(ids []string) ([]profile.Profile, error) {
	var out []profile.Profile
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			return nil, sharedstore.Invalidf("profile %s is there twice", id)
		}
		if s.profiles == nil {
			return nil, fmt.Errorf("%w: no profile %s", sharedstore.ErrNotFound, id)
		}
		p, ok := s.profiles.Get(id)
		if !ok {
			return nil, fmt.Errorf("%w: no profile %s", sharedstore.ErrNotFound, id)
		}
		out = append(out, p)
	}
	return out, nil
}

// startFromProfiles gives a new machine its profiles' sizes and adds to its cloud-init.
func startFromProfiles(spec *virt.CreateSpec, ps []profile.Profile) {
	m := profile.Merge(ps)
	if m.VCPUs != 0 {
		spec.VCPUs = int(m.VCPUs)
	}
	if m.MemoryMiB != 0 {
		spec.MemoryMiB = m.MemoryMiB
	}
	if c := m.CloudInit; c != nil && spec.CloudInit != nil && spec.CloudInit.UserData == "" {
		ci := *spec.CloudInit
		ci.User = cmp.Or(ci.User, c.User)
		for _, k := range c.SSHKeys {
			if !slices.Contains(ci.SSHKeys, k) {
				ci.SSHKeys = append(ci.SSHKeys, k)
			}
		}
		for _, p := range c.Packages {
			if !slices.Contains(ci.Packages, p) {
				ci.Packages = append(ci.Packages, p)
			}
		}
		spec.CloudInit = &ci
	}
}

func machineOn(d virt.DomainDetail) bool {
	return d.State != virt.StateShutoff && d.State != virt.StateCrashed
}

// planProfiles compares a machine with the profiles ps (their adapters are taken away again
// when a profile no longer has them, or the machine no longer has the profile).
func (s *Server) planProfiles(uuid string, ps []profile.Profile) (ProfileResult, []profileStep, error) {
	det, err := s.backend.DomainDetail(uuid)
	if err != nil {
		return ProfileResult{}, nil, err
	}
	res := ProfileResult{UUID: det.UUID, Name: det.Name, Running: machineOn(det), Changes: []ProfileChange{}}
	if det.Kind == "container" {
		return res, nil, sharedstore.Invalidf("profiles are for virtual machines")
	}
	var steps []profileStep
	add := func(st profileStep) { steps = append(steps, st); res.Changes = append(res.Changes, st.changes...) }
	want := profile.Merge(ps)

	cur, err := s.backend.GetSettings(uuid)
	if err != nil {
		return res, nil, err
	}
	next := want.Settings(cur.Settings)
	var ch []ProfileChange
	num := func(kind string, from, to uint64, unit string) {
		if from != to {
			c := ProfileChange{Kind: kind, To: strconv.FormatUint(to, 10) + unit}
			if from != 0 {
				c.From = strconv.FormatUint(from, 10) + unit
			}
			ch = append(ch, c)
		}
	}
	num("vcpus", uint64(cur.VCPUs), uint64(next.VCPUs), "")
	num("memory", cur.MemoryMiB, next.MemoryMiB, " MiB")
	if cur.MemoryMiB == next.MemoryMiB {
		num("memory", cur.CurrentMemoryMiB, next.CurrentMemoryMiB, " MiB")
	}
	num("cpuWeight", uint64(cur.CPUWeight), uint64(next.CPUWeight), "")
	num("cpuLimit", uint64(cur.CPULimit), uint64(next.CPULimit), " %")
	if len(ch) > 0 {
		add(profileStep{ch, func(res *ProfileResult) error {
			r, err := s.backend.SaveSettings(uuid, next)
			live := map[string]bool{}
			for _, l := range r.AppliedLive {
				live[l] = true
			}
			if err == nil && res.Running && !(live["vCPUs"] || live["memory"] || live["CPU weight and limit"]) {
				res.AppliesOnNextBoot = true
			}
			if res.Running && next.MemoryMiB > cur.MemoryMiB || next.VCPUs > cur.MaxVCPUs {
				res.AppliesOnNextBoot = res.Running
			}
			res.Errors = append(res.Errors, r.LiveErrors...)
			return err
		}})
	}
	if want.Autostart != nil && *want.Autostart != det.Autostart {
		on := *want.Autostart
		add(profileStep{[]ProfileChange{{Kind: "autostart", From: strconv.FormatBool(det.Autostart), To: strconv.FormatBool(on)}}, func(*ProfileResult) error {
			return s.backend.SetAutostart(uuid, on)
		}})
	}

	have := map[string]virt.Device{}
	for _, d := range det.Devices {
		if d.Alias != "" {
			have[d.Alias] = d
		}
	}
	kept := map[string]bool{}
	for _, p := range ps {
		for _, n := range p.Networks {
			alias := profile.Alias(p.ID, "net", n.Name)
			kept[alias] = true
			limits := virt.NICBandwidth{InMbps: n.InMbps, OutMbps: n.OutMbps}
			to := cmp.Or(n.Network, n.Bridge)
			dev, there := have[alias]
			if there && !strings.HasSuffix(connectedTo(dev), " "+to) { // the profile connects it elsewhere now
				there = false
				old := dev
				add(profileStep{[]ProfileChange{{Kind: "networkRemoved", Name: n.Name, From: connectedTo(dev)}}, s.dropAdapter(uuid, old)})
			}
			if !there {
				add(profileStep{[]ProfileChange{{Kind: "network", Name: n.Name, To: to}}, func(*ProfileResult) error {
					mac := newMAC()
					if err := s.backend.AttachInterface(uuid, virt.NICSpec{Network: n.Network, Bridge: n.Bridge, Model: n.Model, VLAN: n.VLAN, MAC: mac, Alias: alias}); err != nil {
						return fmt.Errorf("adapter %s: %w", n.Name, err)
					}
					if limits != (virt.NICBandwidth{}) {
						return s.limitAdapter(uuid, mac, limits)
					}
					return nil
				}})
				continue
			}
			now := virt.NICBandwidth{}
			if dev.Bandwidth != nil {
				now = *dev.Bandwidth
			}
			if now != limits {
				add(profileStep{[]ProfileChange{{Kind: "bandwidth", Name: n.Name, From: mbit(now), To: mbit(limits)}}, func(*ProfileResult) error {
					return s.limitAdapter(uuid, dev.MAC, limits)
				}})
			}
		}
		for _, d := range p.Disks {
			alias := profile.Alias(p.ID, "disk", d.Name)
			if _, there := have[alias]; there {
				continue
			}
			add(profileStep{[]ProfileChange{{Kind: "disk", Name: d.Name, To: fmt.Sprintf("%d GiB, %s", d.SizeGiB, d.Pool)}}, func(*ProfileResult) error {
				_, err := s.backend.AttachDisk(uuid, virt.DiskSpec{Pool: d.Pool, SizeGiB: d.SizeGiB, IoTune: d.IoTune, Alias: alias})
				if err != nil {
					return fmt.Errorf("disk %s: %w", d.Name, err)
				}
				return nil
			}})
		}
	}
	for alias, dev := range have {
		if _, kind, name, ok := profile.ParseAlias(alias); ok && kind == "net" && !kept[alias] {
			add(profileStep{[]ProfileChange{{Kind: "networkRemoved", Name: name, From: connectedTo(dev)}}, s.dropAdapter(uuid, dev)})
		}
	}
	if fw, ok := s.backend.(Firewaller); ok && want.Firewall != nil {
		now, err := fw.Firewall(uuid)
		if err != nil {
			return res, nil, err
		}
		f := *want.Firewall
		f.ACLs = slices.Clone(now.ACLs) // the machine keeps the rule sets given to it by hand
		for _, id := range want.Firewall.ACLs {
			if !slices.Contains(f.ACLs, id) {
				f.ACLs = append(f.ACLs, id)
			}
		}
		if !sameFirewall(now, f) {
			add(profileStep{[]ProfileChange{{Kind: "firewall", From: firewallText(now), To: firewallText(f)}}, func(res *ProfileResult) error {
				if err := s.defineACLs(append([]string{}, f.ACLs...)); err != nil {
					return err
				}
				r, err := fw.SetFirewall(uuid, f)
				if r.LiveError != "" {
					res.Errors = append(res.Errors, r.LiveError)
				}
				return err
			}})
		}
	}
	if s.ha != nil && want.HA != nil {
		now, had := s.ha.Policy(uuid)
		pr := cmp.Or(want.HA.Priority, "normal")
		if now.Enabled != want.HA.Enabled || want.HA.Enabled && now.Priority != pr {
			from := "off"
			if had && now.Enabled {
				from = now.Priority
			}
			to := "off"
			if want.HA.Enabled {
				to = pr
			}
			now.UUID, now.Name, now.Enabled, now.Priority = uuid, det.Name, want.HA.Enabled, pr
			add(profileStep{[]ProfileChange{{Kind: "ha", From: from, To: to}}, s.saveHA(now)})
		}
	}
	return res, steps, nil
}

func (s *Server) limitAdapter(uuid, mac string, bw virt.NICBandwidth) error {
	b, ok := s.backend.(interface {
		SetInterfaceBandwidth(uuid, mac string, bw virt.NICBandwidth) error
	})
	if !ok {
		return errors.New("traffic limits are not available on this host")
	}
	return b.SetInterfaceBandwidth(uuid, mac, bw)
}

func (s *Server) saveHA(p ha.VMPolicy) func(*ProfileResult) error {
	return func(*ProfileResult) error { _, err := s.ha.SetPolicy(p); return err }
}

func (s *Server) dropAdapter(uuid string, dev virt.Device) func(*ProfileResult) error {
	return func(*ProfileResult) error {
		_, err := s.backend.DetachDevice(uuid, virt.DeviceRef{Kind: "interface", MAC: dev.MAC})
		return err
	}
}

func connectedTo(d virt.Device) string {
	for _, p := range d.Props {
		if p.Label == "Connected to" {
			return p.Value
		}
	}
	return ""
}

func mbit(b virt.NICBandwidth) string {
	if b == (virt.NICBandwidth{}) {
		return ""
	}
	return fmt.Sprintf("%d / %d Mbit/s", b.InMbps, b.OutMbps)
}

func sameFirewall(a, b virt.Firewall) bool {
	if !a.Enabled && !b.Enabled {
		return true
	}
	return a.Enabled == b.Enabled && a.DefaultIn == b.DefaultIn && a.DefaultOut == b.DefaultOut && a.AntiSpoof == b.AntiSpoof && slices.Equal(a.Rules, b.Rules) && slices.Equal(a.ACLs, b.ACLs)
}

func firewallText(f virt.Firewall) string {
	if !f.Enabled {
		return "off"
	}
	return fmt.Sprintf("in: %s, out: %s, %d rules", f.DefaultIn, f.DefaultOut, len(f.Rules))
}

// setProfiles records ids as the machine's profiles and applies them. What fails is in the
// result's Errors; the rest is done all the same.
func (s *Server) setProfiles(uuid string, ids []string) (ProfileResult, error) {
	pb, ok := s.backend.(Profiled)
	if !ok {
		return ProfileResult{}, errors.New("profiles are not available on this host")
	}
	ps, err := s.profilesByID(ids)
	if err != nil {
		return ProfileResult{}, err
	}
	res, steps, err := s.planProfiles(uuid, ps)
	if err != nil {
		return res, err
	}
	if err := pb.SetProfiles(uuid, ids); err != nil {
		return res, err
	}
	for _, st := range steps {
		if err := st.do(&res); err != nil {
			res.Errors = append(res.Errors, err.Error())
		}
	}
	return res, nil
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	list := []profile.Profile{}
	if s.profiles != nil {
		list = s.profiles.List()
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"profiles": list})
}

func (s *Server) createProfile(w http.ResponseWriter, r *http.Request) {
	s.saveProfile(w, r, "")
}

func (s *Server) updateProfile(w http.ResponseWriter, r *http.Request) {
	s.saveProfile(w, r, r.PathValue("id"))
}

func (s *Server) saveProfile(w http.ResponseWriter, r *http.Request, id string) {
	var p profile.Profile
	if s.noProfiles(w) || !s.decode(w, r, &p) {
		return
	}
	now := time.Now().UTC()
	method, path, status, save := http.MethodPost, "/api/v1/profiles", http.StatusCreated, s.profiles.Create
	if id != "" {
		p.ID, method, path, status, save = id, http.MethodPut, "/api/v1/profiles/"+id, http.StatusOK, s.profiles.Update
		if old, ok := s.profiles.Get(id); ok {
			p.Created = old.Created
		}
	}
	if p.Created.IsZero() {
		p.Created = now
	}
	if r.URL.Query().Get("local") == "" {
		p.Updated = now
	}
	err := p.Validate()
	if err == nil {
		err = save(p)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.replicateToMembers(r, method, path, p)
	s.writeJSON(w, status, p)
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	if s.noProfiles(w) {
		return
	}
	id := r.PathValue("id")
	if r.URL.Query().Get("local") == "" {
		if ms := s.machinesWith(r, id); len(ms) > 0 {
			var names []string
			for _, m := range ms {
				names = append(names, m.Name)
			}
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("machines have this profile: %s; take it off them first", strings.Join(names, ", "))})
			return
		}
	}
	if err := s.profiles.Delete(id); err != nil {
		s.writeError(w, err)
		return
	}
	s.replicateToMembers(r, http.MethodDelete, "/api/v1/profiles/"+id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// localWith compares this host's machines that have a profile with their profiles.
func (s *Server) localWith(id string, apply bool, user string) []ProfileResult {
	out := []ProfileResult{}
	doms, err := s.backend.ListDomains()
	if err != nil {
		return out
	}
	for _, d := range doms {
		if !slices.Contains(d.Profiles, id) {
			continue
		}
		var res ProfileResult
		if apply {
			path := "/api/v1/domains/" + d.UUID + "/profiles"
			s.captureConfig(path, "")
			res, err = s.setProfiles(d.UUID, d.Profiles)
			s.captureConfig(path, user)
		} else {
			var ps []profile.Profile
			if ps, err = s.profilesByID(d.Profiles); err == nil {
				res, _, err = s.planProfiles(d.UUID, ps)
			}
		}
		res.UUID, res.Name, res.Host = d.UUID, d.Name, s.hostName
		if res.Changes == nil {
			res.Changes = []ProfileChange{}
		}
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
		}
		out = append(out, res)
	}
	return out
}

// everywhere asks all members the same and joins their machines.
func (s *Server) everywhere(ctx context.Context, r *http.Request, method, path string, local func() []ProfileResult) []ProfileResult {
	out := local()
	if r.URL.Query().Get("local") != "" || s.cluster == nil || !s.cluster.Clustered() {
		return out
	}
	id := identity(r)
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
			var got struct{ Machines []ProfileResult }
			err := s.peer(n).As(id.Name, id.Role.String(), id.Token).Call(ctx, method, path+"?local=1", nil, &got)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				out = append(out, ProfileResult{Host: n.Name, Name: n.Name, Changes: []ProfileChange{}, Errors: []string{"this member did not answer: " + err.Error()}})
			}
			out = append(out, got.Machines...)
		}(n)
	}
	wg.Wait()
	return out
}

func (s *Server) machinesWith(r *http.Request, id string) []ProfileResult {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	return s.everywhere(ctx, r, http.MethodGet, "/api/v1/profiles/"+id+"/machines", func() []ProfileResult { return s.localWith(id, false, "") })
}

func (s *Server) profileMachines(w http.ResponseWriter, r *http.Request) {
	if s.noProfiles(w) {
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"machines": s.machinesWith(r, r.PathValue("id"))})
}

// applyProfile brings every machine that has the profile up to date.
func (s *Server) applyProfile(w http.ResponseWriter, r *http.Request) {
	if s.noProfiles(w) {
		return
	}
	id := r.PathValue("id")
	if _, ok := s.profiles.Get(id); !ok {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no profile " + id})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	user := identity(r).Name
	res := s.everywhere(ctx, r, http.MethodPost, "/api/v1/profiles/"+id+"/apply", func() []ProfileResult { return s.localWith(id, true, user) })
	s.live.Refresh()
	s.writeJSON(w, http.StatusOK, map[string]any{"machines": res})
}

func (s *Server) decodeProfiles(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	var b struct {
		Profiles []string `json:"profiles"`
	}
	if s.noProfiles(w) || !s.decode(w, r, &b) {
		return nil, false
	}
	// The machine's owner may change it, but a profile can give it other networks and more
	// than its owner may have: that is an admin's decision.
	if identity(r).Role < auth.Admin {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "giving a machine profiles needs the admin role"})
		return nil, false
	}
	return b.Profiles, true
}

func (s *Server) previewMachineProfiles(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.decodeProfiles(w, r)
	if !ok {
		return
	}
	ps, err := s.profilesByID(ids)
	if err == nil {
		var res ProfileResult
		if res, _, err = s.planProfiles(r.PathValue("uuid"), ps); err == nil {
			s.writeJSON(w, http.StatusOK, res)
			return
		}
	}
	s.writeError(w, err)
}

func (s *Server) putMachineProfiles(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.decodeProfiles(w, r)
	if !ok {
		return
	}
	uuid := r.PathValue("uuid")
	ps, err := s.profilesByID(ids)
	if err != nil {
		s.writeError(w, err)
		return
	}
	cur, err := s.backend.GetSettings(uuid)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !s.mayGrow(w, r, uuid, profile.Merge(ps).Settings(cur.Settings)) {
		return
	}
	res, err := s.setProfiles(uuid, ids)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.done(w, http.StatusOK, res)
}
