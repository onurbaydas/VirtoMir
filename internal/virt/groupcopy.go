package virt

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// Copying several machines at one point in time, for whole environments. The copies keep the
// MAC addresses of their sources and get networks of their own, so nothing inside them has to
// be configured again. The sources keep running: they stand still only while the copy begins.

// GroupMember is one machine to copy and the name of its copy.
type GroupMember struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// GroupSpec says what to copy and where the copies are connected.
type GroupSpec struct {
	Members []GroupMember
	// Linked shares unchanged blocks where that is safe: overlays on a template, reflinks on
	// btrfs and XFS. Everything else is copied in full; GroupCopy.How tells.
	Linked bool
	// Networks maps what an adapter is connected to (NICKey) to the libvirt network its copy
	// joins. An adapter without an entry is a mistake, never a way out: the copy is refused.
	Networks map[string]string
	Owner    string
	Project  string
}

// How a machine's disks were copied.
const (
	CopyOverlay = "overlay" // qcow2 overlay on a template
	CopyReflink = "reflink" // shared blocks
	CopyLive    = "live"    // backup job of the running machine
	CopyFull    = "full"    // of a stopped machine
)

// GroupCopy is one finished copy.
type GroupCopy struct {
	Source string   `json:"source"`
	UUID   string   `json:"uuid"`
	Name   string   `json:"name"`
	How    string   `json:"how"`
	Frozen bool     `json:"frozen"` // the guest's file systems were frozen for it
	Notes  []string `json:"notes,omitempty"`
}

// GroupNIC is an adapter of a machine as the copy sees it.
type GroupNIC struct {
	MAC string `json:"mac"`
	Key string `json:"key"`
}

// NICKey names what an adapter is connected to, as "network:default" or "bridge:br0".
func NICKey(n libvirtxml.DomainInterface) string {
	s := n.Source
	switch {
	case s == nil:
		return "other:none"
	case s.Network != nil:
		return "network:" + s.Network.Network
	case s.Bridge != nil:
		return "bridge:" + s.Bridge.Bridge
	case s.Direct != nil:
		return "direct:" + s.Direct.Dev
	case s.User != nil:
		return "other:user"
	}
	return "other:device"
}

// GroupNICs lists a machine's adapters.
func (c *Client) GroupNICs(uuid string) ([]GroupNIC, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return nil, err
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return nil, err
	}
	out := []GroupNIC{}
	if x.Devices != nil {
		for _, n := range x.Devices.Interfaces {
			g := GroupNIC{Key: NICKey(n)}
			if n.MAC != nil {
				g.MAC = strings.ToLower(n.MAC.Address)
			}
			out = append(out, g)
		}
	}
	return out, nil
}

// CreateSegment makes a network that is a bridge and nothing else: the host has no address on
// it, serves no DHCP there and does not route it.
func (c *Client) CreateSegment(name, bridge string) error {
	doc, err := segmentXML(name, bridge)
	if err != nil {
		return err
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	if _, err := l.NetworkLookupByName(name); err == nil {
		return refusedf("A network named %s already exists.", name)
	}
	n, err := l.NetworkDefineXML(doc)
	if err != nil {
		return classify(err)
	}
	if err := l.NetworkCreate(n); err != nil {
		_ = l.NetworkUndefine(n)
		return classify(err)
	}
	_ = l.NetworkSetAutostart(n, 1)
	return nil
}

func segmentXML(name, bridge string) (string, error) {
	if err := checkName("Network", name); err != nil {
		return "", err
	}
	if !ifaceNameRE.MatchString(bridge) {
		return "", invalidf("%q cannot be the name of a bridge.", bridge)
	}
	x := libvirtxml.Network{Name: name, Bridge: &libvirtxml.NetworkBridge{Name: bridge, STP: "on", Delay: "0"}}
	return x.Marshal()
}

// groupDisk is one disk of a machine being copied.
type groupDisk struct {
	disk   *libvirtxml.DomainDisk
	src    string
	target string // the new file (reflink) or volume path
	vol    libvirt.StorageVol
}

type groupMachine struct {
	GroupMember
	d       libvirt.Domain
	x       *libvirtxml.Domain
	running bool // has to stand still while the copy begins
	paused  bool // was paused already and stays so
	disks   []groupDisk
	out     GroupCopy
}

// CopyGroup copies the machines and returns the copies, shut off, with the moment their disks
// are from. If anything fails nothing is left behind.
func (c *Client) CopyGroup(ctx context.Context, spec GroupSpec, report func(string)) (out []GroupCopy, at time.Time, err error) {
	if len(spec.Members) == 0 {
		return nil, at, invalidf("Choose at least one machine.")
	}
	l, err := c.conn()
	if err != nil {
		return nil, at, err
	}
	var undo []func()
	defer func() {
		if err != nil {
			for _, f := range slices.Backward(undo) {
				f()
			}
		}
	}()

	var ms []*groupMachine
	for _, m := range spec.Members {
		if err := checkName("Machine", m.Name); err != nil {
			return nil, at, err
		}
		_, d, err := c.lookup(m.UUID)
		if err != nil {
			return nil, at, err
		}
		if _, err := l.DomainLookupByName(m.Name); err == nil {
			return nil, at, refusedf("A machine named %s already exists.", m.Name)
		}
		sum, err := summary(l, d)
		if err != nil {
			return nil, at, classify(err)
		}
		running, paused := isOn(sum.State), sum.State == StatePaused
		release, err := c.leases.take("copy", !running && !paused, machineKey(formatUUID(d.UUID)), nameKey(m.Name))
		if err != nil {
			return nil, at, err
		}
		defer release()
		x, err := c.parseDomain(l, d, true)
		if err != nil {
			return nil, at, err
		}
		if running || paused {
			// The files the machine writes to now: a snapshot may have moved it on to others.
			live, err := c.parseDomain(l, d, false)
			if err != nil {
				return nil, at, err
			}
			useLiveDisks(x, live)
		}
		g := &groupMachine{GroupMember: m, d: d, x: x, running: running, paused: paused}
		g.out = GroupCopy{Source: formatUUID(d.UUID), Name: m.Name}
		for _, disk := range templateDisks(x) {
			if disk.Source == nil || disk.Source.File == nil || disk.Source.File.File == "" {
				return nil, at, refusedf("Disk %s of %s is not a file image; environments copy file-based disks only.", targetOf(disk), d.Name)
			}
			if diskKeyID(*disk) != "" {
				return nil, at, refusedf("Disk %s of %s is encrypted; a copy would be written out unencrypted.", targetOf(disk), d.Name)
			}
			g.disks = append(g.disks, groupDisk{disk: disk, src: disk.Source.File.File})
		}
		notes, err := isolateCopy(x, m.Name, spec.Networks)
		if err != nil {
			return nil, at, err
		}
		g.out.Notes = notes
		ms = append(ms, g)
	}

	// The copies belong to no machine until they are defined: mark them as being written.
	mark := func(p string) func() { return inFlight.add(p) }
	var live []*groupMachine
	for _, g := range ms {
		if !g.running && !g.paused {
			continue
		}
		live = append(live, g)
		g.out.How = CopyLive
		if spec.Linked && canReflink(g.disks) {
			g.out.How = CopyReflink
		}
		for i := range g.disks {
			gd := &g.disks[i]
			if g.out.How == CopyReflink {
				gd.target = path.Join(path.Dir(gd.src), cloneVolName(g.Name, gd.disk))
				if _, err := os.Lstat(gd.target); !errors.Is(err, fs.ErrNotExist) {
					return nil, at, refusedf("%s exists already.", gd.target)
				}
				defer mark(gd.target)()
				continue
			}
			src, err := l.StorageVolLookupByPath(gd.src)
			if err != nil {
				return nil, at, refusedf("%s is not in a storage pool, so VirtoMir cannot copy it. Add its directory as a pool first.", gd.src)
			}
			info, err := volumeInfo(l, src)
			if err != nil {
				return nil, at, err
			}
			vol, p, err := createVolume(l, src.Pool, fmt.Sprintf("%s-%s.qcow2", g.Name, targetOf(gd.disk)), info.CapacityBytes, "qcow2")
			if err != nil {
				return nil, at, err
			}
			defer mark(p)()
			undo = append(undo, func() { dropVolume(c.log, l, vol) })
			gd.vol, gd.target = vol, p
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, at, err
	}

	report("Taking the common point in time…")
	at, began, err := c.commonPoint(l, live, func(p string) { undo = append(undo, func() { _ = os.Remove(p) }) })
	defer func() {
		if err != nil {
			for _, g := range began { // before the targets are removed
				_ = l.DomainAbortJob(g.d)
			}
		}
	}()
	if err != nil {
		return nil, at, err
	}
	for _, g := range began {
		if err := c.waitBackup(ctx, l, g.d, func(s string) { report(g.d.Name + ": " + s) }); err != nil {
			return nil, at, fmt.Errorf("copy %s: %w", g.d.Name, err)
		}
	}

	for _, g := range ms {
		template := !g.running && !g.paused && c.meta(l, g.d).Template
		for i := range g.disks {
			gd := &g.disks[i]
			if err := ctx.Err(); err != nil {
				return nil, at, err
			}
			switch {
			case g.out.How == CopyLive:
				gd.disk.Driver = qcow2Driver(gd.disk.Driver)
			case g.out.How == CopyReflink:
				if p, err := l.StoragePoolLookupByTargetPath(path.Dir(gd.target)); err == nil {
					_ = l.StoragePoolRefresh(p, 0)
				}
			case spec.Linked && template:
				report(fmt.Sprintf("Linking %s…", path.Base(gd.src)))
				vol, p, err := overlayVolume(l, gd.src, fmt.Sprintf("%s-%s.qcow2", g.Name, targetOf(gd.disk)))
				if err != nil {
					return nil, at, err
				}
				undo = append(undo, func() { dropVolume(c.log, l, vol) })
				gd.target, gd.disk.Driver = p, qcow2Driver(gd.disk.Driver)
			default:
				report(fmt.Sprintf("Copying %s…", path.Base(gd.src)))
				done := mark(path.Join(path.Dir(gd.src), cloneVolName(g.Name, gd.disk)))
				defer done()
				vol, p, err := copyVolume(l, gd.src, cloneVolName(g.Name, gd.disk))
				if err != nil {
					return nil, at, err
				}
				undo = append(undo, func() { dropVolume(c.log, l, vol) })
				gd.target = p
			}
			gd.disk.Source.File.File, gd.disk.BackingStore = gd.target, nil
		}
		if g.out.How == "" {
			g.out.How = CopyFull
			if spec.Linked && template {
				g.out.How = CopyOverlay
			}
		}
		if at.IsZero() {
			at = time.Now()
		}
		if err := c.defineCopy(l, g, spec, template, &undo); err != nil {
			return nil, at, err
		}
		out = append(out, g.out)
	}
	c.log.Info("machines copied together", "count", len(out), "linked", spec.Linked)
	return out, at, nil
}

func (c *Client) defineCopy(l *libvirt.Libvirt, g *groupMachine, spec GroupSpec, template bool, undo *[]func()) error {
	// Boot entries live in the UEFI variables: some systems do not start without them.
	if v := nvramOf(g.x); v != "" {
		dst := filepath.Join(filepath.Dir(v), g.Name+"_VARS"+filepath.Ext(v))
		if err := copySmall(v, dst); err == nil {
			setNVRAM(g.x, dst)
			*undo = append(*undo, func() { _ = os.Remove(dst) })
		} else {
			setNVRAM(g.x, "")
			g.out.Notes = append(g.out.Notes, "The UEFI variables were not copied; the copy starts with fresh ones.")
		}
	}
	doc, err := g.x.Marshal()
	if err != nil {
		return err
	}
	nd, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	if err != nil {
		return classify(err)
	}
	*undo = append(*undo, func() {
		_ = l.DomainUndefineFlags(nd, libvirt.DomainUndefineNvram|libvirt.DomainUndefineTpm)
	})
	g.out.UUID = formatUUID(nd.UUID)
	m := vmMeta{Owner: spec.Owner, Project: spec.Project}
	if spec.Linked && template {
		m.LinkedFrom = g.out.Source
	}
	if err := c.writeMeta(l, nd, m); err != nil {
		return err
	}
	// The same rules around the copy as around its source.
	fw, err := c.Firewall(g.out.Source)
	if err != nil {
		return fmt.Errorf("read the firewall of %s: %w", g.d.Name, err)
	}
	if fw.Enabled {
		*undo = append(*undo, func() { _ = c.RemoveFirewall(g.out.UUID) })
		if _, err := c.SetFirewall(g.out.UUID, fw); err != nil {
			return fmt.Errorf("firewall of %s: %w", g.Name, err)
		}
	}
	return nil
}

// commonPoint lets all machines stand still at once, begins their copies and lets them go on.
// began are the machines whose copy still runs as a backup job.
func (c *Client) commonPoint(l *libvirt.Libvirt, ms []*groupMachine, made func(string)) (at time.Time, began []*groupMachine, err error) {
	if len(ms) == 0 {
		return at, nil, nil
	}
	var frozen, stopped []*groupMachine
	resume := func() {
		for _, g := range stopped {
			for range 3 {
				rerr := l.DomainResume(g.d)
				if rerr == nil {
					break
				}
				c.log.Error("a machine did not go on after a copy began", "domain", g.d.Name, "err", rerr)
				time.Sleep(200 * time.Millisecond)
			}
		}
		for _, g := range frozen {
			for range 3 {
				if _, terr := l.DomainFsthaw(g.d, nil, 0); terr == nil {
					break
				} else if g.out.Frozen {
					c.log.Error("guest file systems may still be frozen after a copy began", "domain", g.d.Name, "err", terr)
				}
			}
		}
	}
	defer resume()
	for _, g := range ms {
		if g.running && agentConnected(liveXML(c, l, g.d)) {
			_, ferr := l.DomainFsfreeze(g.d, nil, 0)
			g.out.Frozen = ferr == nil
			frozen = append(frozen, g) // also after an error: a late answer may have frozen it
		}
	}
	for _, g := range ms {
		if g.running {
			if err := l.DomainSuspend(g.d); err != nil {
				return at, nil, fmt.Errorf("pause %s: %w", g.d.Name, classify(err))
			}
			stopped = append(stopped, g)
		}
	}
	at = time.Now()
	for _, g := range ms {
		if g.out.How == CopyReflink { // QEMU flushed everything when it paused
			for _, gd := range g.disks {
				if err := reflink(gd.src, gd.target); err != nil {
					return at, began, fmt.Errorf("copy %s: %w", path.Base(gd.src), err)
				}
				made(gd.target)
			}
			continue
		}
		if len(g.disks) == 0 {
			continue
		}
		if err := l.DomainBackupBegin(g.d, groupBackupXML(g), nil, libvirt.DomainBackupBeginReuseExternal); err != nil {
			return at, began, fmt.Errorf("copy %s: %w", g.d.Name, classify(err))
		}
		began = append(began, g)
	}
	return at, began, nil
}

func liveXML(c *Client, l *libvirt.Libvirt, d libvirt.Domain) *libvirtxml.Domain {
	x, err := c.parseDomain(l, d, false)
	if err != nil {
		return &libvirtxml.Domain{}
	}
	return x
}

// groupBackupXML writes each writable disk into the volume made for it and leaves the others.
func groupBackupXML(g *groupMachine) string {
	var b strings.Builder
	b.WriteString("<domainbackup mode='push'><disks>")
	own := map[string]bool{}
	for _, gd := range g.disks {
		own[targetOf(gd.disk)] = true
		fmt.Fprintf(&b, "<disk name='%s' backup='yes' type='file'><target file='%s'/><driver type='qcow2'/></disk>",
			xmlEscape(targetOf(gd.disk)), xmlEscape(gd.target))
	}
	if g.x.Devices != nil {
		for i := range g.x.Devices.Disks {
			d := &g.x.Devices.Disks[i]
			if t := targetOf(d); !own[t] && (d.Device == "" || d.Device == "disk") {
				fmt.Fprintf(&b, "<disk name='%s' backup='no'/>", xmlEscape(t))
			}
		}
	}
	b.WriteString("</disks></domainbackup>")
	return b.String()
}

// waitBackup waits for a machine's backup job to end.
func (c *Client) waitBackup(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, report func(string)) error {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		typ, params, err := l.DomainGetJobStats(d, 0)
		if err != nil {
			return classify(err)
		}
		if libvirt.DomainJobType(typ) == libvirt.DomainJobNone {
			break
		}
		var done, total uint64
		for _, p := range params {
			switch p.Field {
			case "disk_processed":
				done = paramUint(p.Value)
			case "disk_total":
				total = paramUint(p.Value)
			}
		}
		if total > 0 {
			report(fmt.Sprintf("%d %% of %s", done*100/total, humanBytes(total)))
		}
	}
	typ, params, err := l.DomainGetJobStats(d, libvirt.DomainJobStatsCompleted)
	if err != nil {
		return classify(err)
	}
	if libvirt.DomainJobType(typ) != libvirt.DomainJobCompleted {
		for _, p := range params {
			if p.Field == "errmsg" {
				return errors.New(paramString(p.Value))
			}
		}
		return errors.New("the copy did not complete")
	}
	return nil
}

// useLiveDisks points the next-boot definition's disks at the files in use now.
func useLiveDisks(x, live *libvirtxml.Domain) {
	if live.Devices == nil {
		return
	}
	now := map[string]*libvirtxml.DomainDisk{}
	for i := range live.Devices.Disks {
		now[targetOf(&live.Devices.Disks[i])] = &live.Devices.Disks[i]
	}
	for _, d := range templateDisks(x) {
		if n := now[targetOf(d)]; n != nil && n.Source != nil && n.Source.File != nil {
			d.Source, d.Driver = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: n.Source.File.File}}, n.Driver
			if n.BackingStore != nil && n.BackingStore.Source != nil {
				d.BackingStore = n.BackingStore
			} else {
				d.BackingStore = nil
			}
		}
	}
}

// isolateCopy makes a definition one for a copy: a new name, the same MAC addresses, its own
// networks, and nothing that reaches a device or folder of the host. notes say what is missing.
func isolateCopy(x *libvirtxml.Domain, name string, networks map[string]string) (notes []string, err error) {
	source := x.Name
	nvram := nvramOf(x)
	var macs []*libvirtxml.DomainInterfaceMAC
	if x.Devices != nil {
		for i := range x.Devices.Disks {
			if d := &x.Devices.Disks[i]; d.Shareable != nil {
				return nil, refusedf("Disk %s of %s is shared with other machines; a copy would write to it too.", targetOf(d), source)
			}
		}
		for _, n := range x.Devices.Interfaces {
			macs = append(macs, n.MAC)
		}
	}
	prepareClone(x, name)
	setNVRAM(x, nvram) // copied by the caller
	x.Metadata = nil
	x.OnReboot = orDefault(x.OnReboot, "restart")
	dev := x.Devices
	if dev == nil {
		return nil, nil
	}
	for i := range dev.Interfaces {
		n := &dev.Interfaces[i]
		net, ok := networks[NICKey(*n)]
		if !ok || net == "" {
			return nil, refusedf("An adapter of %s (%s) has no isolated network to go to.", source, NICKey(*n))
		}
		n.MAC = macs[i]
		n.Source = &libvirtxml.DomainInterfaceSource{Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: net}}
		n.VLan, n.VirtualPort, n.PortOptions, n.Backend, n.Alias, n.Managed = nil, nil, nil, nil, nil, ""
		if n.FilterRef != nil && strings.HasPrefix(n.FilterRef.Filter, "virtomir-") {
			n.FilterRef = nil // the copy gets a filter of its own
		}
	}
	if len(dev.Hostdevs) > 0 {
		notes = append(notes, "Passed-through devices of the host are not in the copy.")
		dev.Hostdevs = nil
	}
	if len(dev.Filesystems) > 0 {
		notes = append(notes, "Folders shared with the host are not in the copy.")
		dev.Filesystems = nil
	}
	dev.Leases, dev.RedirDevs, dev.Shmems = nil, nil, nil
	if dev.VSock != nil && dev.VSock.CID != nil {
		dev.VSock.CID = &libvirtxml.DomainVSockCID{Auto: "yes"}
	}
	for i := range dev.TPMs {
		if b := dev.TPMs[i].Backend; b != nil && b.Passthrough != nil {
			notes = append(notes, "The host's TPM is not in the copy.")
			dev.TPMs = nil
			break
		} else if b != nil && b.Emulator != nil {
			notes = append(notes, "The copy has a new, empty TPM: a disk that is unlocked by the TPM asks for its recovery key.")
		}
	}
	return notes, nil
}

func nvramOf(x *libvirtxml.Domain) string {
	if x.OS == nil || x.OS.NVRam == nil {
		return ""
	}
	return x.OS.NVRam.NVRam
}

func setNVRAM(x *libvirtxml.Domain, p string) {
	if x.OS != nil && x.OS.NVRam != nil {
		x.OS.NVRam.NVRam = p
	}
}

// copySmall copies a file of at most 128 MiB (UEFI variables) to a new one.
func copySmall(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > 128<<20 {
		return errors.New("not a file of UEFI variables")
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// canReflink tries it with a small file next to every disk. A disk with a backing file is not
// shared: deleting a snapshot of the source would change what the copy reads.
func canReflink(disks []groupDisk) bool {
	seen := map[string]bool{}
	for _, gd := range disks {
		if gd.disk.BackingStore != nil && gd.disk.BackingStore.Source != nil {
			return false
		}
		dir := path.Dir(gd.src)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if !dirReflinks(dir) {
			return false
		}
	}
	return len(disks) > 0
}

func dirReflinks(dir string) bool {
	f, err := os.CreateTemp(dir, ".virtomir-reflink-*")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_, err = f.Write(make([]byte, 4096))
	if cerr := f.Close(); err != nil || cerr != nil {
		return false
	}
	to := f.Name() + ".copy"
	defer os.Remove(to)
	return reflink(f.Name(), to) == nil
}
