package hypervisors

// VMware vSphere: a vCenter with everything below it, or one ESXi host, through the same API.
// A machine's ID is its managed object ("vm-42").

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/nfc"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

type vmware struct {
	r    Remote
	sess kept[*govmomi.Client]
}

func newVMware(r Remote) *vmware {
	v := &vmware{r: r}
	v.sess = kept[*govmomi.Client]{open: v.signIn, life: 20 * time.Minute, close: func(c *govmomi.Client) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Logout(ctx)
	}}
	return v
}

func (v *vmware) close() { v.sess.drop() }

func (v *vmware) signIn(ctx context.Context) (*govmomi.Client, error) {
	at, err := imports.HTTPSHost(v.r.Address, "")
	if err != nil {
		return nil, err
	}
	if v.r.Username == "" || v.r.Password == "" {
		return nil, invalidf("give the user (root, or administrator@vsphere.local) and the password")
	}
	u, err := url.Parse(at + "/sdk")
	if err != nil {
		return nil, invalidf("the address cannot be used")
	}
	sc := soap.NewClient(u, false)
	if v.r.Fingerprint != "" {
		sc.SetThumbprint(u.Host, strings.ToUpper(v.r.Fingerprint))
	}
	c, err := vim25.NewClient(ctx, sc)
	if err != nil {
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) || soap.IsCertificateUntrusted(err) || strings.Contains(err.Error(), "thumbprint") {
			if f := certificateOf(ctx, u.Host); f != "" {
				return nil, &imports.UntrustedCert{Fingerprint: f}
			}
		}
		return nil, refusedf("%s does not answer like vCenter or ESXi: %v", v.r.Address, err)
	}
	cl := &govmomi.Client{Client: c, SessionManager: session.NewManager(c)}
	if err := cl.Login(ctx, url.UserPassword(v.r.Username, v.r.Password)); err != nil {
		if soap.IsSoapFault(err) {
			if _, ok := soap.ToSoapFault(err).VimFault().(types.InvalidLogin); ok {
				return nil, refusedf("VMware refuses the user or the password")
			}
		}
		return nil, refusedf("sign in to VMware: %s", strings.ReplaceAll(err.Error(), v.r.Password, "••••"))
	}
	return cl, nil
}

// certificateOf is the SHA-256 fingerprint of what a server shows, for a person to compare.
// The certificate is checked as always: one that nobody vouches for comes with the refusal.
func certificateOf(ctx context.Context, host string) string {
	if !strings.Contains(strings.TrimSuffix(host[strings.LastIndex(host, "]")+1:], "]"), ":") {
		host += ":443"
	}
	d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12}}
	c, err := d.DialContext(ctx, "tcp", host)
	var refused *tls.CertificateVerificationError
	if errors.As(err, &refused) && len(refused.UnverifiedCertificates) > 0 {
		return imports.Fingerprint(refused.UnverifiedCertificates[0])
	}
	if err != nil {
		return ""
	}
	defer c.Close()
	return imports.Fingerprint(c.(*tls.Conn).ConnectionState().PeerCertificates[0])
}

// vmErr says what VMware refused.
func vmErr(err error) error {
	if err == nil {
		return nil
	}
	var fault any
	if soap.IsSoapFault(err) {
		fault = soap.ToSoapFault(err).VimFault()
	} else if soap.IsVimFault(err) {
		fault = soap.ToVimFault(err)
	} else {
		var t interface{ Fault() types.BaseMethodFault }
		if errors.As(err, &t) {
			fault = t.Fault()
		}
	}
	name := strings.TrimPrefix(fmt.Sprintf("%T", fault), "*")
	switch {
	case strings.HasSuffix(name, "RestrictedVersion"):
		return refusedf("this ESXi host runs with the free license, which lets nobody change anything through the API: it can only be watched")
	case strings.HasSuffix(name, "ManagedObjectNotFound"):
		return fmt.Errorf("%w: VMware has no such machine any more", ErrNotFound)
	case strings.HasSuffix(name, "NoPermission"):
		return refusedf("the VMware user is not allowed to do that")
	case strings.HasSuffix(name, "ToolsUnavailable"):
		return refusedf("VMware Tools do not run in the machine, so it cannot be asked; force it off instead")
	case fault != nil:
		return refusedf("VMware: %v", err)
	}
	return err
}

func (v *vmware) client(ctx context.Context) (*govmomi.Client, error) {
	c, err := v.sess.get(ctx)
	if err != nil {
		return nil, err
	}
	if ok, err := c.SessionManager.SessionIsActive(ctx); err == nil && !ok {
		v.sess.drop()
		return v.sess.get(ctx)
	}
	return c, nil
}

func (v *vmware) Info(ctx context.Context) Info {
	in := platformInfo(v.r)
	c, err := v.client(ctx)
	if err != nil {
		in.Message = err.Error()
		return in
	}
	a := c.ServiceContent.About
	in.State, in.Version = "running", a.Version
	in.Product = a.Name
	return in
}

func retrieve[T any](ctx context.Context, c *govmomi.Client, kind string, props []string) ([]T, error) {
	w, err := view.NewManager(c.Client).CreateContainerView(ctx, c.ServiceContent.RootFolder, []string{kind}, true)
	if err != nil {
		return nil, vmErr(err)
	}
	defer after(ctx, func(ctx context.Context) { _ = w.Destroy(ctx) })
	var out []T
	return out, vmErr(w.Retrieve(ctx, []string{kind}, props, &out))
}

func (v *vmware) hosts(ctx context.Context, c *govmomi.Client) ([]mo.HostSystem, map[string]string, error) {
	hs, err := retrieve[mo.HostSystem](ctx, c, "HostSystem", []string{"name", "summary", "parent"})
	names := map[string]string{}
	for _, h := range hs {
		names[h.Self.Value] = h.Name
	}
	return hs, names, err
}

var vmProps = []string{"name", "summary", "guest", "snapshot", "config"}

func (v *vmware) machine(m mo.VirtualMachine, hosts map[string]string) Machine {
	s := m.Summary
	out := Machine{Hypervisor: v.r.ID(), ID: m.Self.Value, Name: m.Name, Type: "vm", State: "stopped", VCPUs: int(s.Config.NumCpu), MemoryMiB: int64(s.Config.MemorySizeMB),
		Image: s.Config.GuestFullName, Addresses: []string{}, Template: s.Config.Template}
	if h := s.Runtime.Host; h != nil {
		out.Node = hosts[h.Value]
	}
	switch {
	case s.Runtime.ConnectionState != "" && s.Runtime.ConnectionState != types.VirtualMachineConnectionStateConnected:
		out.State = "unknown"
	case s.Runtime.PowerState == types.VirtualMachinePowerStatePoweredOn:
		out.State = "running"
		out.Usage = &Usage{MemoryUsedMiB: int64(s.QuickStats.GuestMemoryUsage)}
		if s.Runtime.MaxCpuUsage > 0 {
			out.Usage.CPUPercent = float64(s.QuickStats.OverallCpuUsage) * 100 / float64(s.Runtime.MaxCpuUsage)
		}
	case s.Runtime.PowerState == types.VirtualMachinePowerStateSuspended:
		out.State = "paused"
	}
	if m.Guest != nil {
		for _, n := range m.Guest.Net {
			for _, a := range n.IpAddress {
				if !strings.HasPrefix(a, "fe80:") {
					out.Addresses = append(out.Addresses, a)
				}
			}
		}
	}
	if m.Config != nil && m.Config.CreateDate != nil {
		out.Created = *m.Config.CreateDate
	}
	return out
}

func (v *vmware) Machines(ctx context.Context) ([]Machine, error) {
	c, err := v.client(ctx)
	if err != nil {
		return nil, err
	}
	_, names, err := v.hosts(ctx, c)
	if err != nil {
		return nil, err
	}
	vms, err := retrieve[mo.VirtualMachine](ctx, c, "VirtualMachine", []string{"name", "summary", "guest.net"})
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, m := range vms {
		out = append(out, v.machine(m, names))
	}
	return out, nil
}

func (v *vmware) Inventory(ctx context.Context) (Inventory, error) {
	c, err := v.client(ctx)
	if err != nil {
		return Inventory{}, err
	}
	hs, _, err := v.hosts(ctx, c)
	if err != nil {
		return Inventory{}, err
	}
	var inv Inventory
	vms, err := retrieve[mo.VirtualMachine](ctx, c, "VirtualMachine", []string{"summary.runtime.host"})
	if err != nil {
		return inv, err
	}
	on := map[string]int{}
	for _, m := range vms {
		if h := m.Summary.Runtime.Host; h != nil {
			on[h.Value]++
		}
	}
	for _, h := range hs {
		n := Node{Name: h.Name, State: "offline", Machines: on[h.Self.Value]}
		if hw := h.Summary.Hardware; hw != nil {
			n.CPUs, n.MemoryMiB = int(hw.NumCpuThreads), hw.MemorySize>>20
			if rt := h.Summary.Runtime; rt != nil && rt.ConnectionState == types.HostSystemConnectionStateConnected {
				n.State = "online"
				n.Usage = &Usage{MemoryUsedMiB: int64(h.Summary.QuickStats.OverallMemoryUsage)}
				if mhz := int32(hw.NumCpuCores) * hw.CpuMhz; mhz > 0 {
					n.Usage.CPUPercent = float64(h.Summary.QuickStats.OverallCpuUsage) * 100 / float64(mhz)
				}
				if rt.InMaintenanceMode {
					n.State = "maintenance"
				}
			}
		}
		if p := h.Summary.Config.Product; p != nil {
			n.Version = p.Version
		}
		inv.Nodes = append(inv.Nodes, n)
	}
	ds, err := retrieve[mo.Datastore](ctx, c, "Datastore", []string{"summary"})
	if err != nil {
		return inv, err
	}
	for _, d := range ds {
		inv.Stores = append(inv.Stores, Datastore{Name: d.Summary.Name, Type: d.Summary.Type, TotalBytes: uint64(max(0, d.Summary.Capacity)), UsedBytes: uint64(max(0, d.Summary.Capacity-d.Summary.FreeSpace))})
	}
	nets, err := retrieve[mo.Network](ctx, c, "Network", []string{"name"})
	if err != nil {
		return inv, err
	}
	for _, n := range nets {
		if !strings.Contains(n.Name, "DVUplinks") {
			inv.Networks = append(inv.Networks, Net{Name: n.Name, Type: "port group"})
		}
	}
	return inv, nil
}

func (v *vmware) vm(ctx context.Context, id string) (*govmomi.Client, *object.VirtualMachine, error) {
	c, err := v.client(ctx)
	if err != nil {
		return nil, nil, err
	}
	if id == "" || strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
		return nil, nil, fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	return c, object.NewVirtualMachine(c.Client, types.ManagedObjectReference{Type: "VirtualMachine", Value: id}), nil
}

func (v *vmware) Machine(ctx context.Context, id string) (Detail, error) {
	c, vm, err := v.vm(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	var m mo.VirtualMachine
	if err := vm.Properties(ctx, vm.Reference(), vmProps, &m); err != nil {
		return Detail{}, vmErr(err)
	}
	hs, names, err := v.hosts(ctx, c)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Machine: v.machine(m, names), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: true, Can: can(v)}
	for _, h := range hs {
		if h.Name != d.Node && h.Summary.Runtime != nil && h.Summary.Runtime.ConnectionState == types.HostSystemConnectionStateConnected && !h.Summary.Runtime.InMaintenanceMode {
			d.Nodes = append(d.Nodes, h.Name)
		}
	}
	if m.Config != nil {
		l := object.VirtualDeviceList(m.Config.Hardware.Device)
		portgroups := v.portgroups(ctx, c)
		for _, dev := range l {
			switch x := dev.(type) {
			case *types.VirtualDisk:
				_, file := diskFile(x)
				d.Disks = append(d.Disks, Disk{Name: label(x), Source: file, SizeBytes: uint64(max(x.CapacityInBytes, x.CapacityInKB<<10))})
			case *types.VirtualCdrom:
				if b, ok := x.Backing.(*types.VirtualCdromIsoBackingInfo); ok {
					d.Disks = append(d.Disks, Disk{Name: label(x), Source: b.FileName, ReadOnly: true})
				}
			case types.BaseVirtualEthernetCard:
				card := x.GetVirtualEthernetCard()
				d.NICs = append(d.NICs, NIC{Name: label(dev), Network: networkOf(card, portgroups), MAC: imports.MAC(card.MacAddress)})
			}
		}
		d.Definition = vmxText(m, d, nil)
	}
	if m.Snapshot != nil {
		var walk func([]types.VirtualMachineSnapshotTree)
		walk = func(t []types.VirtualMachineSnapshotTree) {
			for _, s := range t {
				d.Snapshots = append(d.Snapshots, Snapshot{Name: s.Name, Created: s.CreateTime})
				walk(s.ChildSnapshotList)
			}
		}
		walk(m.Snapshot.RootSnapshotList)
	}
	d.Actions = actionsFor(d.State, true)
	if !c.IsVC() { // one ESXi host has nobody to copy or move it
		d.Can = without(d.Can, CanClone, CanMigrate)
	}
	if d.Template {
		d.Actions, d.CanSnapshot, d.Can = []string{}, false, []string{CanClone, CanDelete}
	}
	return d, nil
}

func label(d types.BaseVirtualDevice) string {
	if i := d.GetVirtualDevice().DeviceInfo; i != nil {
		return i.GetDescription().Label
	}
	return fmt.Sprint(d.GetVirtualDevice().Key)
}

func diskFile(d *types.VirtualDisk) (*types.ManagedObjectReference, string) {
	if b, ok := d.Backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
		f := b.GetVirtualDeviceFileBackingInfo()
		return f.Datastore, f.FileName
	}
	return nil, ""
}

// portgroups names the distributed ones, whose cards only carry a key.
func (v *vmware) portgroups(ctx context.Context, c *govmomi.Client) map[string]string {
	out := map[string]string{}
	nets, _ := retrieve[mo.Network](ctx, c, "Network", []string{"name"})
	for _, n := range nets {
		out[n.Self.Value] = n.Name
	}
	return out
}

func networkOf(card *types.VirtualEthernetCard, names map[string]string) string {
	switch b := card.Backing.(type) {
	case *types.VirtualEthernetCardNetworkBackingInfo:
		return b.DeviceName
	case *types.VirtualEthernetCardDistributedVirtualPortBackingInfo:
		if n := names[b.Port.PortgroupKey]; n != "" {
			return n
		}
		return b.Port.PortgroupKey
	}
	return ""
}

// vmxText describes the machine like the .vmx file it has on the datastore; disks names the
// files of a backup.
func vmxText(m mo.VirtualMachine, d Detail, disks []string) string {
	var b strings.Builder
	set := func(k string, val any) {
		fmt.Fprintf(&b, "%s = \"%s\"\n", k, strings.NewReplacer("\"", "'", "\n", " ", "\r", " ").Replace(fmt.Sprint(val)))
	}
	set("config.version", 8)
	set("displayName", d.Name)
	set("numvcpus", d.VCPUs)
	set("memsize", d.MemoryMiB)
	if c := m.Config; c != nil {
		set("guestOS", strings.TrimSuffix(c.GuestId, "Guest"))
		if c.Firmware == "efi" {
			set("firmware", "efi")
			if c.BootOptions != nil && c.BootOptions.EfiSecureBootEnabled != nil && *c.BootOptions.EfiSecureBootEnabled {
				set("uefi.secureBoot.enabled", "TRUE")
			}
		}
		for _, dev := range c.Hardware.Device {
			if _, ok := dev.(*types.VirtualTPM); ok {
				set("vtpm.present", "TRUE")
			}
		}
	}
	if disks == nil {
		for _, x := range d.Disks {
			if !x.ReadOnly {
				disks = append(disks, x.Source)
			}
		}
	}
	for i, f := range disks {
		k := fmt.Sprintf("scsi%d:%d", i/15, i%15+boolInt(i%15 >= 7))
		set(k+".present", "TRUE")
		set(k+".fileName", f)
	}
	for i, n := range d.NICs {
		k := fmt.Sprintf("ethernet%d", i)
		set(k+".present", "TRUE")
		set(k+".vnet", n.Network)
		set(k+".address", n.MAC)
	}
	return b.String()
}

func (v *vmware) wait(ctx context.Context, t *object.Task, err error) error {
	if err == nil {
		err = t.Wait(ctx)
	}
	return vmErr(err)
}

func (v *vmware) Options(ctx context.Context) (Options, error) {
	inv, err := v.Inventory(ctx)
	if err != nil {
		return Options{}, err
	}
	c, err := v.client(ctx)
	if err != nil {
		return Options{}, err
	}
	o := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}, Images: []Choice{{Value: "none", Label: "Nothing: an empty disk"}}}
	if c.IsVC() {
		vms, err := retrieve[mo.VirtualMachine](ctx, c, "VirtualMachine", []string{"name", "summary.config.template"})
		if err != nil {
			return o, err
		}
		for _, m := range vms {
			if m.Summary.Config.Template {
				o.Images = append(o.Images, Choice{Value: "template:" + m.Self.Value, Label: "Template " + m.Name})
			}
		}
	}
	ds, err := retrieve[mo.Datastore](ctx, c, "Datastore", []string{"summary", "browser"})
	if err != nil {
		return o, err
	}
	for _, d := range ds {
		if !d.Summary.Accessible {
			continue
		}
		o.Storages = append(o.Storages, Choice{Value: d.Summary.Name, Label: d.Summary.Name})
		for _, iso := range v.isos(ctx, c, d) {
			o.Images = append(o.Images, Choice{Value: iso, Label: path.Base(iso) + " (" + d.Summary.Name + ")"})
		}
	}
	for _, n := range inv.Networks {
		if !slices.ContainsFunc(o.Networks, func(x Choice) bool { return x.Value == n.Name }) {
			o.Networks = append(o.Networks, Choice{Value: n.Name, Label: n.Name})
		}
	}
	for _, n := range inv.Nodes {
		if n.State == "online" {
			o.Groups = append(o.Groups, Choice{Value: n.Name, Label: n.Name})
		}
	}
	switch {
	case len(o.Groups) == 0:
		o.Missing = "no ESXi host there is connected"
	case len(o.Storages) == 0:
		o.Missing = "no datastore there can be reached"
	}
	return o, nil
}

// isos are the installation images on a datastore; a slow one is left out.
func (v *vmware) isos(ctx context.Context, c *govmomi.Client, d mo.Datastore) []string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	b := object.NewHostDatastoreBrowser(c.Client, d.Browser)
	t, err := b.SearchDatastoreSubFolders(ctx, "["+d.Summary.Name+"]", &types.HostDatastoreBrowserSearchSpec{MatchPattern: []string{"*.iso"}})
	if err != nil {
		return nil
	}
	info, err := t.WaitForResult(ctx)
	if err != nil {
		return nil
	}
	var out []string
	if r, ok := info.Result.(types.ArrayOfHostDatastoreBrowserSearchResults); ok {
		for _, folder := range r.HostDatastoreBrowserSearchResults {
			for _, f := range folder.File {
				at := folder.FolderPath
				if !strings.HasSuffix(at, "/") && !strings.HasSuffix(at, "] ") {
					at += map[bool]string{true: " ", false: "/"}[strings.HasSuffix(at, "]")]
				}
				out = append(out, at+f.GetFileInfo().Path)
			}
		}
	}
	return out
}

// place finds the objects a new machine needs around a host.
func (v *vmware) place(ctx context.Context, c *govmomi.Client, host, store string) (folder *object.Folder, pool *object.ResourcePool, h *object.HostSystem, ds types.ManagedObjectReference, err error) {
	hs, _, err := v.hosts(ctx, c)
	if err != nil {
		return
	}
	i := slices.IndexFunc(hs, func(x mo.HostSystem) bool { return x.Name == host })
	if i < 0 {
		return nil, nil, nil, ds, invalidf("there is no host %q", host)
	}
	h = object.NewHostSystem(c.Client, hs[i].Self)
	if pool, err = h.ResourcePool(ctx); err != nil {
		return nil, nil, nil, ds, vmErr(err)
	}
	stores, err := retrieve[mo.Datastore](ctx, c, "Datastore", []string{"name", "host"})
	if err != nil {
		return
	}
	for _, d := range stores {
		if d.Name == store && slices.ContainsFunc(d.Host, func(m types.DatastoreHostMount) bool { return m.Key == hs[i].Self }) {
			ds = d.Self
		}
	}
	if store != "" && ds.Value == "" {
		return nil, nil, nil, ds, invalidf("%s does not reach the datastore %s", host, store)
	}
	// Up from the host to its datacenter, which has the folder of the machines.
	for at := hs[i].Parent; at != nil; {
		if at.Type == "Datacenter" {
			f, err := object.NewDatacenter(c.Client, *at).Folders(ctx)
			if err != nil {
				return nil, nil, nil, ds, vmErr(err)
			}
			return f.VmFolder, pool, h, ds, nil
		}
		var e mo.ManagedEntity
		if err := h.Properties(ctx, *at, []string{"parent"}, &e); err != nil {
			return nil, nil, nil, ds, vmErr(err)
		}
		at = e.Parent
	}
	return nil, nil, nil, ds, refusedf("the host is in no datacenter")
}

func (v *vmware) netBacking(ctx context.Context, c *govmomi.Client, name string) (types.BaseVirtualDeviceBackingInfo, error) {
	nets, err := retrieve[mo.Network](ctx, c, "Network", []string{"name"})
	if err != nil {
		return nil, err
	}
	for _, n := range nets {
		if n.Name != name {
			continue
		}
		var ref object.NetworkReference = object.NewNetwork(c.Client, n.Self)
		switch n.Self.Type {
		case "DistributedVirtualPortgroup":
			ref = object.NewDistributedVirtualPortgroup(c.Client, n.Self)
		case "OpaqueNetwork":
			ref = object.NewOpaqueNetwork(c.Client, n.Self)
		}
		b, err := ref.EthernetCardBackingInfo(ctx)
		return b, vmErr(err)
	}
	return nil, invalidf("there is no network %q", name)
}

func (v *vmware) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	o, err := v.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(o, 0, 0); err != nil {
		return "", err
	}
	if s.SSHKey != "" {
		return "", invalidf("VMware cannot put an SSH key into a machine")
	}
	c, err := v.client(ctx)
	if err != nil {
		return "", err
	}
	folder, pool, host, ds, err := v.place(ctx, c, s.Group, s.Storage)
	if err != nil {
		return "", err
	}
	var ref types.ManagedObjectReference
	if tpl, ok := strings.CutPrefix(s.Image, "template:"); ok {
		_, from, err := v.vm(ctx, tpl)
		if err != nil {
			return "", err
		}
		report("Copying the template…")
		p, h := pool.Reference(), host.Reference()
		t, err := from.Clone(ctx, folder, s.Name, types.VirtualMachineCloneSpec{PowerOn: s.Start,
			Location: types.VirtualMachineRelocateSpec{Pool: &p, Host: &h, Datastore: &ds},
			Config:   &types.VirtualMachineConfigSpec{NumCPUs: int32(s.VCPUs), MemoryMB: s.MemoryMiB}})
		if err != nil {
			return "", vmErr(err)
		}
		info, err := t.WaitForResult(ctx)
		if err != nil {
			return "", vmErr(err)
		}
		return info.Result.(types.ManagedObjectReference).Value, nil
	}
	if s.DiskGiB == 0 {
		s.DiskGiB = 32
	}
	windows := strings.Contains(strings.ToLower(s.Image), "win")
	var l object.VirtualDeviceList
	bus := "pvscsi"
	guest := "otherLinux64Guest"
	if windows { // pvscsi needs a driver disk there
		bus, guest = "lsilogic-sas", "windows9Server64Guest"
	}
	scsi, err := l.CreateSCSIController(bus)
	if err != nil {
		return "", err
	}
	l = append(l, scsi)
	ctrl, err := l.FindDiskController(l.Name(scsi))
	if err != nil {
		return "", err
	}
	disk := l.CreateDisk(ctrl, ds, "")
	disk.CapacityInKB = s.DiskGiB << 20
	l = append(l, disk)
	if s.Image != "none" {
		sata, err := l.CreateSATAController()
		if err != nil {
			return "", err
		}
		l = append(l, sata)
		cd := &types.VirtualCdrom{}
		cd.Key = l.NewKey()
		l.AssignController(cd, sata.(types.BaseVirtualController))
		l = append(l, l.InsertIso(cd, s.Image))
		cd.Connectable = &types.VirtualDeviceConnectInfo{StartConnected: true, Connected: true, AllowGuestControl: true}
	}
	if s.Network != "" {
		back, err := v.netBacking(ctx, c, s.Network)
		if err != nil {
			return "", err
		}
		card, err := l.CreateEthernetCard(map[bool]string{true: "e1000e", false: "vmxnet3"}[windows], back)
		if err != nil {
			return "", err
		}
		l = append(l, card)
	}
	change, err := l.ConfigSpec(types.VirtualDeviceConfigSpecOperationAdd)
	if err != nil {
		return "", err
	}
	report("Creating the machine…")
	t, err := folder.CreateVM(ctx, types.VirtualMachineConfigSpec{Name: s.Name, GuestId: guest, NumCPUs: int32(s.VCPUs), MemoryMB: s.MemoryMiB, Firmware: "efi",
		Files: &types.VirtualMachineFileInfo{VmPathName: "[" + s.Storage + "]"}, DeviceChange: change}, pool, host)
	if err != nil {
		return "", vmErr(err)
	}
	info, err := t.WaitForResult(ctx)
	if err != nil {
		return "", vmErr(err)
	}
	ref = info.Result.(types.ManagedObjectReference)
	if s.Start {
		report("Starting it…")
		if err := v.Action(ctx, ref.Value, "start"); err != nil {
			return ref.Value, fmt.Errorf("the machine was created but does not start: %w", err)
		}
	}
	return ref.Value, nil
}

func (v *vmware) Action(ctx context.Context, id, action string) error {
	_, vm, err := v.vm(ctx, id)
	if err != nil {
		return err
	}
	switch action {
	case "start", "resume":
		t, err := vm.PowerOn(ctx)
		return v.wait(ctx, t, err)
	case "poweroff":
		t, err := vm.PowerOff(ctx)
		return v.wait(ctx, t, err)
	case "pause":
		t, err := vm.Suspend(ctx)
		return v.wait(ctx, t, err)
	case "shutdown":
		return vmErr(vm.ShutdownGuest(ctx))
	case "reboot":
		return vmErr(vm.RebootGuest(ctx))
	}
	return invalidf("no such action")
}

func (v *vmware) Delete(ctx context.Context, id string) error {
	d, err := v.Machine(ctx, id)
	if err != nil {
		return err
	}
	if d.State != "stopped" {
		return refusedf("%s is not switched off; stop it first", d.Name)
	}
	_, vm, err := v.vm(ctx, id)
	if err != nil {
		return err
	}
	t, err := vm.Destroy(ctx)
	return v.wait(ctx, t, err)
}

func (*vmware) Console(context.Context, string) (engines.Terminal, error) {
	return nil, refusedf("VMware's machines have their screen in the vSphere client")
}

// ConsoleLink leads to VMware's own page, where the user signs in as somebody themselves: a
// link with a ticket would hand over the session VirtoMir works with.
func (v *vmware) ConsoleLink(ctx context.Context, id string) (string, error) {
	c, _, err := v.vm(ctx, id)
	if err != nil {
		return "", err
	}
	at, err := imports.HTTPSHost(v.r.Address, "")
	if err != nil {
		return "", classed(err)
	}
	if !c.IsVC() {
		return at + "/ui/#/console/" + id, nil
	}
	return at + "/ui/app/vm;nav=h/urn:vmomi:VirtualMachine:" + id + ":" + c.ServiceContent.About.InstanceUuid + "/summary", nil
}

func (v *vmware) Snapshot(ctx context.Context, id, do, name string) error {
	_, vm, err := v.vm(ctx, id)
	if err != nil {
		return err
	}
	switch do {
	case "take":
		if err := snapName(name); err != nil {
			return err
		}
		if s, err := vm.FindSnapshot(ctx, name); err == nil && s != nil { // names need not be unique there, but here
			return refusedf("there is already a snapshot %s", name)
		}
		t, err := vm.CreateSnapshot(ctx, name, "VirtoMir", false, false)
		return v.wait(ctx, t, err)
	case "restore":
		t, err := vm.RevertToSnapshot(ctx, name, false)
		return v.wait(ctx, t, err)
	}
	t, err := vm.RemoveSnapshot(ctx, name, false, types.NewBool(true))
	return v.wait(ctx, t, err)
}

func (v *vmware) Change(ctx context.Context, id string, ch Change) error {
	d, err := v.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := ch.check(d); err != nil {
		return err
	}
	c, vm, err := v.vm(ctx, id)
	if err != nil {
		return err
	}
	spec := types.VirtualMachineConfigSpec{NumCPUs: int32(ch.VCPUs), MemoryMB: ch.MemoryMiB}
	l, err := vm.Device(ctx)
	if err != nil {
		return vmErr(err)
	}
	edit := func(dev types.BaseVirtualDevice, op types.VirtualDeviceConfigSpecOperation, file types.VirtualDeviceConfigSpecFileOperation) {
		spec.DeviceChange = append(spec.DeviceChange, &types.VirtualDeviceConfigSpec{Operation: op, FileOperation: file, Device: dev})
	}
	for _, dev := range l {
		if x, ok := dev.(*types.VirtualDisk); ok && ch.GrowDisk != "" && label(dev) == ch.GrowDisk {
			x.CapacityInKB, x.CapacityInBytes = ch.GrowToGiB<<20, ch.GrowToGiB<<30
			edit(x, types.VirtualDeviceConfigSpecOperationEdit, "")
		}
		if x, ok := dev.(types.BaseVirtualEthernetCard); ok && ch.NIC != "" && label(dev) == ch.NIC {
			back, err := v.netBacking(ctx, c, ch.Network)
			if err != nil {
				return err
			}
			x.GetVirtualEthernetCard().Backing = back
			edit(dev, types.VirtualDeviceConfigSpecOperationEdit, "")
		}
	}
	if ch.AddDiskGiB > 0 {
		_, _, _, ds, err := v.place(ctx, c, d.Node, ch.Storage)
		if err != nil {
			return err
		}
		ctrl, err := l.FindDiskController("")
		if err != nil {
			return refusedf("the machine has no controller for another disk")
		}
		disk := l.CreateDisk(ctrl, ds, "")
		disk.CapacityInKB = ch.AddDiskGiB << 20
		edit(disk, types.VirtualDeviceConfigSpecOperationAdd, types.VirtualDeviceConfigSpecFileOperationCreate)
	}
	t, err := vm.Reconfigure(ctx, spec)
	return v.wait(ctx, t, err)
}

func (v *vmware) Clone(ctx context.Context, id, name string, report func(string)) (string, error) {
	if err := newName(name); err != nil {
		return "", err
	}
	c, vm, err := v.vm(ctx, id)
	if err != nil {
		return "", err
	}
	if !c.IsVC() {
		return "", refusedf("an ESXi host copies machines only with a vCenter")
	}
	d, err := v.Machine(ctx, id)
	if err != nil {
		return "", err
	}
	folder, pool, _, _, err := v.place(ctx, c, d.Node, "")
	if err != nil {
		return "", err
	}
	report("VMware copies the machine…")
	p := pool.Reference()
	t, err := vm.Clone(ctx, folder, name, types.VirtualMachineCloneSpec{Location: types.VirtualMachineRelocateSpec{Pool: &p}})
	if err != nil {
		return "", vmErr(err)
	}
	info, err := t.WaitForResult(ctx)
	if err != nil {
		return "", vmErr(err)
	}
	return info.Result.(types.ManagedObjectReference).Value, nil
}

func (v *vmware) Migrate(ctx context.Context, id, node string, report func(string)) error {
	c, vm, err := v.vm(ctx, id)
	if err != nil {
		return err
	}
	_, pool, host, _, err := v.place(ctx, c, node, "")
	if err != nil {
		return err
	}
	report("vMotion to " + node + "…")
	p, h := pool.Reference(), host.Reference()
	t, err := vm.Relocate(ctx, types.VirtualMachineRelocateSpec{Pool: &p, Host: &h}, types.VirtualMachineMovePriorityDefaultPriority)
	return v.wait(ctx, t, err)
}

// Save takes a snapshot of a running machine, downloads its disks and describes the machine
// next to them the way VMware Workstation does, which internal/imports reads.
func (v *vmware) Save(ctx context.Context, id, dir string, report func(string)) (string, error) {
	_, vm, err := v.vm(ctx, id)
	if err != nil {
		return "", err
	}
	d, err := v.Machine(ctx, id)
	if err != nil {
		return "", err
	}
	var m mo.VirtualMachine
	if err := vm.Properties(ctx, vm.Reference(), vmProps, &m); err != nil {
		return "", vmErr(err)
	}
	var lease *nfc.Lease
	if d.State == "stopped" && len(d.Snapshots) == 0 {
		lease, err = vm.Export(ctx)
	} else {
		name := "virtomir-backup-" + time.Now().Format("20060102-150405")
		report("VMware takes a snapshot")
		t, serr := vm.CreateSnapshot(ctx, name, "Made by VirtoMir for a backup; it is deleted afterwards.", false, d.State == "running" && m.Guest != nil && m.Guest.ToolsRunningStatus == "guestToolsRunning")
		if serr != nil {
			return "", vmErr(serr)
		}
		info, serr := t.WaitForResult(ctx)
		defer func() {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
			defer cancel()
			if t, err := vm.RemoveSnapshot(clean, name, false, types.NewBool(true)); err == nil {
				_ = t.Wait(clean)
			}
		}()
		if serr != nil {
			return "", vmErr(serr)
		}
		ref := info.Result.(types.ManagedObjectReference)
		lease, err = vm.ExportSnapshot(ctx, &ref)
	}
	if err != nil {
		return "", vmErr(err)
	}
	info, err := lease.Wait(ctx, nil)
	if err != nil {
		return "", vmErr(err)
	}
	up := lease.StartUpdater(ctx, info)
	var files []string
	for _, item := range info.Items {
		if !strings.EqualFold(filepath.Ext(item.Path), ".vmdk") {
			continue
		}
		name := fmt.Sprintf("disk-%d.vmdk", len(files))
		report(fmt.Sprintf("Downloading disk %d", len(files)+1))
		if err := lease.DownloadFile(ctx, filepath.Join(dir, name), item, soap.DefaultDownload); err != nil {
			up.Done()
			after(ctx, func(ctx context.Context) { _ = lease.Abort(ctx, nil) })
			return "", vmErr(err)
		}
		files = append(files, name)
	}
	up.Done()
	if err := lease.Complete(ctx); err != nil {
		return "", vmErr(err)
	}
	if len(files) == 0 {
		return "", refusedf("VMware gave no disks for the machine")
	}
	return imports.VMX, os.WriteFile(filepath.Join(dir, "machine.vmx"), []byte(vmxText(m, d, files)), 0o600)
}
