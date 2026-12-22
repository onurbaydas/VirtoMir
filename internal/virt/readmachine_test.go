package virt

import (
	"bytes"
	"io"
	"math/rand"
	"testing"
	"testing/iotest"

	"libvirt.org/go/libvirtxml"
)

type onlyIn struct {
	t    *testing.T
	b    []byte
	runs []Extent
}

func (o onlyIn) ReadAt(p []byte, at int64) (int, error) {
	for _, r := range o.runs {
		if at >= r.Offset && at+int64(len(p)) <= r.Offset+r.Length {
			return copy(p, o.b[at:]), nil
		}
	}
	o.t.Errorf("asks for %d+%d, which is empty or behind the end", at, len(p))
	return 0, io.EOF
}

func TestSparseReader(t *testing.T) {
	runs := []Extent{{0, 10}, {10, 90}, {5000, 1}, {9000, 1000}}
	disk := make([]byte, 10000)
	for _, r := range runs {
		_, _ = rand.New(rand.NewSource(r.Offset)).Read(disk[r.Offset : r.Offset+r.Length]) //nolint:gosec // test data
	}
	for name, wrap := range map[string]func(io.Reader) io.Reader{"at once": func(r io.Reader) io.Reader { return r }, "byte by byte": iotest.OneByteReader, "in halves": iotest.HalfReader} {
		got, err := io.ReadAll(wrap(&sparseReader{d: DiskContents{Size: 10000, Data: runs, R: onlyIn{t, disk, runs}}}))
		if err != nil || !bytes.Equal(got, disk) {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
	}
	empty, err := io.ReadAll(&sparseReader{d: DiskContents{Size: 3000}})
	if err != nil || !bytes.Equal(empty, make([]byte, 3000)) {
		t.Errorf("an empty disk: %d %v", len(empty), err)
	}
}

func TestBootFirst(t *testing.T) {
	disk := func(dev string, order uint) libvirtxml.DomainDisk {
		d := libvirtxml.DomainDisk{Target: &libvirtxml.DomainDiskTarget{Dev: dev}}
		if order > 0 {
			d.Boot = &libvirtxml.DomainDeviceBoot{Order: order}
		}
		return d
	}
	for want, disks := range map[string][]libvirtxml.DomainDisk{
		"vda vdb ":     {disk("vda", 0), disk("vdb", 0)},
		"vdb vda vdc ": {disk("vda", 2), disk("vdb", 1), disk("vdc", 0)},
		"vdc vda vdb ": {disk("vda", 0), disk("vdb", 0), disk("vdc", 3)},
	} {
		got := ""
		for _, d := range bootFirst(nil, disks) {
			got += d.Target.Dev + " "
		}
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestBlockPoolPaths(t *testing.T) {
	Block = fakeBlock{}
	defer func() { Block = nil }()
	for path, want := range map[string]string{"/dev/virtomir/fast/web": "fast", "/dev/virtomir/other/web": "", "/dev/virtomir/fast": "", "/var/lib/x": "", "/dev/virtomirfast/web": ""} {
		if got := blockPoolOf(path); got != want {
			t.Errorf("%s: %q", path, got)
		}
	}
	if s := volumeSource("fast", "web"); s.Block == nil || s.Block.Dev != "/dev/virtomir/fast/web" {
		t.Errorf("%+v", s)
	}
	if s := volumeSource("lvm", "web"); s.Volume == nil || s.Volume.Pool != "lvm" {
		t.Errorf("%+v", s)
	}
	p := Pool{Name: "fast", Type: "dir"}
	addBlockPool(&p)
	if p.Type != "linstor" || p.CapacityBytes != 100 || p.AllocationBytes != 70 {
		t.Errorf("%+v", p)
	}
}

type fakeBlock struct{ BlockBackend }

func (fakeBlock) Has(p string) bool                    { return p == "fast" }
func (fakeBlock) Kind(string) (string, string)         { return "linstor", "rg" }
func (fakeBlock) Space(string) (uint64, uint64, error) { return 100, 30, nil }
