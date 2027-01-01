package virt

import (
	"slices"
	"strings"
	"testing"

	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/archive"
)

// A definition from elsewhere must not reach files, devices or programs of this host.
const hostileDomain = `<domain type='kvm' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>
<name>web</name><uuid>11111111-2222-3333-4444-555555555555</uuid><memory unit='KiB'>1048576</memory>
<metadata><v:vm xmlns:v='https://github.com/onurbaydas/virtomir' owner='root' project='other'/></metadata>
<memoryBacking><hugepages/><source type='file'/></memoryBacking><vcpu cpuset='4-7'>2</vcpu><cputune><vcpupin vcpu='0' cpuset='4'/></cputune>
<sysinfo type='fwcfg'><entry name='opt/x' file='/etc/shadow'/></sysinfo>
<os><type arch='x86_64' machine='pc-q35-9.0'>hvm</type><loader readonly='yes' secure='yes' type='pflash'>/etc/evil.fd</loader>
<nvram template='/etc/evil'>/etc/passwd</nvram><kernel>/etc/evil-kernel</kernel><cmdline>x</cmdline></os>
<devices><emulator>/tmp/evil-qemu</emulator>
<disk type='file' device='disk'><driver name='qemu' type='raw' cache='none'/><source file='/etc/evil-disk'/><target dev='vda' bus='virtio'/><boot order='1'/></disk>
<disk type='block' device='disk'><source dev='/dev/evil'/><target dev='vdb' bus='virtio'/><shareable/></disk>
<disk type='file' device='cdrom'><source file='/etc/evil.iso'/><target dev='sda' bus='sata'/><readonly/></disk>
<interface type='network'><mac address='52:54:00:00:00:01'/><source network='lan'/><script path='/tmp/evil.sh'/><model type='e1000e'/><filterref filter='evil'/></interface>
<interface type='bridge'><source bridge='br9'/><model type='virtio'/></interface>
<filesystem type='mount'><source dir='/etc/evil'/><target dir='x'/></filesystem>
<hostdev mode='subsystem' type='pci' managed='yes'><source><address domain='0' bus='1' slot='0' function='0'/></source></hostdev>
<serial type='file'><source path='/etc/evil-serial'/><target port='0'/></serial>
<console type='file'><source path='/etc/evil-serial'/><target type='serial' port='0'/></console>
<channel type='unix'><source mode='bind' path='/etc/evil-channel'/><target type='virtio' name='org.qemu.guest_agent.0'/></channel>
<graphics type='vnc' port='5900' listen='0.0.0.0'/><video><model type='virtio'><acceleration accel3d='yes' rendernode='/dev/evil'/></model></video>
<rng model='virtio'><backend model='random'>/dev/evil</backend></rng>
<tpm model='tpm-crb'><backend type='emulator' version='2.0'><source type='dir' path='/etc/evil-tpm'/></backend></tpm></devices>
<seclabel type='none'/><qemu:commandline><qemu:arg value='evil'/></qemu:commandline></domain>`

func TestForeignDomain(t *testing.T) {
	m := archive.Manifest{Name: "web", Disks: []archive.Disk{{Target: "vda"}}}
	here := func(n string) bool { return n == "network:default" }
	load := func() *libvirtxml.Domain {
		var x libvirtxml.Domain
		if err := x.Unmarshal(hostileDomain); err != nil {
			t.Fatal(err)
		}
		return &x
	}
	if _, err := foreignDomain(load(), m, ArchiveImport{}, here); err == nil || !strings.Contains(err.Error(), "network:lan, bridge:br9") {
		t.Fatalf("missing networks: %v", err)
	}
	x := load()
	notes, err := foreignDomain(x, m, ArchiveImport{Networks: map[string]string{"network:lan": "network:default", "bridge:br9": "none"}}, here)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := x.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"evil", "/etc", "0.0.0.0", "5900", "52:54", "11111111", "owner", "cpuset", "seclabel", "hugepages", "filterref", "script", "hostdev"} {
		if strings.Contains(doc, bad) {
			t.Errorf("%q is still in the definition:\n%s", bad, doc)
		}
	}
	for _, want := range []string{"network='default'", "e1000e", "firmware='efi'", `name="secure-boot"`, "accel3d", "guest_agent", "dev=\"vda\""} {
		if !strings.Contains(strings.ReplaceAll(doc, `"`, "'"), strings.ReplaceAll(want, `"`, "'")) {
			t.Errorf("%s is missing:\n%s", want, doc)
		}
	}
	if !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "Passed-through") }) {
		t.Error(notes)
	}
	x = load()
	if _, err = foreignDomain(x, m, ArchiveImport{KeepIdentity: true, Networks: map[string]string{"network:lan": "network:default", "bridge:br9": "none"}}, here); err != nil || x.Devices.Interfaces[0].MAC.Address != "52:54:00:00:00:01" {
		t.Error("the MAC address was not kept", err)
	}
	x = load()
	x.Type = "lxc"
	if _, err := foreignDomain(x, m, ArchiveImport{}, here); err == nil {
		t.Error("took a container")
	}
	if _, err := foreignDomain(load(), archive.Manifest{Disks: []archive.Disk{{Target: "vdz"}}}, ArchiveImport{Networks: map[string]string{"network:lan": "none", "bridge:br9": "none"}}, here); err == nil {
		t.Error("a disk without a definition")
	}
}

func TestSwtpmOwner(t *testing.T) {
	known := map[string]int{"tss": 59, "swtpm": 101}
	lookup := func(n string) (int, int, bool) { id, ok := known[n]; return id, id, ok }
	for conf, want := range map[string]int{"": 59, "swtpm_user = \"swtpm\"\n": 101, "#swtpm_user = \"swtpm\"\n": 101,
		"#swtpm_user = \"swtpm\"\nswtpm_user = \"tss\"\n": 59, "swtpm_user = \"gone\"": 59} {
		if uid, _ := swtpmOwner(conf, lookup); uid != want {
			t.Errorf("%q: %d, want %d", conf, uid, want)
		}
	}
}

// A machine of this cluster goes on with its port of a private network; what somebody sent does
// not get to say which port it has.
func TestPrivateNetworkPortOnAnotherHost(t *testing.T) {
	old := bridgeHere
	defer func() { bridgeHere = old }()
	inNetwork := true
	bridgeHere = func(name string) bool { return inNetwork && name == "br-int" }
	const xml = `<domain type='kvm'><name>web</name><uuid>53611331-42c9-4286-b1fd-81161e5d675e</uuid><os><type arch='x86_64' machine='q35'>hvm</type></os>
<devices><disk type='file' device='disk'><source file='/p/web.qcow2'/><target dev='vda'/></disk>
<interface type='bridge'><mac address='52:54:00:aa:bb:cc'/><source bridge='br-int'/><virtualport type='openvswitch'><parameters interfaceid='56744d72-b34f-89a7-b961-02b26134fe6b'/></virtualport><model type='virtio'/></interface></devices></domain>`
	m := archive.Manifest{Disks: []archive.Disk{{Target: "vda"}}}
	run := func(o ArchiveImport) (*libvirtxml.Domain, []string, error) {
		var x libvirtxml.Domain
		if err := x.Unmarshal(xml); err != nil {
			t.Fatal(err)
		}
		notes, err := foreignDomain(&x, m, o, func(string) bool { return false })
		return &x, notes, err
	}
	x, _, err := run(ArchiveImport{KeepIdentity: true, own: true})
	if err != nil || len(x.Devices.Interfaces) != 1 {
		t.Fatalf("%v", err)
	}
	if n := x.Devices.Interfaces[0]; n.MAC.Address != "52:54:00:aa:bb:cc" || n.VirtualPort.Params.OpenVSwitch.InterfaceID != "56744d72-b34f-89a7-b961-02b26134fe6b" {
		t.Errorf("%+v", n)
	}
	for name, o := range map[string]ArchiveImport{"a copy": {own: true}, "no such network here": {own: true, KeepIdentity: true}} {
		inNetwork = name == "a copy"
		if x, notes, err := run(o); err != nil || len(x.Devices.Interfaces) != 0 || len(notes) != 1 {
			t.Errorf("%s: %v %v", name, notes, err)
		}
	}
	inNetwork = true
	if _, _, err := run(ArchiveImport{KeepIdentity: true}); err == nil {
		t.Error("an archive from anywhere took a port")
	}
}
