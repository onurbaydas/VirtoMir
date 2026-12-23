package virt

// ImportMachine makes a machine from one of another hypervisor (ADR-0085): its description and,
// one after the other, its disks, which internal/imports hands over as files or as an NBD
// export on a UNIX socket. The source is only ever read.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// ImportSpec is the machine to make.
type ImportSpec struct {
	Name, Pool string
	OS         string // linux, windows, other
	VCPUs      int
	MemoryMiB  uint64
	UEFI       bool
	SecureBoot bool
	TPM        bool
	Disks      []ImportDisk // the first one boots
	NICs       []NICSpec
	// Vars fetches the UEFI variables (boot entries, Secure Boot keys), when the source has them
	// in the layout of this host's firmware.
	Vars *ImportDisk
}

// ImportDisk is one disk. Fetch makes it readable, with dir for what it has to download, and
// done ends that.
type ImportDisk struct {
	Bus   string // virtio, scsi (virtio-scsi) or sata
	Fetch func(ctx context.Context, dir string, report func(string)) (ImportSource, error)
}

// ImportSource is where qemu-img reads a disk.
type ImportSource struct {
	Path string // a file, or nbd+unix:///?socket=…
	// Format of the file; empty: by its magic bytes.
	Format string
	// Chained: the file may have parents and extents next to it, which the caller has checked.
	Chained bool
	Done    func()
}

var importBus = map[string]bool{"virtio": true, "scsi": true, "sata": true}

// ImportMachine copies the disks into a directory pool as qcow2 and defines the machine, not
// started. A failure leaves nothing behind.
func (c *Client) ImportMachine(ctx context.Context, s ImportSpec, report func(string)) (CreateResult, error) {
	spec := CreateSpec{Name: s.Name, OS: s.OS, VCPUs: s.VCPUs, MemoryMiB: s.MemoryMiB, Firmware: "bios", SecureBoot: s.UEFI && s.SecureBoot, TPM: s.TPM, DiskPath: "-"}
	if s.UEFI {
		spec.Firmware = "uefi"
	}
	if err := spec.normalize(); err != nil {
		return CreateResult{}, err
	}
	if len(s.Disks) == 0 {
		return CreateResult{}, invalidf("The machine has no disks to copy.")
	}
	l, err := c.conn()
	if err != nil {
		return CreateResult{}, err
	}
	if c.nameTaken(l, s.Name) {
		return CreateResult{}, refusedf("A machine named %s already exists.", s.Name)
	}
	var nics []libvirtxml.DomainInterface
	for _, n := range s.NICs { // now, not after an hour of copying
		nic, err := buildNIC(n)
		if err != nil {
			return CreateResult{}, err
		}
		if n.Bridge != "" && !hostIfExists(n.Bridge) {
			return CreateResult{}, invalidf("This host has no bridge %s. Pick one of its bridges or networks.", n.Bridge)
		}
		if n.Network != "" {
			if _, err := l.NetworkLookupByName(n.Network); err != nil {
				return CreateResult{}, invalidf("This host has no virtual network %s. Pick one of its networks.", n.Network)
			}
		}
		nics = append(nics, nic)
	}
	sp, err := l.StoragePoolLookupByName(s.Pool)
	if err != nil {
		return CreateResult{}, classify(err)
	}
	dir, err := poolDirectory(l, sp)
	if err != nil {
		return CreateResult{}, err
	}
	tmp, err := os.MkdirTemp(dir, ".virtomir-import-")
	if err != nil {
		return CreateResult{}, err
	}
	defer os.RemoveAll(tmp)

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go guardRoom(ctx, dir, stop)

	var made []string
	fail := func(err error) (CreateResult, error) {
		for _, p := range made {
			_ = os.Remove(p)
		}
		_ = l.StoragePoolRefresh(sp, 0)
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		}
		return CreateResult{}, err
	}
	for i, d := range s.Disks {
		if !importBus[d.Bus] {
			return fail(invalidf("Unsupported bus %q.", d.Bus))
		}
		label := fmt.Sprintf("disk %d of %d", i+1, len(s.Disks))
		file := fmt.Sprintf("%s-disk%d.qcow2", s.Name, i)
		if !filepath.IsLocal(file) || filepath.Base(file) != file {
			return fail(invalidf("%q cannot be the name of a disk.", file))
		}
		dst := filepath.Join(dir, file)
		if _, err := os.Lstat(dst); err == nil {
			return fail(refusedf("%s already exists in pool %s.", filepath.Base(dst), s.Pool))
		}
		report("Copying " + label + "…")
		src, err := d.Fetch(ctx, tmp, func(p string) { report("Copying " + label + ": " + p) })
		if err != nil {
			return fail(fmt.Errorf("copy %s: %w", label, err))
		}
		made = append(made, dst)
		err = importConvert(ctx, src, dst, "qcow2", func(pct int) { report(fmt.Sprintf("Writing %s: %d %%", label, pct)) })
		if src.Done != nil {
			src.Done()
		}
		if err != nil {
			return fail(fmt.Errorf("copy %s: %w", label, err))
		}
	}
	_ = l.StoragePoolRefresh(sp, 0)

	report("Creating " + s.Name + "…")
	x := buildDomain(spec, made[0], "qcow2", "")
	importDevices(x, s, made, nics)
	doc, err := x.Marshal()
	if err != nil {
		return fail(err)
	}
	d, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	if err != nil {
		return fail(classify(err))
	}
	res := CreateResult{UUID: formatUUID(d.UUID)}
	if s.UEFI && s.Vars != nil {
		if err := c.importVars(ctx, l, d, *s.Vars, tmp); err != nil {
			// The machine is whole; its firmware looks for the default boot loader instead.
			c.log.Warn("UEFI variables not taken over", "domain", s.Name, "err", err)
		}
	}
	c.log.Info("machine imported", "domain", s.Name, "disks", len(made))
	return res, nil
}

// importDevices puts every disk on its bus and adds the adapters.
func importDevices(x *libvirtxml.Domain, s ImportSpec, paths []string, nics []libvirtxml.DomainInterface) {
	dev := x.Devices
	model := dev.Disks[0]
	dev.Disks = dev.Disks[1:]
	scsi := false
	var disks []libvirtxml.DomainDisk
	for i, p := range paths {
		d := model
		driver := *model.Driver
		bus := s.Disks[i].Bus
		d.Driver = &driver
		d.Source = imageSource(p)
		d.Boot = nil
		if i == 0 {
			d.Boot = &libvirtxml.DomainDeviceBoot{Order: 1}
		}
		scsi = scsi || bus == "scsi"
		d.Target = &libvirtxml.DomainDiskTarget{Dev: nextTarget(x, busPrefix[bus]), Bus: bus}
		disks = append(disks, d)
		dev.Disks = append(dev.Disks, d) // nextTarget has to see it
	}
	dev.Disks = append(disks, dev.Disks[:len(dev.Disks)-len(disks)]...)
	if scsi {
		dev.Controllers = append(dev.Controllers, libvirtxml.DomainController{Type: "scsi", Model: "virtio-scsi"})
	}
	dev.Interfaces = append(dev.Interfaces, nics...)
}

// guardRoom ends the copy before it takes the space running machines need.
func guardRoom(ctx context.Context, dir string, stop context.CancelCauseFunc) {
	for {
		if err := importRoom(dir, 0, "copying the disks"); err != nil {
			stop(err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// poolDirectory is the folder of a directory or NFS pool.
func poolDirectory(l *libvirt.Libvirt, sp libvirt.StoragePool) (string, error) {
	raw, err := l.StoragePoolGetXMLDesc(sp, 0)
	if err != nil {
		return "", classify(err)
	}
	var px libvirtxml.StoragePool
	if err := px.Unmarshal(raw); err != nil || px.Target == nil || px.Target.Path == "" || isBlockPool(px.Name) || (px.Type != "dir" && px.Type != "netfs") {
		return "", invalidf("Import into a directory or NFS pool (pool %s is not one).", sp.Name)
	}
	return px.Target.Path, nil
}

var qemuProgress = regexp.MustCompile(`\((\d+)(?:\.\d+)?/100%\)`)

// importConvert writes src to dst. A file from elsewhere is opened by its magic bytes, never
// probed by qemu-img, and may not refer to another one unless the caller checked that.
func importConvert(ctx context.Context, src ImportSource, dst, format string, progress func(int)) error {
	from := src.Format
	if !strings.HasPrefix(src.Path, "nbd+unix:") {
		if from == "" {
			var err error
			if from, err = sniffFormat(src.Path); err != nil {
				return err
			}
		}
		if !src.Chained {
			if _, err := checkedImage(ctx, src.Path, from, false); err != nil {
				return err
			}
		}
	}
	cmd := exec.CommandContext(ctx, "qemu-img", "convert", "-p", "-f", orDefault(from, "raw"), "-O", format, src.Path, dst)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	last, buf := -1, make([]byte, 4096)
	for {
		n, err := out.Read(buf)
		if m := qemuProgress.FindAllSubmatch(buf[:n], -1); m != nil {
			if pct, _ := strconv.Atoi(string(m[len(m)-1][1])); pct != last {
				last = pct
				progress(pct)
			}
		}
		if err != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("qemu-img convert: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// importVars gives the new machine the source's UEFI variables. They only fit when the store is
// as large as the one of the firmware libvirt chose; otherwise the firmware starts afresh.
func (c *Client) importVars(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, vars ImportDisk, tmp string) error {
	raw, err := l.DomainGetXMLDesc(d, libvirt.DomainXMLInactive)
	if err != nil {
		return classify(err)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(raw); err != nil {
		return err
	}
	if x.OS == nil || x.OS.NVRam == nil || x.OS.NVRam.NVRam == "" || x.OS.NVRam.Template == "" {
		return errors.New("libvirt did not say where it keeps them")
	}
	nv := x.OS.NVRam
	format, templateFormat := orDefault(nv.Format, "raw"), orDefault(nv.TemplateFormat, "raw")
	if format != "raw" && format != "qcow2" { // Fedora's firmware uses qcow2
		return errors.New("this host's firmware keeps them in another format")
	}
	info, err := checkedImage(ctx, nv.Template, templateFormat, false)
	if err != nil {
		return err
	}
	want := int64(info[0].VirtualSize)
	src, err := vars.Fetch(ctx, tmp, func(string) {})
	if err != nil {
		return err
	}
	if src.Done != nil {
		defer src.Done()
	}
	file := filepath.Join(tmp, "vars.fd")
	if err := importConvert(ctx, src, file, "raw", func(int) {}); err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	// A store on block storage is rounded up; what is behind it is empty.
	if size := int(want); len(data) > size && len(data) <= 8<<20 && len(bytes.Trim(data[size:], "\x00\xff")) == 0 {
		data = data[:size]
	}
	if int64(len(data)) != want || !bytes.Contains(data[:min(64, len(data))], []byte("_FVH")) {
		return fmt.Errorf("they do not fit this host's firmware (%d bytes, it has %d)", len(data), want)
	}
	if format == "qcow2" {
		if _, err := os.Lstat(nv.NVRam); err == nil {
			return errors.New("there are variables for this machine already")
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			return err
		}
		if out, err := exec.CommandContext(ctx, "qemu-img", convertArgs("raw", file, nv.NVRam, false)...).CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
		}
		return os.Chmod(nv.NVRam, 0o600)
	}
	f, err := os.OpenFile(nv.NVRam, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
