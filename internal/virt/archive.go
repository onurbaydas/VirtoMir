package virt

// A machine as one file, and back (docs/machine-archive.md, #61).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/archive"
	"github.com/onurbaydas/virtomir/internal/nbd"
)

const swtpmDir = "/var/lib/libvirt/swtpm"

// ExportMachine writes the machine to w as an archive. It may run: its disks are then read as
// they were when the export began. An error leaves w with something that is no archive.
func (c *Client) ExportMachine(ctx context.Context, uuid string, w io.Writer, report func(string)) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	release, err := c.leases.take("export", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	ctx, stop := context.WithCancel(ctx) // ends what is left of the NBD sessions
	defer stop()
	raw, err := l.DomainGetXMLDesc(d, libvirt.DomainXMLInactive)
	if err != nil {
		return classify(err)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(raw); err != nil {
		return err
	}
	if x.Type == "lxc" || c.meta(l, d).Kind == "container" {
		return refusedf("%s is a system container; only virtual machines can be exported.", d.Name)
	}
	disks := backupDisks(&x)
	if len(disks) == 0 {
		return refusedf("%s has no disks to export.", d.Name)
	}
	report("Opening the disks…")
	src, err := c.openDisks(ctx, l, d, disks, "", nil)
	if err != nil {
		return err
	}
	defer src.Close()

	m := archive.Manifest{Created: time.Now().UTC(), Name: d.Name, UUID: formatUUID(d.UUID), Firmware: "bios",
		Live: src.Live, Disks: []archive.Disk{}, Networks: adapterNetworks(&x), Notes: []string{}}
	if x.VCPU != nil {
		m.VCPUs = int(x.VCPU.Value)
	}
	if x.Memory != nil {
		m.MemoryMiB = kibOf(uint64(x.Memory.Value), x.Memory.Unit) / 1024
	}
	if src.Live {
		m.Consistency, _ = consistencyOf(src.FreezeErr)
	}
	if n, err := l.DomainSnapshotListNames(d, 1, 0); err == nil && len(n) > 0 {
		m.Notes = append(m.Notes, "Snapshots stay behind: the archive holds the disks as they are now.")
	}
	var conns []*nbd.Conn
	var extents [][]archive.Extent
	var total int64
	for _, disk := range disks {
		conn, err := src.open(ctx, disk.Target.Dev, nbd.Allocation)
		if err != nil {
			return fmt.Errorf("open disk %s: %w", disk.Target.Dev, err)
		}
		runs, err := conn.Extents(nbd.Allocation, 0, conn.Size())
		if err != nil {
			return fmt.Errorf("read disk %s: %w", disk.Target.Dev, err)
		}
		var ex []archive.Extent
		for _, r := range runs {
			if !r.Zero() {
				ex = append(ex, archive.Extent{Offset: r.Offset, Length: r.Length})
			}
		}
		ex = archive.Coalesce(ex)
		var data int64
		for _, e := range ex {
			data += e.Length
		}
		total += data
		conns, extents = append(conns, conn), append(extents, ex)
		m.Disks = append(m.Disks, archive.Disk{Target: disk.Target.Dev, File: archive.DiskDir + disk.Target.Dev + ".raw", SizeBytes: conn.Size(), DataBytes: data})
	}

	var nvram []byte
	if x.OS != nil && x.OS.NVRam != nil && x.OS.NVRam.NVRam != "" {
		m.Firmware = "uefi"
		if nvram, err = readNVRAM(ctx, x.OS.NVRam); err != nil && !errors.Is(err, os.ErrNotExist) { // none before the first start
			c.log.Info("export without UEFI variables", "domain", d.Name, "err", err)
			m.Notes = append(m.Notes, "The UEFI settings (boot entries) are not included; the machine starts with defaults.")
		}
	}
	tpm := map[string][]byte{}
	if x.Devices != nil && len(x.Devices.TPMs) > 0 {
		m.TPM = true
		if _, serr := os.Stat(filepath.Join(swtpmDir, m.UUID)); errors.Is(serr, os.ErrNotExist) && x.Devices.TPMs[0].Backend != nil && x.Devices.TPMs[0].Backend.Emulator != nil {
			// It never started: the TPM is empty here too.
		} else if tpm, err = readTPM(m.UUID, x.Devices.TPMs[0]); err != nil || len(tpm) == 0 {
			c.log.Info("export without TPM state", "domain", d.Name, "err", err)
			m.Notes = append(m.Notes, "The TPM's contents are not included; what is locked with it (BitLocker) asks for its recovery key.")
		}
	}

	out, err := archive.NewWriter(w)
	if err != nil {
		return err
	}
	if err := errors.Join(out.Manifest(m), out.File(archive.DomainName, []byte(raw))); err != nil {
		out.Abort()
		return err
	}
	if nvram != nil {
		err = out.File(archive.NVRAMName, nvram)
	}
	for name, b := range tpm {
		err = errors.Join(err, out.File(archive.TPMDir+name, b))
	}
	var before int64
	last := time.Time{}
	for i, disk := range m.Disks {
		if err != nil {
			break
		}
		err = out.Disk(disk.File, disk.SizeBytes, extents[i], conns[i], func(n int64) {
			if time.Since(last) > time.Second && total > 0 {
				last = time.Now()
				report(fmt.Sprintf("Copying disk %s (%d of %d): %d %% of %s", disk.Target, i+1, len(m.Disks), (before+n)*100/total, humanBytes(uint64(total))))
			}
		})
		if err != nil {
			err = fmt.Errorf("copy disk %s: %w", disk.Target, err)
		}
		before += disk.DataBytes
		_ = conns[i].Close()
	}
	if err == nil && !src.Live {
		// Started behind VirtoMir's back (virsh): the copy may mix old and new blocks.
		if now, serr := summary(l, d); serr == nil && (isOn(now.State) || now.State == StatePaused) {
			err = refusedf("%s was started while its disks were copied, so the copy was given up. Try again.", d.Name)
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		out.Abort()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	c.log.Info("machine exported", "domain", d.Name, "live", src.Live, "dataBytes", total)
	return nil
}

func kibOf(v uint64, unit string) uint64 {
	switch unit {
	case "b", "bytes":
		return v / 1024
	case "MiB", "M":
		return v * 1024
	case "GiB", "G":
		return v << 20
	}
	return v
}

// adapterNetworks names what each adapter is connected to: network:<name>, bridge:<name> or
// other:<kind>, each once.
func adapterNetworks(x *libvirtxml.Domain) []string {
	out := []string{}
	if x.Devices == nil {
		return out
	}
	for _, ifc := range x.Devices.Interfaces {
		out = appendUnique(out, adapterNetwork(ifc))
	}
	return out
}

func adapterNetwork(ifc libvirtxml.DomainInterface) string {
	switch s := ifc.Source; {
	case s != nil && s.Network != nil:
		return "network:" + s.Network.Network
	case s != nil && s.Bridge != nil && ifc.VirtualPort == nil:
		return "bridge:" + s.Bridge.Bridge
	case s != nil && s.Bridge != nil:
		return "other:SDN"
	case s != nil && s.Direct != nil:
		return "other:macvtap"
	}
	return "other:special"
}

// readNVRAM returns the UEFI variables as a raw image.
func readNVRAM(ctx context.Context, nv *libvirtxml.DomainNVRam) ([]byte, error) {
	if orDefault(nv.Format, "raw") == "qcow2" {
		dir, err := os.MkdirTemp("", "virtomir-nvram-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		dst := filepath.Join(dir, "vars")
		if out, err := exec.CommandContext(ctx, "qemu-img", "convert", "-U", "-f", "qcow2", "-O", "raw", nv.NVRam, dst).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
		}
		return os.ReadFile(dst)
	}
	st, err := os.Stat(nv.NVRam)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 16<<20 {
		return nil, errors.New("not a plain variables file")
	}
	return os.ReadFile(nv.NVRam)
}

var tpmFileRE = regexp.MustCompile(`^(tpm2|tpm1\.2)/tpm2?-00\.(permall|volatilestate|savestate)$`)

// readTPM returns the files swtpm keeps for a machine ("tpm2/tpm2-00.permall"). Encrypted
// ones are left out: their key is a secret of this host.
func readTPM(uuid string, t libvirtxml.DomainTPM) (map[string][]byte, error) {
	out := map[string][]byte{}
	if t.Backend == nil || t.Backend.Emulator == nil || t.Backend.Emulator.Encryption != nil || t.Backend.Emulator.Source != nil {
		return out, errors.New("not a plain emulated TPM")
	}
	files, err := filepath.Glob(filepath.Join(swtpmDir, uuid, "*", "*"))
	if err != nil {
		return out, err
	}
	for _, f := range files {
		rel, _ := filepath.Rel(filepath.Join(swtpmDir, uuid), f)
		st, err := os.Lstat(f)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 || !tpmFileRE.MatchString(rel) || strings.HasSuffix(rel, "volatilestate") {
			continue
		}
		if out[rel], err = os.ReadFile(f); err != nil {
			return out, err
		}
	}
	return out, nil
}

// ArchiveImport says how an archive becomes a machine here.
type ArchiveImport struct {
	Name string `json:"name"` // "" for the name in the archive
	Pool string `json:"pool"` // where the disks go
	// Networks says where each network of the archive's manifest is here: network:<name>,
	// bridge:<name> or none. Those that exist here by the same name need no entry.
	Networks map[string]string `json:"networks"`
	// KeepIdentity keeps the machine's UUID and MAC addresses, for when the original will not
	// run any more. Otherwise it gets new ones, like a clone.
	KeepIdentity bool `json:"keepIdentity"`
	// own: the definition was read from a machine of this cluster, not sent by anybody. Only then
	// it is believed which port of a private network (SDN) is the machine's.
	own bool
}

// ArchiveResult is the machine made from an archive.
type ArchiveResult struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
	// Notes are what did not come along.
	Notes []string `json:"notes"`
}

// ArchiveCheck is what an archive holds and what this host has for it.
type ArchiveCheck struct {
	archive.Manifest
	// NameTaken: another machine here has its name.
	NameTaken bool `json:"nameTaken"`
	// Missing are the networks of the manifest that do not exist here.
	Missing []string `json:"missing"`
}

// CheckArchive reads the start of an archive (its first MiB is plenty).
func (c *Client) CheckArchive(r io.Reader) (ArchiveCheck, error) {
	a, err := archive.NewReader(r)
	if err != nil {
		return ArchiveCheck{}, invalidf("%v", err)
	}
	defer a.Close()
	l, err := c.conn()
	if err != nil {
		return ArchiveCheck{}, err
	}
	out := ArchiveCheck{Manifest: a.Manifest, NameTaken: c.nameTaken(l, a.Manifest.Name), Missing: []string{}}
	for _, n := range a.Manifest.Networks {
		if !networkHere(l, n) {
			out.Missing = append(out.Missing, n)
		}
	}
	return out, nil
}

func networkHere(l *libvirt.Libvirt, n string) bool {
	kind, name, _ := strings.Cut(n, ":")
	switch kind {
	case "network":
		_, err := l.NetworkLookupByName(name)
		return err == nil
	case "bridge":
		return name != "" && hostIfExists(name)
	}
	return false
}

// ImportArchive makes a machine from an archive, reading it once from start to end. The
// machine is not started. A failure leaves nothing behind.
func (c *Client) ImportArchive(ctx context.Context, r io.Reader, o ArchiveImport, report func(string)) (ArchiveResult, error) {
	a, err := archive.NewReader(r)
	if err != nil {
		return ArchiveResult{}, invalidf("%v", err)
	}
	defer a.Close()
	name := orDefault(strings.TrimSpace(o.Name), a.Manifest.Name)
	if err := checkName("Machine", name); err != nil {
		return ArchiveResult{}, err
	}
	l, err := c.conn()
	if err != nil {
		return ArchiveResult{}, err
	}
	release, err := c.leases.take("import", false, nameKey(name))
	if err != nil {
		return ArchiveResult{}, err
	}
	defer release()
	if c.nameTaken(l, name) {
		return ArchiveResult{}, refusedf("A machine named %s already exists. Give this one another name.", name)
	}
	file, data, disk, err := a.Next()
	if err != nil || disk != nil || file != archive.DomainName {
		return ArchiveResult{}, invalidf("The archive has no machine definition where it belongs.")
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(string(data)); err != nil {
		return ArchiveResult{}, invalidf("The machine definition in the archive is not valid: %v", err)
	}
	res := ArchiveResult{Name: name, Notes: slices.Clone(a.Manifest.Notes)}
	notes, err := foreignDomain(&x, a.Manifest, o, func(n string) bool { return networkHere(l, n) })
	if err != nil {
		return ArchiveResult{}, err
	}
	res.Notes = append(res.Notes, notes...)
	if o.KeepIdentity {
		if u, err := parseUUID(a.Manifest.UUID); err != nil {
			return ArchiveResult{}, invalidf("The archive has no usable machine ID; import it as a new machine.")
		} else if other, err := l.DomainLookupByUUID(u); err == nil {
			return ArchiveResult{}, refusedf("The original (%s) is on this host; import it as a new machine.", other.Name)
		}
		x.UUID = a.Manifest.UUID
	}
	x.Name = name
	if x.Title != "" {
		x.Title = name
	}
	if _, hostKiB, hostCPUs, _, _, _, _, _, err := l.NodeGetInfo(); err == nil {
		if memoryFits(a.Manifest.MemoryMiB, hostKiB) != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("It has %s of memory, more than this host (%s): lower it before you start it.", formatMiB(a.Manifest.MemoryMiB), humanBytes(hostKiB<<10)))
		}
		if cpusFit(uint(max(0, a.Manifest.VCPUs)), hostCPUs) != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("It has %d vCPUs, more than this host has CPU threads (%d): lower them before you start it.", a.Manifest.VCPUs, hostCPUs))
		}
	}
	if note := knownMachineType(l, &x); note != "" {
		res.Notes = append(res.Notes, note)
	}
	if n, err := l.ConnectGetCapabilities(); err == nil && x.Type == "kvm" && !strings.Contains(string(n), "<domain type='kvm'") {
		return ArchiveResult{}, refusedf("This host cannot run virtual machines: it has no hardware virtualization (/dev/kvm).")
	}

	sp, err := l.StoragePoolLookupByName(o.Pool)
	if err != nil {
		return ArchiveResult{}, classify(err)
	}
	kind := poolTypeOf(l, sp)
	files := kind == "dir" || kind == "fs" || kind == "netfs"
	if !files && kind != "logical" && kind != "zfs" {
		return ArchiveResult{}, invalidf("Import into a directory, NFS, file system, LVM or ZFS pool (pool %s is %s).", o.Pool, kind)
	}
	_ = l.StoragePoolRefresh(sp, 0)
	var need uint64
	for _, d := range a.Manifest.Disks {
		if files {
			need += uint64(d.DataBytes)
		} else {
			need += uint64(d.SizeBytes)
		}
	}
	if _, _, _, avail, err := l.StoragePoolGetInfo(sp); err == nil && need > avail {
		return ArchiveResult{}, refusedf("Pool %s has %s free; this machine needs about %s. Free some space or pick another pool.", o.Pool, humanBytes(avail), humanBytes(need))
	}

	var volumes []libvirt.StorageVol
	var nvram []byte
	tpm := map[string][]byte{}
	fail := func(err error) (ArchiveResult, error) {
		for _, v := range volumes {
			dropVolume(c.log, l, v)
		}
		_ = l.StoragePoolRefresh(sp, 0)
		if errors.Is(err, archive.ErrFormat) {
			err = invalidf("The archive is damaged or was cut off: %v", err)
		}
		return ArchiveResult{}, err
	}
	written := map[string]bool{}
	var before int64
	for {
		file, data, disk, err := a.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(err)
		}
		switch rel, isTPM := strings.CutPrefix(file, archive.TPMDir); {
		case disk != nil:
			if written[disk.Target] {
				return fail(invalidf("The archive has disk %s twice.", disk.Target))
			}
			written[disk.Target] = true
			volName, format := name+"-"+disk.Target, "raw"
			if files {
				volName, format = volName+".qcow2", "qcow2"
			}
			vol, dst, err := createVolume(l, o.Pool, volName, uint64(disk.SizeBytes), format)
			if err != nil {
				return fail(err)
			}
			volumes = append(volumes, vol)
			done := inFlight.add(dst)
			last := time.Time{}
			err = fillDisk(ctx, dst, format, !files, disk.SizeBytes, a, func(n int64) {
				if time.Since(last) > time.Second && need > 0 {
					last = time.Now()
					report(fmt.Sprintf("Writing disk %s: %d %% of %s", disk.Target, min(100, (before+n)*100/int64(need)), humanBytes(need)))
				}
			})
			done()
			if err != nil {
				return fail(fmt.Errorf("write disk %s: %w", disk.Target, err))
			}
			before += disk.DataBytes
			def := findDisk(&x, disk.Target)
			if def == nil {
				return fail(invalidf("The definition in the archive has no disk %s.", disk.Target))
			}
			def.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: format, Cache: driverCache(def.Driver), Discard: "unmap"}
			if files {
				def.Source = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: dst}}
			} else {
				def.Source = &libvirtxml.DomainDiskSource{Block: &libvirtxml.DomainDiskSourceBlock{Dev: dst}}
			}
		case file == archive.NVRAMName:
			nvram = data
		case isTPM && tpmFileRE.MatchString(rel):
			tpm[rel] = data
		}
	}
	for _, d := range a.Manifest.Disks {
		if !written[d.Target] {
			return fail(invalidf("The archive has no contents for disk %s.", d.Target))
		}
	}
	_ = l.StoragePoolRefresh(sp, 0)

	report("Defining " + name + "…")
	doc, err := x.Marshal()
	if err != nil {
		return fail(err)
	}
	d, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	if err != nil {
		return fail(classify(err))
	}
	res.UUID = formatUUID(d.UUID)
	// Owner, project and GPU pool are things of the other installation.
	if err := c.writeMeta(l, d, vmMeta{}); err != nil {
		c.log.Warn("metadata of an imported machine", "domain", name, "err", err)
	}
	if nvram != nil {
		if err := c.putNVRAM(ctx, l, d, nvram); err != nil {
			c.log.Warn("UEFI variables not taken over", "domain", name, "err", err)
			res.Notes = append(res.Notes, "The UEFI settings (boot entries) do not fit this host's firmware; the machine starts with defaults.")
		}
	}
	if len(tpm) > 0 {
		if err := putTPM(res.UUID, tpm); err != nil {
			c.log.Warn("TPM state not taken over", "domain", name, "err", err)
			res.Notes = append(res.Notes, "The TPM's contents could not be taken over; what is locked with it (BitLocker) asks for its recovery key.")
		}
	}
	c.log.Info("machine imported from an archive", "domain", name, "disks", len(volumes))
	return res, nil
}

// putNVRAM is importVars for variables that are already here.
func (c *Client) putNVRAM(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, data []byte) error {
	tmp, err := os.MkdirTemp("", "virtomir-nvram-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	f := filepath.Join(tmp, "in.fd")
	if err := os.WriteFile(f, data, 0o600); err != nil {
		return err
	}
	return c.importVars(ctx, l, d, ImportDisk{Fetch: func(context.Context, string, func(string)) (ImportSource, error) {
		return ImportSource{Path: f, Format: "raw"}, nil
	}}, tmp)
}

// putTPM stores swtpm's files for a machine that has never started. They belong to the user
// libvirt runs swtpm as, which it only sets for files it made itself.
func putTPM(uuid string, files map[string][]byte) (err error) {
	dir := filepath.Join(swtpmDir, uuid)
	if _, err := os.Lstat(dir); err == nil {
		return errors.New("there is a TPM for this machine already")
	}
	if err := os.MkdirAll(swtpmDir, 0o711); err != nil {
		return err
	}
	conf, _ := os.ReadFile("/etc/libvirt/qemu.conf")
	uid, gid := swtpmOwner(string(conf), func(name string) (int, int, bool) {
		u, err := user.Lookup(name)
		if err != nil {
			return 0, 0, false
		}
		id, e1 := strconv.Atoi(u.Uid)
		group, e2 := strconv.Atoi(u.Gid)
		return id, group, e1 == nil && e2 == nil
	})
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir) // half a TPM is worse than an empty one
		}
	}()
	for name, b := range files {
		if !tpmFileRE.MatchString(name) {
			return fmt.Errorf("%q is no file of a TPM", name)
		}
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o711); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
		if err := errors.Join(os.Chown(p, uid, gid), os.Chown(filepath.Dir(p), uid, gid), os.Chmod(filepath.Dir(p), 0o700)); err != nil {
			return err
		}
	}
	return nil
}

var swtpmUserRE = regexp.MustCompile(`(?m)^\s*(#?)\s*swtpm_user\s*=\s*"([^"]+)"`)

// swtpmOwner is the user libvirt runs swtpm as: what qemu.conf sets, else the default it
// mentions in a comment, else the usual names.
func swtpmOwner(conf string, lookup func(string) (uid, gid int, ok bool)) (uid, gid int) {
	var set, mentioned []string
	for _, m := range swtpmUserRE.FindAllStringSubmatch(conf, -1) {
		if m[1] == "" {
			set = append(set, m[2])
		} else {
			mentioned = append(mentioned, m[2])
		}
	}
	for _, name := range append(append(set, mentioned...), "tss", "swtpm") {
		if uid, gid, ok := lookup(name); ok {
			return uid, gid
		}
	}
	return 0, 0
}

// fillDisk writes size bytes from r into a new image. fresh volumes of a file pool read as
// zeros; a logical volume may hold old data, so its empty parts are zeroed.
func fillDisk(ctx context.Context, dst, format string, zero bool, size int64, r io.Reader, progress func(int64)) error {
	sock, stop, err := nbd.Serve(ctx, dst, format, true)
	if err != nil {
		return err
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = stop()
		}
	}()
	conn, err := nbd.Dial(ctx, sock, "disk")
	if err != nil {
		return err
	}
	defer conn.Close()
	if conn.Size() < size {
		return fmt.Errorf("the new volume is smaller than the disk (%d < %d bytes)", conn.Size(), size)
	}
	const block = 64 << 10
	buf := make([]byte, 4<<20)
	empty := make([]byte, block)
	var at, data, hole int64 // hole: zeros before at that were not written yet
	flushHole := func() error {
		n := hole
		hole = 0
		if n == 0 || !zero {
			return nil
		}
		return conn.Zero(at-n, n)
	}
	for at < size {
		b := buf[:min(int64(len(buf)), size-at)]
		if _, err := io.ReadFull(r, b); err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) || err == io.EOF {
				err = fmt.Errorf("%w: a disk ends too early", archive.ErrFormat)
			}
			return err
		}
		for len(b) > 0 {
			n := 0 // a run of blocks that are all empty or all not
			isEmpty := bytes.Equal(b[:min(block, len(b))], empty[:min(block, len(b))])
			for n < len(b) {
				part := b[n:min(len(b), n+block)]
				if bytes.Equal(part, empty[:len(part)]) != isEmpty {
					break
				}
				n += len(part)
			}
			if isEmpty {
				hole += int64(n)
				at += int64(n)
			} else {
				if err := flushHole(); err != nil {
					return err
				}
				if _, err := conn.WriteAt(b[:n], at); err != nil {
					return err
				}
				at += int64(n)
				data += int64(n)
			}
			b = b[n:]
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		progress(data)
	}
	if err := flushHole(); err != nil {
		return err
	}
	if err := conn.Flush(); err != nil {
		return err
	}
	_ = conn.Close()
	stopped = true
	return stop()
}

// knownMachineType moves a machine to the newest type of its family when this QEMU does not
// know the exact version it had.
func knownMachineType(l *libvirt.Libvirt, x *libvirtxml.Domain) string {
	if x.OS == nil || x.OS.Type == nil || x.OS.Type.Machine == "" {
		return ""
	}
	t := x.OS.Type
	ask := func(m string) bool {
		_, err := l.ConnectGetDomainCapabilities(libvirt.OptString{}, libvirt.OptString{t.Arch}, libvirt.OptString{m}, libvirt.OptString{x.Type}, 0)
		return err == nil
	}
	if ask(t.Machine) {
		return ""
	}
	family := "pc"
	switch {
	case strings.Contains(t.Machine, "q35"):
		family = "q35"
	case strings.HasPrefix(t.Machine, "virt"):
		family = "virt"
	}
	if !ask(family) {
		return "" // libvirt's own message is the best one
	}
	was := t.Machine
	t.Machine = family
	return fmt.Sprintf("The virtual hardware is this host's newest %s instead of %s, which its QEMU does not have.", family, was)
}

// ownPort is the adapter of a machine of this cluster on a private network: its port there belongs
// to its UUID and MAC address, so it goes on where the machine keeps both and this host is part of
// the network. Otherwise nil.
func ownPort(ifc libvirtxml.DomainInterface, sameMachine bool) (*libvirtxml.DomainInterface, error) {
	v := ifc.VirtualPort
	if !sameMachine || ifc.MAC == nil || v.Params == nil || v.Params.OpenVSwitch == nil || !bridgeHere(ifc.Source.Bridge.Bridge) {
		return nil, nil
	}
	spec := NICSpec{Model: "virtio", MAC: ifc.MAC.Address, Bridge: ifc.Source.Bridge.Bridge, IfaceID: v.Params.OpenVSwitch.InterfaceID}
	if ifc.Model != nil && ifc.Model.Type != "" {
		spec.Model = ifc.Model.Type
	}
	nic, err := buildNIC(spec)
	if err != nil {
		return nil, err
	}
	nic.Boot, nic.Link, nic.Address = ifc.Boot, ifc.Link, ifc.Address
	return &nic, nil
}

var bridgeHere = func(name string) bool { // tests replace it
	_, err := os.Stat(filepath.Join("/sys/class/net", filepath.Base(name)))
	return err == nil
}

// foreignDomain makes a definition from another host fit for this one. The archive may come
// from anywhere, so what could reach this host's files, devices or programs is dropped, not
// trusted: only plain virtual hardware stays.
func foreignDomain(x *libvirtxml.Domain, m archive.Manifest, o ArchiveImport, here func(string) bool) ([]string, error) {
	var notes []string
	note := func(cond bool, s string) {
		if cond {
			notes = append(notes, s)
		}
	}
	if x.Type != "kvm" && x.Type != "qemu" {
		return nil, invalidf("The archive holds a machine of type %q; only KVM and QEMU machines can be imported.", x.Type)
	}
	if x.Devices == nil || x.OS == nil || x.OS.Type == nil {
		return nil, invalidf("The machine definition in the archive is incomplete.")
	}
	x.ID, x.UUID, x.HWUUID = nil, "", ""
	if !o.KeepIdentity {
		x.GenID = nil
	}
	x.Metadata, x.SecLabel, x.Resource, x.IDMap, x.IOMMUFD = nil, nil, nil, nil, nil
	x.Bootloader, x.BootloaderArgs = "", ""
	note(x.QEMUCommandline != nil || x.QEMUOverride != nil, "Its own QEMU arguments were left out.")
	x.QEMUCommandline, x.QEMUOverride, x.QEMUCapabilities, x.QEMUDeprecation = nil, nil, nil, nil
	x.LXCNamespace, x.BHyveCommandline, x.VMWareDataCenterPath, x.XenCommandline = nil, nil, nil, nil
	note(x.CPUTune != nil && len(x.CPUTune.VCPUPin) > 0 || x.NUMATune != nil, "CPU and NUMA pinning were left out: they belong to the other host's processor.")
	x.CPUTune, x.NUMATune = nil, nil
	if x.VCPU != nil {
		x.VCPU.CPUSet, x.VCPU.Placement = "", ""
	}
	note(x.MemoryBacking != nil && x.MemoryBacking.MemoryHugePages != nil, "Huge pages were left out: they have to be reserved on this host first.")
	x.MemoryBacking = nil
	note(x.LaunchSecurity != nil, "Memory encryption (confidential computing) was left out.")
	x.LaunchSecurity, x.KeyWrap = nil, nil

	x.SysInfo = slices.DeleteFunc(x.SysInfo, func(s libvirtxml.DomainSysInfo) bool { return s.SMBIOS == nil }) // fw_cfg entries read host files

	os := x.OS
	note(os.Kernel != "", "It started a kernel of the other host directly; it now starts from its disk.")
	os.Kernel, os.Initrd, os.Cmdline, os.Shim, os.DTB, os.ACPI, os.VarStore = "", "", "", "", "", nil, nil
	os.Init, os.InitArgs, os.InitEnv, os.InitDir, os.InitUser, os.InitGroup = "", nil, nil, "", "", ""
	if os.Firmware == "efi" || os.Loader != nil && os.Loader.Type == "pflash" {
		// libvirt picks this host's firmware by what the machine needs.
		secure := os.Loader != nil && os.Loader.Secure == "yes"
		if os.FirmwareInfo != nil {
			for _, f := range os.FirmwareInfo.Features {
				secure = secure || f.Name == "secure-boot" && f.Enabled == "yes"
			}
		}
		os.Firmware = "efi"
		os.FirmwareInfo = &libvirtxml.DomainOSFirmwareInfo{Features: []libvirtxml.DomainOSFirmwareFeature{{Name: "secure-boot", Enabled: "no"}}}
		if secure {
			os.FirmwareInfo.Features = []libvirtxml.DomainOSFirmwareFeature{{Name: "secure-boot", Enabled: "yes"}, {Name: "enrolled-keys", Enabled: "yes"}}
		}
	} else {
		os.Firmware, os.FirmwareInfo = "", nil
	}
	os.Loader, os.NVRam = nil, nil

	dev := x.Devices
	dev.Emulator = ""
	var disks []libvirtxml.DomainDisk
	for _, d := range dev.Disks {
		if d.Target == nil {
			continue
		}
		keep := libvirtxml.DomainDisk{Device: d.Device, Target: d.Target, Boot: d.Boot, Serial: d.Serial, WWN: d.WWN, Vendor: d.Vendor, Product: d.Product,
			ReadOnly: d.ReadOnly, Address: d.Address, IOTune: d.IOTune, BlockIO: d.BlockIO, Model: d.Model}
		switch {
		case slices.ContainsFunc(m.Disks, func(a archive.Disk) bool { return a.Target == d.Target.Dev }):
			if d.Driver != nil && slices.Contains([]string{"none", "writeback", "writethrough", "directsync"}, d.Driver.Cache) {
				keep.Driver = &libvirtxml.DomainDiskDriver{Cache: d.Driver.Cache}
			}
		case d.Device == "cdrom" || d.Device == "floppy":
			src, _ := diskSource(d.Source)
			note(src != "", "Ejected "+path.Base(src)+" (it stays on the other host).")
			keep.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"}
		default:
			note(true, "Disk "+d.Target.Dev+" is not in the archive (shared or read only) and was left out.")
			continue
		}
		disks = append(disks, keep)
	}
	dev.Disks = disks
	for _, d := range m.Disks {
		if findDisk(x, d.Target) == nil {
			return nil, invalidf("The definition in the archive has no disk %s.", d.Target)
		}
	}

	var missing []string
	var nics []libvirtxml.DomainInterface
	for _, ifc := range dev.Interfaces {
		from := adapterNetwork(ifc)
		to, chosen := o.Networks[from]
		if !chosen {
			to = from
		}
		if to == "none" {
			note(true, "The adapter on "+strings.TrimPrefix(strings.TrimPrefix(from, "network:"), "bridge:")+" was left out.")
			continue
		}
		if from == "other:SDN" && !chosen && o.own {
			nic, err := ownPort(ifc, o.KeepIdentity)
			if err != nil {
				return nil, err
			}
			if nic == nil {
				note(true, "The adapter on a private network (SDN) was left out; connect the machine again on its page.")
				continue
			}
			nics = append(nics, *nic)
			continue
		}
		if !here(to) {
			missing = appendUnique(missing, to)
			continue
		}
		spec := NICSpec{Model: "virtio"}
		if ifc.Model != nil && ifc.Model.Type != "" {
			spec.Model = ifc.Model.Type
		}
		if kind, name, _ := strings.Cut(to, ":"); kind == "network" {
			spec.Network = name
		} else {
			spec.Bridge = name
		}
		if o.KeepIdentity && ifc.MAC != nil {
			spec.MAC = ifc.MAC.Address
		}
		nic, err := buildNIC(spec)
		if err != nil {
			return nil, err
		}
		nic.VLan, nic.Boot, nic.Link, nic.Address = ifc.VLan, ifc.Boot, ifc.Link, ifc.Address
		note(ifc.FilterRef != nil, "The adapter's firewall rules stay on the other host; set them up again here.")
		nics = append(nics, nic)
	}
	if len(missing) > 0 {
		return nil, invalidf("This host does not have %s. Say which network or bridge to use instead (or none).", strings.Join(missing, ", "))
	}
	dev.Interfaces = nics

	note(len(dev.Hostdevs) > 0, "Passed-through devices (GPU, USB) were left out: they are in the other host.")
	note(len(dev.Filesystems) > 0, "Shared folders were left out: they are on the other host.")
	note(len(dev.Shmems) > 0 || len(dev.Leases) > 0, "Shared memory devices were left out.")
	dev.Hostdevs, dev.Filesystems, dev.Shmems, dev.Leases, dev.RedirFilters = nil, nil, nil, nil, nil
	dev.Smartcards, dev.Audios, dev.NVRAM, dev.Parallels, dev.Crypto = nil, nil, nil, nil, nil
	dev.Memorydevs = slices.DeleteFunc(dev.Memorydevs, func(d libvirtxml.DomainMemorydev) bool { return d.Model != "dimm" || d.Source != nil })

	pty := func() *libvirtxml.DomainChardevSource {
		return &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}}
	}
	for i := range dev.Serials {
		dev.Serials[i] = libvirtxml.DomainSerial{Source: pty(), Target: dev.Serials[i].Target}
	}
	for i := range dev.Consoles {
		dev.Consoles[i] = libvirtxml.DomainConsole{Source: pty(), Target: dev.Consoles[i].Target}
	}
	spice := slices.ContainsFunc(dev.Graphics, func(g libvirtxml.DomainGraphic) bool { return g.Spice != nil })
	var channels []libvirtxml.DomainChannel
	for _, ch := range dev.Channels {
		if ch.Target == nil || ch.Target.VirtIO == nil {
			continue
		}
		n := libvirtxml.DomainChannel{Target: &libvirtxml.DomainChannelTarget{VirtIO: &libvirtxml.DomainChannelTargetVirtIO{Name: ch.Target.VirtIO.Name}}, Address: ch.Address}
		switch {
		case ch.Source != nil && ch.Source.SpiceVMC != nil && spice:
			n.Source = &libvirtxml.DomainChardevSource{SpiceVMC: &libvirtxml.DomainChardevSourceSpiceVMC{}}
		case ch.Source != nil && ch.Source.QEMUVDAgent != nil && !spice:
			n.Source = &libvirtxml.DomainChardevSource{QEMUVDAgent: ch.Source.QEMUVDAgent}
		case ch.Source != nil && ch.Source.UNIX != nil:
			n.Source = &libvirtxml.DomainChardevSource{UNIX: &libvirtxml.DomainChardevSourceUNIX{Mode: "bind"}}
		default:
			continue
		}
		channels = append(channels, n)
	}
	dev.Channels = channels
	dev.RedirDevs = slices.DeleteFunc(dev.RedirDevs, func(r libvirtxml.DomainRedirDev) bool { return !spice || r.Source == nil || r.Source.SpiceVMC == nil })
	graphics := []libvirtxml.DomainGraphic{}
	local := []libvirtxml.DomainGraphicListener{{Address: &libvirtxml.DomainGraphicListenerAddress{Address: "127.0.0.1"}}}
	for _, g := range dev.Graphics {
		switch {
		case g.VNC != nil:
			graphics = append(graphics, libvirtxml.DomainGraphic{VNC: &libvirtxml.DomainGraphicVNC{Port: -1, AutoPort: "yes", Listen: "127.0.0.1", Listeners: local}})
		case g.Spice != nil:
			graphics = append(graphics, libvirtxml.DomainGraphic{Spice: &libvirtxml.DomainGraphicSpice{Port: -1, AutoPort: "yes", Listen: "127.0.0.1", Listeners: local}})
		}
	}
	dev.Graphics = graphics
	for i := range dev.RNGs {
		dev.RNGs[i].Backend = &libvirtxml.DomainRNGBackend{Random: &libvirtxml.DomainRNGBackendRandom{Device: "/dev/urandom"}}
	}
	for i := range dev.TPMs {
		version := "2.0"
		if b := dev.TPMs[i].Backend; b != nil && b.Emulator != nil {
			version = orDefault(b.Emulator.Version, version)
		}
		dev.TPMs[i].Backend = &libvirtxml.DomainTPMBackend{Emulator: &libvirtxml.DomainTPMBackendEmulator{Version: version}}
	}
	for i := range dev.Videos {
		if a := dev.Videos[i].Model.Accel; a != nil {
			a.RenderNode = ""
		}
		dev.Videos[i].Driver = nil
	}
	if v := dev.VSock; v != nil {
		dev.VSock = &libvirtxml.DomainVSock{Model: v.Model, CID: &libvirtxml.DomainVSockCID{Auto: "yes"}, Address: v.Address}
	}
	return notes, nil
}

// ExportToPool writes the archive as a file into a directory or NFS pool and returns its name.
func (c *Client) ExportToPool(ctx context.Context, uuid, pool string, report func(string)) (string, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return "", err
	}
	sp, err := l.StoragePoolLookupByName(pool)
	if err != nil {
		return "", classify(err)
	}
	dir, err := poolDirectory(l, sp)
	if err != nil {
		return "", invalidf("Export into a directory or NFS pool (pool %s is not one).", pool)
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go guardRoom(ctx, dir, stop)
	name := fmt.Sprintf("%s-%s%s", d.Name, time.Now().Format("20060102-150405"), archive.Ext)
	dst := filepath.Join(dir, name)
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	done := inFlight.add(dst)
	err = c.ExportMachine(ctx, uuid, f, report)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	done()
	if err != nil {
		_ = os.Remove(dst)
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		}
		return "", err
	}
	_ = l.StoragePoolRefresh(sp, 0)
	return name, nil
}

// OpenArchive opens an archive that lies in a storage pool.
func (c *Client) OpenArchive(pool, volume string) (io.ReadCloser, error) {
	l, err := c.conn()
	if err != nil {
		return nil, err
	}
	sp, err := l.StoragePoolLookupByName(pool)
	if err != nil {
		return nil, classify(err)
	}
	vol, err := l.StorageVolLookupByName(sp, volume)
	if err != nil {
		return nil, classify(err)
	}
	p, err := l.StorageVolGetPath(vol)
	if err != nil {
		return nil, classify(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || inFlight.has(p) {
		return nil, refusedf("%s is not a finished file.", volume)
	}
	return os.Open(p)
}

// NetworksOf lists what a machine's adapters are connected to, as an archive names it.
func (c *Client) NetworksOf(uuid string) (string, []string, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return "", nil, err
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return "", nil, err
	}
	return d.Name, adapterNetworks(x), nil
}
