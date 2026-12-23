package virt

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// CreateSpec is what the new-machine wizard collects. Everything else gets a sensible,
// modern default (q35, VirtIO where the guest supports it, UEFI), and can be changed later.
type CreateSpec struct {
	Name      string `json:"name"`
	Kind      string `json:"kind,omitempty"` // vm (default) or container (CreateContainer)
	OS        string `json:"os"`             // linux (default), windows, other
	VCPUs     int    `json:"vcpus"`
	MemoryMiB uint64 `json:"memoryMiB"`
	// Firmware: uefi (default) or bios. Secure Boot and TPM default on for Windows.
	Firmware     string `json:"firmware"`
	SecureBoot   bool   `json:"secureBoot"`
	TPM          bool   `json:"tpm"`
	Confidential string `json:"confidential,omitempty"` // sev, sev-snp, tdx
	// Containers: one of ContainerImages and root's password.
	Image        string `json:"image,omitempty"`
	RootPassword string `json:"rootPassword,omitempty"`
	// App makes Image an application image of a registry, such as nginx or ghcr.io/a/b:1.2,
	// instead of a system (see appcontainer.go).
	App *AppSpec `json:"app,omitempty"`
	// Nesting lets programs in a container run containers of their own.
	Nesting bool `json:"nesting,omitempty"`
	// Disk: a new empty volume (Pool + DiskGiB), a copy of a cloud image grown to DiskGiB
	// (BaseImage), an existing image used as is (DiskPath), or none.
	Pool         string `json:"pool"`
	DiskGiB      uint64 `json:"diskGiB"`
	Provisioning string `json:"provisioning,omitempty"` // thin (default) or thick
	DiskPath     string `json:"diskPath,omitempty"`
	BaseImage    string `json:"baseImage,omitempty"`
	// CloudInit configures a cloud image on first boot (seed ISO attached as a CD-ROM).
	CloudInit *CloudInit `json:"cloudInit,omitempty"`
	// Installation media to boot from (optional).
	ISO string `json:"iso,omitempty"`
	// DriverISO is a second CD with drivers, e.g. virtio-win for Windows (optional, not booted).
	DriverISO string   `json:"driverIso,omitempty"`
	Network   *NICSpec `json:"network,omitempty"` // nil: no network adapter
	Start     bool     `json:"start"`
}

// CreateResult reports the new machine; StartError is set when it was created but did not start.
type CreateResult struct {
	UUID       string `json:"uuid"`
	StartError string `json:"startError,omitempty"`
}

// osProfile is the device set a guest OS can use without extra drivers.
type osProfile struct {
	diskBus, nicModel, video string
	localClock, hyperv       bool
}

var profiles = map[string]osProfile{
	"linux": {diskBus: "virtio", nicModel: "virtio", video: "virtio"},
	// Windows installs without VirtIO drivers on SATA + e1000e; drivers can be added later.
	"windows": {diskBus: "sata", nicModel: "e1000e", video: "vga", localClock: true, hyperv: true},
	"other":   {diskBus: "sata", nicModel: "e1000e", video: "vga"},
}

func (s *CreateSpec) normalize() error {
	if err := checkName("Machine", s.Name); err != nil {
		return err
	}
	s.Kind = orDefault(s.Kind, "vm")
	if s.Kind == "container" {
		if s.VCPUs < 1 || s.VCPUs > 512 {
			return invalidf("Choose between 1 and 512 virtual CPUs.")
		}
		if s.MemoryMiB < 64 || s.MemoryMiB > 16<<20 {
			return invalidf("Memory must be between 64 MiB and 16 TiB.")
		}
		if s.App != nil {
			return s.App.check(s)
		}
		if len(s.RootPassword) < 8 || strings.ContainsFunc(s.RootPassword, func(r rune) bool { return r == ':' || r < ' ' }) {
			return invalidf("Give root a password of at least 8 characters (no colon or line break); you sign in with it on the console.")
		}
		return nil
	}
	if s.Kind != "vm" {
		return invalidf("Kind must be vm or container.")
	}
	s.OS = orDefault(s.OS, "linux")
	if _, ok := profiles[s.OS]; !ok {
		return invalidf("Unknown operating system type %q.", s.OS)
	}
	s.Firmware = orDefault(s.Firmware, "uefi")
	if s.Firmware != "uefi" && s.Firmware != "bios" {
		return invalidf("Firmware must be uefi or bios.")
	}
	if s.Firmware == "bios" && s.SecureBoot {
		return invalidf("Secure Boot needs UEFI firmware.")
	}
	switch s.Confidential {
	case "", "sev", "sev-snp", "tdx":
	default:
		return invalidf("Memory encryption is sev, sev-snp or tdx.")
	}
	if s.Confidential != "" && s.Firmware != "uefi" {
		return invalidf("Encrypted machines (%s) need UEFI firmware.", s.Confidential)
	}
	if s.VCPUs < 1 || s.VCPUs > 512 {
		return invalidf("Choose between 1 and 512 virtual CPUs.")
	}
	if s.MemoryMiB < 64 || s.MemoryMiB > 16<<20 {
		return invalidf("Memory must be between 64 MiB and 16 TiB.")
	}
	if s.DiskPath == "" && s.DiskGiB > 0 && s.Pool == "" {
		s.Pool = "default"
	}
	if s.DiskGiB > 64<<10 {
		return invalidf("Disk size must be at most 64 TiB.")
	}
	if s.DiskPath != "" && s.BaseImage != "" {
		return invalidf("Use either an existing disk or a cloud image, not both.")
	}
	if s.DiskPath == "" && s.BaseImage == "" && s.DiskGiB == 0 && s.ISO == "" {
		return invalidf("Give the machine a disk or installation media, otherwise it has nothing to boot.")
	}
	if s.CloudInit != nil {
		if err := s.CloudInit.normalize(s.Name); err != nil {
			return err
		}
		// A fixed address belongs to the adapter with its MAC.
		if n := s.CloudInit.Network; n != nil {
			switch {
			case s.Network == nil:
				return invalidf("A fixed address needs a network adapter.")
			case s.Network.MAC == "":
				s.Network.MAC = n.MAC
			case !strings.EqualFold(s.Network.MAC, n.MAC):
				return invalidf("The fixed address is for %s, but the adapter's MAC is %s.", n.MAC, s.Network.MAC)
			}
		}
	}
	return nil
}

// BuildDomain constructs the libvirt Domain configuration for a CreateSpec.
func BuildDomain(s CreateSpec, diskPath, diskFormat, seedPath string, diskVolume ...*libvirtxml.DomainDiskSourceVolume) *libvirtxml.Domain {
	return buildDomain(s, diskPath, diskFormat, seedPath, diskVolume...)
}

// buildDomain returns the domain XML for a normalized spec. diskPath/diskFormat describe the
// prepared system disk ("" for none). Optional diskVolume handles block storage pools (LVM, ZFS).
func buildDomain(s CreateSpec, diskPath, diskFormat, seedPath string, diskVolume ...*libvirtxml.DomainDiskSourceVolume) *libvirtxml.Domain {
	var diskVol *libvirtxml.DomainDiskSourceVolume
	if len(diskVolume) > 0 {
		diskVol = diskVolume[0]
	}
	p := profiles[s.OS]
	x := &libvirtxml.Domain{
		Type:          "kvm",
		Name:          s.Name,
		Memory:        &libvirtxml.DomainMemory{Value: uint(s.MemoryMiB), Unit: "MiB"},
		CurrentMemory: &libvirtxml.DomainCurrentMemory{Value: uint(s.MemoryMiB), Unit: "MiB"},
		VCPU:          &libvirtxml.DomainVCPU{Placement: "static", Value: uint(s.VCPUs)},
		CPU:           &libvirtxml.DomainCPU{Mode: "host-passthrough", Check: "none", Migratable: "on"},
		OS: &libvirtxml.DomainOS{
			Type: &libvirtxml.DomainOSType{Arch: "x86_64", Machine: "q35", Type: "hvm"},
		},
		Features: &libvirtxml.DomainFeatureList{
			ACPI: &libvirtxml.DomainFeature{},
			APIC: &libvirtxml.DomainFeatureAPIC{},
		},
		Clock:      &libvirtxml.DomainClock{Offset: "utc"},
		OnPoweroff: "destroy", OnReboot: "restart", OnCrash: "destroy",
		PM: &libvirtxml.DomainPM{
			SuspendToMem:  &libvirtxml.DomainPMPolicy{Enabled: "no"},
			SuspendToDisk: &libvirtxml.DomainPMPolicy{Enabled: "no"},
		},
		Devices: &libvirtxml.DomainDeviceList{},
	}
	if s.Firmware == "uefi" {
		x.OS.Firmware = "efi"
		feats := []libvirtxml.DomainOSFirmwareFeature{{Name: "secure-boot", Enabled: "no"}}
		if s.SecureBoot {
			feats = []libvirtxml.DomainOSFirmwareFeature{{Name: "secure-boot", Enabled: "yes"}, {Name: "enrolled-keys", Enabled: "yes"}}
			x.Features.SMM = &libvirtxml.DomainFeatureSMM{State: "on"}
		}
		x.OS.FirmwareInfo = &libvirtxml.DomainOSFirmwareInfo{Features: feats}
	}
	if s.Confidential != "" {
		switch s.Confidential {
		case "sev":
			x.LaunchSecurity = &libvirtxml.DomainLaunchSecurity{
				SEV: &libvirtxml.DomainLaunchSecuritySEV{},
			}
		case "sev-snp":
			x.LaunchSecurity = &libvirtxml.DomainLaunchSecurity{
				SEVSNP: &libvirtxml.DomainLaunchSecuritySEVSNP{},
			}
		case "tdx":
			x.LaunchSecurity = &libvirtxml.DomainLaunchSecurity{
				TDX: &libvirtxml.DomainLaunchSecurityTDX{},
			}
		}
	}
	if p.localClock {
		x.Clock.Offset = "localtime"
		x.Clock.Timer = []libvirtxml.DomainTimer{{Name: "rtc", TickPolicy: "catchup"}, {Name: "pit", TickPolicy: "delay"}, {Name: "hpet", Present: "no"}, {Name: "hypervclock", Present: "yes"}}
	}
	if p.hyperv {
		on := &libvirtxml.DomainFeatureState{State: "on"}
		x.Features.HyperV = &libvirtxml.DomainFeatureHyperV{
			Relaxed:   on,
			VAPIC:     on,
			Spinlocks: &libvirtxml.DomainFeatureHyperVSpinlocks{DomainFeatureState: libvirtxml.DomainFeatureState{State: "on"}, Retries: 8191},
		}
	}

	dev := x.Devices
	boot := uint(1)
	if s.ISO != "" {
		dev.Disks = append(dev.Disks, libvirtxml.DomainDisk{
			Device:   "cdrom",
			Driver:   &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"},
			Source:   &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: s.ISO}},
			Target:   &libvirtxml.DomainDiskTarget{Dev: "sda", Bus: "sata"},
			ReadOnly: &libvirtxml.DomainDiskReadOnly{},
			Boot:     &libvirtxml.DomainDeviceBoot{Order: boot},
		})
		boot++
	}
	if diskPath != "" || diskVol != nil {
		target := "vda"
		if p.diskBus != "virtio" {
			target = "sdb"
			if s.ISO == "" {
				target = "sda"
			}
		}
		driver := &libvirtxml.DomainDiskDriver{Name: "qemu", Type: orDefault(diskFormat, "raw"), Cache: "none", Discard: "unmap"}
		src := &libvirtxml.DomainDiskSource{}
		switch {
		case diskVol != nil:
			src = volumeSource(diskVol.Pool, diskVol.Volume)
		case strings.HasPrefix(diskPath, "/dev/"): // a LUN, disk or logical volume given as is
			src.Block = &libvirtxml.DomainDiskSourceBlock{Dev: diskPath}
		default:
			src.File = &libvirtxml.DomainDiskSourceFile{File: diskPath}
		}
		dev.Disks = append(dev.Disks, libvirtxml.DomainDisk{
			Device: "disk",
			Driver: driver,
			Source: src,
			Target: &libvirtxml.DomainDiskTarget{Dev: target, Bus: p.diskBus},
			Boot:   &libvirtxml.DomainDeviceBoot{Order: boot},
		})
	}
	if seedPath != "" {
		// cloud-init finds its NoCloud seed by the volume label; it never boots from it.
		dev.Disks = append(dev.Disks, libvirtxml.DomainDisk{
			Device:   "cdrom",
			Driver:   &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"},
			Source:   &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: seedPath}},
			Target:   &libvirtxml.DomainDiskTarget{Dev: nextTarget(x, "sd"), Bus: "sata"},
			ReadOnly: &libvirtxml.DomainDiskReadOnly{},
		})
	}
	if s.DriverISO != "" {
		dev.Disks = append(dev.Disks, libvirtxml.DomainDisk{
			Device:   "cdrom",
			Driver:   &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"},
			Source:   &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: s.DriverISO}},
			Target:   &libvirtxml.DomainDiskTarget{Dev: nextTarget(x, "sd"), Bus: "sata"},
			ReadOnly: &libvirtxml.DomainDiskReadOnly{},
		})
	}
	if s.Network != nil {
		spec := *s.Network
		spec.Model = orDefault(spec.Model, p.nicModel)
		if nic, err := buildNIC(spec); err == nil {
			dev.Interfaces = append(dev.Interfaces, nic)
		}
	}
	zero := uint(0)
	dev.Controllers = append(dev.Controllers, libvirtxml.DomainController{Type: "usb", Index: &zero, Model: "qemu-xhci"})
	// Spare PCIe root ports: on q35 every hot-plugged disk or adapter needs a free one.
	// Indexes are explicit: libvirt (11.x) reads a missing index as 0, which is pcie-root's.
	dev.Controllers = append(dev.Controllers, libvirtxml.DomainController{Type: "pci", Index: &zero, Model: "pcie-root"})
	for i := uint(1); i <= 8; i++ {
		dev.Controllers = append(dev.Controllers, libvirtxml.DomainController{Type: "pci", Index: &i, Model: "pcie-root-port"})
	}
	dev.Inputs = []libvirtxml.DomainInput{{Type: "tablet", Bus: "usb"}}
	// The console proxy in virtomird connects locally; VNC is never exposed directly.
	dev.Graphics = []libvirtxml.DomainGraphic{{VNC: &libvirtxml.DomainGraphicVNC{Port: -1, AutoPort: "yes", Listen: "127.0.0.1",
		Listeners: []libvirtxml.DomainGraphicListener{{Address: &libvirtxml.DomainGraphicListenerAddress{Address: "127.0.0.1"}}}}}}
	dev.Videos = []libvirtxml.DomainVideo{{Model: libvirtxml.DomainVideoModel{Type: p.video, Primary: "yes"}}}
	port := uint(0)
	dev.Serials = []libvirtxml.DomainSerial{{Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}, Target: &libvirtxml.DomainSerialTarget{Port: &port}}}
	dev.Consoles = []libvirtxml.DomainConsole{{Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}, Target: &libvirtxml.DomainConsoleTarget{Type: "serial", Port: &port}}}
	dev.Channels = []libvirtxml.DomainChannel{{
		Source: &libvirtxml.DomainChardevSource{UNIX: &libvirtxml.DomainChardevSourceUNIX{Mode: "bind"}},
		Target: &libvirtxml.DomainChannelTarget{VirtIO: &libvirtxml.DomainChannelTargetVirtIO{Name: "org.qemu.guest_agent.0"}},
	}}
	dev.RNGs = []libvirtxml.DomainRNG{{Model: "virtio", Backend: &libvirtxml.DomainRNGBackend{Random: &libvirtxml.DomainRNGBackendRandom{Device: "/dev/urandom"}}}}
	dev.MemBalloon = &libvirtxml.DomainMemBalloon{Model: "virtio", Stats: &libvirtxml.DomainMemBalloonStats{Period: 5}}
	if s.TPM {
		dev.TPMs = []libvirtxml.DomainTPM{{Model: "tpm-crb", Backend: &libvirtxml.DomainTPMBackend{Emulator: &libvirtxml.DomainTPMBackendEmulator{Version: "2.0"}}}}
	}
	return x
}

// memoryFits refuses a machine that asks for more memory than the host has in total: it
// could not start, or would push the host into swapping. hostKiB 0 means unknown.
func memoryFits(memoryMiB, hostKiB uint64) error {
	if hostKiB == 0 || memoryMiB*1024 <= hostKiB {
		return nil
	}
	return invalidf("The host has %s of memory; give the machine at most that much (asked for %s).", formatMiB(hostKiB/1024), formatMiB(memoryMiB))
}

// cpusFit refuses a machine with more vCPUs than the host has CPU threads: its vCPUs would
// compete with each other for the same threads. hostCPUs 0 means unknown.
func cpusFit(vcpus uint, hostCPUs int32) error {
	if hostCPUs <= 0 || vcpus <= uint(hostCPUs) {
		return nil
	}
	return invalidf("The host has %d CPU threads; give the machine at most %d vCPUs (asked for %d).", hostCPUs, hostCPUs, vcpus)
}

func formatMiB(mib uint64) string {
	if mib >= 1024 && mib%1024 == 0 {
		return fmt.Sprintf("%d GiB", mib/1024)
	}
	if mib >= 1024 {
		return fmt.Sprintf("%.1f GiB", float64(mib)/1024)
	}
	return fmt.Sprintf("%d MiB", mib)
}

// CheckCreate answers the mistakes CreateDomain would refuse before it touches any disk
// (invalid spec, name taken, pool without files, disk in use), so the API can say so
// before it starts the slow part in the background.
func (c *Client) CheckCreate(spec CreateSpec) error {
	if err := spec.normalize(); err != nil {
		return err
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	if c.nameTaken(l, spec.Name) {
		return refusedf("A machine named %s already exists.", spec.Name)
	}
	if _, hostKiB, hostCPUs, _, _, _, _, _, err := l.NodeGetInfo(); err == nil {
		if err := memoryFits(spec.MemoryMiB, hostKiB); err != nil {
			return err
		}
		if err := cpusFit(uint(spec.VCPUs), hostCPUs); err != nil {
			return err
		}
	}
	if n := spec.Network; n != nil && n.Bridge != "" && !hostIfExists(n.Bridge) {
		return invalidf("This host has no bridge %s: a machine on it would not start. Pick one of its bridges or networks.", n.Bridge)
	}
	if spec.Pool != "" && !poolKeepsFiles(l, spec.Pool) && (spec.BaseImage != "" || spec.CloudInit != nil) {
		return invalidf("Pool %s holds block volumes, not files. Cloud images and cloud-init require a directory or NFS pool.", spec.Pool)
	}
	if p := spec.DiskPath; p != "" && !strings.HasSuffix(strings.ToLower(p), ".iso") {
		return c.checkDiskFree(l, p, spec.Name)
	}
	return nil
}

// CreateDomain creates the system disk, defines the machine and optionally starts it.
func (c *Client) CreateDomain(spec CreateSpec) (CreateResult, error) {
	if spec.Kind == "container" {
		return CreateResult{}, invalidf("Containers are created with CreateContainer.")
	}
	if err := spec.normalize(); err != nil {
		return CreateResult{}, err
	}
	l, err := c.conn()
	if err != nil {
		return CreateResult{}, err
	}
	if c.nameTaken(l, spec.Name) {
		return CreateResult{}, refusedf("A machine named %s already exists.", spec.Name)
	}
	if spec.Confidential != "" { // before any disk is made
		if err := c.applyConfidential(l, spec, &libvirtxml.Domain{}); err != nil {
			return CreateResult{}, err
		}
	}
	// Cloud-init seed requires a file (ISO); block pools (LVM, ZFS, Ceph, iSCSI) cannot store ISOs.
	// Cloud base images are also image files. Empty disks can be native raw block volumes.
	keepsFiles := spec.Pool == "" || poolKeepsFiles(l, spec.Pool)
	if !keepsFiles && (spec.BaseImage != "" || spec.CloudInit != nil) {
		return CreateResult{}, invalidf("Pool %s holds block volumes, not files. Cloud images and cloud-init require a directory or NFS pool.", spec.Pool)
	}

	diskPath, diskFormat := spec.DiskPath, ""
	var diskVol *libvirtxml.DomainDiskSourceVolume
	var created []libvirt.StorageVol
	rollback := func() {
		for _, v := range created {
			dropVolume(c.log, l, v)
		}
	}
	switch {
	case spec.BaseImage != "":
		vol, p, err := copyVolumeInto(l, spec.BaseImage, spec.Pool, spec.Name+".qcow2", "qcow2", spec.DiskGiB<<30)
		if err != nil {
			return CreateResult{}, err
		}
		created, diskPath, diskFormat = append(created, vol), p, "qcow2"
	case diskPath == "" && spec.DiskGiB > 0:
		if keepsFiles {
			vol, p, err := createVolume(l, spec.Pool, spec.Name+".qcow2", spec.DiskGiB<<30, "qcow2", spec.Provisioning)
			if err != nil {
				return CreateResult{}, err
			}
			created, diskPath, diskFormat = append(created, vol), p, "qcow2"
		} else {
			volName := spec.Name + "-root"
			vol, _, err := createVolume(l, spec.Pool, volName, spec.DiskGiB<<30, "raw", spec.Provisioning)
			if err != nil {
				return CreateResult{}, err
			}
			created = append(created, vol)
			diskVol = &libvirtxml.DomainDiskSourceVolume{Pool: spec.Pool, Volume: volName}
			diskFormat = "raw"
		}
	case diskPath != "":
		iso := strings.HasSuffix(strings.ToLower(diskPath), ".iso")
		if v, err := l.StorageVolLookupByPath(diskPath); err == nil {
			if info, err := volumeInfo(l, v); err == nil {
				iso = info.Format == "iso"
				if !iso {
					diskFormat = info.Format
				}
			}
		}
		if !iso {
			if err := c.checkDiskFree(l, diskPath, spec.Name); err != nil {
				return CreateResult{}, err
			}
		}
	}

	seedPath := ""
	if spec.CloudInit != nil {
		iso, err := spec.CloudInit.seedISO()
		if err != nil {
			rollback()
			return CreateResult{}, fmt.Errorf("build cloud-init seed: %w", err)
		}
		vol, p, err := uploadBytes(l, spec.Pool, spec.Name+"-cidata.iso", iso)
		if err != nil {
			rollback()
			return CreateResult{}, err
		}
		created, seedPath = append(created, vol), p
	}

	x := buildDomain(spec, diskPath, diskFormat, seedPath, diskVol)
	if err := c.applyConfidential(l, spec, x); err != nil {
		rollback()
		return CreateResult{}, err
	}
	doc, err := x.Marshal()
	if err != nil {
		rollback()
		return CreateResult{}, err
	}
	d, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	if err != nil {
		rollback()
		return CreateResult{}, classify(err)
	}
	res := CreateResult{UUID: formatUUID(d.UUID)}
	c.log.Info("domain created", "domain", spec.Name, "os", spec.OS)
	if spec.Start {
		if err := l.DomainCreate(d); err != nil {
			res.StartError = classify(err).Error()
		}
	}
	return res, nil
}

// copyVolumeInto copies the pool volume at src into pool as name (converting to format) and
// grows it to minBytes if it is smaller. Used for cloud images.
func copyVolumeInto(l *libvirt.Libvirt, src, pool, name, format string, minBytes uint64) (libvirt.StorageVol, string, error) {
	srcVol, err := l.StorageVolLookupByPath(src)
	if err != nil {
		return libvirt.StorageVol{}, "", refusedf("%s is not in a storage pool. Upload the image in Storage first.", src)
	}
	_, srcCap, _, err := l.StorageVolGetInfo(srcVol)
	if err != nil {
		return libvirt.StorageVol{}, "", classify(err)
	}
	p, err := l.StoragePoolLookupByName(pool)
	if err != nil {
		return libvirt.StorageVol{}, "", classify(err)
	}
	if _, err := l.StorageVolLookupByName(p, name); err == nil {
		return libvirt.StorageVol{}, "", refusedf("Pool %s already has a volume named %s.", pool, name)
	}
	if poolKeepsFiles(l, pool) && poolKeepsFiles(l, srcVol.Pool) {
		if vol, path, ok := reflinkInto(l, p, srcVol, name, format); ok {
			if minBytes > srcCap {
				if err := resizeVol(l, vol, minBytes); err != nil {
					dropVolume(slog.Default(), l, vol)
					return libvirt.StorageVol{}, "", classify(err)
				}
			}
			return vol, path, nil
		}
	}
	nv := libvirtxml.StorageVolume{
		Name:     name,
		Capacity: &libvirtxml.StorageVolumeSize{Unit: "bytes", Value: srcCap},
		Target:   &libvirtxml.StorageVolumeTarget{Format: &libvirtxml.StorageVolumeTargetFormat{Type: format}},
	}
	doc, err := nv.Marshal()
	if err != nil {
		return libvirt.StorageVol{}, "", err
	}
	vol, err := l.StorageVolCreateXMLFrom(p, doc, srcVol, 0)
	if err != nil {
		return libvirt.StorageVol{}, "", classify(err)
	}
	if minBytes > srcCap {
		if err := resizeVol(l, vol, minBytes); err != nil {
			dropVolume(slog.Default(), l, vol)
			return libvirt.StorageVol{}, "", classify(err)
		}
	}
	path, err := l.StorageVolGetPath(vol)
	if err != nil {
		dropVolume(slog.Default(), l, vol)
		return libvirt.StorageVol{}, "", classify(err)
	}
	return vol, path, nil
}

// reflinkInto copies an image of the same format at once when both directories are on one
// btrfs or XFS file system.
func reflinkInto(l *libvirt.Libvirt, p libvirt.StoragePool, srcVol libvirt.StorageVol, name, format string) (libvirt.StorageVol, string, bool) {
	var none libvirt.StorageVol
	raw, err := l.StoragePoolGetXMLDesc(p, 0)
	if err != nil {
		return none, "", false
	}
	var px libvirtxml.StoragePool
	if px.Unmarshal(raw) != nil || px.Target == nil || px.Target.Path == "" {
		return none, "", false
	}
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return none, "", false
	}
	// Where libvirt says the image is, not what the request called it.
	src, err := l.StorageVolGetPath(srcVol)
	if err != nil {
		return none, "", false
	}
	info, err := volumeInfo(l, srcVol)
	if err != nil || info.Format != format || info.Backing != "" {
		return none, "", false
	}
	dst := filepath.Join(px.Target.Path, name)
	if reflink(src, dst) != nil {
		return none, "", false
	}
	vol, path, err := findVolume(l, p, name)
	if err != nil {
		_ = os.Remove(dst)
		return none, "", false
	}
	return vol, path, true
}

// uploadBytes stores data as a new raw volume (e.g. a cloud-init seed ISO).
func uploadBytes(l *libvirt.Libvirt, pool, name string, data []byte) (libvirt.StorageVol, string, error) {
	vol, path, err := createVolume(l, pool, name, uint64(len(data)), "raw")
	if err != nil {
		return libvirt.StorageVol{}, "", err
	}
	if err := l.StorageVolUpload(vol, bytes.NewReader(data), 0, uint64(len(data)), 0); err != nil {
		dropVolume(slog.Default(), l, vol)
		return libvirt.StorageVol{}, "", classify(err)
	}
	return vol, path, nil
}

// CopyVolumeInto copies the pool volume at src into pool as name (converting to format) and resizes it if needed.
func (c *Client) CopyVolumeInto(src, pool, name, format string, minBytes uint64) (libvirt.StorageVol, string, error) {
	l, err := c.conn()
	if err != nil {
		return libvirt.StorageVol{}, "", err
	}
	return copyVolumeInto(l, src, pool, name, format, minBytes)
}

// UploadBytes stores raw byte data as a new volume in pool (e.g. a cloud-init seed ISO).
func (c *Client) UploadBytes(pool, name string, data []byte) (libvirt.StorageVol, string, error) {
	l, err := c.conn()
	if err != nil {
		return libvirt.StorageVol{}, "", err
	}
	return uploadBytes(l, pool, name, data)
}
