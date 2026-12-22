package virt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/nbd"
)

// MachineContents is a machine with its disks open for reading, as ReadMachine hands it out.
type MachineContents struct {
	Name       string
	OS         string // linux, windows, or "" when nobody knows
	UEFI       bool
	SecureBoot bool
	TPM        bool
	Arch       string
	VCPUs      int
	MemoryMiB  uint64
	Live       bool // read at one point in time while it runs
	Disks      []DiskContents
}

// DiskContents is one disk; Data are the parts that are not empty.
type DiskContents struct {
	Target string
	Bus    string
	Size   int64
	Data   []Extent
	R      io.ReaderAt
	// Qcow2 writes it to a temporary file in the roomiest pool.
	Qcow2 func(ctx context.Context, report func(string)) (path string, done func(), err error)
}

// Extent is a part of a disk.
type Extent struct{ Offset, Length int64 }

// ReadMachine opens the machine's disks for f, the one it boots from first. A machine that is
// off stays off meanwhile; one that runs is read as it was at the start.
func (c *Client) ReadMachine(ctx context.Context, uuid string, f func(MachineContents) error) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	release, err := c.leases.take("export", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	ctx, stop := context.WithCancel(ctx)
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
		return refusedf("%s is a system container; only virtual machines can be copied there.", d.Name)
	}
	disks := bootFirst(&x, backupDisks(&x))
	if len(disks) == 0 {
		return refusedf("%s has no disks to copy.", d.Name)
	}
	src, err := c.openDisks(ctx, l, d, disks, "", nil)
	if err != nil {
		return err
	}
	defer src.Close()
	m := MachineContents{Name: d.Name, Live: src.Live, Arch: "x86_64"}
	if o := x.OS; o != nil {
		m.UEFI = o.Firmware == "efi" || o.Loader != nil && o.Loader.Type == "pflash"
		m.SecureBoot = m.UEFI && o.Loader != nil && o.Loader.Secure == "yes"
		if o.Type != nil && o.Type.Arch != "" {
			m.Arch = o.Type.Arch
		}
	}
	if x.VCPU != nil {
		m.VCPUs = int(x.VCPU.Value)
	}
	if x.Memory != nil {
		m.MemoryMiB = memoryKiB(x.Memory.Value, x.Memory.Unit) >> 10
	}
	m.TPM = x.Devices != nil && len(x.Devices.TPMs) > 0
	if x.Features != nil && x.Features.HyperV != nil || x.Metadata != nil && strings.Contains(strings.ToLower(x.Metadata.XML), "microsoft.com/win") {
		m.OS = "windows"
	}
	for _, disk := range disks {
		conn, err := src.open(ctx, disk.Target.Dev, nbd.Allocation)
		if err != nil {
			return fmt.Errorf("open disk %s: %w", disk.Target.Dev, err)
		}
		defer conn.Close()
		runs, err := conn.Extents(nbd.Allocation, 0, conn.Size())
		if err != nil {
			return fmt.Errorf("read disk %s: %w", disk.Target.Dev, err)
		}
		x := DiskContents{Target: disk.Target.Dev, Bus: disk.Target.Bus, Size: conn.Size(), R: conn}
		for _, r := range runs {
			if !r.Zero() {
				x.Data = append(x.Data, Extent{r.Offset, r.Length})
			}
		}
		x.Qcow2 = func(ctx context.Context, report func(string)) (string, func(), error) {
			return c.qcow2Of(ctx, l, x, report)
		}
		m.Disks = append(m.Disks, x)
	}
	if err := f(m); err != nil {
		return err
	}
	if !src.Live {
		if now, serr := summary(l, d); serr == nil && (isOn(now.State) || now.State == StatePaused) {
			return refusedf("%s was started while its disks were copied, so the copy may not be whole. Delete it and try again.", d.Name)
		}
	}
	return nil
}

// bootFirst puts the disk the machine starts from in front.
func bootFirst(x *libvirtxml.Domain, disks []libvirtxml.DomainDisk) []libvirtxml.DomainDisk {
	best, order := -1, uint(0)
	for i, d := range disks {
		if d.Boot != nil && d.Boot.Order > 0 && (best < 0 || d.Boot.Order < order) {
			best, order = i, d.Boot.Order
		}
	}
	if best <= 0 {
		return disks
	}
	out := []libvirtxml.DomainDisk{disks[best]}
	out = append(out, disks[:best]...)
	return append(out, disks[best+1:]...)
}

func (c *Client) qcow2Of(ctx context.Context, l *libvirt.Libvirt, d DiskContents, report func(string)) (string, func(), error) {
	pool := roomiestPool(l)
	if pool == "" {
		return "", nil, refusedf("There is no started directory or NFS pool for the temporary file.")
	}
	dir, err := os.MkdirTemp(pool, ".virtomir-export-")
	if err != nil {
		return "", nil, err
	}
	drop := func() { _ = os.RemoveAll(dir) }
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go guardRoom(ctx, pool, stop)
	file := filepath.Join(dir, "disk.qcow2")
	if err = exec.CommandContext(ctx, "qemu-img", "create", "-q", "-f", "qcow2", file, strconv.FormatInt(d.Size, 10)).Run(); err == nil {
		err = fillDisk(ctx, file, "qcow2", false, d.Size, &sparseReader{d: d}, func(n int64) {
			report(fmt.Sprintf("Writing a qcow2 file: %s", humanBytes(uint64(n))))
		})
	}
	if err != nil {
		drop()
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		}
		return "", nil, err
	}
	return file, drop, nil
}

// sparseReader reads a disk from start to end and does not ask for its empty parts.
type sparseReader struct {
	d   DiskContents
	at  int64
	run int
}

func (r *sparseReader) Read(p []byte) (int, error) {
	if r.at >= r.d.Size {
		return 0, io.EOF
	}
	for r.run < len(r.d.Data) && r.d.Data[r.run].Offset+r.d.Data[r.run].Length <= r.at {
		r.run++
	}
	end, data := r.d.Size, false
	if r.run < len(r.d.Data) {
		x := r.d.Data[r.run]
		if data = r.at >= x.Offset; data {
			end = x.Offset + x.Length
		} else {
			end = x.Offset
		}
	}
	p = p[:min(int64(len(p)), end-r.at)]
	if !data {
		clear(p)
		r.at += int64(len(p))
		return len(p), nil
	}
	n, err := r.d.R.ReadAt(p, r.at)
	r.at += int64(n)
	if n > 0 {
		err = nil
	}
	return n, err
}
