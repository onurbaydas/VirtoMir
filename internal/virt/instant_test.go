package virt

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"libvirt.org/go/libvirtxml"
)

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return string(out)
}

func needs(t *testing.T, tools ...string) {
	t.Helper()
	for _, n := range tools {
		if _, err := exec.LookPath(n); err != nil {
			t.Skip(n + " is not installed")
		}
	}
}

// testBackups makes a full, compressed backup and an incremental one on it, as BackupDomain
// lays them out, and returns the location, the newest ID and what the disk holds.
func testBackups(t *testing.T) (dir, id, content string) {
	t.Helper()
	needs(t, "qemu-img", "qemu-io")
	dir = t.TempDir()
	machine := filepath.Join(dir, "web-0f0f0f0f")
	full, incr := filepath.Join(machine, "20270101-020000"), filepath.Join(machine, "20270102-020000")
	for _, d := range []string{full, incr} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	content = filepath.Join(t.TempDir(), "disk.raw")
	run(t, "qemu-img", "create", "-q", "-f", "raw", content, "8M")
	run(t, "qemu-io", "-f", "raw", "-c", "write -P 0x11 0 2M", "-c", "write -P 0x22 4M 1M", content)
	run(t, "qemu-img", "convert", "-c", "-f", "raw", "-O", "qcow2", content, filepath.Join(full, "vda.qcow2"))
	run(t, "qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", "../20270101-020000/vda.qcow2", filepath.Join(incr, "vda.qcow2"))
	run(t, "qemu-io", "-f", "qcow2", "-c", "write -P 0x33 1M 1M", filepath.Join(incr, "vda.qcow2"))
	run(t, "qemu-io", "-f", "raw", "-c", "write -P 0x33 1M 1M", content)
	xml, err := os.ReadFile("testdata/debian-uefi.xml")
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range []string{full, incr} {
		b := Backup{Domain: "web", DomainUUID: "0f0f0f0f-0000-4000-8000-000000000001", Created: time.Date(2027, 1, 1+i, 2, 0, 0, 0, time.UTC), Disks: []BackupDisk{{Target: "vda", File: "vda.qcow2"}}}
		if i == 1 {
			b.Incremental, b.Parent = true, "web-0f0f0f0f/20270101-020000"
		}
		st, _ := os.Stat(filepath.Join(d, "vda.qcow2"))
		b.Disks[0].SizeBytes = uint64(st.Size())
		if err := errors.Join(writeManifest(d, b), os.WriteFile(filepath.Join(d, "domain.xml"), xml, 0o640)); err != nil {
			t.Fatal(err)
		}
	}
	return dir, "web-0f0f0f0f/20270102-020000", content
}

func hashTree(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(f)
		h.Write([]byte(f + st.ModTime().String()))
		h.Write(raw)
	}
	return string(h.Sum(nil))
}

func TestInstantOverlayNeverWritesTheBackup(t *testing.T) {
	dir, id, content := testBackups(t)
	c := &Client{log: slog.New(slog.DiscardHandler)}
	b, chains, err := c.BackupChain(context.Background(), BackupDir(dir), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(chains) != 1 || len(chains[0]) != 2 || !b.Incremental {
		t.Fatalf("chains %v of %+v", chains, b)
	}
	before := hashTree(t, dir)
	d := InstantDisk{Target: "vda", Backing: chains[0][0], Overlay: filepath.Join(t.TempDir(), "web-instant-vda.qcow2")}
	if err := createOverlay(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if !ownOverlay(d) {
		t.Error("the overlay is not recognised")
	}
	if err := createOverlay(context.Background(), d); err == nil {
		t.Error("an existing disk was overwritten")
	}
	run(t, "qemu-img", "compare", "-f", "raw", "-F", "qcow2", content, d.Overlay)
	run(t, "qemu-io", "-f", "qcow2", "-c", "write -P 0x44 0 512k", d.Overlay)
	run(t, "qemu-io", "-f", "raw", "-c", "write -P 0x44 0 512k", content)

	m := InstantMachine{Disks: []InstantDisk{d}}
	for _, p := range chains[0] {
		f, err := instantFile(p)
		if err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, f)
	}
	x := &libvirtxml.Domain{Devices: &libvirtxml.DomainDeviceList{Disks: []libvirtxml.DomainDisk{{
		Driver: &libvirtxml.DomainDiskDriver{Type: "qcow2"}, Target: &libvirtxml.DomainDiskTarget{Dev: "vda"},
		Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: d.Overlay}}}}}}
	if got := readsBackup(x, m); !slices.Equal(got, []string{"vda"}) {
		t.Errorf("reads the backup: %v", got)
	}
	if err := standAlone(context.Background(), d.Overlay); err != nil {
		t.Fatal(err)
	}
	if got := readsBackup(x, m); len(got) != 0 {
		t.Errorf("still reads the backup after the move: %v", got)
	}
	if b, _ := qcow2Backing(d.Overlay); b != "" {
		t.Errorf("the disk still has %s below it", b)
	}
	run(t, "qemu-img", "compare", "-f", "raw", "-F", "qcow2", content, d.Overlay)
	if hashTree(t, dir) != before {
		t.Error("the backup changed")
	}
	if !c.CloseBackup(m, false) {
		t.Error("CloseBackup sees a change that is not there")
	}
	if ownOverlay(d) {
		t.Error("a disk that stands alone would be deleted as a leftover")
	}
	m.Files[0].Size++
	if c.CloseBackup(m, false) {
		t.Error("CloseBackup misses a change")
	}
}

// TestPullWhileOpen does what a move does in a running machine: QEMU's block layer pulls the
// backup into the overlay while the guest writes, with the backup's files not writable.
func TestPullWhileOpen(t *testing.T) {
	needs(t, "qemu-storage-daemon")
	dir, id, content := testBackups(t)
	c := &Client{log: slog.New(slog.DiscardHandler)}
	_, chains, err := c.BackupChain(context.Background(), BackupDir(dir), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range chains[0] {
		if err := os.Chmod(p, 0o440); err != nil {
			t.Fatal(err)
		}
	}
	before := hashTree(t, dir)
	d := InstantDisk{Target: "vda", Backing: chains[0][0], Overlay: filepath.Join(t.TempDir(), "o.qcow2")}
	if err := createOverlay(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "qemu-storage-daemon", "--chardev", "stdio,id=c", "--monitor", "chardev=c",
		"--blockdev", "driver=file,node-name=f,filename="+d.Overlay, "--blockdev", "driver=qcow2,node-name=top,file=f")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	lines := bufio.NewScanner(out)
	_, _ = in.Write([]byte(`{"execute":"qmp_capabilities"}{"execute":"block-stream","arguments":{"job-id":"j","device":"top"}}` + "\n"))
	done := false
	for lines.Scan() && !done {
		var ev struct {
			Event string `json:"event"`
			Error any    `json:"error"`
			Data  struct {
				Error string `json:"error"`
			} `json:"data"`
		}
		_ = json.Unmarshal(lines.Bytes(), &ev)
		if ev.Error != nil || ev.Data.Error != "" {
			t.Fatal(lines.Text())
		}
		done = ev.Event == "BLOCK_JOB_COMPLETED"
	}
	if !done {
		t.Fatal("the pull did not complete")
	}
	_, _ = in.Write([]byte(`{"execute":"quit"}` + "\n"))
	_ = cmd.Wait()
	if b, _ := qcow2Backing(d.Overlay); b != "" {
		t.Errorf("the disk still has %s below it", b)
	}
	run(t, "qemu-img", "compare", "-f", "raw", "-F", "qcow2", content, d.Overlay)
	if hashTree(t, dir) != before {
		t.Error("the backup changed")
	}
}

func TestBackupChainRefusesStrangers(t *testing.T) {
	dir, id, _ := testBackups(t)
	c := &Client{log: slog.New(slog.DiscardHandler)}
	p := filepath.Join(dir, filepath.FromSlash(id))
	b, err := readManifest(filepath.Join(p, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	try := func(change func(*Backup)) error {
		x := b
		x.Disks = slices.Clone(b.Disks)
		change(&x)
		if err := writeManifest(p, x); err != nil {
			t.Fatal(err)
		}
		_, _, err := c.BackupChain(context.Background(), BackupDir(dir), id)
		return err
	}
	for name, change := range map[string]func(*Backup){
		"a file elsewhere":  func(b *Backup) { b.Disks[0].File = "../../x.qcow2" },
		"another size":      func(b *Backup) { b.Disks[0].SizeBytes++ },
		"a container":       func(b *Backup) { b.Kind = containerKind },
		"another platform":  func(b *Backup) { b.Kind = foreignKind },
		"a hidden parent":   func(b *Backup) { b.Incremental = false },
		"no disks recorded": func(b *Backup) { b.Disks = nil },
	} {
		if try(change) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := try(func(*Backup) {}); err != nil {
		t.Error(err)
	}
}

const backedUpXML = `<domain type='kvm'><name>web</name><uuid>0f0f0f0f-0000-4000-8000-000000000001</uuid><memory unit='GiB'>2</memory><vcpu>2</vcpu>
<os><type arch='x86_64' machine='q35'>hvm</type></os><devices>
<disk type='file' device='disk'><driver name='qemu' type='qcow2' cache='none' io='native'/><source file='/var/lib/libvirt/images/web.qcow2'/><target dev='vda' bus='virtio'/></disk>
<disk type='file' device='cdrom'><source file='/gone/debian.iso'/><target dev='sda' bus='sata'/><readonly/></disk>
<interface type='network'><mac address='52:54:00:ab:cd:ef'/><source network='default'/><model type='virtio'/></interface>
<interface type='bridge'><mac address='52:54:00:ab:cd:f0'/><source bridge='br0'/><model type='virtio'/></interface>
<channel type='unix'><target type='virtio' name='org.qemu.guest_agent.0'/></channel>
<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm>
<filesystem type='mount'><driver type='virtiofs'/><source dir='/srv/data'/><target dir='data'/></filesystem>
<hostdev mode='subsystem' type='pci' managed='yes'><source><address domain='0x0000' bus='0x01' slot='0x00' function='0x0'/></source></hostdev>
</devices></domain>`

func TestInstantDefinition(t *testing.T) {
	raw := backedUpXML
	m := InstantMachine{UUID: newUUID(), Name: "web-instant", Disks: []InstantDisk{{Target: "vda", Overlay: "/pool/web-instant-vda.qcow2", Backing: "/b/2/vda.qcow2"}}}
	chains := [][]string{{"/b/2/vda.qcow2", "/b/1/vda.qcow2"}}
	build := func(spec InstantSpec, here bool) (*libvirtxml.Domain, []string) {
		t.Helper()
		x := &libvirtxml.Domain{}
		if err := x.Unmarshal(raw); err != nil {
			t.Fatal(err)
		}
		if len(x.Devices.Interfaces) == 0 {
			t.Fatal("the sample has no network card")
		}
		x.Devices.Disks = append(x.Devices.Disks,
			libvirtxml.DomainDisk{Device: "disk", Shareable: &libvirtxml.DomainDiskShareable{}, Target: &libvirtxml.DomainDiskTarget{Dev: "vdz", Bus: "virtio"},
				Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: "/pool/shared.raw"}}})
		notes := instantDefinition(x, m, spec, chains, true, 64<<20, func(string, string) bool { return here })
		doc, err := x.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(doc, "/pool/shared.raw") {
			t.Error("the copy would write to a disk the original machine uses")
		}
		if n := strings.Count(doc, "<seclabel model=\"dac\" relabel=\"no\"></seclabel>"); n != 2 {
			t.Errorf("%d of the backup's files keep their owner, want 2:\n%s", n, doc)
		}
		if schema := "/usr/share/libvirt/schemas/domain.rng"; fileExists(schema) {
			if _, err := exec.LookPath("xmllint"); err == nil {
				f := filepath.Join(t.TempDir(), "d.xml")
				_ = os.WriteFile(f, []byte(doc), 0o600)
				run(t, "xmllint", "--noout", "--relaxng", schema, f)
			}
		}
		var back libvirtxml.Domain
		if err := back.Unmarshal(doc); err != nil {
			t.Fatal(err)
		}
		return &back, notes
	}

	x, notes := build(InstantSpec{Network: InstantOff}, true)
	if x.UUID != m.UUID || x.Name != m.Name {
		t.Errorf("identity %s %s", x.Name, x.UUID)
	}
	if n := x.Devices.Interfaces; len(n) == 0 || n[0].Link == nil || n[0].Link.State != "down" || n[0].MAC != nil {
		t.Errorf("cards: %+v", n)
	}
	if !slices.ContainsFunc(notes, func(s string) bool { return strings.Contains(s, "vdz") }) {
		t.Errorf("nothing says that the shared disk is missing: %v", notes)
	}
	if x.Devices.Hostdevs != nil || x.Devices.Filesystems != nil || len(notes) != 4 {
		t.Errorf("notes %q", notes)
	}
	if src, _ := diskSource(findDisk(x, "sda").Source); src != "" {
		t.Error("an image that is gone keeps the machine from starting")
	}
	vda := findDisk(x, "vda")
	if src, _ := diskSource(vda.Source); src != "/pool/web-instant-vda.qcow2" {
		t.Errorf("vda is %s", src)
	}
	if x, _ := build(InstantSpec{Network: InstantBackup}, false); len(x.Devices.Interfaces) != 0 {
		t.Error("a card on a network that is not here would keep the machine from starting")
	}

	orig := &libvirtxml.Domain{}
	_ = orig.Unmarshal(raw)
	key := nicSource(orig.Devices.Interfaces[0])
	x, _ = build(InstantSpec{Network: InstantIsolated, Throwaway: true, Networks: map[string]string{key: "virtomir-proof-a-1"}}, true)
	if n := x.Devices.Interfaces; len(n) == 0 || n[0].Source.Network == nil || n[0].Source.Network.Network != "virtomir-proof-a-1" || n[0].MAC == nil || n[0].MAC.Address != orig.Devices.Interfaces[0].MAC.Address {
		t.Errorf("isolated cards: %+v", n)
	}
	for _, n := range x.Devices.Interfaces {
		if nicSource(n) == key {
			t.Error("a proof is on the real network")
		}
	}
	if x.Description != instantDescription {
		t.Error("a throwaway machine does not say that it is one")
	}
	// Without a mapping there is no network at all.
	if x, _ = build(InstantSpec{Network: InstantIsolated, Throwaway: true}, true); len(x.Devices.Interfaces) != 0 {
		t.Error("an unmapped card is connected to something")
	}
}

func TestBackupUse(t *testing.T) {
	dir, id, _ := testBackups(t)
	c := &Client{log: slog.New(slog.DiscardHandler)}
	parent := "web-0f0f0f0f/20270101-020000"
	if err := c.HoldBackup(BackupDir(dir), id, "abc-1", "web-instant runs from it"); err != nil {
		t.Fatal(err)
	}
	if err := refuseUsed(BackupDir(dir), id); err == nil || !strings.Contains(err.Error(), "web-instant runs from it") {
		t.Errorf("refusal: %v", err)
	}
	if err := refuseUsed(BackupDir(dir), parent); err != nil {
		t.Errorf("the parent is protected by its child, not by the mark: %v", err)
	}
	drop := map[string]bool{id: true, parent: true}
	c.keepUsed(BackupDir(dir), drop)
	if drop[id] {
		t.Error("retention would delete a backup in use")
	}
	if list, err := c.ListBackups(BackupDir(dir), ""); err != nil || len(list) != 2 {
		t.Errorf("the mark disturbs the list: %d %v", len(list), err)
	}
	for _, bad := range []string{"", "../x", "A"} {
		if c.HoldBackup(BackupDir(dir), id, bad, "") == nil {
			t.Errorf("key %q was accepted", bad)
		}
	}
	for range 2 {
		if err := c.ReleaseBackup(BackupDir(dir), id, "abc-1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := refuseUsed(BackupDir(dir), id); err != nil {
		t.Error(err)
	}
}

func TestLetQEMURead(t *testing.T) {
	// Without root nothing can be given to another group: what everyone may read passes, the
	// rest is refused with a way out.
	if os.Geteuid() == 0 {
		t.Skip("runs as an ordinary user")
	}
	f := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(f, nil, 0o644)
	if err := grantRead(f, 107, 0o640); err != nil {
		t.Error(err)
	}
	_ = os.Chmod(f, 0o600)
	if err := grantRead(f, 107, 0o640); err == nil || !strings.Contains(err.Error(), "Restore the backup instead") {
		t.Errorf("refusal: %v", err)
	}
}

func TestParseQEMUUser(t *testing.T) {
	caps := `<capabilities><host><cpu><arch>x86_64</arch></cpu><secmodel><model>selinux</model><doi>0</doi><baselabel type='kvm'>system_u:system_r:svirt_t:s0</baselabel></secmodel>
<secmodel><model>dac</model><doi>0</doi><baselabel type='kvm'>+107:+108</baselabel></secmodel></host></capabilities>`
	if u, g, ok := parseQEMUUser(caps); !ok || u != 107 || g != 108 {
		t.Errorf("%d %d %v", u, g, ok)
	}
	if _, _, ok := parseQEMUUser(strings.ReplaceAll(caps, "+107", "+0")); ok {
		t.Error("root needs nothing")
	}
}

func TestToPNG(t *testing.T) {
	raw := append([]byte("P6\n2 1\n255\n"), 255, 0, 0, 0, 0, 255)
	out, err := toPNG(raw)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, b, _ := img.At(1, 0).RGBA(); r != 0 || b != 0xffff {
		t.Error("colours are mixed up")
	}
	for _, bad := range []string{"", "P6\n99999 1\n255\n", "P6\n2 2\n255\nx", "GIF89a"} {
		if _, err := toPNG([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestIsolatedNetworkNames(t *testing.T) {
	c := &Client{log: slog.New(slog.DiscardHandler)}
	for _, n := range []string{"default", "virtomir", "virtomir-proof-a'/><forward/>"} {
		if c.CreateIsolatedNetwork(n) == nil {
			t.Errorf("%q was accepted", n)
		}
	}
	if err := c.DropIsolatedNetwork("default"); err == nil {
		t.Error("a real network would be removed")
	}
	xml := isolatedNetworkXML("virtomir-proof-1-1")
	if strings.Contains(xml, "<ip") || strings.Contains(xml, "forward") {
		t.Errorf("not isolated: %s", xml)
	}
	if schema := "/usr/share/libvirt/schemas/network.rng"; fileExists(schema) {
		if _, err := exec.LookPath("xmllint"); err == nil {
			f := filepath.Join(t.TempDir(), "n.xml")
			_ = os.WriteFile(f, []byte(xml), 0o600)
			run(t, "xmllint", "--noout", "--relaxng", schema, f)
		}
	}
}

// A backup something reads from survives deletion and retention, and so does the one it builds on.
func TestUsedBackupsAreKept(t *testing.T) {
	dir, id, _ := testBackups(t)
	c := &Client{log: slog.New(slog.DiscardHandler)}
	if err := c.HoldBackup(BackupDir(dir), id, "k", "x"); err != nil {
		t.Fatal(err)
	}
	if c.DeleteBackup(BackupDir(dir), id) == nil {
		t.Fatal("a backup in use was deleted")
	}
	for _, stamp := range []string{"20270101-020000", "20270102-020000"} {
		folder := filepath.Join(dir, "web-0f0f0f0f", stamp)
		b, err := readManifest(filepath.Join(folder, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		b.Automatic = true
		if err := writeManifest(folder, b); err != nil {
			t.Fatal(err)
		}
	}
	keepNone := func(times []time.Time) []bool { return make([]bool, len(times)) }
	if n, err := c.PruneBackups(BackupDir(dir), "", keepNone); n != 0 || err != nil {
		t.Fatalf("while in use: %d deleted, %v", n, err)
	}
	c.ReleaseBackup(BackupDir(dir), id, "k")
	if n, err := c.PruneBackups(BackupDir(dir), "", keepNone); n != 2 || err != nil {
		t.Fatalf("after its release: %d deleted, %v", n, err)
	}
}
