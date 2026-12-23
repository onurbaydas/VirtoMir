package hypervisors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/digitalocean/go-libvirt"
	"github.com/digitalocean/go-libvirt/socket"
	"github.com/digitalocean/go-libvirt/socket/dialers"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// Cloud Hypervisor, Xen and bhyve through their libvirt drivers, on this host or, over SSH, on
// another one (Xen has to be booted as the host's hypervisor, bhyve needs FreeBSD).

// localSocket is where the driver's own daemon listens on a host with modular daemons, and
// libvirtd's socket otherwise.
func localSocket(kind string) string {
	modular := map[string]string{Xen: "/run/libvirt/virtxend-sock", CloudHypervisor: "/run/libvirt/virtchd-sock", Bhyve: "/run/libvirt/virtbhyved-sock"}[kind]
	if _, err := os.Stat(modular); err == nil {
		return modular
	}
	return "/run/libvirt/libvirt-sock"
}

type libvirtDriver struct {
	id, kind, address string
	uri               libvirt.ConnectURI
	sys               system
	log               *slog.Logger

	mu    sync.Mutex
	l     *libvirt.Libvirt
	conn  *sshConn // of l, when remote
	retry time.Time
	err   error
}

// systemURIs are the drivers' addresses; the one of another host is part of a command there.
var systemURIs = map[string]libvirt.ConnectURI{CloudHypervisor: "ch:///system", Xen: "xen:///system", Bhyve: "bhyve:///system", "qemu": "qemu:///system"}

func newLibvirt(id, kind, address string, sys system, log *slog.Logger) *libvirtDriver {
	return &libvirtDriver{id: id, kind: kind, address: address, uri: systemURIs[kind], sys: sys, log: log}
}

func (h *libvirtDriver) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked()
}

func (h *libvirtDriver) dropLocked() {
	if h.l != nil {
		_ = h.l.Disconnect()
		h.l = nil
	}
	if h.conn != nil {
		_ = h.conn.Close()
		h.conn = nil
	}
}

// connect returns a live connection. A driver that is not there is asked again after a while,
// so an ordinary KVM host does not try them all every few seconds.
func (h *libvirtDriver) connect(ctx context.Context) (*libvirt.Libvirt, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.l != nil {
		select {
		case <-h.l.Disconnected():
			h.dropLocked()
		default:
			return h.l, nil
		}
	}
	if time.Now().Before(h.retry) {
		return nil, h.err
	}
	var d socket.Dialer
	var remote *sshConn
	if h.address == "" {
		d = dialers.NewLocal(dialers.WithSocket(h.sys.libvirt(h.kind)), dialers.WithLocalTimeout(5*time.Second))
	} else {
		var err error
		if remote, err = dialSSH(h.address, string(h.uri)); err != nil {
			return nil, err
		}
		d = dialers.NewAlreadyConnected(remote)
	}
	l := libvirt.NewWithDialer(d)
	done := make(chan error, 1)
	go func() { done <- l.ConnectToURI(h.uri) }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		err = errors.New("it did not answer in time")
	case <-time.After(15 * time.Second):
		err = errors.New("it did not answer in time")
	}
	if err != nil {
		if remote != nil {
			if msg := remote.said(); msg != "" {
				err = errors.New(msg)
			}
			_ = remote.Close()
		}
		h.err, h.retry = err, time.Now().Add(20*time.Second)
		return nil, err
	}
	h.l, h.conn, h.err = l, remote, nil
	return l, nil
}

// packages that bring the driver, for the message when it is missing.
var driverHelp = map[string]string{
	CloudHypervisor: "Install cloud-hypervisor and libvirt's driver for it (Fedora: dnf install cloud-hypervisor libvirt-daemon-driver-ch, then systemctl enable --now virtchd.socket). Debian and Ubuntu do not package the driver.",
	Xen:             "This host is not running on Xen. Add a host that is (Debian: apt install xen-system-amd64 libvirt-daemon-driver-xen, then reboot into Xen).",
	Bhyve:           "bhyve runs on FreeBSD. Add a FreeBSD host with libvirt (pkg install libvirt bhyve-firmware, service libvirtd enable, service libvirtd start).",
}

func (h *libvirtDriver) Info(ctx context.Context) Info {
	in := Info{ID: h.id, Kind: h.kind, Name: kindNames[h.kind], Address: h.address, State: "missing"}
	if h.address != "" {
		_, name, _ := strings.Cut(h.id, "@")
		in.Name, in.State = name, "stopped"
	}
	l, err := h.connect(ctx)
	if err != nil {
		in.Message = driverHelp[h.kind]
		if h.address != "" {
			in.Message = fmt.Sprintf("%s could not be reached: %v", h.address, err)
		}
		return in
	}
	in.State = "running"
	if v, err := l.ConnectGetVersion(); err == nil {
		in.Version = fmt.Sprintf("%d.%d.%d", v/1000000, v/1000%1000, v%1000)
	}
	return in
}

func (h *libvirtDriver) lookup(ctx context.Context, name string) (*libvirt.Libvirt, libvirt.Domain, error) {
	l, err := h.connect(ctx)
	if err != nil {
		return nil, libvirt.Domain{}, err
	}
	d, err := l.DomainLookupByName(name)
	if err != nil {
		return nil, d, fmt.Errorf("%w: no machine called %q", ErrNotFound, name)
	}
	return l, d, nil
}

func (h *libvirtDriver) summary(l *libvirt.Libvirt, d libvirt.Domain) (Machine, error) {
	st, maxMem, _, cpus, _, err := l.DomainGetInfo(d)
	if err != nil {
		return Machine{}, err
	}
	m := Machine{Hypervisor: h.id, ID: d.Name, Name: d.Name, Type: "vm", State: "stopped", VCPUs: int(cpus), MemoryMiB: int64(maxMem / 1024), Addresses: []string{}}
	switch libvirt.DomainState(st) {
	case libvirt.DomainRunning, libvirt.DomainBlocked, libvirt.DomainShutdown:
		m.State = "running"
	case libvirt.DomainPaused, libvirt.DomainPmsuspended:
		m.State = "paused"
	case libvirt.DomainCrashed:
		m.State = "failed"
	}
	if a, err := l.DomainGetAutostart(d); err == nil {
		m.Autostart = a != 0
	}
	if m.State == "running" {
		// Source 0: the DHCP leases of libvirt's networks.
		if ifs, err := l.DomainInterfaceAddresses(d, 0, 0); err == nil {
			for _, i := range ifs {
				for _, a := range i.Addrs {
					m.Addresses = append(m.Addresses, a.Addr)
				}
			}
		}
	}
	return m, nil
}

func (h *libvirtDriver) Machines(ctx context.Context) ([]Machine, error) {
	l, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	doms, _, err := l.ConnectListAllDomains(1, libvirt.ConnectListDomainsActive|libvirt.ConnectListDomainsInactive)
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, d := range doms {
		if h.kind == Xen && d.ID == 0 && d.Name == "Domain-0" {
			continue // the host itself
		}
		if m, err := h.summary(l, d); err == nil { // it may be gone by now
			out = append(out, m)
		}
	}
	return out, nil
}

func (h *libvirtDriver) Machine(ctx context.Context, id string) (Detail, error) {
	l, d, err := h.lookup(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	m, err := h.summary(l, d)
	if err != nil {
		return Detail{}, err
	}
	det := Detail{Machine: m, Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, Actions: actionsFor(m.State, true)}
	if det.Definition, err = l.DomainGetXMLDesc(d, 0); err != nil {
		return Detail{}, err
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(det.Definition); err != nil {
		return Detail{}, fmt.Errorf("read the definition: %w", err)
	}
	if x.Devices != nil {
		for _, dk := range x.Devices.Disks {
			out := Disk{Source: diskSource(dk), ReadOnly: dk.ReadOnly != nil}
			if dk.Target != nil {
				out.Name = dk.Target.Dev
			}
			if v, err := l.StorageVolLookupByPath(out.Source); out.Source != "" && err == nil {
				if _, size, _, err := l.StorageVolGetInfo(v); err == nil {
					out.SizeBytes = size
				}
			}
			det.Disks = append(det.Disks, out)
		}
		for _, n := range x.Devices.Interfaces {
			nic := NIC{}
			if n.Target != nil {
				nic.Name = n.Target.Dev
			}
			if n.MAC != nil {
				nic.MAC = n.MAC.Address
			}
			if s := n.Source; s != nil {
				switch {
				case s.Network != nil:
					nic.Network = s.Network.Network
				case s.Bridge != nil:
					nic.Network = s.Bridge.Bridge
				}
			}
			det.NICs = append(det.NICs, nic)
		}
		det.Console = m.State == "running" && len(x.Devices.Consoles)+len(x.Devices.Serials) > 0
	}
	// libvirt has snapshots only for QEMU among the drivers used here.
	return det, nil
}

func diskSource(d libvirtxml.DomainDisk) string {
	if d.Source == nil {
		return ""
	}
	switch s := d.Source; {
	case s.File != nil:
		return s.File.File
	case s.Block != nil:
		return s.Block.Dev
	case s.Volume != nil:
		return s.Volume.Pool + "/" + s.Volume.Volume
	}
	return ""
}

// firmware the drivers boot a disk image with, by architecture. The first that exists on the
// host is used; on a remote host the common path is trusted and libvirt says when it is wrong.
var firmware = map[string][]string{
	CloudHypervisor: {"/usr/share/cloud-hypervisor/CLOUDHV_EFI.fd", "/usr/share/cloud-hypervisor/CLOUDHV.fd", "/usr/share/cloud-hypervisor/hypervisor-fw", "/usr/share/edk2/ovmf/OVMF.cloudhv.fd", "/usr/share/OVMF/OVMF_CLOUDHV.fd"},
	Bhyve:           {"/usr/local/share/uefi-firmware/BHYVE_UEFI.fd"},
}

func (h *libvirtDriver) firmware() string {
	list := firmware[h.kind]
	if h.address == "" {
		for _, f := range list {
			if h.sys.exists(f) {
				return f
			}
		}
		if len(list) > 0 {
			return ""
		}
	}
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

func (h *libvirtDriver) Options(ctx context.Context) (Options, error) {
	l, err := h.connect(ctx)
	if err != nil {
		return Options{}, err
	}
	o := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}, Autostart: h.kind != CloudHypervisor}
	if h.kind == Xen {
		o.Types = []Choice{{Value: "hvm", Label: "HVM (any system)"}, {Value: "pvh", Label: "PVH (Linux, light and isolated by the CPU)"}, {Value: "pv", Label: "PV (Linux, boots with pygrub)"}}
	}
	if len(firmware[h.kind]) > 0 && h.firmware() == "" {
		o.Missing = "no firmware for " + kindNames[h.kind] + " on this host: put CLOUDHV.fd from its releases into /usr/share/cloud-hypervisor"
	}
	pools, _, err := l.ConnectListAllStoragePools(1, libvirt.ConnectListStoragePoolsActive)
	if err != nil {
		return o, fmt.Errorf("list the storage pools: %w", err)
	}
	for _, p := range pools {
		o.Storages = append(o.Storages, Choice{Value: p.Name, Label: p.Name})
		vols, _, err := l.StoragePoolListAllVolumes(p, 1, 0)
		if err != nil {
			continue
		}
		for _, v := range vols {
			if slices.Contains([]string{".qcow2", ".img", ".raw"}, strings.ToLower(path.Ext(v.Name))) {
				o.Images = append(o.Images, Choice{Value: p.Name + "/" + v.Name, Label: v.Name + " (" + p.Name + ")"})
			}
		}
	}
	nets, _, err := l.ConnectListAllNetworks(1, libvirt.ConnectListNetworksActive)
	if err != nil {
		return o, fmt.Errorf("list the networks: %w", err)
	}
	for _, n := range nets {
		o.Networks = append(o.Networks, Choice{Value: n.Name, Label: n.Name})
	}
	switch {
	case o.Missing != "":
	case len(o.Storages) == 0:
		o.Missing = "that host has no active storage pool"
	case len(o.Images) == 0:
		o.Missing = "no disk image to start from: put a cloud image (.qcow2, .img or .raw) into a storage pool first"
	case len(o.Networks) == 0:
		o.Missing = "that host has no active libvirt network"
	}
	return o, nil
}

func (h *libvirtDriver) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	l, err := h.connect(ctx)
	if err != nil {
		return "", err
	}
	_, memKiB, cpus, _, _, _, _, _, err := l.NodeGetInfo()
	if err != nil {
		return "", err
	}
	if err := s.check(o, int(cpus), int64(memKiB/1024)); err != nil {
		return "", err
	}
	if s.SSHKey != "" {
		return "", invalidf("the image decides who may sign in here; an SSH key cannot be added")
	}
	if _, err := l.DomainLookupByName(s.Name); err == nil {
		return "", refusedf("there is already a machine called %s", s.Name)
	}

	// The disk is a raw copy of the image: every one of these hypervisors reads raw.
	report("Copying the image…")
	srcPool, srcName, _ := strings.Cut(s.Image, "/")
	sp, err := l.StoragePoolLookupByName(srcPool)
	if err != nil {
		return "", err
	}
	src, err := l.StorageVolLookupByName(sp, srcName)
	if err != nil {
		return "", err
	}
	_, size, _, err := l.StorageVolGetInfo(src)
	if err != nil {
		return "", err
	}
	want := uint64(s.DiskGiB) << 30
	if want == 0 {
		want = size
	}
	if want < size {
		return "", invalidf("the image needs a disk of at least %d GiB", (size+1<<30-1)>>30)
	}
	pool, err := l.StoragePoolLookupByName(s.Storage)
	if err != nil {
		return "", err
	}
	vx := libvirtxml.StorageVolume{Name: s.Name + ".raw", Capacity: &libvirtxml.StorageVolumeSize{Unit: "bytes", Value: want},
		Target: &libvirtxml.StorageVolumeTarget{Format: &libvirtxml.StorageVolumeTargetFormat{Type: "raw"}}}
	raw, err := vx.Marshal()
	if err != nil {
		return "", err
	}
	vol, err := l.StorageVolCreateXMLFrom(pool, raw, src, 0)
	if err != nil {
		return "", fmt.Errorf("copy the image: %w", err)
	}
	created := false
	defer func() {
		if !created {
			_ = l.StorageVolDelete(vol, 0)
		}
	}()
	if _, now, _, err := l.StorageVolGetInfo(vol); err == nil && now < want {
		if err := l.StorageVolResize(vol, want, 0); err != nil {
			return "", fmt.Errorf("grow the disk: %w", err)
		}
	}
	file, err := l.StorageVolGetPath(vol)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	report("Defining the machine…")
	x, err := h.domain(s, file).Marshal()
	if err != nil {
		return "", err
	}
	d, err := l.DomainDefineXMLFlags(x, 0)
	if err != nil {
		return "", fmt.Errorf("define the machine: %w", err)
	}
	created = true
	if s.Autostart {
		if err := l.DomainSetAutostart(d, 1); err != nil {
			return s.Name, fmt.Errorf("the machine was created, but it will not start with the host: %w", err)
		}
	}
	if s.Start {
		report("Starting it…")
		if err := l.DomainCreate(d); err != nil {
			return s.Name, fmt.Errorf("the machine was created but does not start: %w", err)
		}
	}
	return s.Name, nil
}

// domain is the definition of a new machine in the dialect of the driver.
func (h *libvirtDriver) domain(s Spec, disk string) *libvirtxml.Domain {
	x := &libvirtxml.Domain{Name: s.Name, Memory: &libvirtxml.DomainMemory{Value: uint(s.MemoryMiB), Unit: "MiB"},
		VCPU: &libvirtxml.DomainVCPU{Value: uint(s.VCPUs)}, OS: &libvirtxml.DomainOS{Type: &libvirtxml.DomainOSType{Type: "hvm"}},
		OnPoweroff: "destroy", OnReboot: "restart", OnCrash: "destroy", Devices: &libvirtxml.DomainDeviceList{}}
	dk := libvirtxml.DomainDisk{Device: "disk", Driver: &libvirtxml.DomainDiskDriver{Type: "raw"},
		Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: disk}},
		Target: &libvirtxml.DomainDiskTarget{Dev: "vda", Bus: "virtio"}}
	nic := libvirtxml.DomainInterface{Source: &libvirtxml.DomainInterfaceSource{Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: s.Network}}}
	port := uint(0)
	switch h.kind {
	case CloudHypervisor:
		x.Type = "kvm"
		if h.address == "" && h.sys.exists("/dev/mshv") {
			x.Type = "hyperv" // the Linux root partition of Microsoft's hypervisor
		}
		x.OS.Kernel = h.firmware() // the driver takes the firmware here
		nic.Model = &libvirtxml.DomainInterfaceModel{Type: "virtio"}
		x.Devices.Serials = []libvirtxml.DomainSerial{{Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}, Target: &libvirtxml.DomainSerialTarget{Port: &port}}}
	case Xen:
		x.Type = "xen"
		dk.Driver.Name = "qemu"
		dk.Target = &libvirtxml.DomainDiskTarget{Dev: "xvda", Bus: "xen"}
		x.Devices.Consoles = []libvirtxml.DomainConsole{{Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}, Target: &libvirtxml.DomainConsoleTarget{Type: "xen", Port: &port}}}
		if s.Type == "pv" || s.Type == "pvh" { // both boot the kernel inside the image
			x.OS.Type = &libvirtxml.DomainOSType{Type: "linux", Machine: "xenpv"}
			if s.Type == "pvh" {
				x.OS.Type = &libvirtxml.DomainOSType{Type: "xenpvh", Machine: "xenpvh"}
			}
			x.Bootloader = "pygrub"
			break
		}
		x.Features = &libvirtxml.DomainFeatureList{ACPI: &libvirtxml.DomainFeature{}, APIC: &libvirtxml.DomainFeatureAPIC{}, PAE: &libvirtxml.DomainFeature{}}
		x.OS.BootDevices = []libvirtxml.DomainBootDevice{{Dev: "hd"}}
		// The firmware boots from an emulated disk; the guest then finds it as a Xen one.
		dk.Target = &libvirtxml.DomainDiskTarget{Dev: "hda", Bus: "ide"}
		x.Devices.Consoles = nil
		x.Devices.Serials = []libvirtxml.DomainSerial{{Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}, Target: &libvirtxml.DomainSerialTarget{Port: &port}}}
	case Bhyve:
		x.Type = "bhyve"
		x.OS.Loader = &libvirtxml.DomainLoader{Readonly: "yes", Type: "pflash", Path: h.firmware()}
		x.Features = &libvirtxml.DomainFeatureList{ACPI: &libvirtxml.DomainFeature{}, APIC: &libvirtxml.DomainFeatureAPIC{}}
		nic.Model = &libvirtxml.DomainInterfaceModel{Type: "virtio"}
		// A null-modem pair per machine: the guest has A, the console opens B.
		tty := "/dev/nmdm-" + s.Name + "."
		x.Devices.Serials = []libvirtxml.DomainSerial{{Source: &libvirtxml.DomainChardevSource{NMDM: &libvirtxml.DomainChardevSourceNMDM{Master: tty + "A", Slave: tty + "B"}}, Target: &libvirtxml.DomainSerialTarget{Port: &port}}}
	default: // QEMU, which only TestLive reaches this way
		x.Type = h.kind
		x.Devices.Serials = []libvirtxml.DomainSerial{{Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}, Target: &libvirtxml.DomainSerialTarget{Port: &port}}}
		x.OS.Type.Arch = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	}
	x.Devices.Disks = []libvirtxml.DomainDisk{dk}
	x.Devices.Interfaces = []libvirtxml.DomainInterface{nic}
	return x
}

func (h *libvirtDriver) Action(ctx context.Context, id, action string) error {
	l, d, err := h.lookup(ctx, id)
	if err != nil {
		return err
	}
	switch action {
	case "start":
		err = l.DomainCreate(d)
	case "shutdown":
		err = l.DomainShutdown(d)
	case "reboot":
		err = l.DomainReboot(d, 0)
	case "poweroff":
		err = l.DomainDestroy(d)
	case "pause":
		err = l.DomainSuspend(d)
	case "resume":
		err = l.DomainResume(d)
	default:
		return invalidf("no such action")
	}
	return classify(err)
}

// classify makes libvirt's refusals ("domain is not running") a conflict, not a server error.
func classify(err error) error {
	var le libvirt.Error
	if errors.As(err, &le) {
		return refusedf("%s", le.Message)
	}
	return err
}

func (h *libvirtDriver) Delete(ctx context.Context, id string) error {
	det, err := h.Machine(ctx, id)
	if err != nil {
		return err
	}
	if det.State != "stopped" && det.State != "failed" {
		return refusedf("%s is running; stop it first", id)
	}
	l, d, err := h.lookup(ctx, id)
	if err != nil {
		return err
	}
	if err := l.DomainUndefineFlags(d, 0); err != nil {
		return classify(err)
	}
	// Only the disk VirtoMir made for it: any other may belong to somebody else too.
	for _, dk := range det.Disks {
		if path.Base(dk.Source) != id+".raw" {
			continue
		}
		if v, err := l.StorageVolLookupByPath(dk.Source); err == nil {
			if err := l.StorageVolDelete(v, 0); err != nil {
				return fmt.Errorf("the machine is gone, but its disk %s is not: %w", dk.Source, classify(err))
			}
		}
	}
	return nil
}

func (*libvirtDriver) Snapshot(context.Context, string, string, string) error {
	return refusedf("libvirt has no snapshots for this hypervisor")
}

func (h *libvirtDriver) Console(ctx context.Context, id string) (engines.Terminal, error) {
	l, d, err := h.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		err := l.DomainOpenConsoleBidirectional(d, nil, inR, outW, uint32(libvirt.DomainConsoleForce))
		if err == nil {
			err = io.EOF
		}
		_ = outW.CloseWithError(classify(err))
		_ = inR.Close()
	}()
	return &pipeTerminal{Reader: outR, Writer: inW, close: func() { _ = inW.Close(); _ = outR.Close() }}, nil
}

// pipeTerminal is a console without a window size (a serial line).
type pipeTerminal struct {
	io.Reader
	io.Writer
	close func()
	once  sync.Once
}

func (t *pipeTerminal) Close() error                { t.once.Do(t.close); return nil }
func (t *pipeTerminal) Resize(cols, rows int) error { return nil }

// ---- libvirt over SSH -----------------------------------------------------------------

// sshConn carries libvirt's protocol through ssh to the helper of the other host's libvirt.
type sshConn struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.ReadCloser
	stderr *tail
	once   sync.Once
}

// sshArgs asks the remote helper for the driver's socket; a libvirt without the helper
// (before 6.8) has the one socket nc can reach. BatchMode: nobody is there to type.
func sshArgs(address, uri string) []string {
	host, port := address, ""
	if h, p, err := net.SplitHostPort(address[strings.Index(address, "@")+1:]); err == nil {
		host, port = address[:strings.Index(address, "@")+1]+h, p
	}
	args := []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
	if port != "" {
		args = append(args, "-p", port)
	}
	return append(args, "--", host, "sh -c 'if command -v virt-ssh-helper >/dev/null 2>&1; then exec virt-ssh-helper "+uri+
		"; else exec nc -U /var/run/libvirt/libvirt-sock; fi'")
}

func dialSSH(address, uri string) (*sshConn, error) {
	c := &sshConn{cmd: exec.Command("ssh", sshArgs(address, uri)...), stderr: &tail{}}
	c.cmd.Stderr = c.stderr
	c.cmd.WaitDelay = 2 * time.Second
	var err error
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if c.out, err = c.cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	return c, nil
}

// said is what ssh complained about.
func (c *sshConn) said() string {
	msg := c.stderr.String()
	if strings.Contains(msg, "Permission denied") || strings.Contains(msg, "Host key verification failed") {
		msg += " (this host's root needs its SSH key in the other host's authorized_keys: add it on the replication page or with ssh-copy-id)"
	}
	return msg
}

func (c *sshConn) Read(b []byte) (int, error)  { return c.out.Read(b) }
func (c *sshConn) Write(b []byte) (int, error) { return c.in.Write(b) }
func (c *sshConn) Close() error {
	c.once.Do(func() {
		_ = c.in.Close()
		_ = c.cmd.Process.Kill()
		go func() { _ = c.cmd.Wait() }()
	})
	return nil
}
func (*sshConn) LocalAddr() net.Addr              { return &net.UnixAddr{Name: "ssh"} }
func (*sshConn) RemoteAddr() net.Addr             { return &net.UnixAddr{Name: "ssh"} }
func (*sshConn) SetDeadline(time.Time) error      { return nil }
func (*sshConn) SetReadDeadline(time.Time) error  { return nil }
func (*sshConn) SetWriteDeadline(time.Time) error { return nil }

// tail keeps the end of what a command prints.
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 2000 {
		t.b = t.b[len(t.b)-2000:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}
