package hypervisors

// Plain KVM of another host, without VirtoMir there: the libvirt driver with what QEMU has and
// the others lack. Installing VirtoMir on that host gives everything (internal/api/addhost.go);
// this is for hosts where nothing may be installed.

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type kvm struct {
	*libvirtDriver
	busy, all uint64 // the node's CPU time at the last look
}

func newKVM(r Remote, h *libvirtDriver) *kvm { return &kvm{libvirtDriver: h} }

func (h *kvm) Machines(ctx context.Context) ([]Machine, error) {
	ms, err := h.libvirtDriver.Machines(ctx)
	if err != nil {
		return nil, err
	}
	l, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	// Statistics are a bonus: an old libvirt without them still has its list.
	recs, err := l.ConnectGetAllDomainStats(nil, uint32(libvirt.DomainStatsCPUTotal|libvirt.DomainStatsBalloon|libvirt.DomainStatsInterface|libvirt.DomainStatsBlock), uint32(libvirt.ConnectGetAllDomainsStatsActive))
	if err != nil {
		return ms, nil //nolint:nilerr // see above
	}
	for _, r := range recs {
		i := slices.IndexFunc(ms, func(m Machine) bool { return m.ID == r.Dom.Name })
		if i < 0 || ms[i].State != "running" {
			continue
		}
		ms[i].Usage, ms[i].raw = kvmUsage(r.Params)
	}
	return ms, nil
}

func kvmUsage(ps []libvirt.TypedParam) (*Usage, counters) {
	u, c := &Usage{}, counters{at: time.Now()}
	var rss, unused, balloon float64
	for _, p := range ps {
		v := typed(p.Value.I)
		f := p.Field
		switch {
		case f == "cpu.time":
			c.cpu = v / 1e9
		case f == "balloon.rss":
			rss = v
		case f == "balloon.usable":
			unused = v
		case f == "balloon.current":
			balloon = v
		case strings.HasPrefix(f, "block.") && strings.HasSuffix(f, ".rd.bytes"):
			c.diskRead += v
		case strings.HasPrefix(f, "block.") && strings.HasSuffix(f, ".wr.bytes"):
			c.diskWrite += v
		case strings.HasPrefix(f, "net.") && strings.HasSuffix(f, ".rx.bytes"): // seen from the host: what the machine sent
			c.netIn += v
		case strings.HasPrefix(f, "net.") && strings.HasSuffix(f, ".tx.bytes"):
			c.netOut += v
		}
	}
	u.MemoryUsedMiB = int64(rss) >> 10
	if unused > 0 && balloon > unused {
		u.MemoryUsedMiB = int64(balloon-unused) >> 10
	}
	return u, c
}

func typed(v any) float64 {
	switch v := v.(type) {
	case int32:
		return float64(v)
	case uint32:
		return float64(v)
	case int64:
		return float64(v)
	case uint64:
		return float64(v)
	case float64:
		return v
	}
	return 0
}

func (h *kvm) Inventory(ctx context.Context) (Inventory, error) {
	l, err := h.connect(ctx)
	if err != nil {
		return Inventory{}, err
	}
	var inv Inventory
	_, mem, cpus, _, _, _, _, _, err := l.NodeGetInfo()
	if err != nil {
		return inv, err
	}
	name, err := l.ConnectGetHostname()
	if err != nil {
		return inv, err
	}
	doms, _, err := l.ConnectListAllDomains(1, 0)
	if err != nil {
		return inv, err
	}
	n := Node{Name: name, State: "online", CPUs: int(cpus), MemoryMiB: int64(mem / 1024), Machines: len(doms), Usage: &Usage{}}
	// libvirt wants to be asked for exactly as many figures as it has.
	_, count, _ := l.NodeGetMemoryStats(0, -1, 0)
	if st, _, err := l.NodeGetMemoryStats(count, -1, 0); err == nil {
		var free uint64
		for _, s := range st {
			if s.Field == "free" || s.Field == "buffers" || s.Field == "cached" {
				free += s.Value
			}
		}
		if mem > free {
			n.Usage.MemoryUsedMiB = int64((mem - free) / 1024)
		}
	}
	_, count, _ = l.NodeGetCPUStats(-1, 0, 0)
	if st, _, err := l.NodeGetCPUStats(-1, count, 0); err == nil {
		var busy, all uint64
		for _, s := range st {
			all += s.Value
			if s.Field == "kernel" || s.Field == "user" {
				busy += s.Value
			}
		}
		h.mu.Lock()
		if h.all > 0 && all > h.all && busy >= h.busy {
			n.Usage.CPUPercent = float64(busy-h.busy) * 100 / float64(all-h.all)
		}
		h.busy, h.all = busy, all
		h.mu.Unlock()
	}
	inv.Nodes = []Node{n}
	pools, _, err := l.ConnectListAllStoragePools(1, libvirt.ConnectListStoragePoolsActive)
	if err != nil {
		return inv, err
	}
	for _, p := range pools {
		if _, size, used, _, err := l.StoragePoolGetInfo(p); err == nil {
			inv.Stores = append(inv.Stores, Datastore{Name: p.Name, Type: "pool", TotalBytes: size, UsedBytes: used})
		}
	}
	nets, _, err := l.ConnectListAllNetworks(1, libvirt.ConnectListNetworksActive)
	if err != nil {
		return inv, err
	}
	for _, n := range nets {
		inv.Networks = append(inv.Networks, Net{Name: n.Name, Type: "network"})
	}
	return inv, nil
}

func (h *kvm) Machine(ctx context.Context, id string) (Detail, error) {
	d, err := h.libvirtDriver.Machine(ctx, id)
	if err != nil {
		return d, err
	}
	d.Can = can(h)
	l, dom, err := h.lookup(ctx, id)
	if err != nil {
		return d, err
	}
	d.CanSnapshot = snapshottable(d.Definition)
	snaps, _, err := l.DomainListAllSnapshots(dom, 1, 0)
	if err != nil {
		return d, classify(err)
	}
	for _, s := range snaps {
		at := Snapshot{Name: s.Name}
		if raw, err := l.DomainSnapshotGetXMLDesc(s, 0); err == nil {
			var x struct {
				Created string `xml:"creationTime"`
			}
			if xml.Unmarshal([]byte(raw), &x) == nil {
				if sec, err := strconv.ParseInt(x.Created, 10, 64); err == nil {
					at.Created = time.Unix(sec, 0)
				}
			}
		}
		d.Snapshots = append(d.Snapshots, at)
	}
	if _, _, err := vncOf(d.Definition); err != nil {
		d.Can = without(d.Can, CanScreen)
	}
	return d, nil
}

// snapshottable: libvirt keeps snapshots inside the disks, which only qcow2 can.
func snapshottable(definition string) bool {
	var x libvirtxml.Domain
	if x.Unmarshal(definition) != nil || x.Devices == nil {
		return false
	}
	if x.OS != nil && x.OS.NVRam != nil && x.OS.NVRam.NVRam != "" && x.OS.NVRam.Format != "qcow2" {
		return false
	}
	n := 0
	for _, d := range x.Devices.Disks {
		if d.ReadOnly != nil || d.Device != "" && d.Device != "disk" {
			continue
		}
		if d.Driver == nil || d.Driver.Type != "qcow2" {
			return false
		}
		n++
	}
	return n > 0
}

// vncOf finds where the VNC server of a running machine listens on its host.
func vncOf(definition string) (network, address string, err error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(definition); err != nil {
		return "", "", err
	}
	if x.Devices != nil {
		for _, g := range x.Devices.Graphics {
			v := g.VNC
			if v == nil {
				continue
			}
			if v.Socket != "" {
				return "unix", v.Socket, nil
			}
			host := v.Listen
			for _, s := range v.Listeners {
				if s.Socket != nil && s.Socket.Socket != "" {
					return "unix", s.Socket.Socket, nil
				}
				if s.Address != nil && s.Address.Address != "" {
					host = s.Address.Address
				}
			}
			if v.Port > 0 {
				if host == "" || host == "0.0.0.0" || host == "::" {
					host = "127.0.0.1"
				}
				return "tcp", net.JoinHostPort(host, strconv.Itoa(v.Port)), nil
			}
		}
	}
	return "", "", refusedf("the machine has to run, with a VNC screen, for that")
}

func (h *kvm) Screen(ctx context.Context, id string) (Screen, error) {
	l, dom, err := h.lookup(ctx, id)
	if err != nil {
		return Screen{}, err
	}
	raw, err := l.DomainGetXMLDesc(dom, libvirt.DomainXMLSecure)
	if err != nil {
		return Screen{}, classify(err)
	}
	network, at, err := vncOf(raw)
	if err != nil {
		return Screen{}, err
	}
	var c *sshConn
	if network == "unix" {
		c, err = startSSH(imports.SSHCommand(h.address, "exec nc -U "+quote(at)))
	} else {
		args, dest := imports.SSHOptions(h.address, "-p")
		c, err = startSSH(append(append([]string{"ssh", "-T"}, args...), "-W", at, "--", dest))
	}
	if err != nil {
		return Screen{}, err
	}
	var x libvirtxml.Domain
	s := Screen{Conn: c}
	if x.Unmarshal(raw) == nil && x.Devices != nil {
		for _, g := range x.Devices.Graphics {
			if g.VNC != nil {
				s.Password = g.VNC.Passwd
			}
		}
	}
	return s, nil
}

func (h *kvm) Snapshot(ctx context.Context, id, do, name string) error {
	l, dom, err := h.lookup(ctx, id)
	if err != nil {
		return err
	}
	if do == "take" {
		if err := snapName(name); err != nil {
			return err
		}
		raw, err := (&libvirtxml.DomainSnapshot{Name: name, Description: "VirtoMir"}).Marshal()
		if err != nil {
			return err
		}
		_, err = l.DomainSnapshotCreateXML(dom, raw, 0)
		return classify(err)
	}
	s, err := l.DomainSnapshotLookupByName(dom, name, 0)
	if err != nil {
		return fmt.Errorf("%w: there is no snapshot %s", ErrNotFound, name)
	}
	if do == "restore" {
		return classify(l.DomainRevertToSnapshot(s, 0))
	}
	return classify(l.DomainSnapshotDelete(s, 0))
}

func (h *kvm) Change(ctx context.Context, id string, c Change) error {
	d, err := h.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	l, dom, err := h.lookup(ctx, id)
	if err != nil {
		return err
	}
	raw, err := l.DomainGetXMLDesc(dom, libvirt.DomainXMLInactive|libvirt.DomainXMLSecure)
	if err != nil {
		return classify(err)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(raw); err != nil {
		return err
	}
	// The definition changes; a running machine gets it with its next start.
	if c.VCPUs > 0 {
		x.VCPU = &libvirtxml.DomainVCPU{Value: uint(c.VCPUs)}
		x.VCPUs = nil
		if x.CPU != nil {
			x.CPU.Topology = nil
		}
	}
	if c.MemoryMiB > 0 {
		x.Memory = &libvirtxml.DomainMemory{Value: uint(c.MemoryMiB), Unit: "MiB"}
		x.CurrentMemory = nil
	}
	if c.NIC != "" {
		found := false
		for i := range x.Devices.Interfaces {
			n := &x.Devices.Interfaces[i]
			if n.MAC != nil && slices.ContainsFunc(d.NICs, func(s NIC) bool { return s.Name == c.NIC && s.MAC == n.MAC.Address }) {
				n.Source, found = &libvirtxml.DomainInterfaceSource{Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: c.Network}}, true
			}
		}
		if !found {
			return invalidf("the machine has no adapter %q", c.NIC)
		}
	}
	made := ""
	if c.AddDiskGiB > 0 {
		pool, err := l.StoragePoolLookupByName(c.Storage)
		if err != nil {
			return invalidf("there is no storage pool %q", c.Storage)
		}
		dev := ""
		for r := 'a'; r <= 'z'; r++ {
			// Those of the definition: one added while it runs is not in the machine yet.
			if t := "vd" + string(r); !slices.ContainsFunc(x.Devices.Disks, func(k libvirtxml.DomainDisk) bool { return k.Target != nil && k.Target.Dev == t }) {
				dev = t
				break
			}
		}
		if dev == "" {
			return refusedf("the machine takes no more disks")
		}
		vx := libvirtxml.StorageVolume{Name: id + "-" + dev + ".qcow2", Capacity: &libvirtxml.StorageVolumeSize{Unit: "GiB", Value: uint64(c.AddDiskGiB)},
			Target: &libvirtxml.StorageVolumeTarget{Format: &libvirtxml.StorageVolumeTargetFormat{Type: "qcow2"}}}
		text, err := vx.Marshal()
		if err != nil {
			return err
		}
		vol, err := l.StorageVolCreateXML(pool, text, 0)
		if err != nil {
			return classify(err)
		}
		if made, err = l.StorageVolGetPath(vol); err != nil {
			return err
		}
		x.Devices.Disks = append(x.Devices.Disks, libvirtxml.DomainDisk{Device: "disk", Driver: &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "qcow2"},
			Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: made}}, Target: &libvirtxml.DomainDiskTarget{Dev: dev, Bus: "virtio"}})
		defer func() {
			if made != "" {
				_ = l.StorageVolDelete(vol, 0)
			}
		}()
	}
	if c.VCPUs > 0 || c.MemoryMiB > 0 || c.NIC != "" || made != "" {
		text, err := x.Marshal()
		if err != nil {
			return err
		}
		if _, err := l.DomainDefineXMLFlags(text, libvirt.DomainDefineValidate); err != nil {
			return classify(err)
		}
		made = "" // it is the machine's now
	}
	if c.GrowDisk != "" {
		return h.grow(l, dom, d, c)
	}
	return nil
}

func (h *kvm) grow(l *libvirt.Libvirt, dom libvirt.Domain, d Detail, c Change) error {
	i := slices.IndexFunc(d.Disks, func(x Disk) bool { return x.Name == c.GrowDisk })
	size := uint64(c.GrowToGiB) << 30
	if d.State == "running" || d.State == "paused" {
		return classify(l.DomainBlockResize(dom, c.GrowDisk, size, libvirt.DomainBlockResizeBytes))
	}
	v, err := l.StorageVolLookupByPath(d.Disks[i].Source)
	if err != nil {
		return refusedf("the disk is in no storage pool of that host: start the machine and try again")
	}
	return classify(l.StorageVolResize(v, size, 0))
}

func (h *kvm) ImportFrom() (imports.Connection, error) {
	return imports.Connection{Kind: imports.KVM, Address: h.address}, nil
}

// Clone copies the disks and the definition; the addresses of the adapters are new.
func (h *kvm) Clone(ctx context.Context, id, name string, report func(string)) (made string, err error) {
	if !nameRE.MatchString(name) {
		return "", invalidf("the name takes small letters, digits and dashes (at most 42)")
	}
	l, dom, err := h.lookup(ctx, id)
	if err != nil {
		return "", err
	}
	if st, _, _, _, _, err := l.DomainGetInfo(dom); err != nil { //nolint:dogsled // libvirt's reply
		return "", classify(err)
	} else if s := libvirt.DomainState(st); s != libvirt.DomainShutoff && s != libvirt.DomainCrashed {
		return "", refusedf("%s is running; shut it down first, so that the copy is whole", id)
	}
	if _, err := l.DomainLookupByName(name); err == nil {
		return "", refusedf("there is already a machine called %s", name)
	}
	raw, err := l.DomainGetXMLDesc(dom, libvirt.DomainXMLInactive|libvirt.DomainXMLSecure)
	if err != nil {
		return "", classify(err)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(raw); err != nil {
		return "", err
	}
	x.Name, x.UUID, x.ID = name, "", nil
	if x.OS != nil && x.OS.NVRam != nil { // a new one is made from its template
		x.OS.NVRam.NVRam, x.OS.NVRam.Source = "", nil
	}
	if x.SysInfo != nil {
		x.SysInfo = nil // it carries the UUID of the first
	}
	var vols []libvirt.StorageVol
	defer func() {
		if err != nil {
			for _, v := range vols {
				_ = l.StorageVolDelete(v, 0)
			}
		}
	}()
	if x.Devices == nil {
		return "", refusedf("the machine has no disks")
	}
	for i := range x.Devices.Interfaces {
		x.Devices.Interfaces[i].MAC, x.Devices.Interfaces[i].Target = nil, nil
	}
	for i := range x.Devices.Disks {
		d := &x.Devices.Disks[i]
		if d.ReadOnly != nil || d.Shareable != nil || d.Device != "" && d.Device != "disk" || d.Target == nil {
			continue
		}
		src, err := l.StorageVolLookupByPath(diskSource(*d))
		if err != nil {
			return "", refusedf("the disk %s is in no storage pool of that host, so it cannot be copied from here", d.Target.Dev)
		}
		pool, err := l.StoragePoolLookupByVolume(src)
		if err != nil {
			return "", classify(err)
		}
		_, size, _, err := l.StorageVolGetInfo(src)
		if err != nil {
			return "", classify(err)
		}
		format := "raw"
		if d.Driver != nil && d.Driver.Type != "" {
			format = d.Driver.Type
		}
		vol := name + "-" + d.Target.Dev + "." + format
		if len(vols) == 0 {
			vol = name + "." + format
		}
		text, err := (&libvirtxml.StorageVolume{Name: vol, Capacity: &libvirtxml.StorageVolumeSize{Unit: "bytes", Value: size},
			Target: &libvirtxml.StorageVolumeTarget{Format: &libvirtxml.StorageVolumeTargetFormat{Type: format}}}).Marshal()
		if err != nil {
			return "", err
		}
		report("Copying the disk " + d.Target.Dev + "…")
		v, err := l.StorageVolCreateXMLFrom(pool, text, src, 0)
		if err != nil {
			return "", fmt.Errorf("copy the disk %s: %w", d.Target.Dev, err)
		}
		vols = append(vols, v)
		at, err := l.StorageVolGetPath(v)
		if err != nil {
			return "", err
		}
		if d.Source.Block != nil {
			d.Source = &libvirtxml.DomainDiskSource{Block: &libvirtxml.DomainDiskSourceBlock{Dev: at}}
		} else {
			d.Source = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: at}}
		}
		d.BackingStore, d.Serial = nil, ""
	}
	if len(vols) == 0 {
		return "", refusedf("the machine has no disks")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	report("Defining the machine…")
	text, err := x.Marshal()
	if err != nil {
		return "", err
	}
	if _, err := l.DomainDefineXMLFlags(text, 0); err != nil {
		return "", classify(err)
	}
	return name, nil
}

// Save reads the disks over SSH; a running machine goes on in an overlay meanwhile.
func (h *kvm) Save(ctx context.Context, id, dir string, report func(string)) (string, error) {
	return imports.SaveLibvirt(ctx, h.address, id, dir, report)
}
