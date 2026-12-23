package imports

// Folders of the desktop hypervisors besides VMware's: VirtualBox (.vbox with VDI, VMDK or VHD
// files), Parallels Desktop (.pvm with .hdd bundles) and UTM (.utm with qcow2 files). As with
// VMware's, a disk is only read when it is a plain file in the machine's own folder.

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// hostArch is this host's architecture as libvirt calls it.
var hostArch = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]

func wrongArch(arch string) string {
	if arch == "" || arch == hostArch {
		return ""
	}
	return "It is a machine for " + arch + " processors, and this host has " + hostArch + "."
}

const bootNote = "Its UEFI boot entries stay behind. If it does not find its system, pick the boot file once in the firmware's menu."

// plan makes a disk readable.
type plan func(ctx context.Context, dir string, report func(string)) (virt.ImportSource, error)

func (v *vmxFolder) plan(name string, size uint64, bus string, p plan) Disk {
	if v.plans == nil {
		v.plans = map[string]plan{}
	}
	ref := "#" + strconv.Itoa(len(v.plans))
	v.plans[ref] = p
	return Disk{Name: name, CapacityBytes: size, ref: ref, bus: bus}
}

// base is the last part of a path, whatever system wrote it.
func base(p string) string { return p[strings.LastIndexAny(p, `/\`)+1:] }

// local finds a file a machine names: where it says, or, when it names a place on the old
// computer, one of the same name in the folder.
func local(dir string, names ...string) string {
	for _, n := range names {
		n = strings.ReplaceAll(n, `\`, "/")
		if filepath.IsLocal(filepath.FromSlash(n)) {
			if p := filepath.Join(dir, filepath.FromSlash(n)); inside(p, dir) == nil {
				return p
			}
		}
	}
	for _, n := range names {
		for _, sub := range []string{"", "Snapshots"} {
			if p := filepath.Join(dir, sub, base(n)); base(n) != "" && inside(p, dir) == nil {
				return p
			}
		}
	}
	return ""
}

// keepSize leaves the file as long as write made it.
const keepSize = true

func rawPlan(size int64, write func(ctx context.Context, f *os.File, report func(string)) error, keep ...bool) plan {
	return func(ctx context.Context, dir string, report func(string)) (virt.ImportSource, error) {
		file := filepath.Join(dir, "disk.raw")
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return virt.ImportSource{}, err
		}
		if err = write(ctx, f, report); err == nil && len(keep) == 0 {
			err = f.Truncate(size)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(file)
			return virt.ImportSource{}, err
		}
		return virt.ImportSource{Path: file, Format: "raw", Done: func() { _ = os.Remove(file) }}, nil
	}
}

func filePlan(path, dir, format string) plan {
	return func(context.Context, string, func(string)) (virt.ImportSource, error) {
		if err := inside(path, dir); err != nil {
			return virt.ImportSource{}, err
		}
		return virt.ImportSource{Path: path, Format: format}, nil // checked for parents before it is read
	}
}

// ---- VirtualBox ------------------------------------------------------------------------

type vboxDisk struct {
	UUID     string     `xml:"uuid,attr"`
	Location string     `xml:"location,attr"`
	Format   string     `xml:"format,attr"`
	Children []vboxDisk `xml:"HardDisk"`
}

type vboxController struct {
	Type     string `xml:"type,attr"`
	Attached []struct {
		Type  string `xml:"type,attr"`
		Port  int    `xml:"port,attr"`
		Unit  int    `xml:"device,attr"`
		Image struct {
			UUID string `xml:"uuid,attr"`
		} `xml:"Image"`
	} `xml:"AttachedDevice"`
}

type vboxFile struct {
	Machine struct {
		Name      string     `xml:"name,attr"`
		OSType    string     `xml:"OSType,attr"`
		StateFile string     `xml:"stateFile,attr"`
		Disks     []vboxDisk `xml:"MediaRegistry>HardDisks>HardDisk"`
		Platform  struct {
			Arch string `xml:"architecture,attr"`
		} `xml:"Platform"`
		Hardware struct {
			CPU struct {
				Count int `xml:"count,attr"`
			} `xml:"CPU"`
			Memory struct {
				MiB uint64 `xml:"RAMSize,attr"`
			} `xml:"Memory"`
			Firmware struct {
				Type string `xml:"type,attr"`
			} `xml:"Firmware"`
			TPM struct {
				Type string `xml:"type,attr"`
			} `xml:"TrustedPlatformModule"`
			Adapters []struct {
				Enabled bool   `xml:"enabled,attr"`
				MAC     string `xml:"MACAddress,attr"`
				Type    string `xml:"type,attr"`
				Bridged *named `xml:"BridgedInterface"`
				Host    *named `xml:"HostOnlyInterface"`
				HostNet *named `xml:"HostOnlyNetwork"`
				Intern  *named `xml:"InternalNetwork"`
				NATNet  *named `xml:"NATNetwork"`
			} `xml:"Network>Adapter"`
			Controllers []vboxController `xml:"StorageControllers>StorageController"`
		} `xml:"Hardware"`
		Controllers []vboxController `xml:"StorageControllers>StorageController"` // before version 1.19 of the format
	} `xml:"Machine"`
}

type named struct {
	Name string `xml:"name,attr"`
}

func (v *vmxFolder) readVBox(path string) (Machine, error) {
	data, err := readSmall(path, 8<<20)
	if err != nil {
		return Machine{}, err
	}
	var doc vboxFile
	if err := xml.Unmarshal(data, &doc); err != nil {
		return Machine{}, err
	}
	x, dir := doc.Machine, filepath.Dir(path)
	h := x.Hardware
	m := Machine{Name: x.Name, State: "off", VCPUs: max(1, h.CPU.Count), MemoryMiB: h.Memory.MiB, UEFI: strings.HasPrefix(h.Firmware.Type, "EFI"), TPM: strings.HasPrefix(h.TPM.Type, "v2")}
	if m.Name == "" {
		m.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if m.MemoryMiB == 0 {
		m.MemoryMiB = 1024
	}
	m.OS = guestOS(x.OSType)
	switch {
	case x.Platform.Arch == "ARM" || strings.HasSuffix(strings.ToLower(x.OSType), "_arm64"):
		m.Blocked = wrongArch("aarch64")
	default:
		m.Blocked = wrongArch("x86_64")
	}
	if x.StateFile != "" {
		m.State, m.Blocked = "other", "Its state is saved: start it and shut it down first."
	}
	chains := map[string][]vboxDisk{} // UUID → the disk and what it builds on, the newest first
	var walk func(d vboxDisk, below []vboxDisk, depth int)
	walk = func(d vboxDisk, below []vboxDisk, depth int) {
		if depth > 60 {
			return
		}
		c := append([]vboxDisk{d}, below...)
		chains[strings.ToLower(d.UUID)] = c
		for _, k := range d.Children {
			walk(k, c, depth+1)
		}
	}
	for _, d := range x.Disks {
		walk(d, nil, 0)
	}
	for _, c := range append(h.Controllers, x.Controllers...) {
		for _, a := range c.Attached {
			if a.Type != "HardDisk" {
				continue
			}
			name := fmt.Sprintf("%s %d:%d", c.Type, a.Port, a.Unit)
			bus := "sata"
			if c.Type == "VirtioSCSI" {
				bus = "scsi"
			}
			d, err := v.vboxDisk(name, bus, dir, chains[strings.ToLower(a.Image.UUID)])
			if err != nil {
				m.Blocked = "The disk " + name + " cannot be used: " + err.Error()
				d = Disk{Name: name}
			}
			m.Disks = append(m.Disks, d)
		}
	}
	for _, a := range h.Adapters {
		if !a.Enabled {
			continue
		}
		n := NIC{Network: "NAT", MAC: macFrom(a.MAC), virtio: a.Type == "virtio"}
		for _, k := range []*named{a.Bridged, a.Host, a.HostNet, a.Intern, a.NATNet} {
			if k != nil && k.Name != "" {
				n.Network = k.Name
			}
		}
		m.NICs = append(m.NICs, n)
	}
	desktopNotes(&m)
	return m, nil
}

func (v *vmxFolder) vboxDisk(name, bus, dir string, chain []vboxDisk) (Disk, error) {
	if len(chain) == 0 {
		return Disk{}, invalidf("the file that describes the machine does not say where it is.")
	}
	var files []string
	for _, d := range chain {
		p := local(dir, d.Location)
		if p == "" {
			return Disk{}, invalidf("%s is not in the machine's folder.", base(d.Location))
		}
		files = append(files, p)
	}
	switch strings.ToUpper(chain[0].Format) {
	case "VDI":
		size, err := checkVDIs(files, chain)
		if err != nil {
			return Disk{}, err
		}
		return v.plan(name, uint64(size), bus, rawPlan(size, func(ctx context.Context, out *os.File, report func(string)) error {
			var ls []*layer
			defer func() {
				for _, l := range ls {
					l.f.Close()
				}
			}()
			for _, f := range files {
				if err := inside(f, dir); err != nil {
					return err
				}
				l, _, err := openVDI(f)
				if err != nil {
					return err
				}
				ls = append(ls, l)
			}
			if ls[0].size != size {
				return invalidf("The disk changed since it was listed.")
			}
			return flatten(ctx, ls, out, 0, report)
		})), nil
	case "VMDK":
		if len(files) > 1 {
			return Disk{}, invalidf("it has snapshots, and with VMDK files VirtualBox itself has to merge those: delete them there.")
		}
		size, err := checkVMDK(files[0], dir, 0)
		if err != nil {
			return Disk{}, err
		}
		return Disk{Name: name, CapacityBytes: size, ref: files[0], bus: bus}, nil
	case "VHD":
		if len(files) > 1 {
			return Disk{}, invalidf("it has snapshots, and with VHD files VirtualBox itself has to merge those: delete them there.")
		}
		return v.plan(name, 0, bus, filePlan(files[0], dir, "vpc")), nil
	}
	return Disk{}, invalidf("VirtoMir does not read its format (%s).", chain[0].Format)
}

// checkVDIs makes sure that the files build on each other as the machine says.
func checkVDIs(files []string, chain []vboxDisk) (int64, error) {
	var size int64
	parent := ""
	for i, f := range files {
		l, h, err := openVDI(f)
		if err != nil {
			return 0, err
		}
		l.f.Close()
		if i == 0 {
			size = l.size
		} else if h.uuid != parent {
			return 0, invalidf("%s is not the disk that %s builds on.", filepath.Base(f), filepath.Base(files[i-1]))
		}
		if last := i == len(files)-1; last == (h.kind == 4) {
			return 0, invalidf("%s does not fit into the chain of snapshots.", base(chain[i].Location))
		}
		parent = h.parent
	}
	return size, nil
}

func guestOS(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "windows"):
		return "windows"
	case s == "", strings.HasPrefix(s, "other"), strings.Contains(s, "bsd"), strings.Contains(s, "mac"), strings.Contains(s, "solaris"), strings.Contains(s, "dos"), strings.Contains(s, "os2"):
		return ""
	}
	return "linux"
}

func desktopNotes(m *Machine) {
	if m.TPM {
		m.Notes = append(m.Notes, tpmNote)
	}
	if m.OS == "windows" {
		return
	}
	if m.UEFI && m.vars == "" {
		m.Notes = append(m.Notes, bootNote)
	}
	for _, d := range m.Disks {
		if d.bus == "sata" {
			m.Notes = append(m.Notes, initramfsNote)
			return
		}
	}
}

// ---- Parallels -------------------------------------------------------------------------

type pvsFile struct {
	Name     string `xml:"Identification>VmName"`
	Settings struct {
		OSType int `xml:"General>OsType"`
		EFI    int `xml:"Startup>Bios>EfiEnabled"`
	} `xml:"Settings"`
	Hardware struct {
		CPUs  int    `xml:"Cpu>Number"`
		RAM   uint64 `xml:"Memory>RAM"`
		Disks []struct {
			Enabled string `xml:"Enabled"`
			Name    string `xml:"SystemName"`
			Index   int    `xml:"StackIndex"`
		} `xml:"Hdd"`
		Adapters []struct {
			Enabled string `xml:"Enabled"`
			MAC     string `xml:"MAC"`
			Network string `xml:"VirtualNetworkID"`
			Adapter string `xml:"AdapterName"`
			Kind    int    `xml:"EmulatedType"`
		} `xml:"NetworkAdapter"`
		TPM int `xml:"TpmChip>Type"`
	} `xml:"Hardware"`
}

func (v *vmxFolder) readPVM(dir string) (Machine, error) {
	data, err := readSmall(filepath.Join(dir, "config.pvs"), 8<<20)
	if err != nil {
		return Machine{}, err
	}
	var x pvsFile
	if err := xml.Unmarshal(data, &x); err != nil {
		return Machine{}, err
	}
	m := Machine{Name: x.Name, State: "off", VCPUs: max(1, x.Hardware.CPUs), MemoryMiB: x.Hardware.RAM, UEFI: x.Settings.EFI == 1, TPM: x.Hardware.TPM > 0}
	if m.Name == "" {
		m.Name = strings.TrimSuffix(filepath.Base(dir), filepath.Ext(dir))
	}
	if m.MemoryMiB == 0 {
		m.MemoryMiB = 1024
	}
	switch x.Settings.OSType {
	case 8:
		m.OS = "windows"
	case 9:
		m.OS = "linux"
	case 7:
		m.Notes = append(m.Notes, "It runs macOS, which only starts on Apple's own computers.")
	}
	if saved, _ := filepath.Glob(filepath.Join(glob(dir), "*.mem")); len(saved) > 0 {
		m.State, m.Blocked = "other", "It is suspended: resume it and shut it down first."
	}
	for i, d := range x.Hardware.Disks {
		if d.Enabled == "0" {
			continue
		}
		name := fmt.Sprintf("disk %d", i)
		disk, err := v.parallelsDisk(name, dir, d.Name)
		if err != nil {
			m.Blocked = "The disk " + base(d.Name) + " cannot be used: " + err.Error()
			disk = Disk{Name: name}
		}
		m.Disks = append(m.Disks, disk)
	}
	for _, a := range x.Hardware.Adapters {
		if a.Enabled == "0" {
			continue
		}
		n := NIC{Network: "Shared", MAC: macFrom(a.MAC)}
		if a.Kind == 2 || a.Adapter != "" && a.Kind != 1 {
			n.Network = "Bridged"
		}
		if a.Network != "" {
			n.Network = a.Network
		}
		m.NICs = append(m.NICs, n)
	}
	// The file does not say so on every version; an Apple Silicon Mac only runs such machines.
	m.Notes = append(m.Notes, "From a Mac with Apple Silicon it is a machine for ARM processors, which does not start on a host with x86 ones.")
	desktopNotes(&m)
	return m, nil
}

const noGUID = "{00000000-0000-0000-0000-000000000000}"

func (v *vmxFolder) parallelsDisk(name, dir, hdd string) (Disk, error) {
	bundle := ""
	for _, sub := range []string{hdd, base(hdd)} {
		if p := filepath.Join(dir, filepath.FromSlash(sub)); filepath.IsLocal(filepath.FromSlash(sub)) && inside(filepath.Join(p, "DiskDescriptor.xml"), dir) == nil {
			bundle = p
			break
		}
	}
	if bundle == "" {
		return Disk{}, invalidf("it is not in the machine's folder.")
	}
	data, err := readSmall(filepath.Join(bundle, "DiskDescriptor.xml"), 4<<20)
	if err != nil {
		return Disk{}, err
	}
	var x struct {
		Sectors    int64 `xml:"Disk_Parameters>Disk_size"`
		Encryption struct {
			Engine string `xml:"Engine"`
		} `xml:"Disk_Parameters>Encryption"`
		Storage []struct {
			Start  int64 `xml:"Start"`
			End    int64 `xml:"End"`
			Images []struct {
				GUID, Type, File string
			} `xml:"Image"`
		} `xml:"StorageData>Storage"`
		Top   string `xml:"Snapshots>TopGUID"`
		Shots []struct {
			GUID   string `xml:"GUID"`
			Parent string `xml:"ParentGUID"`
		} `xml:"Snapshots>Shot"`
	}
	if err := xml.Unmarshal(data, &x); err != nil {
		return Disk{}, invalidf("DiskDescriptor.xml cannot be read.")
	}
	if e := x.Encryption.Engine; e != "" && e != noGUID {
		return Disk{}, invalidf("it is encrypted: remove the encryption in Parallels first.")
	}
	if len(x.Storage) == 0 || x.Sectors <= 0 || x.Sectors > maxDisk/512 {
		return Disk{}, invalidf("DiskDescriptor.xml does not say what it consists of.")
	}
	parents := map[string]string{}
	children := map[string]bool{}
	for _, s := range x.Shots {
		parents[s.GUID] = s.Parent
		children[s.Parent] = true
	}
	top := x.Top
	if top == "" || top == noGUID { // before there were snapshots, the only one is the disk
		for _, s := range x.Shots {
			if !children[s.GUID] {
				top = s.GUID
			}
		}
	}
	type part struct {
		start int64
		files []string
		plain []bool
		size  int64
	}
	var parts []part
	for _, s := range x.Storage {
		p := part{start: s.Start, size: s.End - s.Start}
		if s.Start < 0 || p.size <= 0 || s.End > x.Sectors {
			return Disk{}, invalidf("DiskDescriptor.xml has parts that do not fit.")
		}
		for id, n := top, 0; id != "" && id != noGUID; id, n = parents[id], n+1 {
			if n > 200 {
				return Disk{}, invalidf("the chain of snapshots does not end.")
			}
			for _, img := range s.Images {
				if img.GUID != id {
					continue
				}
				f := local(bundle, img.File)
				if f == "" {
					return Disk{}, invalidf("%s is missing.", base(img.File))
				}
				l, err := openHDS(f, strings.EqualFold(img.Type, "Plain"), p.size)
				if err != nil {
					return Disk{}, err
				}
				l.f.Close()
				p.files, p.plain = append(p.files, f), append(p.plain, strings.EqualFold(img.Type, "Plain"))
			}
		}
		if len(p.files) == 0 {
			return Disk{}, invalidf("DiskDescriptor.xml names no file for a part of it.")
		}
		parts = append(parts, p)
	}
	size := x.Sectors * 512
	return v.plan(name, uint64(size), "sata", rawPlan(size, func(ctx context.Context, out *os.File, report func(string)) error {
		for _, p := range parts {
			err := func() error {
				var ls []*layer
				defer func() {
					for _, l := range ls {
						l.f.Close()
					}
				}()
				for i, f := range p.files {
					if err := inside(f, bundle); err != nil {
						return err
					}
					l, err := openHDS(f, p.plain[i], p.size)
					if err != nil {
						return err
					}
					ls = append(ls, l)
				}
				return flatten(ctx, ls, out, p.start*512, report)
			}()
			if err != nil {
				return err
			}
		}
		return nil
	})), nil
}

// ---- UTM -------------------------------------------------------------------------------

func (v *vmxFolder) readUTM(dir string) (Machine, error) {
	data, err := readSmall(filepath.Join(dir, "config.plist"), 8<<20)
	if err != nil {
		return Machine{}, err
	}
	m := Machine{Name: strings.TrimSuffix(filepath.Base(dir), filepath.Ext(dir)), State: "off", VCPUs: 1, MemoryMiB: 1024}
	if strings.HasPrefix(string(data), "bplist") {
		m.Blocked = "Its config.plist is a binary one: run plutil -convert xml1 config.plist on the Mac first."
		return m, nil
	}
	x, err := readPlist(data)
	if err != nil {
		return m, err
	}
	get := func(at any, keys ...string) any {
		for _, k := range keys {
			d, _ := at.(map[string]any)
			at = d[k]
		}
		return at
	}
	str := func(at any, keys ...string) string { s, _ := get(at, keys...).(string); return s }
	num := func(at any, keys ...string) int64 { n, _ := get(at, keys...).(int64); return n }
	arr := func(at any, keys ...string) []any { a, _ := get(at, keys...).([]any); return a }
	yes := func(at any, keys ...string) bool { b, _ := get(at, keys...).(bool); return b }

	if n := str(x, "Information", "Name"); n != "" {
		m.Name = n
	}
	arch := str(x, "System", "Architecture")
	if str(x, "Backend") == "Apple" {
		arch = "aarch64"
		if str(x, "System", "Architecture") != "" {
			arch = str(x, "System", "Architecture")
		}
		if arch == "arm64" {
			arch = "aarch64"
		}
	}
	m.Blocked = wrongArch(arch)
	for _, k := range []string{"MemorySize", "Memory"} {
		if n := num(x, "System", k); n > 0 {
			m.MemoryMiB = uint64(n)
		}
	}
	m.VCPUs = 1
	if n := num(x, "System", "CPUCount"); n > 0 && n <= 512 {
		m.VCPUs = int(n)
	} else if n == 0 {
		m.VCPUs = 2 // it took all the Mac has
		m.Notes = append(m.Notes, "It used all processors of the Mac; here it gets 2.")
	}
	m.UEFI = yes(x, "QEMU", "UEFIBoot") || yes(x, "System", "UEFI") || strings.HasPrefix(str(x, "System", "Target"), "virt")
	m.TPM = yes(x, "QEMU", "TPMDevice")
	icon := str(x, "Information", "Icon") + str(x, "Info", "Icon")
	m.OS = map[bool]string{true: guestOS(icon)}[icon != ""]
	drives := append(arr(x, "Drive"), arr(x, "Drives")...)
	for i, d := range drives {
		kind, file, iface := str(d, "ImageType"), str(d, "ImageName"), strings.ToLower(str(d, "Interface")+str(d, "InterfaceType"))
		if file == "" {
			file = str(d, "ImagePath")
		}
		if kind != "Disk" && kind != "disk" || file == "" {
			if str(x, "Backend") != "Apple" || file == "" || yes(d, "ReadOnly") {
				continue
			}
		}
		bus := "sata"
		if strings.Contains(iface, "virtio") || str(x, "Backend") == "Apple" {
			bus = "virtio"
		}
		name := fmt.Sprintf("disk %d", i)
		p := local(dir, "Data/"+file, "Images/"+file)
		if p == "" {
			m.Blocked = "The disk " + base(file) + " is not in the bundle."
			m.Disks = append(m.Disks, Disk{Name: name})
			continue
		}
		format, size, err := qcow2Size(p)
		if err != nil {
			m.Blocked = "The disk " + base(file) + " cannot be used: " + err.Error()
		}
		m.Disks = append(m.Disks, v.plan(name, size, bus, filePlan(p, dir, format)))
	}
	if p := local(dir, "Data/efi_vars.fd"); m.UEFI && p != "" && filepath.Base(p) == "efi_vars.fd" {
		m.vars = v.plan("vars", 0, "sata", filePlan(p, dir, "")).ref
	}
	for _, n := range append(arr(x, "Network"), get(x, "Networking")) {
		mode, mac := str(n, "Mode")+str(n, "NetworkMode"), str(n, "MacAddress")+str(n, "NetworkCardMac")
		if mode == "" || strings.EqualFold(mode, "none") {
			continue
		}
		m.NICs = append(m.NICs, NIC{Network: mode, MAC: macFrom(mac), virtio: strings.HasPrefix(str(n, "Hardware")+str(n, "NetworkCard"), "virtio") || str(x, "Backend") == "Apple"})
	}
	desktopNotes(&m)
	return m, nil
}

// qcow2Size tells a qcow2 file from a raw one, and its size.
func qcow2Size(path string) (string, uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	b := make([]byte, 32)
	if n, _ := io.ReadFull(f, b); n == 32 && string(b[:4]) == "QFI\xfb" {
		if beUint64(b[8:]) != 0 {
			return "", 0, invalidf("it builds on another file.")
		}
		return "qcow2", beUint64(b[24:]), nil
	}
	st, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	return "raw", uint64(st.Size()), nil
}

func beUint64(b []byte) uint64 {
	var n uint64
	for _, c := range b[:8] {
		n = n<<8 | uint64(c)
	}
	return n
}

// readPlist reads Apple's XML property list into maps, lists, strings, int64 and bool.
func readPlist(data []byte) (any, error) {
	d := xml.NewDecoder(strings.NewReader(string(data)))
	var value func(s xml.StartElement, depth int) (any, error)
	value = func(s xml.StartElement, depth int) (any, error) {
		if depth > 30 {
			return nil, invalidf("The property list is nested too deep.")
		}
		switch s.Name.Local {
		case "dict", "array":
			dict, list, key := map[string]any{}, []any{}, ""
			for {
				t, err := d.Token()
				if err != nil {
					return nil, err
				}
				switch t := t.(type) {
				case xml.EndElement:
					if s.Name.Local == "dict" {
						return dict, nil
					}
					return list, nil
				case xml.StartElement:
					v, err := value(t, depth+1)
					if err != nil {
						return nil, err
					}
					if t.Name.Local == "key" {
						key, _ = v.(string)
					} else if s.Name.Local == "dict" {
						dict[key] = v
					} else {
						list = append(list, v)
					}
				}
			}
		}
		var text string
		if err := d.DecodeElement(&text, &s); err != nil {
			return nil, err
		}
		switch s.Name.Local {
		case "true", "false":
			return s.Name.Local == "true", nil
		case "integer":
			n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
			return n, err
		}
		return text, nil
	}
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		if s, ok := t.(xml.StartElement); ok && s.Name.Local != "plist" {
			return value(s, 0)
		}
	}
}

// machineAt reads what is at p, when it is a machine of one of the desktop hypervisors.
func (v *vmxFolder) machineAt(p string, d fs.DirEntry) (m Machine, bundle bool, err error) {
	ext := strings.ToLower(filepath.Ext(p))
	switch {
	case d.IsDir() && ext == ".pvm":
		m, err = v.readPVM(p)
		return m, true, err
	case d.IsDir() && ext == ".utm":
		m, err = v.readUTM(p)
		return m, true, err
	case d.Type().IsRegular() && ext == ".vmx":
		m, err = readVMX(p)
		return m, false, err
	case d.Type().IsRegular() && ext == ".vbox":
		m, err = v.readVBox(p)
		return m, false, err
	}
	if m, ok, err := v.backupAt(p, d.IsDir()); ok {
		return m, d.IsDir(), err
	}
	return m, false, fs.ErrNotExist
}
