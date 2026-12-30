package hypervisors

// Platforms that are clusters of their own with a REST API: oVirt (also Red Hat Virtualization
// and Oracle's), Nutanix AHV through Prism, and OpenStack. A machine's ID is its UUID.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

func (r Remote) connection(kind string) imports.Connection {
	return imports.Connection{Kind: kind, Address: r.Address, Username: r.Username, Password: r.Password, Region: r.Region, Fingerprint: r.Fingerprint}
}

type noSerial struct{}

func (noSerial) Console(context.Context, string) (engines.Terminal, error) {
	return nil, refusedf("this platform has no serial console for others")
}

func uuidOnly(id string) error {
	if !guid.MatchString(id) {
		return fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	return nil
}

func indent(v any) string {
	raw, _ := json.MarshalIndent(v, "", "  ")
	return string(raw)
}

// ---- oVirt -----------------------------------------------------------------------------------

type ovirtSession struct {
	c     *imports.REST
	leave func()
}

type ovirt struct {
	noSerial
	r    Remote
	sess kept[ovirtSession]
}

func newOVirt(r Remote) *ovirt {
	o := &ovirt{r: r}
	o.sess = kept[ovirtSession]{life: 25 * time.Minute, close: func(s ovirtSession) { s.leave() }, open: func(ctx context.Context) (ovirtSession, error) {
		c, leave, err := imports.DialOVirt(ctx, r.connection(imports.OVirt))
		return ovirtSession{c, leave}, err
	}}
	return o
}

func (o *ovirt) close() { o.sess.drop() }
func (o *ovirt) ImportFrom() (imports.Connection, error) {
	return o.r.connection(imports.OVirt), nil
}

func (o *ovirt) call(ctx context.Context, method, path string, body, into any) error {
	s, err := o.sess.get(ctx)
	if err != nil {
		return err
	}
	err = s.c.Do(ctx, method, "/api"+path, body, into)
	if imports.StatusOf(err) == http.StatusUnauthorized {
		o.sess.drop()
	}
	return classed(err)
}

func (o *ovirt) Info(ctx context.Context) Info {
	in := platformInfo(o.r)
	var a struct {
		Product struct {
			Name    string `json:"name"`
			Version struct {
				Full string `json:"full_version"`
			} `json:"version"`
		} `json:"product_info"`
	}
	if err := o.call(ctx, http.MethodGet, "", nil, &a); err != nil {
		in.Message = err.Error()
		return in
	}
	in.State, in.Version, in.Product = "running", a.Product.Version.Full, a.Product.Name
	return in
}

type (
	ovStat struct {
		List []struct {
			Name   string `json:"name"`
			Values struct {
				List []struct {
					Datum num `json:"datum"`
				} `json:"value"`
			} `json:"values"`
		} `json:"statistic"`
	}
	ovRef struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	ovVM struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Status  string `json:"status"`
		Memory  num    `json:"memory"`
		Created num    `json:"creation_time"`
		Host    ovRef  `json:"host"`
		CPU     struct {
			Topology struct {
				Cores   num `json:"cores"`
				Sockets num `json:"sockets"`
				Threads num `json:"threads"`
			} `json:"topology"`
		} `json:"cpu"`
		OS struct {
			Type string `json:"type"`
		} `json:"os"`
		Stats   ovStat `json:"statistics"`
		Devices struct {
			List []struct {
				IPs struct {
					List []struct {
						Address string `json:"address"`
					} `json:"ip"`
				} `json:"ips"`
			} `json:"reported_device"`
		} `json:"reported_devices"`
	}
	ovHost struct {
		ovRef
		Status string `json:"status"`
		Memory num    `json:"memory"`
		CPU    struct {
			Topology struct {
				Cores   num `json:"cores"`
				Sockets num `json:"sockets"`
				Threads num `json:"threads"`
			} `json:"topology"`
		} `json:"cpu"`
		Version struct {
			Full string `json:"full_version"`
		} `json:"version"`
		Summary struct {
			Total num `json:"total"`
		} `json:"summary"`
		Stats ovStat `json:"statistics"`
	}
)

func (s ovStat) get(name string) float64 {
	for _, x := range s.List {
		if x.Name == name && len(x.Values.List) > 0 {
			return float64(x.Values.List[0].Datum)
		}
	}
	return 0
}

func product(a, b, c num) int { return int(max(1, a) * max(1, b) * max(1, c)) }

func (o *ovirt) hosts(ctx context.Context) ([]ovHost, error) {
	var hs struct {
		List []ovHost `json:"host"`
	}
	return hs.List, o.call(ctx, http.MethodGet, "/hosts?follow=statistics", nil, &hs)
}

func (o *ovirt) machine(v ovVM, hosts []ovHost) Machine {
	m := Machine{Hypervisor: o.r.ID(), ID: v.ID, Name: v.Name, Type: "vm", State: "unknown", VCPUs: product(v.CPU.Topology.Cores, v.CPU.Topology.Sockets, v.CPU.Topology.Threads),
		MemoryMiB: int64(v.Memory) >> 20, Addresses: []string{}, Image: strings.ReplaceAll(v.OS.Type, "_", " ")}
	if v.Created > 0 {
		m.Created = time.UnixMilli(int64(v.Created))
	}
	for _, h := range hosts {
		if h.ID == v.Host.ID && v.Host.ID != "" {
			m.Node = h.Name
		}
	}
	switch v.Status {
	case "up", "migrating", "powering_down", "reboot_in_progress":
		m.State = "running"
		m.Usage = &Usage{CPUPercent: v.Stats.get("cpu.current.total") / float64(max(1, m.VCPUs)), MemoryUsedMiB: int64(v.Stats.get("memory.used")) >> 20}
	case "down", "image_locked":
		m.State = "stopped"
	case "paused", "suspended":
		m.State = "paused"
	case "powering_up", "wait_for_launch", "restoring_state", "saving_state":
		m.State = "starting"
	case "not_responding":
		m.State = "failed"
	}
	for _, d := range v.Devices.List {
		for _, ip := range d.IPs.List {
			if ip.Address != "" && !strings.HasPrefix(ip.Address, "fe80:") {
				m.Addresses = append(m.Addresses, ip.Address)
			}
		}
	}
	return m
}

func (o *ovirt) Machines(ctx context.Context) ([]Machine, error) {
	hosts, err := o.hosts(ctx)
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	const page = 200
	for n := 1; n <= 500; n++ {
		var got struct {
			List []ovVM `json:"vm"`
		}
		q := url.Values{"follow": {"statistics,reported_devices"}, "search": {fmt.Sprintf("sortby name asc page %d", n)}, "max": {strconv.Itoa(page)}}
		if err := o.call(ctx, http.MethodGet, "/vms?"+q.Encode(), nil, &got); err != nil {
			return nil, err
		}
		for _, v := range got.List {
			out = append(out, o.machine(v, hosts))
		}
		if len(got.List) < page {
			break
		}
	}
	return out, nil
}

func (o *ovirt) Inventory(ctx context.Context) (Inventory, error) {
	hs, err := o.hosts(ctx)
	if err != nil {
		return Inventory{}, err
	}
	var inv Inventory
	for _, h := range hs {
		n := Node{Name: h.Name, State: "offline", Version: h.Version.Full, CPUs: product(h.CPU.Topology.Cores, h.CPU.Topology.Sockets, h.CPU.Topology.Threads), MemoryMiB: int64(h.Memory) >> 20, Machines: int(h.Summary.Total)}
		switch h.Status {
		case "up":
			n.State = "online"
			n.Usage = &Usage{CPUPercent: 100 - h.Stats.get("cpu.current.idle"), MemoryUsedMiB: int64(h.Stats.get("memory.used")) >> 20}
		case "maintenance", "preparing_for_maintenance":
			n.State = "maintenance"
		}
		inv.Nodes = append(inv.Nodes, n)
	}
	var sd struct {
		List []struct {
			Name    string `json:"name"`
			Type    string `json:"type"`
			Free    num    `json:"available"`
			Used    num    `json:"used"`
			Storage struct {
				Type string `json:"type"`
			} `json:"storage"`
		} `json:"storage_domain"`
	}
	if err := o.call(ctx, http.MethodGet, "/storagedomains", nil, &sd); err != nil {
		return inv, err
	}
	for _, d := range sd.List {
		if d.Type == "data" {
			inv.Stores = append(inv.Stores, Datastore{Name: d.Name, Type: d.Storage.Type, TotalBytes: uint64(d.Free + d.Used), UsedBytes: uint64(d.Used)})
		}
	}
	var ps struct {
		List []ovRef `json:"vnic_profile"`
	}
	if err := o.call(ctx, http.MethodGet, "/vnicprofiles", nil, &ps); err != nil {
		return inv, err
	}
	for _, p := range ps.List {
		inv.Networks = append(inv.Networks, Net{Name: p.Name, Type: "vNIC profile"})
	}
	return inv, nil
}

func (o *ovirt) Machine(ctx context.Context, id string) (Detail, error) {
	if err := uuidOnly(id); err != nil {
		return Detail{}, err
	}
	var v struct {
		ovVM
		Disks struct {
			List []struct {
				ID   string `json:"id"`
				Disk struct {
					Alias string `json:"alias"`
					Size  num    `json:"provisioned_size"`
				} `json:"disk"`
			} `json:"disk_attachment"`
		} `json:"disk_attachments"`
		NICs struct {
			List []struct {
				Name string `json:"name"`
				MAC  struct {
					Address string `json:"address"`
				} `json:"mac"`
				Profile ovRef `json:"vnic_profile"`
			} `json:"nic"`
		} `json:"nics"`
		Snaps struct {
			List []struct {
				Text string `json:"description"`
				Type string `json:"snapshot_type"`
				Date num    `json:"date"`
			} `json:"snapshot"`
		} `json:"snapshots"`
	}
	var raw json.RawMessage
	if err := o.call(ctx, http.MethodGet, "/vms/"+id+"?follow=disk_attachments.disk,nics.vnic_profile,snapshots,statistics,reported_devices", nil, &raw); err != nil {
		return Detail{}, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return Detail{}, refusedf("the engine's answer cannot be read: %v", err)
	}
	hosts, err := o.hosts(ctx)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Machine: o.machine(v.ovVM, hosts), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: true, Can: can(o)}
	for _, x := range v.Disks.List {
		d.Disks = append(d.Disks, Disk{Name: x.Disk.Alias, Source: x.ID, SizeBytes: uint64(max(0, x.Disk.Size))})
	}
	for _, x := range v.NICs.List {
		d.NICs = append(d.NICs, NIC{Name: x.Name, Network: x.Profile.Name, MAC: imports.MAC(x.MAC.Address)})
	}
	for _, x := range v.Snaps.List {
		if x.Type == "regular" {
			d.Snapshots = append(d.Snapshots, Snapshot{Name: x.Text, Created: time.UnixMilli(int64(x.Date))})
		}
	}
	for _, h := range hosts {
		if h.Status == "up" && h.Name != d.Node {
			d.Nodes = append(d.Nodes, h.Name)
		}
	}
	var text any
	if json.Unmarshal(raw, &text) == nil {
		d.Definition = indent(text)
	}
	d.Actions = actionsFor(d.State, true)
	return d, nil
}

func (o *ovirt) Options(ctx context.Context) (Options, error) {
	out := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}}
	var tpl struct {
		List []ovRef `json:"template"`
	}
	if err := o.call(ctx, http.MethodGet, "/templates", nil, &tpl); err != nil {
		return out, err
	}
	for _, t := range tpl.List {
		if t.Name != "Blank" {
			out.Images = append(out.Images, Choice{Value: t.ID, Label: "Template " + t.Name})
		}
	}
	var cl struct {
		List []ovRef `json:"cluster"`
	}
	if err := o.call(ctx, http.MethodGet, "/clusters", nil, &cl); err != nil {
		return out, err
	}
	for _, c := range cl.List {
		out.Groups = append(out.Groups, Choice{Value: c.ID, Label: c.Name})
	}
	if len(out.Images) == 0 {
		out.Missing = "the engine has no template to make machines from"
	}
	return out, nil
}

func (o *ovirt) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	opt, err := o.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(opt, 0, 0); err != nil {
		return "", err
	}
	if s.SSHKey != "" || s.DiskGiB != 0 {
		return "", invalidf("the template decides about disks and sign-in; leave the disk size and the key empty")
	}
	report("Copying the template…")
	mem := s.MemoryMiB << 20
	var got ovRef
	err = o.call(ctx, http.MethodPost, "/vms?clone=true", map[string]any{"name": s.Name, "template": map[string]string{"id": s.Image}, "cluster": map[string]string{"id": s.Group},
		"memory": mem, "memory_policy": map[string]any{"guaranteed": mem, "max": mem}, "cpu": map[string]any{"topology": map[string]int{"sockets": s.VCPUs, "cores": 1, "threads": 1}}}, &got)
	if err != nil {
		return "", err
	}
	if err := o.unlocked(ctx, got.ID); err != nil {
		return got.ID, err
	}
	if s.Start {
		return got.ID, o.Action(ctx, got.ID, "start")
	}
	return got.ID, nil
}

// unlocked waits until the engine has finished with the disks of a machine.
func (o *ovirt) unlocked(ctx context.Context, id string) error {
	return poll(ctx, pollEvery, func() (bool, error) {
		var v ovVM
		err := o.call(ctx, http.MethodGet, "/vms/"+id, nil, &v)
		return v.Status != "image_locked", err
	})
}

func (o *ovirt) Action(ctx context.Context, id, action string) error {
	if err := uuidOnly(id); err != nil {
		return err
	}
	do := map[string]string{"start": "start", "resume": "start", "shutdown": "shutdown", "poweroff": "stop", "reboot": "reboot", "pause": "suspend"}[action]
	if do == "" {
		return invalidf("no such action")
	}
	return o.call(ctx, http.MethodPost, "/vms/"+id+"/"+do, map[string]any{}, nil)
}

func (o *ovirt) Delete(ctx context.Context, id string) error {
	if err := uuidOnly(id); err != nil {
		return err
	}
	return o.call(ctx, http.MethodDelete, "/vms/"+id, nil, nil)
}

func (o *ovirt) Snapshot(ctx context.Context, id, do, name string) error {
	if err := uuidOnly(id); err != nil {
		return err
	}
	var all struct {
		List []struct {
			ID   string `json:"id"`
			Text string `json:"description"`
		} `json:"snapshot"`
	}
	if err := o.call(ctx, http.MethodGet, "/vms/"+id+"/snapshots", nil, &all); err != nil {
		return err
	}
	at := ""
	for _, s := range all.List {
		if s.Text == name {
			at = s.ID
		}
	}
	base := "/vms/" + id + "/snapshots"
	switch {
	case do == "take":
		if err := snapName(name); err != nil {
			return err
		}
		if at != "" {
			return refusedf("there is already a snapshot %s", name)
		}
		if err := o.call(ctx, http.MethodPost, base, map[string]any{"description": name, "persist_memorystate": false}, nil); err != nil {
			return err
		}
	case at == "":
		return fmt.Errorf("%w: there is no snapshot %s", ErrNotFound, name)
	case do == "restore":
		if err := o.call(ctx, http.MethodPost, base+"/"+at+"/restore", map[string]any{}, nil); err != nil {
			return err
		}
	default:
		if err := o.call(ctx, http.MethodDelete, base+"/"+at, nil, nil); err != nil {
			return err
		}
	}
	return o.unlocked(ctx, id)
}

func (o *ovirt) Change(ctx context.Context, id string, c Change) error {
	d, err := o.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	if c.AddDiskGiB > 0 || c.NIC != "" {
		return refusedf("add disks and change networks in the engine's own portal")
	}
	set := map[string]any{}
	if c.VCPUs > 0 {
		set["cpu"] = map[string]any{"topology": map[string]int{"sockets": c.VCPUs, "cores": 1, "threads": 1}}
	}
	if c.MemoryMiB > 0 {
		set["memory"] = c.MemoryMiB << 20
		set["memory_policy"] = map[string]any{"guaranteed": c.MemoryMiB << 20, "max": max(c.MemoryMiB, d.MemoryMiB) << 20}
	}
	if len(set) > 0 {
		if err := o.call(ctx, http.MethodPut, "/vms/"+id, set, nil); err != nil {
			return err
		}
	}
	for _, x := range d.Disks {
		if c.GrowDisk != "" && x.Name == c.GrowDisk {
			return o.call(ctx, http.MethodPut, "/vms/"+id+"/diskattachments/"+x.Source, map[string]any{"disk": map[string]any{"provisioned_size": c.GrowToGiB << 30}}, nil)
		}
	}
	return nil
}

func (o *ovirt) Migrate(ctx context.Context, id, node string, report func(string)) error {
	if err := uuidOnly(id); err != nil {
		return err
	}
	hs, err := o.hosts(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(hs, func(h ovHost) bool { return h.Name == node })
	if i < 0 {
		return invalidf("the engine has no host %q", node)
	}
	if err := o.call(ctx, http.MethodPost, "/vms/"+id+"/migrate", map[string]any{"host": map[string]string{"id": hs[i].ID}}, nil); err != nil {
		return err
	}
	report("The machine moves to " + node)
	return poll(ctx, pollEvery, func() (bool, error) {
		var v ovVM
		if err := o.call(ctx, http.MethodGet, "/vms/"+id, nil, &v); err != nil || v.Status == "migrating" {
			return false, err
		}
		if v.Host.ID != hs[i].ID {
			return true, refusedf("the engine did not move the machine; its events say why")
		}
		return true, nil
	})
}

// ---- Nutanix ---------------------------------------------------------------------------------

type nutanix struct {
	noSerial
	noSnapshots
	r    Remote
	sess kept[ovirtSession]
}

func newNutanix(r Remote) *nutanix {
	n := &nutanix{r: r}
	n.sess = kept[ovirtSession]{life: time.Hour, close: func(s ovirtSession) { s.leave() }, open: func(ctx context.Context) (ovirtSession, error) {
		c, leave, err := imports.DialNutanix(ctx, r.connection(imports.Nutanix))
		return ovirtSession{c, leave}, err
	}}
	return n
}

func (n *nutanix) close() { n.sess.drop() }
func (n *nutanix) ImportFrom() (imports.Connection, error) {
	return n.r.connection(imports.Nutanix), nil
}

func (n *nutanix) call(ctx context.Context, method, path string, body, into any) error {
	s, err := n.sess.get(ctx)
	if err != nil {
		return err
	}
	return classed(s.c.Do(ctx, method, path, body, into))
}

func ntxList[T any](ctx context.Context, n *nutanix, kind string) ([]T, error) {
	var all []T
	const page = 250
	for at := 0; at < 100000; at += page {
		var got struct {
			Entities []T `json:"entities"`
			Metadata struct {
				Total int `json:"total_matches"`
			} `json:"metadata"`
		}
		if err := n.call(ctx, http.MethodPost, "/"+kind+"s/list", map[string]any{"kind": kind, "length": page, "offset": at}, &got); err != nil {
			return nil, err
		}
		all = append(all, got.Entities...)
		if len(got.Entities) == 0 || at+page >= got.Metadata.Total {
			break
		}
	}
	return all, nil
}

type ntxMeta struct {
	UUID    string    `json:"uuid"`
	Created time.Time `json:"creation_time"`
}

type ntxVM struct {
	Metadata ntxMeta `json:"metadata"`
	Status   struct {
		Name    string `json:"name"`
		Cluster struct {
			Name string `json:"name"`
		} `json:"cluster_reference"`
		Resources struct {
			Sockets int    `json:"num_sockets"`
			Per     int    `json:"num_vcpus_per_socket"`
			Memory  int64  `json:"memory_size_mib"`
			Power   string `json:"power_state"`
			Host    struct {
				Name string `json:"name"`
			} `json:"host_reference"`
			Disks []struct {
				UUID  string `json:"uuid"`
				Bytes uint64 `json:"disk_size_bytes"`
				MiB   uint64 `json:"disk_size_mib"`
				Props struct {
					Type string `json:"device_type"`
					At   struct {
						Adapter string `json:"adapter_type"`
						Index   int    `json:"device_index"`
					} `json:"disk_address"`
				} `json:"device_properties"`
			} `json:"disk_list"`
			NICs []struct {
				MAC    string `json:"mac_address"`
				Subnet struct {
					Name string `json:"name"`
				} `json:"subnet_reference"`
				IPs []struct {
					IP string `json:"ip"`
				} `json:"ip_endpoint_list"`
			} `json:"nic_list"`
		} `json:"resources"`
	} `json:"status"`
}

func (n *nutanix) Info(ctx context.Context) Info {
	in := platformInfo(n.r)
	cs, err := ntxList[struct {
		Status struct {
			Resources struct {
				Config struct {
					Build struct {
						Version string `json:"version"`
					} `json:"build"`
				} `json:"config"`
			} `json:"resources"`
		} `json:"status"`
	}](ctx, n, "cluster")
	if err != nil {
		in.Message = err.Error()
		return in
	}
	in.State, in.Product = "running", "Nutanix Prism"
	for _, c := range cs {
		if v := c.Status.Resources.Config.Build.Version; v != "" {
			in.Version = v
		}
	}
	return in
}

func (n *nutanix) machine(v ntxVM) Machine {
	r := v.Status.Resources
	m := Machine{Hypervisor: n.r.ID(), ID: v.Metadata.UUID, Name: v.Status.Name, Type: "vm", State: map[string]string{"ON": "running", "OFF": "stopped", "PAUSED": "paused", "SUSPENDED": "paused"}[r.Power],
		VCPUs: max(1, r.Sockets) * max(1, r.Per), MemoryMiB: r.Memory, Addresses: []string{}, Node: r.Host.Name, Group: v.Status.Cluster.Name, Created: v.Metadata.Created}
	if m.State == "" {
		m.State = "unknown"
	}
	for _, x := range r.NICs {
		for _, ip := range x.IPs {
			if ip.IP != "" {
				m.Addresses = append(m.Addresses, ip.IP)
			}
		}
	}
	return m
}

func (n *nutanix) Machines(ctx context.Context) ([]Machine, error) {
	vms, err := ntxList[ntxVM](ctx, n, "vm")
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, v := range vms {
		out = append(out, n.machine(v))
	}
	return out, nil
}

func (n *nutanix) Inventory(ctx context.Context) (Inventory, error) {
	hs, err := ntxList[struct {
		Status struct {
			Name      string `json:"name"`
			Resources struct {
				Name    string `json:"name"`
				Memory  int64  `json:"memory_capacity_mib"`
				Cores   int    `json:"num_cpu_cores"`
				Sockets int    `json:"num_cpu_sockets"`
				Hyper   struct {
					VMs  int    `json:"num_vms"`
					Name string `json:"hypervisor_full_name"`
				} `json:"hypervisor"`
			} `json:"resources"`
		} `json:"status"`
	}](ctx, n, "host")
	if err != nil {
		return Inventory{}, err
	}
	var inv Inventory
	for _, h := range hs {
		r := h.Status.Resources
		name := h.Status.Name
		if name == "" {
			name = r.Name
		}
		if name != "" { // Prism Central lists itself, without a name
			inv.Nodes = append(inv.Nodes, Node{Name: name, State: "online", Version: r.Hyper.Name, CPUs: r.Cores, MemoryMiB: r.Memory, Machines: r.Hyper.VMs})
		}
	}
	ss, err := ntxList[struct {
		Status struct {
			Name string `json:"name"`
		} `json:"status"`
	}](ctx, n, "subnet")
	if err != nil {
		return inv, err
	}
	for _, s := range ss {
		inv.Networks = append(inv.Networks, Net{Name: s.Status.Name, Type: "subnet"})
	}
	return inv, nil
}

func (n *nutanix) Machine(ctx context.Context, id string) (Detail, error) {
	if err := uuidOnly(id); err != nil {
		return Detail{}, err
	}
	var raw json.RawMessage
	if err := n.call(ctx, http.MethodGet, "/vms/"+id, nil, &raw); err != nil {
		return Detail{}, err
	}
	var v ntxVM
	if err := json.Unmarshal(raw, &v); err != nil {
		return Detail{}, refusedf("Prism's answer cannot be read: %v", err)
	}
	d := Detail{Machine: n.machine(v), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, Can: can(n)}
	for _, x := range v.Status.Resources.Disks {
		size := x.Bytes
		if size == 0 {
			size = x.MiB << 20
		}
		d.Disks = append(d.Disks, Disk{Name: fmt.Sprintf("%s.%d", strings.ToLower(x.Props.At.Adapter), x.Props.At.Index), Source: x.UUID, SizeBytes: size, ReadOnly: x.Props.Type == "CDROM"})
	}
	for i, x := range v.Status.Resources.NICs {
		d.NICs = append(d.NICs, NIC{Name: "nic" + strconv.Itoa(i), Network: x.Subnet.Name, MAC: imports.MAC(x.MAC)})
	}
	var text any
	if json.Unmarshal(raw, &text) == nil {
		d.Definition = indent(text)
	}
	d.Actions = without(actionsFor(d.State, false), "resume")
	if d.State == "running" {
		d.Actions = []string{"shutdown", "reboot", "poweroff"}
	}
	return d, nil
}

func (n *nutanix) Options(ctx context.Context) (Options, error) {
	return Options{Missing: "make new machines in Prism, or bring them over from QEMU/KVM there"}, nil
}

func (n *nutanix) Create(ctx context.Context, _ Spec, _ func(string)) (string, error) {
	return "", refusedf("make new machines in Prism")
}

// update changes the specification of a machine, which Prism wants back whole.
func (n *nutanix) update(ctx context.Context, id string, change func(resources map[string]any)) error {
	if err := uuidOnly(id); err != nil {
		return err
	}
	var v map[string]any
	if err := n.call(ctx, http.MethodGet, "/vms/"+id, nil, &v); err != nil {
		return err
	}
	spec, _ := v["spec"].(map[string]any)
	res, _ := spec["resources"].(map[string]any)
	if res == nil {
		return refusedf("Prism does not say how the machine is made")
	}
	delete(v, "status")
	change(res)
	if err := n.call(ctx, http.MethodPut, "/vms/"+id, v, nil); err != nil {
		return err
	}
	return poll(ctx, pollEvery, func() (bool, error) {
		var got struct {
			Status struct {
				State string `json:"state"`
				Why   []struct {
					Message string `json:"message"`
				} `json:"message_list"`
			} `json:"status"`
		}
		if err := n.call(ctx, http.MethodGet, "/vms/"+id, nil, &got); err != nil {
			return false, err
		}
		if got.Status.State == "ERROR" {
			why := "Prism refused the change"
			if len(got.Status.Why) > 0 {
				why = got.Status.Why[0].Message
			}
			return true, refusedf("%s", why)
		}
		return got.Status.State == "COMPLETE", nil
	})
}

func (n *nutanix) Action(ctx context.Context, id, action string) error {
	var power, how string
	switch action {
	case "start":
		power = "ON"
	case "shutdown":
		power, how = "OFF", "ACPI"
	case "poweroff":
		power, how = "OFF", "HARD"
	case "reboot":
		if err := uuidOnly(id); err != nil {
			return err
		}
		return n.call(ctx, http.MethodPost, "/vms/"+id+"/acpi_reboot", map[string]any{}, nil)
	default:
		return invalidf("no such action")
	}
	return n.update(ctx, id, func(r map[string]any) {
		r["power_state"] = power
		if how != "" {
			r["power_state_mechanism"] = map[string]any{"mechanism": how}
		}
	})
}

func (n *nutanix) Change(ctx context.Context, id string, c Change) error {
	d, err := n.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	if c.AddDiskGiB > 0 || c.NIC != "" || c.GrowDisk != "" {
		return refusedf("change disks and networks in Prism")
	}
	return n.update(ctx, id, func(r map[string]any) {
		if c.VCPUs > 0 {
			r["num_sockets"], r["num_vcpus_per_socket"] = c.VCPUs, 1
		}
		if c.MemoryMiB > 0 {
			r["memory_size_mib"] = c.MemoryMiB
		}
	})
}

func (n *nutanix) Delete(ctx context.Context, id string) error {
	d, err := n.Machine(ctx, id)
	if err != nil {
		return err
	}
	if d.State != "stopped" {
		return refusedf("%s is not switched off; stop it first", d.Name)
	}
	return n.call(ctx, http.MethodDelete, "/vms/"+id, nil, nil)
}

// ---- OpenStack -------------------------------------------------------------------------------

type openstack struct {
	noSerial
	r    Remote
	sess kept[*imports.Stack]
}

func newOpenStack(r Remote) *openstack {
	o := &openstack{r: r}
	o.sess = kept[*imports.Stack]{life: time.Hour, close: (*imports.Stack).Close, open: func(ctx context.Context) (*imports.Stack, error) {
		return imports.DialStack(ctx, r.connection(imports.OpenStack))
	}}
	return o
}

func (o *openstack) close() { o.sess.drop() }
func (o *openstack) ImportFrom() (imports.Connection, error) {
	return o.r.connection(imports.OpenStack), nil
}

func (o *openstack) call(ctx context.Context, method, service, path string, body, into any) error {
	s, err := o.sess.get(ctx)
	if err != nil {
		return err
	}
	return classed(s.Do(ctx, method, service, path, body, into))
}

func osList[T any](ctx context.Context, o *openstack, service, path, key string, id func(T) string) ([]T, error) {
	s, err := o.sess.get(ctx)
	if err != nil {
		return nil, err
	}
	l, err := imports.StackList(ctx, s, service, path, key, id)
	return l, classed(err)
}

func (o *openstack) Info(ctx context.Context) Info {
	in := platformInfo(o.r)
	if _, err := o.sess.get(ctx); err != nil {
		in.Message = err.Error()
		return in
	}
	in.State, in.Product = "running", "OpenStack"
	return in
}

type osServer struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Status  string    `json:"status"`
	Created time.Time `json:"created"`
	Host    string    `json:"OS-EXT-SRV-ATTR:host"` // for administrators
	Zone    string    `json:"OS-EXT-AZ:availability_zone"`
	Flavor  struct {
		Name string `json:"original_name"`
		CPUs int    `json:"vcpus"`
		RAM  int64  `json:"ram"`
	} `json:"flavor"`
	Addresses map[string][]struct {
		Addr string `json:"addr"`
		MAC  string `json:"OS-EXT-IPS-MAC:mac_addr"`
	} `json:"addresses"`
	Volumes []osRef `json:"os-extended-volumes:volumes_attached"`
}

type osRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func refID(r osRef) string { return r.ID }

func (o *openstack) machine(s osServer) Machine {
	m := Machine{Hypervisor: o.r.ID(), ID: s.ID, Name: s.Name, Type: "vm", State: "unknown", VCPUs: s.Flavor.CPUs, MemoryMiB: s.Flavor.RAM, Image: s.Flavor.Name, Addresses: []string{}, Node: s.Host, Created: s.Created}
	if m.Node == "" {
		m.Node = s.Zone
	}
	switch s.Status {
	case "ACTIVE", "PASSWORD", "MIGRATING", "VERIFY_RESIZE", "RESIZE":
		m.State = "running"
	case "SHUTOFF", "SHELVED", "SHELVED_OFFLOADED", "SOFT_DELETED":
		m.State = "stopped"
	case "PAUSED", "SUSPENDED":
		m.State = "paused"
	case "BUILD", "REBOOT", "HARD_REBOOT", "REBUILD":
		m.State = "starting"
	case "ERROR":
		m.State = "failed"
	}
	for _, net := range sortedKeys(s.Addresses) {
		for _, a := range s.Addresses[net] {
			m.Addresses = append(m.Addresses, a.Addr)
		}
	}
	return m
}

func (o *openstack) Machines(ctx context.Context) ([]Machine, error) {
	ss, err := osList(ctx, o, "compute", "/servers/detail", "servers", func(s osServer) string { return s.ID })
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, s := range ss {
		out = append(out, o.machine(s))
	}
	return out, nil
}

func (o *openstack) Inventory(ctx context.Context) (Inventory, error) {
	nets, err := osList(ctx, o, "network", "/networks", "networks", refID)
	if err != nil {
		return Inventory{}, err
	}
	var inv Inventory
	for _, n := range nets {
		inv.Networks = append(inv.Networks, Net{Name: n.Name, Type: "network"})
	}
	return inv, nil // its hosts are the business of the cloud's operator
}

func (o *openstack) server(ctx context.Context, id string) (osServer, any, error) {
	if err := uuidOnly(id); err != nil {
		return osServer{}, nil, err
	}
	var raw struct {
		Server json.RawMessage `json:"server"`
	}
	if err := o.call(ctx, http.MethodGet, "compute", "/servers/"+id, nil, &raw); err != nil {
		return osServer{}, nil, err
	}
	var s osServer
	var text any
	if err := json.Unmarshal(raw.Server, &s); err != nil {
		return s, nil, refusedf("the cloud's answer cannot be read: %v", err)
	}
	return s, text, json.Unmarshal(raw.Server, &text)
}

func (o *openstack) Machine(ctx context.Context, id string) (Detail, error) {
	s, text, err := o.server(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Machine: o.machine(s), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: false, Can: can(o), Definition: indent(text)}
	for _, v := range s.Volumes {
		var got struct {
			Volume struct {
				Name string `json:"name"`
				Size uint64 `json:"size"`
			} `json:"volume"`
		}
		_ = o.call(ctx, http.MethodGet, "volume", "/volumes/"+v.ID, nil, &got)
		d.Disks = append(d.Disks, Disk{Name: "volume " + v.ID[:min(8, len(v.ID))], Source: got.Volume.Name, SizeBytes: got.Volume.Size << 30})
	}
	seen := map[string]bool{}
	for _, net := range sortedKeys(s.Addresses) {
		for _, a := range s.Addresses[net] {
			if !seen[a.MAC] {
				seen[a.MAC] = true
				d.NICs = append(d.NICs, NIC{Name: net, Network: net, MAC: a.MAC})
			}
		}
	}
	d.Actions = actionsFor(d.State, true)
	if d.State != "running" {
		d.Can = without(d.Can, CanLink)
	}
	return d, nil
}

func (o *openstack) Options(ctx context.Context) (Options, error) {
	out := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}, SSHKey: false}
	imgs, err := osList(ctx, o, "image", "/images?status=active", "images", refID)
	if err != nil {
		return out, err
	}
	for _, i := range imgs {
		out.Images = append(out.Images, Choice{Value: i.ID, Label: i.Name})
	}
	nets, err := osList(ctx, o, "network", "/networks", "networks", refID)
	if err != nil {
		return out, err
	}
	for _, n := range nets {
		out.Networks = append(out.Networks, Choice{Value: n.ID, Label: n.Name})
	}
	if len(out.Images) == 0 {
		out.Missing = "the project has no image to start from"
	}
	return out, nil
}

type osFlavor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	CPUs int    `json:"vcpus"`
	RAM  int64  `json:"ram"`
	Disk int64  `json:"disk"`
}

// flavor finds the smallest size that has at least what is asked for.
func (o *openstack) flavor(ctx context.Context, cpus int, mem, disk int64) (osFlavor, error) {
	fs, err := osList(ctx, o, "compute", "/flavors/detail", "flavors", func(f osFlavor) string { return f.ID })
	if err != nil {
		return osFlavor{}, err
	}
	best := -1
	for i, f := range fs {
		if f.CPUs < cpus || f.RAM < mem || f.Disk > 0 && f.Disk < disk {
			continue
		}
		if best < 0 || f.CPUs*4096+int(f.RAM) < fs[best].CPUs*4096+int(fs[best].RAM) {
			best = i
		}
	}
	if best < 0 {
		return osFlavor{}, refusedf("the cloud has no flavour with %d CPUs and %d MiB", cpus, mem)
	}
	return fs[best], nil
}

func (o *openstack) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	opt, err := o.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(opt, 0, 0); err != nil {
		return "", err
	}
	f, err := o.flavor(ctx, s.VCPUs, s.MemoryMiB, s.DiskGiB)
	if err != nil {
		return "", err
	}
	body := map[string]any{"name": s.Name, "flavorRef": f.ID, "networks": []map[string]string{{"uuid": s.Network}}}
	if f.Disk == 0 { // such sizes start from a volume
		body["block_device_mapping_v2"] = []map[string]any{{"boot_index": 0, "uuid": s.Image, "source_type": "image", "destination_type": "volume", "volume_size": max(10, s.DiskGiB), "delete_on_termination": true}}
	} else {
		body["imageRef"] = s.Image
	}
	report("Creating it with the size " + f.Name + "…")
	var got struct {
		Server osRef `json:"server"`
	}
	if err := o.call(ctx, http.MethodPost, "compute", "/servers", map[string]any{"server": body}, &got); err != nil {
		return "", err
	}
	id := got.Server.ID
	err = poll(ctx, pollEvery, func() (bool, error) {
		sv, _, err := o.server(ctx, id)
		if err == nil && sv.Status == "ERROR" {
			return true, refusedf("the cloud could not start the machine")
		}
		return sv.Status == "ACTIVE", err
	})
	if err == nil && !s.Start {
		err = o.Action(ctx, id, "poweroff")
	}
	return id, err
}

func (o *openstack) act(ctx context.Context, id string, body map[string]any, into any) error {
	return o.call(ctx, http.MethodPost, "compute", "/servers/"+id+"/action", body, into)
}

func (o *openstack) Action(ctx context.Context, id, action string) error {
	s, _, err := o.server(ctx, id)
	if err != nil {
		return err
	}
	switch action {
	case "start":
		return o.act(ctx, id, map[string]any{"os-start": nil}, nil)
	case "shutdown", "poweroff": // the cloud asks the system first and cuts the power later
		return o.act(ctx, id, map[string]any{"os-stop": nil}, nil)
	case "reboot":
		return o.act(ctx, id, map[string]any{"reboot": map[string]string{"type": "SOFT"}}, nil)
	case "pause":
		return o.act(ctx, id, map[string]any{"suspend": nil}, nil)
	case "resume":
		if s.Status == "PAUSED" {
			return o.act(ctx, id, map[string]any{"unpause": nil}, nil)
		}
		return o.act(ctx, id, map[string]any{"resume": nil}, nil)
	}
	return invalidf("no such action")
}

func (o *openstack) Delete(ctx context.Context, id string) error {
	s, _, err := o.server(ctx, id)
	if err != nil {
		return err
	}
	if st := o.machine(s).State; st != "stopped" && st != "failed" { // the cloud would not mind
		return refusedf("%s is not switched off; stop it first", s.Name)
	}
	return o.call(ctx, http.MethodDelete, "compute", "/servers/"+id, nil, nil)
}

func (*openstack) Snapshot(context.Context, string, string, string) error {
	return refusedf("a snapshot in OpenStack is a new image; make it in the cloud's dashboard")
}

func (o *openstack) Change(ctx context.Context, id string, c Change) error {
	d, err := o.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	if c.AddDiskGiB > 0 || c.NIC != "" || c.GrowDisk != "" {
		return refusedf("change volumes and networks in the cloud's dashboard")
	}
	cpus, mem := d.VCPUs, d.MemoryMiB
	if c.VCPUs > 0 {
		cpus = c.VCPUs
	}
	if c.MemoryMiB > 0 {
		mem = c.MemoryMiB
	}
	f, err := o.flavor(ctx, cpus, mem, 0)
	if err != nil {
		return err
	}
	if err := o.act(ctx, id, map[string]any{"resize": map[string]string{"flavorRef": f.ID}}, nil); err != nil {
		return err
	}
	err = poll(ctx, pollEvery, func() (bool, error) {
		s, _, err := o.server(ctx, id)
		if err == nil && s.Status == "ERROR" {
			return true, refusedf("the cloud could not change the size")
		}
		return s.Status == "VERIFY_RESIZE", err
	})
	if err != nil {
		return err
	}
	return o.act(ctx, id, map[string]any{"confirmResize": nil}, nil)
}

// ConsoleLink is the cloud's own noVNC page; the token in it opens this one screen.
func (o *openstack) ConsoleLink(ctx context.Context, id string) (string, error) {
	if err := uuidOnly(id); err != nil {
		return "", err
	}
	var got struct {
		Console struct {
			URL string `json:"url"`
		} `json:"remote_console"`
	}
	err := o.call(ctx, http.MethodPost, "compute", "/servers/"+id+"/remote-consoles", map[string]any{"remote_console": map[string]string{"protocol": "vnc", "type": "novnc"}}, &got)
	if err == nil && !strings.HasPrefix(got.Console.URL, "https://") && !strings.HasPrefix(got.Console.URL, "http://") {
		return "", refusedf("the cloud gave no address for the screen")
	}
	return got.Console.URL, err
}
