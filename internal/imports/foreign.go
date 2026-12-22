package imports

import (
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// Kinds whose source is one of this host's other hypervisors (internal/hypervisors).
const (
	Incus    = "incus"
	KubeVirt = "kubevirt"
)

// Foreign is a hypervisor VirtoMir manages itself and can read machines from.
type Foreign interface {
	// CopyList gives its machines; disks are made with NewDisk.
	CopyList(ctx context.Context) ([]Machine, error)
	// CopyDisk makes the disk ref names readable, in a file of dir if it has to.
	CopyDisk(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error)
}

type foreign struct{ Foreign }

func (f foreign) list(ctx context.Context) ([]Machine, error) { return f.CopyList(ctx) }
func (f foreign) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	return f.CopyDisk(ctx, ref, dir, report)
}
func (foreign) close() {}

// NewDisk is a disk on the bus (virtio, scsi, sata) the guest has a driver for.
func NewDisk(name string, size uint64, ref, bus string) Disk {
	return Disk{Name: name, CapacityBytes: size, ref: ref, bus: bus}
}

// NewNIC is an adapter; virtio says that the guest has its driver.
func NewNIC(network, mac string, virtio bool) NIC {
	return NIC{Network: network, MAC: macFrom(mac), virtio: virtio}
}

// WrongArch says why a machine for arch cannot run on this host, "" when it can.
func WrongArch(arch string) string { return wrongArch(arch) }

// SaveRaw writes a raw disk to a file of dir; size 0 means that r says when it ends. zipped is
// for gzip.
func SaveRaw(ctx context.Context, dir string, r io.Reader, size int64, zipped bool, report func(string)) (virt.ImportSource, error) {
	return rawPlan(0, func(_ context.Context, f *os.File, report func(string)) error {
		if zipped {
			z, err := gzip.NewReader(r)
			if err != nil {
				return sourcef("The disk arrives damaged: %v", err)
			}
			r = z
		}
		if size > 0 {
			return writeSparse(f, r, uint64(size), report)
		}
		return copySparse(f, r, report)
	}, keepSize)(ctx, dir, report)
}

// copySparse writes until r ends and leaves holes where it is zero.
func copySparse(f *os.File, r io.Reader, report func(string)) error {
	buf := make([]byte, 1<<20)
	say := progress("", 0, report)
	for at := int64(0); ; {
		n := 0
		var err error
		for n < len(buf) && err == nil {
			var k int
			k, err = r.Read(buf[n:])
			n += k
		}
		if n > 0 && !allZero(buf[:n]) {
			if _, werr := f.WriteAt(buf[:n], at); werr != nil {
				return werr
			}
		}
		at += int64(n)
		if err == io.EOF {
			if at == 0 {
				return sourcef("The disk came without its contents.")
			}
			return f.Truncate(at)
		}
		if err != nil {
			return sourcef("The copy ended early, after %d bytes: %v", at, err)
		}
		say(at)
	}
}

func rel(root, p string) string {
	r, _ := filepath.Rel(root, p)
	return r
}

// Reader reads the disk from start to end.
func (d OutgoingDisk) Reader() io.Reader { return d.reader(d.Size) }
