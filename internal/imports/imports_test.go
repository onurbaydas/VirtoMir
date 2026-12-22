package imports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/virt"
)

const proxmoxAnswer = `=node pve1
=state 100 1
=state 101 
=conf /etc/pve/nodes/pve1/qemu-server/100.conf
#my notes%3A scsi9%3A x
agent: 1
bios: ovmf
boot: order=scsi1;scsi0;ide2
cores: 4
cpu: host
efidisk0: local-lvm:vm-100-disk-0,efitype=4m,pre-enrolled-keys=1,size=4M
hostpci0: 0000:01:00.0
ide2: local:iso/debian.iso,media=cdrom,size=600M
memory: 8192
name: web
net0: virtio=BC:24:11:AA:BB:CC,bridge=vmbr0,firewall=1,tag=20
ostype: l26
scsi0: tank:vm-100-disk-1,discard=on,size=100G
scsi1: local-lvm:base-90-disk-0/vm-100-disk-2,size=32G
scsihw: virtio-scsi-single
sockets: 2
tpmstate0: local-lvm:vm-100-disk-3,size=4M,version=v2.0

[before]
memory: 1024
scsi5: tank:vm-100-disk-9,size=1G

=conf /etc/pve/nodes/pve1/qemu-server/101.conf
memory: current=2048
net0: e1000=BC:24:11:00:00:01,bridge=vmbr1
ostype: win11
sata0: local:101/vm-101-disk-0.qcow2,size=64G

=conf /etc/pve/nodes/pve2/qemu-server/102.conf
virtio0: ceph:vm-102-disk-0,size=10G

=conf /etc/pve/nodes/pve1/qemu-server/103.conf
scsi0: /dev/disk/by-id/ata-WD,size=1T
`

func TestParseProxmox(t *testing.T) {
	ms := parseProxmox(proxmoxAnswer)
	if len(ms) != 4 {
		t.Fatalf("%d machines", len(ms))
	}
	m := ms[0]
	if m.Name != "web" || m.OS != "linux" || m.VCPUs != 8 || m.MemoryMiB != 8192 || !m.UEFI || !m.SecureBoot || !m.TPM || m.State != "off" || m.Blocked != "" || m.vars != "local-lvm:vm-100-disk-0" {
		t.Errorf("machine: %+v", m)
	}
	if len(m.Disks) != 2 || m.Disks[0].ref != "local-lvm:base-90-disk-0/vm-100-disk-2" || m.Disks[0].bus != "scsi" || m.Disks[1].CapacityBytes != 100<<30 {
		t.Errorf("disks: %+v", m.Disks)
	}
	if len(m.NICs) != 1 || m.NICs[0] != (NIC{"vmbr0 (VLAN 20)", "bc:24:11:aa:bb:cc", true}) {
		t.Errorf("nics: %+v", m.NICs)
	}
	if len(m.Notes) != 2 {
		t.Errorf("notes: %q", m.Notes)
	}
	if m = ms[1]; m.State != "running" || m.OS != "windows" || m.MemoryMiB != 2048 || m.Disks[0].bus != "sata" || m.NICs[0].virtio {
		t.Errorf("windows: %+v", m)
	}
	if !strings.Contains(ms[2].Blocked, "pve2") || !strings.Contains(ms[3].Blocked, "/dev/disk/by-id") {
		t.Errorf("blocked: %q %q", ms[2].Blocked, ms[3].Blocked)
	}
}

func TestSSHAddresses(t *testing.T) {
	for _, bad := range []string{"", "pve", "-oProxyCommand=x@h", "root@-oProxyCommand=x", "root@h;id", "root@h -p 1", "ro ot@h"} {
		if checkSSH(bad) == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	for in, want := range map[string]string{"root@pve": "root@pve", "root@[fe80::1]:2222": "root@fe80::1", `LAB\admin@hv:22`: `LAB\admin@hv`} {
		if err := checkSSH(in); err != nil {
			t.Error(err)
		}
		if _, dest := sshOptions(in, "-p"); dest != want {
			t.Errorf("%s: %s", in, dest)
		}
	}
	if _, err := (&proxmox{}).fetch(context.Background(), "a:b'; id '", "", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("a volume with a quote: %v", err)
	}
}

func TestHyperV(t *testing.T) {
	// cmd.exe, the usual shell of Windows' SSH server, takes 8191 characters.
	if n := len(encodedPowerShell(hyperVList)); n > 8000 {
		t.Errorf("the command has %d characters", n)
	}
	ms, err := parseHyperV([]byte(`Welcome
[{"id":"g1","name":"app","state":"Off","cpus":4,"memory":4294967296,"gen":2,"secureBoot":"On","template":"MicrosoftUEFICertificateAuthority","tpm":false,"first":"D:\\VMs\\b.vhdx",
"disks":[{"name":"SCSI 0:0","path":"D:\\VMs\\a disk.vhdx","size":10,"file":5,"parent":""},{"name":"SCSI 0:1","path":"D:\\VMs\\b.vhdx","size":20,"file":6,"parent":""}],
"nics":[{"switch":"LAN","mac":"00155D012A03","vlan":7}]},
{"id":"g2","name":"dc","state":"Saved","cpus":2,"memory":1073741824,"gen":2,"secureBoot":"On","template":"MicrosoftWindows","tpm":true,"first":"","disks":[{"name":"SCSI 0:0","path":"D:\\VMs\\dc_1.avhdx","size":1,"file":1,"parent":"D:\\VMs\\dc.vhdx"}],"nics":[{"switch":"","mac":"000000000000","vlan":0}]}]`))
	if err != nil {
		t.Fatal(err)
	}
	if m := ms[0]; m.OS != "linux" || m.MemoryMiB != 4096 || m.Disks[0].ref != `D:\VMs\b.vhdx` || m.Blocked != "" || m.NICs[0] != (NIC{"LAN (VLAN 7)", "00:15:5d:01:2a:03", false}) {
		t.Errorf("%+v", m)
	}
	if m := ms[1]; m.OS != "windows" || m.State != "other" || !strings.Contains(m.Blocked, "checkpoints") || m.NICs[0].MAC != "" {
		t.Errorf("%+v", m)
	}
	for _, bad := range []string{`\\nas\x\a.vhdx`, `C:\a[1].vhdx`, "C:\\a\".vhdx", `C:\a.iso`} {
		if windowsPath.MatchString(bad) {
			t.Errorf("%q was taken", bad)
		}
	}
}

// fakeXAPI answers like an XCP-ng host with one machine and one disk.
func fakeXAPI(t *testing.T, disk []byte) *httptest.Server {
	records := map[string]string{
		"VM.get_all_records": `{"r1":{"uuid":"u1","name_label":"mail","power_state":"Halted","memory_static_max":"2147483648","VCPUs_max":2,"HVM_boot_policy":"BIOS order","HVM_boot_params":{"firmware":"uefi"},"platform":{"secureboot":"true"},"other_config":{"base_template_name":"Debian Bookworm 12"},"VTPMs":[]},
			"r2":{"uuid":"u2","name_label":"old","power_state":"Running","memory_static_max":"1","VCPUs_max":"1","HVM_boot_policy":"","HVM_boot_params":{},"platform":{},"other_config":{}},
			"r3":{"uuid":"u3","is_a_template":true},"r4":{"uuid":"u4","is_control_domain":true}}`,
		"VBD.get_all_records":     `{"b1":{"VM":"r1","VDI":"d1","type":"Disk","userdevice":"0"},"b2":{"VM":"r1","VDI":"x","type":"CD","userdevice":"3"}}`,
		"VDI.get_all_records":     fmt.Sprintf(`{"d1":{"name_label":"root","virtual_size":"%d"}}`, len(disk)),
		"VIF.get_all_records":     `{"f1":{"VM":"r1","network":"n1","MAC":"aa:bb:cc:dd:ee:01","device":"0"}}`,
		"network.get_all_records": `{"n1":{"name_label":"Pool-wide network"}}`,
	}
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/export_raw_vdi" {
			q := r.URL.Query()
			if q.Get("session_id") != "sess" || q.Get("vdi") != "d1" || q.Get("format") != "raw" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write(disk[:len(disk)-int(r.ContentLength)])
			return
		}
		var q struct {
			Method string
			Params []any
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		switch {
		case q.Method == "session.login_with_password" && q.Params[1] == "right":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":"sess"}`)
		case q.Method == "session.login_with_password":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":1,"message":"SESSION_AUTHENTICATION_FAILED","data":["root"]}}`)
		case records[q.Method] != "" && q.Params[0] == "sess":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, records[q.Method])
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":""}`)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestXAPI(t *testing.T) {
	disk := make([]byte, 3<<20+512)
	copy(disk[2<<20:], "hello")
	s := fakeXAPI(t, disk)
	ctx := context.Background()
	c := Connection{Kind: Xen, Address: strings.TrimPrefix(s.URL, "https://"), Username: "root", Password: "right"}

	_, err := List(ctx, c)
	var cert *UntrustedCert
	if !errors.As(err, &cert) || len(cert.Fingerprint) != 95 {
		t.Fatalf("a certificate nobody signed: %v", err)
	}
	c.Fingerprint = strings.Repeat("00:", 31) + "00"
	if _, err := List(ctx, c); !errors.As(err, &cert) {
		t.Fatalf("another fingerprint: %v", err)
	}
	c.Fingerprint = cert.Fingerprint
	c.Password = "wrong"
	if _, err := List(ctx, c); err == nil || !strings.Contains(err.Error(), "password is wrong") {
		t.Fatalf("%v", err)
	}
	c.Password = "right"
	ms, err := List(ctx, c)
	if err != nil || len(ms) != 2 {
		t.Fatalf("%v %v", ms, err)
	}
	if m := ms[0]; m.Name != "mail" || m.MemoryMiB != 2048 || m.VCPUs != 2 || !m.SecureBoot || m.OS != "linux" || len(m.Disks) != 1 || m.NICs[0].Network != "Pool-wide network" || m.Blocked != "" {
		t.Errorf("%+v", m)
	}
	if !strings.Contains(ms[1].Blocked, "paravirtualized") {
		t.Errorf("%+v", ms[1])
	}

	src, err := open(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer src.close()
	if _, err := src.list(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := src.fetch(ctx, "d1", t.TempDir(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(got.Path); err != nil || string(data) != string(disk) || got.Format != "raw" {
		t.Errorf("the disk is not the same (%d bytes, %v)", len(data), err)
	}
	src.(*xapi).sizes["d1"]++ // one byte short
	dir := t.TempDir()
	if _, err := src.fetch(ctx, "d1", dir, func(string) {}); err == nil || !strings.Contains(err.Error(), "ended early") {
		t.Errorf("a copy cut short: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("a copy cut short stayed")
	}
}

func qemuImg(t *testing.T, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("no qemu-img")
	}
	if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img %v: %s", args, out)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVMX(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Old PC [1]")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(root, "raw")
	write(t, raw, strings.Repeat("VirtoMir", 1<<17))
	// Split in parts, with a snapshot on top, as Workstation keeps it.
	qemuImg(t, "convert", "-f", "raw", "-O", "vmdk", "-o", "subformat=twoGbMaxExtentSparse", raw, filepath.Join(dir, "pc.vmdk"))
	snap := exec.Command("qemu-img", "create", "-f", "vmdk", "-F", "vmdk", "-b", "pc.vmdk", "pc-000001.vmdk")
	snap.Dir = dir
	if out, err := snap.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	write(t, filepath.Join(dir, "pc.vmx"), "displayName = \"Old PC\"\r\nguestOS = \"windows9-64\"\r\nfirmware = \"efi\"\r\nmemsize = \"4096\"\r\nnumvcpus = \"2\"\r\n"+
		"sata0:0.present = \"TRUE\"\r\nsata0:0.fileName = \"pc-000001.vmdk\"\r\nsata0:1.deviceType = \"cdrom-image\"\r\nsata0:1.fileName = \"x.iso\"\r\n"+
		"ethernet0.present = \"TRUE\"\r\nethernet0.connectionType = \"nat\"\r\nethernet0.generatedAddress = \"00:0c:29:01:02:03\"\r\n")

	ctx := context.Background()
	ms, err := List(ctx, Connection{Kind: VMX, Address: root})
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	m := ms[0]
	if m.Name != "Old PC" || m.OS != "windows" || !m.UEFI || m.Blocked != "" || m.Disks[0].CapacityBytes != 1<<20 || m.NICs[0] != (NIC{"nat", "00:0c:29:01:02:03", false}) {
		t.Fatalf("%+v", m)
	}
	src, err := (&vmxFolder{root: root}).fetch(ctx, m.Disks[0].ref, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(root, "back")
	qemuImg(t, "convert", "-f", src.Format, "-O", "raw", src.Path, back)
	a, _ := os.ReadFile(raw)
	if b, _ := os.ReadFile(back); string(a) != string(b) {
		t.Error("the disk is not the same")
	}

	secret := filepath.Join(root, "secret")
	write(t, secret, strings.Repeat("s", 1024))
	for name, text := range map[string]string{
		"absolute": "# Disk DescriptorFile\nCID=1\nparentCID=ffffffff\ncreateType=\"monolithicFlat\"\nRW 2 FLAT \"" + secret + "\" 0\n",
		"upwards":  "# Disk DescriptorFile\nCID=1\nparentCID=ffffffff\ncreateType=\"monolithicFlat\"\n  RW 2 FLAT \"../secret\" 0\n",
		"parent":   "# Disk DescriptorFile\nCID=1\nparentCID=2\nparentFileNameHint=\"../secret\"\ncreateType=\"monolithicFlat\"\nRW 2 ZERO\n",
		"device":   "# Disk DescriptorFile\nCID=1\nparentCID=ffffffff\ncreateType=\"fullDevice\"\nRW 2 FLAT \"/dev/sda\" 0\n",
	} {
		p := filepath.Join(dir, name+".vmdk")
		write(t, p, text)
		if _, err := (&vmxFolder{root: root}).fetch(ctx, p, "", nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
		if err := checkOpened(ctx, p, dir); err == nil {
			t.Errorf("%s: qemu-img's list was taken", name)
		}
	}
	if err := os.Symlink(secret, filepath.Join(dir, "link.vmdk")); err != nil {
		t.Fatal(err)
	}
	if err := inside(filepath.Join(dir, "link.vmdk"), dir); err == nil {
		t.Error("a link out of the folder was taken")
	}
}

type fakeTarget struct{ spec virt.ImportSpec }

func (f *fakeTarget) ImportMachine(_ context.Context, s virt.ImportSpec, _ func(string)) (virt.CreateResult, error) {
	f.spec = s
	return virt.CreateResult{UUID: "new"}, nil
}

func TestImport(t *testing.T) {
	p := &proxmox{ssh: sshTo("root@pve1"), run: func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		if name != "ssh" || args[len(args)-2] != "root@pve1" {
			t.Errorf("%s %v", name, args)
		}
		return []byte(proxmoxAnswer), nil
	}}
	to := &fakeTarget{}
	r := Request{Machine: "100", Name: "web", Pool: "default", OS: "linux", Networks: map[string]string{"vmbr0 (VLAN 20)": "bridge:br0"}}
	id, err := run1(context.Background(), p, to, r, func(string) {})
	if err != nil || id != "new" {
		t.Fatal(id, err)
	}
	s := to.spec
	if len(s.Disks) != 2 || s.Vars == nil || !s.UEFI || s.NICs[0].Bridge != "br0" || s.NICs[0].MAC != "bc:24:11:aa:bb:cc" || s.NICs[0].Model != "" {
		t.Errorf("%+v", s)
	}
	for _, bad := range []Request{
		{Machine: "101", Name: "x", Pool: "p", OS: "windows"}, // running
		{Machine: "100", Name: "x", Pool: "p", OS: "linux"},   // no network chosen
		{Machine: "999", Name: "x", Pool: "p", OS: "linux"},
	} {
		if _, err := run1(context.Background(), p, to, bad, func(string) {}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", bad.Machine, err)
		}
	}
	for _, bad := range []Request{{Machine: "1", Name: "../x", Pool: "p", OS: "linux"}, {Machine: "1", Name: "x", Pool: "p"}, {Machine: "1", Name: "x", Pool: "p", OS: "linux", Networks: map[string]string{"a": "file:x"}}} {
		if bad.Check() == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}
