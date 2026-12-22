package imports

// Any KVM host with libvirt over SSH, without VirtoMir on it: HPE Morpheus VM Essentials (HVM),
// a host run with virt-manager or Cockpit, an old server. The disks come through qemu-nbd there,
// as from Proxmox, so snapshots and linked clones arrive as one disk.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type libvirtHost struct {
	ssh   func(command string, extra ...string) []string
	run   runner
	files map[string][2]string // ref → format and path, as shell words
}

func openLibvirt(address string, run runner) (source, error) {
	if err := checkSSH(address); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(address, "root@") {
		return nil, invalidf("Sign in as root there (root@host): only root reads the disks.")
	}
	return &libvirtHost{ssh: sshTo(address), run: run}, nil
}

func (h *libvirtHost) close() {}

const libvirtList = `export LC_ALL=C
command -v virsh >/dev/null || { echo "This host has no libvirt (virsh is missing)." >&2; exit 1; }
v="virsh -q -c qemu:///system"
echo "=host $(hostname)"
$v list --all --uuid | while read -r u; do
  [ -n "$u" ] || continue
  echo "=domain $($v domstate "$u" </dev/null)"
  $v dumpxml --inactive "$u" </dev/null
  echo "=sizes"
  $v domblkinfo --all "$u" </dev/null 2>/dev/null
done
true`

func (h *libvirtHost) list(ctx context.Context) ([]Machine, error) {
	cmd := h.ssh(libvirtList)
	out, err := h.run(ctx, "", cmd[0], cmd[1:]...)
	if err != nil {
		return nil, err
	}
	h.files = map[string][2]string{}
	var ms []Machine
	host := ""
	for i, part := range strings.Split("\n"+string(out), "\n=domain ") {
		if i == 0 {
			_, host, _ = strings.Cut(strings.TrimSpace(part), "=host ")
			continue
		}
		state, rest, _ := strings.Cut(part, "\n")
		text, sizes, _ := strings.Cut(rest, "\n=sizes")
		var x libvirtxml.Domain
		if err := x.Unmarshal(text); err != nil {
			return nil, sourcef("A machine's definition cannot be read: %v", err)
		}
		m := h.machine(&x, strings.TrimSpace(state), sizes)
		m.Host = host
		ms = append(ms, m)
	}
	return ms, nil
}

func shellWord(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (h *libvirtHost) file(format, word string) string {
	ref := "#" + strconv.Itoa(len(h.files))
	h.files[ref] = [2]string{shellWord(format), word}
	return ref
}

var plainFormat = regexp.MustCompile(`^[a-z0-9]+$`)

func (h *libvirtHost) machine(x *libvirtxml.Domain, state, sizes string) Machine {
	m := Machine{ID: x.UUID, Name: x.Name, State: map[string]string{"shut off": "off", "running": "running"}[state], VCPUs: 1, MemoryMiB: 1024}
	if m.State == "" {
		m.State = "other"
	}
	if x.VCPU != nil {
		m.VCPUs = int(x.VCPU.Value)
	}
	if x.Memory != nil {
		if kib, ok := memoryKiB(x.Memory.Value, x.Memory.Unit); ok {
			m.MemoryMiB = kib / 1024
		}
	}
	if x.Type != "kvm" && x.Type != "qemu" {
		m.Blocked = "It is not a KVM machine (" + x.Type + ")."
	}
	if o := x.OS; o != nil {
		if o.Type != nil {
			if why := wrongArch(o.Type.Arch); why != "" {
				m.Blocked = why
			}
			if o.Type.Arch == "aarch64" {
				m.UEFI = true
			}
		}
		m.UEFI = m.UEFI || o.Firmware == "efi" || o.Loader != nil && o.Loader.Type == "pflash"
		m.SecureBoot = m.UEFI && o.Loader != nil && o.Loader.Secure == "yes"
		if o.FirmwareInfo != nil {
			for _, f := range o.FirmwareInfo.Features {
				m.SecureBoot = m.SecureBoot || m.UEFI && f.Name == "enrolled-keys" && f.Enabled == "yes"
			}
		}
		if n := o.NVRam; m.UEFI && n != nil && strings.HasPrefix(strings.TrimSpace(n.NVRam), "/") {
			format := n.Format
			if !plainFormat.MatchString(format) {
				format = "raw"
			}
			m.vars = h.file(format, shellWord(strings.TrimSpace(n.NVRam)))
		}
		if o.Kernel != "" {
			m.Notes = append(m.Notes, "It starts a kernel from the host ("+o.Kernel+"), which is not copied.")
		}
	}
	meta := ""
	if x.Metadata != nil {
		meta = strings.ToLower(x.Metadata.XML)
	}
	switch {
	case strings.Contains(meta, "microsoft.com/win"), x.Features != nil && x.Features.HyperV != nil:
		m.OS = "windows"
	case strings.Contains(meta, "libosinfo.org/linux"), regexp.MustCompile(`"https?://(www\.)?(ubuntu|debian|redhat|fedoraproject|centos|rockylinux|almalinux|opensuse|suse|oracle|archlinux|alpinelinux)\b`).MatchString(meta):
		m.OS = "linux"
	}
	if x.Devices == nil {
		return m
	}
	d := x.Devices
	m.TPM = len(d.TPMs) > 0
	virtioSCSI := false
	for _, c := range d.Controllers {
		virtioSCSI = virtioSCSI || c.Type == "scsi" && strings.HasPrefix(c.Model, "virtio")
	}
	size := map[string]uint64{}
	for _, l := range strings.Split(sizes, "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				size[f[0]] = n
			}
		}
	}
	type dev struct {
		Disk
		boot uint
	}
	var disks []dev
	for _, k := range d.Disks {
		if k.Device != "" && k.Device != "disk" {
			continue
		}
		name, bus := "disk", "sata"
		if k.Target != nil {
			name = k.Target.Dev
			if k.Target.Bus == "virtio" || k.Target.Bus == "scsi" && virtioSCSI {
				bus = k.Target.Bus
			}
		}
		format := "raw"
		if k.Driver != nil && k.Driver.Type != "" {
			format = k.Driver.Type
		}
		word, why := libvirtSource(k.Source)
		if why == "" && !plainFormat.MatchString(format) {
			why = "has a format VirtoMir does not know"
		}
		if why == "" && k.Encryption != nil || k.Source != nil && k.Source.Encryption != nil {
			why = "is encrypted, and its key stays with that host's libvirt"
		}
		if why != "" {
			m.Blocked = fmt.Sprintf("The disk %s %s.", name, why)
		}
		e := dev{Disk{Name: name, CapacityBytes: size[name], ref: h.file(format, word), bus: bus}, 1000}
		if k.Boot != nil && k.Boot.Order > 0 {
			e.boot = k.Boot.Order
		}
		disks = append(disks, e)
	}
	slices.SortStableFunc(disks, func(a, b dev) int { return int(a.boot) - int(b.boot) })
	for _, e := range disks {
		m.Disks = append(m.Disks, e.Disk)
	}
	for _, i := range d.Interfaces {
		n := NIC{Network: "(other)", virtio: i.Model != nil && strings.HasPrefix(i.Model.Type, "virtio")}
		if i.MAC != nil {
			n.MAC = macFrom(i.MAC.Address)
		}
		if s := i.Source; s != nil {
			switch {
			case s.Network != nil:
				n.Network = s.Network.Network
				if s.Network.PortGroup != "" {
					n.Network += " / " + s.Network.PortGroup
				}
			case s.Bridge != nil:
				n.Network = s.Bridge.Bridge
			case s.Direct != nil:
				n.Network = s.Direct.Dev
			case s.User != nil:
				n.Network = "NAT"
			}
		}
		if i.VLan != nil && len(i.VLan.Tags) == 1 {
			n.Network += fmt.Sprintf(" (VLAN %d)", i.VLan.Tags[0].ID)
		}
		m.NICs = append(m.NICs, n)
	}
	if len(d.Hostdevs) > 0 {
		m.Notes = append(m.Notes, "Its passed-through devices stay behind; give it some of this host's.")
	}
	if len(d.Filesystems) > 0 {
		m.Notes = append(m.Notes, "The folders it shares with its host stay behind.")
	}
	desktopNotes(&m)
	return m
}

func memoryKiB(n uint, unit string) (uint64, bool) {
	f, ok := map[string]uint64{"": 1024, "KiB": 1024, "k": 1024, "b": 1, "bytes": 1, "KB": 1000, "MB": 1e6, "M": 1 << 20, "MiB": 1 << 20, "GB": 1e9, "G": 1 << 30, "GiB": 1 << 30, "T": 1 << 40, "TiB": 1 << 40}[unit]
	return uint64(n) * f / 1024, ok
}

// libvirtSource is the disk as a shell word for qemu-nbd over there, or why there is none.
func libvirtSource(s *libvirtxml.DomainDiskSource) (word, why string) {
	switch {
	case s == nil:
		return "", "has no source"
	case s.File != nil && strings.HasPrefix(s.File.File, "/"):
		return shellWord(s.File.File), ""
	case s.Block != nil && strings.HasPrefix(s.Block.Dev, "/"):
		return shellWord(s.Block.Dev), ""
	case s.Volume != nil && s.Volume.Pool != "" && s.Volume.Volume != "":
		return `"$(virsh -q -c qemu:///system vol-path --pool ` + shellWord(s.Volume.Pool) + ` ` + shellWord(s.Volume.Volume) + `)"`, ""
	case s.Network != nil && s.Network.Protocol == "rbd" && s.Network.Name != "":
		// With the host's own /etc/ceph; the key libvirt keeps is not given out.
		var hosts []string
		for _, h := range s.Network.Hosts {
			port := h.Port
			if port == "" {
				port = "6789"
			}
			hosts = append(hosts, rbdQuote(h.Name)+`\:`+rbdQuote(port))
		}
		spec := "rbd:" + rbdQuote(s.Network.Name)
		if s.Network.Auth != nil && s.Network.Auth.Username != "" {
			spec += ":id=" + rbdQuote(s.Network.Auth.Username)
		}
		if len(hosts) > 0 {
			spec += ":mon_host=" + strings.Join(hosts, `\;`)
		}
		return shellWord(spec), ""
	case s.Network != nil:
		return "", "is on " + s.Network.Protocol + " storage that only that host's libvirt opens: move it to a file there first"
	}
	return "", "is of a kind VirtoMir does not copy"
}

func rbdQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, ":", `\:`, "@", `\@`, "=", `\=`, ";", `\;`).Replace(s)
}

func (h *libvirtHost) fetch(ctx context.Context, ref, _ string, _ func(string)) (virt.ImportSource, error) {
	f, ok := h.files[ref]
	if !ok || f[1] == "" {
		return virt.ImportSource{}, invalidf("%q is not a disk.", ref)
	}
	return nbdOverSSH(ctx, h.ssh, func(dir string) string {
		return "set -e\ncommand -v qemu-nbd >/dev/null || { echo 'qemu-nbd is missing there: install the package qemu-utils (Debian, Ubuntu) or qemu-img (Red Hat, SUSE).' >&2; exit 1; }\nfile=" + f[1] + "\n" + nbdServe(f[0], `"$file"`, dir)
	})
}
