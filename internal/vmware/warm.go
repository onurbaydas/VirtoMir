package vmware

// Machines whose disks VirtoMir reads itself. A running machine is copied while it works:
// round after round only what changed since the last one (Changed Block Tracking), until little
// is left; then it is shut down in VMware and the last changes follow. A template, which
// virt-v2v cannot open, is copied in one go. virt-v2v then converts the copy on this host, which
// also removes VMware Tools and installs the virtio drivers.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/task"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
	"libvirt.org/go/libvirtxml"
)

const (
	warmSmall  = 512 << 20 // less than this left: time to switch over
	warmRounds = 12        // a machine that writes faster than this is taken over anyway
	rangeMost  = 32 << 20
	rangeGap   = 256 << 10
	snapshotNm = "VirtoMir migration"
)

var (
	warmPause   = 10 * time.Minute // between rounds while waiting for the chosen time
	warmPoll    = 5 * time.Second
	warmOff     = 20 * time.Minute // how long a guest may take to shut down
	warmRetries = 4
)

// whyOff says why a running machine cannot be copied while it runs, or "".
func whyOff(mv *mo.VirtualMachine) string {
	switch {
	case !mv.Capability.ChangeTrackingSupported:
		return "its virtual hardware is too old for change tracking"
	case mv.Snapshot != nil && len(mv.Snapshot.RootSnapshotList) > 0:
		return "it has snapshots, which change tracking cannot start with (delete them to migrate it while it runs)"
	case mv.Guest != nil && mv.Guest.ToolsRunningStatus != "" && mv.Guest.ToolsRunningStatus != string(types.VirtualMachineToolsRunningStatusGuestToolsRunning):
		return "VMware Tools does not run in it, so it could not be shut down cleanly at the end"
	}
	for _, dev := range mv.Config.Hardware.Device {
		if d, ok := dev.(*types.VirtualDisk); ok {
			if why := whyDisk(d); why != "" {
				return why
			}
		}
	}
	return ""
}

func whyDisk(d *types.VirtualDisk) string {
	name := "a disk"
	if i, ok := d.DeviceInfo.(*types.Description); ok && i.Label != "" {
		name = i.Label
	}
	mode := ""
	switch b := d.Backing.(type) {
	case *types.VirtualDiskFlatVer2BackingInfo:
		mode = b.DiskMode
	case *types.VirtualDiskSeSparseBackingInfo:
		mode = b.DiskMode
	case *types.VirtualDiskSparseVer2BackingInfo:
		mode = b.DiskMode
	default:
		return name + " is a raw device or of an old kind, which snapshots leave out"
	}
	if strings.HasPrefix(mode, "independent") {
		return name + " is independent, which snapshots leave out"
	}
	return ""
}

// extent is a piece of a disk.
type extent struct{ start, length int64 }

// sourceDisk is one disk as a round sees it.
type sourceDisk struct {
	key      int32
	size     int64
	changeID string
	url      *url.URL // of the flat file
	bus      string
}

// source is the machine in VMware; a stand-in in tests.
type source interface {
	// track switches change tracking on; the first snapshot starts it.
	track(ctx context.Context) error
	// snapshot freezes the disks; release drops it again.
	snapshot(ctx context.Context) (disks []sourceDisk, release func(context.Context) error, err error)
	// disks of a machine that is off and stays off.
	disks(ctx context.Context) ([]sourceDisk, error)
	// changed lists what differs since the change ID; "*" lists what is in use.
	changed(ctx context.Context, d sourceDisk, since string) ([]extent, error)
	read(ctx context.Context, d sourceDisk, e extent) (io.ReadCloser, error)
	shutdown(ctx context.Context) error
	start(ctx context.Context) error
	// untrack undoes track where it changed something.
	untrack(ctx context.Context) error
	definition() libvirtxml.Domain
}

// convertCopy copies the disks itself and lets virt-v2v convert the copy.
func (s *Converter) convertCopy(ctx context.Context, c Connection, vm VM, opts ConvertOpts, report func(string)) (string, error) {
	open := s.open
	if open == nil {
		open = openSource
	}
	src, done, err := open(ctx, c, vm)
	if err != nil {
		return "", redact(err, c.Password)
	}
	defer done()
	dir, err := os.MkdirTemp(opts.PoolPath, ".virtomir-warm-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)

	cp := &copier{src: src, dir: dir, report: report}
	defer cp.close()
	if vm.Template {
		err = cp.whole(ctx)
	} else {
		err = cp.warm(ctx, opts.CutoverAt)
	}
	uuid := ""
	if err == nil {
		uuid, err = s.convertLocal(ctx, src.definition(), cp, vm, opts, report)
	}
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if cp.tracked {
		_ = src.untrack(after)
	}
	if err != nil {
		if cp.stopped { // nothing took its place, so the original goes on
			if serr := src.start(after); serr != nil {
				return "", redact(refusedf("%v. %s is off in VMware and could not be started again: %v", err, vm.Name, serr), c.Password)
			}
			return "", redact(refusedf("%v. %s runs in VMware again.", err, vm.Name), c.Password)
		}
		return "", redact(err, c.Password)
	}
	if vm.Template {
		if err := s.client.SetTemplate(uuid, true); err != nil {
			report("The machine is here, but could not be marked as a template: " + err.Error())
		}
	}
	return uuid, nil
}

// convertLocal runs virt-v2v over the copy.
func (s *Converter) convertLocal(ctx context.Context, x libvirtxml.Domain, cp *copier, vm VM, opts ConvertOpts, report func(string)) (string, error) {
	cp.close()
	letters := map[string]int{}
	for i, d := range cp.last {
		prefix := map[string]string{"scsi": "sd", "sata": "sd", "ide": "hd"}[d.bus]
		x.Devices.Disks = append(x.Devices.Disks, libvirtxml.DomainDisk{Device: "disk", Driver: &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"},
			Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: cp.path(d.key)}},
			Target: &libvirtxml.DomainDiskTarget{Dev: prefix + letter(letters[prefix]), Bus: d.bus}, Boot: &libvirtxml.DomainDeviceBoot{Order: uint(i + 1)}})
		letters[prefix]++
	}
	doc, err := x.Marshal()
	if err != nil {
		return "", err
	}
	def := filepath.Join(cp.dir, "source.xml")
	if err := os.WriteFile(def, []byte(doc), 0o600); err != nil {
		return "", err
	}
	return s.runV2V(ctx, []string{"-i", "libvirtxml", def}, "", vm, opts, report)
}

// letter names the n-th disk: a … z, aa …
func letter(n int) string {
	if n >= 26 {
		return letter(n/26-1) + letter(n%26)
	}
	return string(rune('a' + n))
}

// copier keeps the local raw copies in step.
type copier struct {
	src     source
	dir     string
	report  func(string)
	files   map[int32]*os.File
	ids     map[int32]string // the change ID each copy is at
	last    []sourceDisk
	tracked bool // change tracking may have been switched on
	stopped bool // the machine was shut down in VMware
}

func (c *copier) path(key int32) string { return filepath.Join(c.dir, fmt.Sprintf("disk-%d.raw", key)) }

func (c *copier) close() {
	for k, f := range c.files {
		_ = f.Close()
		delete(c.files, k)
	}
}

// warm copies in rounds and shuts the machine down before the last one.
func (c *copier) warm(ctx context.Context, cutover time.Time) error {
	c.tracked = true
	if err := c.src.track(ctx); err != nil {
		return fmt.Errorf("change tracking cannot be switched on: %w", err)
	}
	before := int64(-1)
	for n := 1; ; n++ {
		copied, err := c.round(ctx, fmt.Sprintf("Round %d, the machine keeps running", n))
		if err != nil {
			return err
		}
		if wait := time.Until(cutover); wait > 0 {
			c.report(fmt.Sprintf("In step with VMware; switching over at %s", cutover.UTC().Format("2006-01-02 15:04 UTC")))
			if err := sleep(ctx, min(wait, warmPause)); err != nil {
				return err
			}
			continue
		}
		// Rounds help as long as each is clearly smaller than the one before.
		if n > 1 && (copied < warmSmall || n >= warmRounds || (before >= 0 && copied > before*3/4)) {
			break
		}
		if n > 1 {
			before = copied
		}
	}
	c.report("Shutting the machine down in VMware")
	c.stopped = true
	if err := c.src.shutdown(ctx); err != nil {
		return err
	}
	_, err := c.round(ctx, "The last changes")
	return err
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// round copies what changed since the one before, out of a snapshot.
func (c *copier) round(ctx context.Context, what string) (copied int64, err error) {
	disks, release, err := c.src.snapshot(ctx)
	if err != nil {
		return 0, fmt.Errorf("VMware could not take a snapshot: %w", err)
	}
	defer func() {
		after, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour) // consolidation takes its time
		defer cancel()
		if rerr := release(after); err == nil && rerr != nil {
			err = fmt.Errorf("VMware could not remove the snapshot %q: %w", snapshotNm, rerr)
		}
	}()
	if c.last != nil && len(disks) != len(c.last) {
		return 0, refusedf("the machine got or lost a disk while it was being copied")
	}
	type work struct {
		d     sourceDisk
		parts []extent
		whole bool
	}
	var all []work
	var total int64
	for _, d := range disks {
		since, again := c.ids[d.key]
		if c.last != nil && !again {
			return 0, refusedf("the disks of the machine changed while it was being copied")
		}
		if !again {
			since = "*"
		}
		parts, err := c.src.changed(ctx, d, since)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			parts = []extent{{0, d.size}} // some datastores cannot tell; the whole disk is right, too
		}
		parts = join(parts, d.size)
		for _, p := range parts {
			total += p.length
		}
		all = append(all, work{d: d, parts: parts, whole: !again})
	}
	var done atomic.Int64
	for _, w := range all {
		if err := c.copy(ctx, w.d, w.parts, w.whole, func(n int64) {
			c.report(fmt.Sprintf("%s: %d %% of %s", what, done.Add(n)*100/max(1, total), humanBytes(uint64(total))))
		}); err != nil {
			return 0, err
		}
		if c.ids == nil {
			c.ids = map[int32]string{}
		}
		c.ids[w.d.key] = w.d.changeID
	}
	c.last = disks
	return total, nil
}

// whole copies the disks of a machine that is off, all of them.
func (c *copier) whole(ctx context.Context) error {
	disks, err := c.src.disks(ctx)
	if err != nil {
		return err
	}
	var total int64
	for _, d := range disks {
		total += d.size
	}
	var done atomic.Int64
	for _, d := range disks {
		if err := c.copy(ctx, d, join([]extent{{0, d.size}}, d.size), true, func(n int64) {
			c.report(fmt.Sprintf("Copying the disks: %d %% of %s", done.Add(n)*100/max(1, total), humanBytes(uint64(total))))
		}); err != nil {
			return err
		}
	}
	c.last = disks
	return nil
}

// join merges neighbours and small gaps, and cuts what is too long for one request.
func join(parts []extent, size int64) []extent {
	parts = slices.Clone(parts)
	slices.SortFunc(parts, func(a, b extent) int { return int(min(1, max(-1, a.start-b.start))) })
	var merged []extent
	for _, p := range parts {
		p.start = max(0, p.start)
		p.length = min(p.length, size-p.start)
		if p.length <= 0 {
			continue
		}
		if n := len(merged); n > 0 && p.start <= merged[n-1].start+merged[n-1].length+rangeGap {
			m := &merged[n-1]
			m.length = max(m.length, p.start+p.length-m.start)
			continue
		}
		merged = append(merged, p)
	}
	var out []extent
	for _, p := range merged {
		for p.length > rangeMost {
			out = append(out, extent{p.start, rangeMost})
			p.start, p.length = p.start+rangeMost, p.length-rangeMost
		}
		out = append(out, p)
	}
	return out
}

// copy reads the parts, a few at a time, into the local file. fresh leaves out zeros, as the
// file has none yet.
func (c *copier) copy(ctx context.Context, d sourceDisk, parts []extent, fresh bool, told func(int64)) error {
	f := c.files[d.key]
	if f == nil {
		var err error
		if f, err = os.OpenFile(c.path(d.key), os.O_CREATE|os.O_RDWR, 0o600); err != nil {
			return err
		}
		if c.files == nil {
			c.files = map[int32]*os.File{}
		}
		c.files[d.key] = f
		if err := f.Truncate(d.size); err != nil {
			return err
		}
	}
	if st, err := f.Stat(); err != nil || st.Size() != d.size {
		return errors.Join(err, refusedf("a disk of the machine was resized while it was being copied"))
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	todo := make(chan extent)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for range 4 {
		wg.Go(func() {
			buf := make([]byte, 1<<20)
			for e := range todo {
				if err := c.part(ctx, f, d, e, fresh, buf); err != nil {
					cancel(err)
					return
				}
				mu.Lock()
				told(e.length)
				mu.Unlock()
			}
		})
	}
feed:
	for _, e := range parts {
		select {
		case todo <- e:
		case <-ctx.Done():
			break feed
		}
	}
	close(todo)
	wg.Wait()
	return context.Cause(ctx)
}

func (c *copier) part(ctx context.Context, f *os.File, d sourceDisk, e extent, fresh bool, buf []byte) error {
	var err error
	for try := range warmRetries {
		if try > 0 {
			if serr := sleep(ctx, time.Duration(try)*warmPoll); serr != nil {
				return serr
			}
		}
		if err = c.once(ctx, f, d, e, fresh, buf); err == nil || errors.Is(err, ErrInvalid) || errors.Is(err, ErrRefused) {
			return err
		}
	}
	return fmt.Errorf("reading a disk from VMware failed: %w", err)
}

var zeros [1 << 20]byte

func (c *copier) once(ctx context.Context, f *os.File, d sourceDisk, e extent, fresh bool, buf []byte) error {
	r, err := c.src.read(ctx, d, e)
	if err != nil {
		return err
	}
	defer r.Close()
	for at, end := e.start, e.start+e.length; at < end; {
		b := buf[:min(int64(len(buf)), end-at)]
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if !fresh || string(b) != string(zeros[:len(b)]) {
			if _, err := f.WriteAt(b, at); err != nil {
				return refusedf("writing the copy failed: %v", err)
			}
		}
		at += int64(len(b))
	}
	return nil
}

// ---- The real one ---------------------------------------------------------------------------

type vsphere struct {
	cl     *govmomi.Client
	vm     *object.VirtualMachine
	dcPath string
	vmName string
	turned bool // change tracking was off before
	snap   *types.ManagedObjectReference
	def    libvirtxml.Domain
}

func openSource(ctx context.Context, c Connection, vm VM) (source, func(), error) {
	cl, done, err := dial(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	v := &vsphere{cl: cl, vm: object.NewVirtualMachine(cl.Client, types.ManagedObjectReference{Type: "VirtualMachine", Value: vm.ID}), vmName: vm.Name}
	fail := func(err error) (source, func(), error) { done(); return nil, nil, err }
	f := find.NewFinder(cl.Client, false)
	dc, err := f.DatacenterOrDefault(ctx, vm.Datacenter)
	if err != nil {
		return fail(err)
	}
	v.dcPath = dc.InventoryPath
	var m mo.VirtualMachine
	if err := v.vm.Properties(ctx, v.vm.Reference(), []string{"config"}, &m); err != nil {
		return fail(err)
	}
	if m.Config == nil {
		return fail(refusedf("%s has no configuration VMware can read.", vm.Name))
	}
	v.def = definitionOf(vm, m.Config)
	return v, done, nil
}

// definitionOf writes the machine as virt-v2v reads it; the disks follow with the copy.
func definitionOf(vm VM, cfg *types.VirtualMachineConfigInfo) libvirtxml.Domain {
	x := libvirtxml.Domain{Type: "kvm", Name: vm.Name, Memory: &libvirtxml.DomainMemory{Value: uint(max(vm.MemoryMiB, 1)), Unit: "MiB"},
		VCPU: &libvirtxml.DomainVCPU{Value: uint(max(vm.VCPUs, 1))}, OS: &libvirtxml.DomainOS{Type: &libvirtxml.DomainOSType{Arch: "x86_64", Type: "hvm"}},
		Features: &libvirtxml.DomainFeatureList{ACPI: &libvirtxml.DomainFeature{}, APIC: &libvirtxml.DomainFeatureAPIC{}}, Devices: &libvirtxml.DomainDeviceList{}}
	if cfg.Firmware == string(types.GuestOsDescriptorFirmwareTypeEfi) {
		x.OS.Firmware = "efi"
		x.OS.Loader = &libvirtxml.DomainLoader{Readonly: "yes", Type: "pflash", Path: "/usr/share/OVMF/OVMF_CODE.fd"} // virt-v2v only looks at the type
		if cfg.BootOptions != nil && cfg.BootOptions.EfiSecureBootEnabled != nil && *cfg.BootOptions.EfiSecureBootEnabled {
			x.OS.Loader.Secure = "yes"
		}
	}
	for _, n := range vm.NICs {
		x.Devices.Interfaces = append(x.Devices.Interfaces, libvirtxml.DomainInterface{MAC: &libvirtxml.DomainInterfaceMAC{Address: n.MAC},
			Source: &libvirtxml.DomainInterfaceSource{Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: n.Network}}, Model: &libvirtxml.DomainInterfaceModel{Type: "vmxnet3"}})
	}
	return x
}

func (v *vsphere) definition() libvirtxml.Domain { return v.def }

func (v *vsphere) setTracking(ctx context.Context, on bool) error {
	t, err := v.vm.Reconfigure(ctx, types.VirtualMachineConfigSpec{ChangeTrackingEnabled: types.NewBool(on)})
	if err != nil {
		return err
	}
	return t.Wait(ctx)
}

func (v *vsphere) track(ctx context.Context) error {
	var m mo.VirtualMachine
	if err := v.vm.Properties(ctx, v.vm.Reference(), []string{"config.changeTrackingEnabled"}, &m); err != nil {
		return err
	}
	if m.Config != nil && m.Config.ChangeTrackingEnabled != nil && *m.Config.ChangeTrackingEnabled {
		return nil // a backup program uses it
	}
	v.turned = true
	return v.setTracking(ctx, true)
}

func (v *vsphere) untrack(ctx context.Context) error {
	if !v.turned {
		return nil
	}
	return v.setTracking(ctx, false)
}

func (v *vsphere) snapshot(ctx context.Context) ([]sourceDisk, func(context.Context) error, error) {
	t, err := v.vm.CreateSnapshot(ctx, snapshotNm, "Made and removed by the migration to KVM", false, false)
	if err != nil {
		return nil, nil, err
	}
	info, err := t.WaitForResult(ctx)
	if err != nil {
		return nil, nil, err
	}
	ref, ok := info.Result.(types.ManagedObjectReference)
	if !ok {
		return nil, nil, errors.New("VMware did not say which snapshot it took")
	}
	v.snap = &ref
	release := func(ctx context.Context) error {
		v.snap = nil
		yes := true
		res, err := methods.RemoveSnapshot_Task(ctx, v.cl.Client, &types.RemoveSnapshot_Task{This: ref, Consolidate: &yes})
		if err != nil {
			return err
		}
		return object.NewTask(v.cl.Client, res.Returnval).Wait(ctx)
	}
	var s mo.VirtualMachineSnapshot
	if err = v.vm.Properties(ctx, ref, []string{"config"}, &s); err == nil {
		var disks []sourceDisk
		if disks, err = v.disksOf(&s.Config); err == nil {
			return disks, release, nil
		}
	}
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	_ = release(after)
	return nil, nil, err
}

func (v *vsphere) disks(ctx context.Context) ([]sourceDisk, error) {
	var m mo.VirtualMachine
	if err := v.vm.Properties(ctx, v.vm.Reference(), []string{"config"}, &m); err != nil {
		return nil, err
	}
	if m.Config == nil {
		return nil, refusedf("%s has no configuration VMware can read.", v.vmName)
	}
	return v.disksOf(m.Config)
}

func (v *vsphere) disksOf(cfg *types.VirtualMachineConfigInfo) ([]sourceDisk, error) {
	buses := map[int32]string{}
	for _, dev := range cfg.Hardware.Device {
		key := dev.GetVirtualDevice().Key
		switch dev.(type) {
		case *types.VirtualIDEController:
			buses[key] = "ide"
		case types.BaseVirtualSCSIController:
			buses[key] = "scsi"
		case *types.VirtualAHCIController, *types.VirtualNVMEController:
			buses[key] = "sata"
		}
	}
	var out []sourceDisk
	for _, dev := range cfg.Hardware.Device {
		d, ok := dev.(*types.VirtualDisk)
		if !ok {
			continue
		}
		_, file := diskBacking(d.Backing)
		id := ""
		switch b := d.Backing.(type) {
		case *types.VirtualDiskFlatVer2BackingInfo:
			id = b.ChangeId
		case *types.VirtualDiskSeSparseBackingInfo:
			id = b.ChangeId
		case *types.VirtualDiskSparseVer2BackingInfo:
			id = b.ChangeId
		}
		var p object.DatastorePath
		if !p.FromString(file) || !strings.HasSuffix(p.Path, ".vmdk") {
			return nil, refusedf("a disk of %s is not a file on a datastore.", v.vmName)
		}
		size := d.CapacityInBytes
		if size == 0 {
			size = d.CapacityInKB << 10
		}
		bus := buses[d.ControllerKey]
		if bus == "" {
			bus = "scsi"
		}
		out = append(out, sourceDisk{key: d.Key, size: size, changeID: id, bus: bus,
			url: object.NewDatastoreURL(*v.cl.Client.URL(), v.dcPath, p.Datastore, strings.TrimSuffix(p.Path, ".vmdk")+"-flat.vmdk")})
	}
	if len(out) == 0 {
		return nil, refusedf("%s has no disks.", v.vmName)
	}
	return out, nil
}

func (v *vsphere) changed(ctx context.Context, d sourceDisk, since string) ([]extent, error) {
	if since == "" {
		return nil, errors.New("no change ID")
	}
	var out []extent
	for at := int64(0); at < d.size; {
		res, err := methods.QueryChangedDiskAreas(ctx, v.cl.Client, &types.QueryChangedDiskAreas{This: v.vm.Reference(), Snapshot: v.snap, DeviceKey: d.key, StartOffset: at, ChangeId: since})
		if err != nil {
			return nil, err
		}
		for _, a := range res.Returnval.ChangedArea {
			out = append(out, extent{a.Start, a.Length})
		}
		next := res.Returnval.StartOffset + res.Returnval.Length
		if next <= at {
			break
		}
		at = next
	}
	return out, nil
}

func (v *vsphere) read(ctx context.Context, d sourceDisk, e extent) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", e.start, e.start+e.length-1))
	// The session's cookie comes along; the certificate is checked as for everything else.
	res, err := v.cl.Client.Client.Client.Do(req)
	if err != nil {
		return nil, err
	}
	switch {
	case res.StatusCode == http.StatusPartialContent, res.StatusCode == http.StatusOK && e.start == 0 && res.ContentLength == e.length:
		return res.Body, nil
	case res.StatusCode == http.StatusNotFound:
		err = refusedf("VMware does not hand out the disk as a file (vSAN and vVols do not). Shut %s down and migrate it switched off.", v.vmName)
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		err = refusedf("the VMware user may not read files of the datastore (privilege Datastore.Browse and Low level file operations).")
	default:
		err = fmt.Errorf("the datastore answered %s", res.Status)
	}
	res.Body.Close()
	return nil, err
}

func (v *vsphere) shutdown(ctx context.Context) error {
	if err := v.vm.ShutdownGuest(ctx); err != nil {
		return refusedf("VMware could not shut %s down: %v", v.vmName, err)
	}
	for end := time.Now().Add(warmOff); ; {
		s, err := v.vm.PowerState(ctx)
		if err != nil {
			return err
		}
		if s == types.VirtualMachinePowerStatePoweredOff {
			return nil
		}
		if time.Now().After(end) {
			return refusedf("%s did not shut down within %d minutes", v.vmName, int(warmOff.Minutes()))
		}
		if err := sleep(ctx, warmPoll); err != nil {
			return err
		}
	}
}

func (v *vsphere) start(ctx context.Context) error {
	s, err := v.vm.PowerState(ctx)
	if err != nil || s == types.VirtualMachinePowerStatePoweredOn {
		return err
	}
	t, err := v.vm.PowerOn(ctx)
	if err != nil {
		return err
	}
	var te task.Error
	if err := t.Wait(ctx); errors.As(err, &te) {
		return errors.New(te.LocalizedMessage)
	} else if err != nil {
		return err
	}
	return nil
}
