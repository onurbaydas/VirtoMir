package imports

import (
	"archive/tar"
	"bytes"
	"crypto/md5" //nolint:gosec // the format's own checksum
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// sample is a disk that is mostly empty, with an odd end.
func sample(size int) []byte {
	b := make([]byte, size)
	r := rand.New(rand.NewSource(1)) //nolint:gosec // test data
	for _, at := range []int{0, 70 << 10, 1<<20 + 4096, size - 5000} {
		_, _ = r.Read(b[at : at+4096])
	}
	copy(b[size-3:], "end")
	return b
}

// makeVMA writes a backup as vzdump does: a header, then extents of up to 59 clusters.
func makeVMA(conf string, disks map[string][]byte, order ...string) []byte {
	be := binary.BigEndian
	h := make([]byte, 12288)
	copy(h, "VMA\x00")
	be.PutUint32(h[4:], 1)
	copy(h[8:], "0123456789abcdef")
	blob := []byte{0}
	put := func(s string) uint32 {
		at := len(blob)
		blob = append(blob, byte(len(s)), byte(len(s)>>8))
		blob = append(blob, s...)
		return uint32(at)
	}
	be.PutUint32(h[2044:], put("qemu-server.conf\x00"))
	be.PutUint32(h[3068:], put(conf))
	for i, n := range order {
		d := h[4096+32*(i+1):]
		be.PutUint32(d, put("drive-"+n+"\x00"))
		be.PutUint64(d[8:], uint64(len(disks[n])))
	}
	be.PutUint32(h[48:], 12288)
	be.PutUint32(h[52:], uint32(len(blob)))
	h = append(h, blob...)
	h = append(h, make([]byte, (512-len(h)%512)%512)...)
	be.PutUint32(h[56:], uint32(len(h)))
	sum := md5.Sum(h) //nolint:gosec // see above
	copy(h[32:], sum[:])

	type cl struct {
		dev, n int
		data   []byte
	}
	var all []cl
	for i, n := range order {
		for c := 0; c*vmaCluster < len(disks[n]); c++ {
			b := make([]byte, vmaCluster)
			copy(b, disks[n][c*vmaCluster:])
			all = append(all, cl{i + 1, c, b})
		}
	}
	for len(all) > 0 {
		now := all[:min(59, len(all))]
		all = all[len(now):]
		e := make([]byte, 512)
		copy(e, "VMAE")
		copy(e[8:], "0123456789abcdef")
		var data []byte
		for i, c := range now {
			mask := uint64(0)
			for b := range 16 {
				if p := c.data[b*4096 : b*4096+4096]; !allZero(p) {
					mask |= 1 << b
					data = append(data, p...)
				}
			}
			be.PutUint64(e[40+8*i:], mask<<48|uint64(c.dev)<<32|uint64(c.n))
		}
		be.PutUint16(e[6:], uint16(len(data)/4096))
		sum := md5.Sum(e) //nolint:gosec // see above
		copy(e[24:], sum[:])
		h = append(append(h, e...), data...)
	}
	return h
}

// fetched reads the disk back, up to its size.
func fetched(t *testing.T, v *vmxFolder, ref string) []byte {
	t.Helper()
	src, err := v.fetch(t.Context(), ref, t.TempDir(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(src.Path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProxmoxBackupFile(t *testing.T) {
	root, disk, second := t.TempDir(), sample(3<<20), sample(1<<20+8192)
	conf := "name: web\nostype: l26\ncores: 2\nmemory: 2048\nbios: ovmf\nboot: order=scsi0\nefidisk0: local:vm-7-disk-9,efitype=4m,size=4M\nscsi0: local:vm-7-disk-0,size=3M\nvirtio1: local:vm-7-disk-1,size=1M\nscsi2: local:vm-7-disk-2,size=1G,backup=0\nnet0: virtio=BC:24:11:AA:BB:CC,bridge=vmbr0\n"
	raw := makeVMA(conf, map[string][]byte{"efidisk0": make([]byte, 600<<10), "scsi0": disk, "virtio1": second}, "efidisk0", "scsi0", "virtio1")
	z, _ := zstd.NewWriter(nil)
	file := filepath.Join(root, "vzdump-qemu-107-2026_01_31-02_00_00.vma.zst")
	write(t, file, string(z.EncodeAll(raw, nil)))
	v := &vmxFolder{root: root}
	ms, err := v.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	m := ms[0]
	if m.Name != "web" || !m.UEFI || m.Blocked != "" || len(m.Disks) != 2 || m.vars == "" || len(m.NICs) != 1 || !strings.Contains(strings.Join(m.Notes, " "), "scsi2") {
		t.Fatalf("%+v", m)
	}
	for i, want := range [][]byte{disk, second} {
		if !bytes.Equal(fetched(t, v, m.Disks[i].ref), want) {
			t.Errorf("disk %d differs", i)
		}
	}

	bad := filepath.Join(root, "bad")
	for name, change := range map[string]func(b []byte) []byte{
		"header":  func(b []byte) []byte { b[12289] ^= 1; return b },
		"cut off": func(b []byte) []byte { return b[:len(b)-100] },
		"extent":  func(b []byte) []byte { b[bytes.Index(b, []byte("VMAE"))+41] ^= 1; return b },
	} {
		write(t, bad, string(change(bytes.Clone(raw))))
		if _, err := vmaPlan(bad, 2)(t.Context(), t.TempDir(), func(string) {}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestXenExportFile(t *testing.T) {
	root, disk := t.TempDir(), sample(3<<20+512)
	obj := func(class, id string, fields ...string) string {
		s := ""
		for i := 0; i < len(fields); i += 2 {
			s += "<member><name>" + fields[i] + "</name><value>" + fields[i+1] + "</value></member>"
		}
		return "<value><struct><member><name>class</name><value>" + class + "</value></member><member><name>id</name><value>" + id +
			"</value></member><member><name>snapshot</name><value><struct>" + s + "</struct></value></member></struct></value>"
	}
	str := func(s ...string) string {
		return "<array><data><value>" + strings.Join(s, "</value><value>") + "</value></data></array>"
	}
	ova := `<?xml version="1.0"?><value><struct><member><name>version</name><value><struct/></value></member><member><name>objects</name><value><array><data>` +
		obj("VM", "Ref:1", "name_label", "mail", "uuid", "u-1", "is_a_template", "<boolean>0</boolean>", "power_state", "Running", "VCPUs_max", "2", "memory_static_max", "2147483648", "VBDs", str("Ref:3"), "VIFs", str("Ref:5"),
			"HVM_boot_policy", "BIOS order", "HVM_boot_params", "<struct><member><name>firmware</name><value>uefi</value></member></struct>") +
		obj("VBD", "Ref:3", "VM", "Ref:1", "VDI", "Ref:4", "type", "Disk", "userdevice", "0", "bootable", "<boolean>1</boolean>", "empty", "<boolean>0</boolean>") +
		obj("VDI", "Ref:4", "name_label", "root", "virtual_size", fmt.Sprint(len(disk))) +
		obj("VIF", "Ref:5", "VM", "Ref:1", "device", "0", "MAC", "aa:bb:cc:00:11:22", "network", "Ref:6") +
		obj("network", "Ref:6", "name_label", "LAN") + `</data></array></value></member></struct></value>`
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	add := func(name string, data []byte) {
		_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))})
		_, _ = w.Write(data)
	}
	add("ova.xml", []byte(ova))
	for i := 0; i<<20 < len(disk); i++ {
		if c := disk[i<<20 : min(len(disk), (i+1)<<20)]; !allZero(c) {
			add(fmt.Sprintf("Ref:4/%08d", i), c)
			add(fmt.Sprintf("Ref:4/%08d.xxhash", i), []byte("0011223344556677"))
		}
	}
	_ = w.Close()
	write(t, filepath.Join(root, "mail.xva"), b.String())
	v := &vmxFolder{root: root}
	ms, err := v.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	m := ms[0]
	if m.Name != "mail" || m.State != "off" || m.Blocked != "" || !m.UEFI || m.VCPUs != 2 || m.MemoryMiB != 2048 || len(m.Disks) != 1 || m.NICs[0].Network != "LAN" {
		t.Fatalf("%+v", m)
	}
	if !bytes.Equal(fetched(t, v, m.Disks[0].ref), disk) {
		t.Error("the disk differs")
	}
}

func TestHyperVExport(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "files 01")
	for _, d := range []string{"Virtual Machines", "Virtual Hard Disks"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(dir, "Virtual Machines", "A1.vmcx"), "binary")
	disk := make([]byte, 2<<20)
	copy(disk[512:], "EFI PART")
	raw := filepath.Join(root, "raw")
	write(t, raw, string(disk))
	qemuImg(t, "convert", "-f", "raw", "-O", "vhdx", raw, filepath.Join(dir, "Virtual Hard Disks", "c.vhdx"))
	v := &vmxFolder{root: root}
	ms, err := v.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	if m := ms[0]; m.Name != "files 01" || !m.UEFI || m.Blocked != "" || len(m.Disks) != 1 || m.Disks[0].CapacityBytes != 2<<20 {
		t.Fatalf("%+v", m)
	}
	write(t, filepath.Join(dir, "Virtual Hard Disks", "c_1.avhdx"), "x")
	if ms, _ = v.list(t.Context()); !strings.Contains(ms[0].Blocked, "checkpoints") {
		t.Errorf("checkpoints: %+v", ms[0])
	}
}

func TestVirtualBoxFolder(t *testing.T) {
	root, disk := t.TempDir(), sample(3<<20)
	dir := filepath.Join(root, "box")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(root, "raw")
	write(t, raw, string(disk))
	vdi := filepath.Join(dir, "box.vdi")
	qemuImg(t, "convert", "-f", "raw", "-O", "vdi", raw, vdi)
	b, err := os.ReadFile(vdi)
	if err != nil {
		t.Fatal(err)
	}
	parent := vdiUUID(b[0x188:])

	// A snapshot on top: a differencing file that has the second block only.
	d := bytes.Clone(b[:binary.LittleEndian.Uint32(b[0x158:])])
	binary.LittleEndian.PutUint32(d[0x4c:], 4)
	copy(d[0x1b8:], b[0x188:0x198])
	copy(d[0x188:], "abcdefghijklmnop")
	at := binary.LittleEndian.Uint32(d[0x154:])
	for i, n := range []uint32{0xffffffff, 0, 0xffffffff} {
		binary.LittleEndian.PutUint32(d[int(at)+4*i:], n)
	}
	block := bytes.Repeat([]byte("new "), 1<<18)
	if err := os.Mkdir(filepath.Join(dir, "Snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "Snapshots", "{s}.vdi"), string(append(bytes.Clone(d), block...)))
	want := bytes.Clone(disk)
	copy(want[1<<20:], block)

	child := vdiUUID(d[0x188:])
	doc := func(parent string) string {
		return `<VirtualBox xmlns="http://www.virtualbox.org/"><Machine name="Box" OSType="Debian_64"><MediaRegistry><HardDisks><HardDisk uuid="{` + parent + `}" location="box.vdi" format="VDI">
<HardDisk uuid="{` + child + `}" location="Snapshots/{s}.vdi" format="VDI"/></HardDisk></HardDisks></MediaRegistry><Hardware><CPU count="2"/><Memory RAMSize="2048"/><Firmware type="EFI"/>
<Network><Adapter slot="0" enabled="true" MACAddress="080027AABBCC" type="82540EM"><NAT/></Adapter><Adapter slot="1" enabled="false"/></Network>
<StorageControllers><StorageController type="AHCI"><AttachedDevice type="HardDisk" port="0" device="0"><Image uuid="{` + child + `}"/></AttachedDevice><AttachedDevice type="DVD" port="1" device="0"/></StorageController></StorageControllers></Hardware></Machine></VirtualBox>`
	}
	write(t, filepath.Join(dir, "Box.vbox"), doc(parent))
	v := &vmxFolder{root: root}
	ms, err := v.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	m := ms[0]
	if m.Name != "Box" || m.OS != "linux" || !m.UEFI || m.VCPUs != 2 || len(m.Disks) != 1 || len(m.NICs) != 1 || m.NICs[0].MAC != "08:00:27:aa:bb:cc" {
		t.Fatalf("%+v", m)
	}
	if hostArch == "x86_64" && m.Blocked != "" {
		t.Fatal(m.Blocked)
	}
	if !bytes.Equal(fetched(t, v, m.Disks[0].ref), want) {
		t.Error("the snapshot and its base were put together wrongly")
	}
	// A base that is not the snapshot's own.
	d[0x1b8] ^= 1
	write(t, filepath.Join(dir, "Snapshots", "{s}.vdi"), string(append(d, block...)))
	if ms, _ = v.list(t.Context()); ms[0].Blocked == "" {
		t.Error("a chain that does not fit was taken")
	}
}

func TestParallelsLayer(t *testing.T) {
	dir, disk := t.TempDir(), sample(3<<20)
	raw, hds := filepath.Join(dir, "raw"), filepath.Join(dir, "d.hds")
	write(t, raw, string(disk))
	qemuImg(t, "convert", "-f", "raw", "-O", "parallels", raw, hds)
	l, err := openHDS(hds, false, int64(len(disk)/512))
	if err != nil {
		t.Fatal(err)
	}
	defer l.f.Close()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := flatten(t.Context(), []*layer{l}, out, 0, func(string) {}); err != nil {
		t.Fatal(err)
	}
	_ = out.Truncate(int64(len(disk)))
	if got, _ := os.ReadFile(out.Name()); !bytes.Equal(got, disk) {
		t.Error("the disk differs")
	}
	if _, err := openHDS(raw, false, 100); !errors.Is(err, ErrInvalid) {
		t.Errorf("a raw file as an expanding disk: %v", err)
	}
}

func TestUnpackStaysInItsFolder(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, n := range []string{"../out", "/etc/out", "a/../../out"} {
		_ = w.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: 1})
		_, _ = w.Write([]byte("x"))
	}
	_ = w.WriteHeader(&tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc"})
	_ = w.WriteHeader(&tar.Header{Name: "l/out", Mode: 0o600, Size: 1})
	_, _ = w.Write([]byte("x"))
	_ = w.Close()
	top := t.TempDir()
	dir := filepath.Join(top, "in")
	_ = os.Mkdir(dir, 0o700)
	_ = Unpack(&b, dir, func() error { return nil })
	if _, err := os.Stat(filepath.Join(top, "out")); err == nil {
		t.Error("written outside")
	}
	if _, err := os.Stat("/etc/out"); err == nil {
		t.Error("written to /etc")
	}
	if fi, err := os.Lstat(filepath.Join(dir, "l")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		t.Error("a link was made")
	}
}

var fixedTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func TestVHDFooter(t *testing.T) {
	dir := t.TempDir()
	disk := sample(4 << 20)
	file := filepath.Join(dir, "x.vhd")
	write(t, file, string(disk)+string(vhdFooter(int64(len(disk)), fixedTime)))
	back := filepath.Join(dir, "back")
	qemuImg(t, "convert", "-O", "raw", "--image-opts", "driver=vpc,force_size_calc=current_size,file.filename="+file, back)
	if got, _ := os.ReadFile(back); !bytes.Equal(got, disk) {
		t.Errorf("Azure's fixed VHD reads back differently (%d bytes)", len(got))
	}
}
