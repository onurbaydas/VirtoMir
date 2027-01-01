package virt

import (
	"strings"
	"testing"

	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/journal"
)

const journalXML = `<domain type='kvm'><name>db</name><devices>
<disk type='file' device='disk'><driver name='qemu' type='raw' cache='none'/><source file='/p/a.img'/><target dev='vda' bus='virtio'/>
<mirror type='network' job='copy' ready='yes'><format type='raw'/><source protocol='nbd' name='virtomir-journal-ab'><host name='127.0.0.1' port='4'/></source></mirror></disk>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/p/b.qcow2'/><target dev='vdb' bus='virtio'/>
<mirror type='file' job='copy'><format type='qcow2'/><source file='/q/b.qcow2'/></mirror></disk>
</devices></domain>`

func TestJournalXML(t *testing.T) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(journalXML); err != nil {
		t.Fatal(err)
	}
	if m := mirrorOf(findDisk(&x, "vda")); !m.Ours || !m.Ready || m.Other {
		t.Fatalf("%+v", m)
	}
	if m := mirrorOf(findDisk(&x, "vdb")); m.Ours || !m.Other {
		t.Fatalf("%+v", m)
	}
	if why := journalRefusal(&x, ""); why != "" {
		t.Fatal(why)
	}
	old, err := exchangeImages(&x, []journal.Image{{Target: "vda", Path: "/p/new.qcow2", Format: "qcow2"}})
	if err != nil || old[0] != (journal.Image{Target: "vda", Path: "/p/a.img", Format: "raw"}) {
		t.Fatal(old, err)
	}
	if back, err := exchangeImages(&x, old); err != nil || back[0].Path != "/p/new.qcow2" {
		t.Fatal(back, err)
	}
	if d := findDisk(&x, "vda"); d.Source.File.File != "/p/a.img" || d.Driver.Type != "raw" || d.Driver.Cache != "none" {
		t.Fatalf("%+v", d)
	}
	x.Devices.Disks[1].Source.Encryption = &libvirtxml.DomainDiskEncryption{Format: "luks"}
	if why := journalRefusal(&x, ""); !strings.Contains(why, "encrypted") {
		t.Fatal(why)
	}
	var d libvirtxml.DomainDisk
	if err := d.Unmarshal(mirrorXML(journal.Target{Host: "127.0.0.1", Port: "5", Export: "a'<"})); err != nil || d.Source.Network.Name != "a'<" {
		t.Fatal(err)
	}
}
