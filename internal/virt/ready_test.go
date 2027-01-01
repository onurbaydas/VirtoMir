package virt

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"libvirt.org/go/libvirtxml"
)

func TestReadyNames(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "a.qcow2")
	if got := ownImage(own); got != own {
		t.Error(got)
	}
	if got := ownImage(own + ".virtomir-ready-12"); got != own {
		t.Error(got)
	}
	if got := ownImage(own + ".virtomir-ready-x"); got != own+".virtomir-ready-x" {
		t.Error("somebody else's file:", got)
	}
	if err := os.WriteFile(own+".virtomir-ready-4", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := nextOverlay(own + ".virtomir-ready-3"); got != own+".virtomir-ready-5" {
		t.Error(got)
	}
	if got := readyRE.ReplaceAllString("<source file='"+own+".virtomir-ready-3'/>", ""); got != "<source file='"+own+"'/>" {
		t.Error(got)
	}
}

const readyXML = `<domain type='kvm'><name>db</name><devices>
<disk type='file' device='disk'><driver name='qemu' type='raw'/><source file='/p/a.img'/><target dev='vda' bus='virtio'/></disk>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/p/b.qcow2.virtomir-ready-2'/><target dev='vdb' bus='virtio'/></disk>
<disk type='file' device='cdrom'><source file='/p/c.iso'/><target dev='sda' bus='sata'/><readonly/></disk>
</devices></domain>`

func TestCaptureDoc(t *testing.T) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(readyXML); err != nil {
		t.Fatal(err)
	}
	doc, prior, err := captureDoc(&x, "/j/m.sav")
	if err != nil || len(prior) != 2 {
		t.Fatal(prior, err)
	}
	for _, want := range []string{`snapshot="external" file="/j/m.sav"`, `<source file="/p/a.img.virtomir-ready-1">`, `<source file="/p/b.qcow2.virtomir-ready-3">`, `<disk name="sda" snapshot="no">`} {
		if !strings.Contains(doc, want) {
			t.Errorf("no %s in\n%s", want, doc)
		}
	}
	if why := memoryRefusal(&x); why != "" {
		t.Error(why)
	}
	x.Devices.Hostdevs = []libvirtxml.DomainHostdev{{}}
	if memoryRefusal(&x) == "" {
		t.Error("the state of a passed-through device is not in the memory")
	}
	// The saved machine gets the disks it has here, and a drive without its disc.
	var now libvirtxml.Domain
	if err := now.Unmarshal(strings.NewReplacer("/p/a.img", "/q/a.qcow2", "'raw'", "'qcow2'", "<source file='/p/c.iso'/>", "").Replace(readyXML)); err != nil {
		t.Fatal(err)
	}
	doc, err = savedDoc(readyXML, &now)
	if err != nil || !strings.Contains(doc, `/q/a.qcow2`) || strings.Contains(doc, "raw") || strings.Contains(doc, "c.iso") {
		t.Error(doc, err)
	}
	now.Devices.Disks = now.Devices.Disks[:1]
	if _, err := savedDoc(readyXML, &now); err == nil {
		t.Error("a disk is missing and nobody says so")
	}
}

// An overlay gives what was written into it, also zeros, and nothing of the image below.
func TestReadLayer(t *testing.T) {
	for _, p := range []string{"qemu-img", "qemu-io", "qemu-nbd"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is missing")
		}
	}
	dir := t.TempDir()
	own, top := filepath.Join(dir, "a.img"), filepath.Join(dir, "a.img.virtomir-ready-1")
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", args, out)
		}
	}
	run("qemu-img", "create", "-q", "-f", "raw", own, "8M")
	run("qemu-io", "-f", "raw", "-c", "write -P 1 0 4M", own)
	run("qemu-img", "create", "-q", "-f", "qcow2", "-b", own, "-F", "raw", top)
	run("qemu-io", "-f", "qcow2", "-c", "write -P 2 1M 64k", "-c", "write -z 2M 64k", top)
	read := func(file, format string, only bool) (b []byte, touched int64) {
		b = bytes.Repeat([]byte{9}, 8<<20)
		err := readLayer(t.Context(), file, format, only,
			func(off int64, p []byte) error { copy(b[off:], p); touched += int64(len(p)); return nil },
			func(off, n int64) error { copy(b[off:], make([]byte, n)); touched += n; return nil })
		if err != nil {
			t.Fatal(err)
		}
		return b, touched
	}
	if b, n := read(own, "raw", false); n != 8<<20 || b[0] != 1 || b[4<<20] != 0 {
		t.Error("the whole image:", n, b[0], b[4<<20])
	}
	if b, n := read(top, "qcow2", true); n != 128<<10 || b[1<<20] != 2 || b[2<<20] != 0 || b[0] != 9 {
		t.Error("the overlay alone:", n, b[1<<20], b[2<<20], b[0])
	}
}
