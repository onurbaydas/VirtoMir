package virt

import (
	"strings"
	"testing"

	"libvirt.org/go/libvirtxml"
)

const groupXML = `<domain type='kvm'><name>web</name><uuid>11111111-1111-1111-1111-111111111111</uuid><memory>1024</memory>
<os><type arch='x86_64' machine='q35'>hvm</type><loader readonly='yes' type='pflash'>/x</loader><nvram>/var/lib/libvirt/qemu/nvram/web_VARS.fd</nvram></os>
<devices><disk type='file' device='disk'><driver name='qemu' type='raw'/><source file='/p/web.img'/><target dev='vda'/></disk>
<disk type='file' device='cdrom'><source file='/iso/a.iso'/><target dev='sda'/><readonly/></disk>
<filesystem type='mount'><source dir='/srv'/><target dir='srv'/></filesystem>
<interface type='bridge'><mac address='52:54:00:aa:bb:cc'/><source bridge='br0'/><vlan><tag id='5'/></vlan><filterref filter='virtomir-11111111-1111-1111-1111-111111111111'/></interface>
<hostdev mode='subsystem' type='usb'><source><address bus='1' device='2'/></source></hostdev></devices></domain>`

func TestIsolateCopy(t *testing.T) {
	parse := func() *libvirtxml.Domain {
		x := &libvirtxml.Domain{}
		if err := x.Unmarshal(groupXML); err != nil {
			t.Fatal(err)
		}
		return x
	}
	x := parse()
	notes, err := isolateCopy(x, "copy-web", map[string]string{"bridge:br0": "env-1-0"})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := x.Marshal()
	for _, want := range []string{"<name>copy-web</name>", "52:54:00:aa:bb:cc", `network="env-1-0"`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
	for _, not := range []string{"br0", "11111111", "hostdev", "/srv", "<vlan"} {
		if strings.Contains(out, not) {
			t.Errorf("%s is still in\n%s", not, out)
		}
	}
	if len(notes) != 2 {
		t.Errorf("notes %v", notes)
	}
	if _, err := isolateCopy(parse(), "copy-web", nil); err == nil {
		t.Error("an adapter without an isolated network was let through")
	}
	x = parse()
	x.Devices.Disks[0].Shareable = &libvirtxml.DomainDiskShareable{}
	if _, err := isolateCopy(x, "c", map[string]string{"bridge:br0": "n"}); err == nil {
		t.Error("a shared disk was copied")
	}
}

func TestGroupBackupAndSegment(t *testing.T) {
	x := &libvirtxml.Domain{}
	if err := x.Unmarshal(groupXML); err != nil {
		t.Fatal(err)
	}
	g := &groupMachine{x: x, disks: []groupDisk{{disk: &x.Devices.Disks[0], target: "/p/copy.qcow2"}}}
	if s := groupBackupXML(g); !strings.Contains(s, "name='vda' backup='yes'") || strings.Contains(s, "sda") {
		t.Error(s)
	}
	s, err := segmentXML("env-00112233-0", "vmb00112233n0")
	if err != nil || strings.Contains(s, "<ip") || strings.Contains(s, "forward") {
		t.Errorf("%s %v", s, err)
	}
	if _, err := segmentXML("x", "bad name"); err == nil {
		t.Error("a bad bridge name was accepted")
	}
}
