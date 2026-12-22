package virt

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLiveArchive exports a machine that is off and one that runs, and imports both, on this
// host's libvirt (as root; needs qemu, OVMF, swtpm and a directory pool "default", no KVM):
// VIRTOMIR_LIVE_ARCHIVE=1 go test -run LiveArchive ./internal/virt
func TestLiveArchive(t *testing.T) {
	if os.Getenv("VIRTOMIR_LIVE_ARCHIVE") == "" {
		t.Skip("changes this host's libvirt")
	}
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	ctx := context.Background()
	c := NewClient("/var/run/libvirt/libvirt-sock", slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer c.Close()
	const name = "vm-archive-test"
	img := "/var/lib/libvirt/images/" + name + ".qcow2"
	raw := filepath.Join(t.TempDir(), "d.raw")
	// Data at both ends and a hole of 2 GiB between.
	f, _ := os.Create(raw)
	_, _ = f.WriteAt(bytes.Repeat([]byte("head"), 1<<18), 0)
	_, _ = f.WriteAt(bytes.Repeat([]byte("tail"), 1<<18), 2<<30)
	_ = f.Truncate(2<<30 + 8<<20)
	_ = f.Close()
	run("qemu-img", "convert", "-O", "qcow2", raw, img)
	doc := filepath.Join(t.TempDir(), "d.xml")
	_ = os.WriteFile(doc, []byte(`<domain type='qemu'><name>`+name+`</name><memory unit='MiB'>256</memory><vcpu>1</vcpu>
<os firmware='efi'><type arch='x86_64' machine='q35'>hvm</type></os><features><acpi/></features>
<devices><disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='`+img+`'/><target dev='vda' bus='virtio'/></disk>
<interface type='bridge'><mac address='52:54:00:aa:bb:cc'/><source bridge='lan0'/><model type='virtio'/></interface>
<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm><serial type='pty'/><console type='pty'/></devices></domain>`), 0o600)
	run("virsh", "define", doc)
	drop := func(n string) {
		_ = exec.Command("virsh", "destroy", n).Run()
		_ = exec.Command("virsh", "undefine", n, "--nvram", "--tpm", "--remove-all-storage").Run()
	}
	t.Cleanup(func() { drop(name); _ = os.Remove(img); drop(name + "-2") })
	uuid := run("virsh", "domuuid", name)

	_ = exec.Command("ip", "link", "add", "lan0", "type", "bridge").Run()
	defer func() { _ = exec.Command("ip", "link", "del", "lan0").Run() }()

	check := func(what string, opts ArchiveImport) string {
		t.Helper()
		var file bytes.Buffer
		if err := c.ExportMachine(ctx, uuid, &file, func(string) {}); err != nil {
			t.Fatalf("%s: export: %v", what, err)
		}
		if file.Len() > 20<<20 {
			t.Errorf("%s: %d bytes for 2 MiB of data", what, file.Len())
		}
		info, err := c.CheckArchive(bytes.NewReader(file.Bytes()[:min(file.Len(), 1<<20)]))
		if err != nil || !info.NameTaken || info.Manifest.Live != (what == "running") {
			t.Fatalf("%s: check: %+v %v", what, info, err)
		}
		if _, err := c.ImportArchive(ctx, bytes.NewReader(file.Bytes()[:file.Len()-10]), opts, func(string) {}); err == nil {
			t.Fatalf("%s: took a cut-off archive", what)
		}
		if _, err := os.Stat("/var/lib/libvirt/images/" + opts.Name + "-vda.qcow2"); err == nil {
			t.Fatalf("%s: a failed import left its disk", what)
		}
		res, err := c.ImportArchive(ctx, &file, opts, func(string) {})
		if err != nil {
			t.Fatalf("%s: import: %v", what, err)
		}
		t.Log(what, res.Notes)
		run("qemu-img", "compare", "-f", "raw", "-F", "qcow2", raw, "/var/lib/libvirt/images/"+opts.Name+"-vda.qcow2")
		return res.UUID
	}
	opts := ArchiveImport{Name: name + "-2", Pool: "default", Networks: map[string]string{"bridge:lan0": "none"}}

	check("stopped", opts)
	drop(opts.Name)

	run("virsh", "start", name) // makes the UEFI variables and the TPM
	time.Sleep(3 * time.Second)
	id := check("running", opts)
	if run("virsh", "domstate", name) != "running" || run("virsh", "domjobinfo", name) != "Job type:         None" {
		t.Error("the original does not run on, or its job was left")
	}
	left, _ := filepath.Glob("/var/lib/libvirt/images/.*scratch")
	if len(left) > 0 {
		t.Error("scratch files stay:", left)
	}
	if _, err := os.Stat(swtpmDir + "/" + id + "/tpm2/tpm2-00.permall"); err != nil {
		t.Error("no TPM state:", err)
	}
	run("virsh", "start", opts.Name) // with the taken-over TPM and UEFI variables
	time.Sleep(2 * time.Second)
	if st := run("virsh", "domstate", opts.Name); st != "running" {
		t.Error("the copy does not run:", st)
	}
	drop(opts.Name)

	// The same machine, once the original is gone.
	run("virsh", "destroy", name)
	var file bytes.Buffer
	if err := c.ExportMachine(ctx, uuid, &file, func(string) {}); err != nil {
		t.Fatal(err)
	}
	same := ArchiveImport{Pool: "default", KeepIdentity: true}
	if _, err := c.ImportArchive(ctx, bytes.NewReader(file.Bytes()), same, func(string) {}); err == nil {
		t.Fatal("imported next to the original")
	}
	drop(name)
	res, err := c.ImportArchive(ctx, &file, same, func(string) {})
	if err != nil || res.UUID != uuid || !strings.Contains(run("virsh", "domiflist", name), "52:54:00:aa:bb:cc") {
		t.Fatalf("%+v %v", res, err)
	}
}
