package virt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"libvirt.org/go/libvirtxml"
)

type fakeKeys struct{ all [][]byte }

func (f fakeKeys) DiskKey(context.Context, string) ([]byte, error)    { return f.all[0], nil }
func (f fakeKeys) DiskKeys(context.Context, string) ([][]byte, error) { return f.all, nil }

func plainImage(t *testing.T) cryptImage {
	t.Helper()
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("no qemu-img")
	}
	dir := t.TempDir()
	raw := filepath.Join(dir, "a, b.raw") // a comma must not end an option
	if err := os.WriteFile(raw, []byte(strings.Repeat("contents of the disk ", 100_000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(raw, 8<<20); err != nil {
		t.Fatal(err)
	}
	return cryptImage{path: raw, format: "raw"}
}

func TestEncryptRekeyDecrypt(t *testing.T) {
	ctx := context.Background()
	src := plainImage(t)
	for _, format := range []string{"qcow2", "raw"} {
		old, next := []byte("first-passphrase"), []byte("second-passphrase")
		enc := cryptImage{path: filepath.Join(filepath.Dir(src.path), "enc."+format), format: format, pass: old}
		if err := convertCrypt(ctx, src, enc); err != nil {
			t.Fatal(err)
		}
		if raw, _ := os.ReadFile(enc.path); strings.Contains(string(raw), "contents of the disk") {
			t.Fatalf("%s: the disk is readable", format)
		}
		if err := sameContents(ctx, src, enc); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if err := rekeyImage(ctx, enc, old, next); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if err := rekeyImage(ctx, enc, old, next); err != nil { // again, as after an interruption
			t.Fatalf("%s again: %v", format, err)
		}
		if ok, err := enc.opens(ctx, old); ok || err != nil {
			t.Errorf("%s: the old key still opens it (%v)", format, err)
		}
		if ok, err := enc.opens(ctx, next); !ok || err != nil {
			t.Errorf("%s: the new key does not open it (%v)", format, err)
		}
		enc.pass = next
		back := cryptImage{path: filepath.Join(filepath.Dir(src.path), "back."+format), format: "qcow2"}
		if err := convertCrypt(ctx, enc, back); err != nil {
			t.Fatal(err)
		}
		if err := sameContents(ctx, src, back); err != nil {
			t.Errorf("%s: decrypted: %v", format, err)
		}
	}
}

func TestBackupOfEncryptedDisk(t *testing.T) {
	ctx := context.Background()
	src := plainImage(t)
	dir := filepath.Dir(src.path)
	old := DiskKeys
	defer func() { DiskKeys = old }()
	DiskKeys = fakeKeys{[][]byte{[]byte("current"), []byte("earlier")}}
	enc := cryptImage{path: filepath.Join(dir, "enc.qcow2"), format: "qcow2", pass: []byte("earlier")}
	if err := convertCrypt(ctx, src, enc); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, "copy.qcow2")
	if err := copyCrypt(ctx, enc.path, "qcow2", copied, "k"); err != nil {
		t.Fatal(err)
	}
	if err := cryptCheck("k")(ctx, copied); err != nil {
		t.Error(err)
	}
	if err := sameContents(ctx, src, cryptImage{path: copied, format: "qcow2", pass: []byte("current")}); err != nil {
		t.Error(err)
	}
	DiskKeys = fakeKeys{[][]byte{[]byte("other")}}
	if err := copyCrypt(ctx, enc.path, "qcow2", filepath.Join(dir, "no.qcow2"), "k"); err == nil {
		t.Error("a wrong key made a copy")
	}
}

func TestDiskKeyID(t *testing.T) {
	const id = "0a1b2c3d-0000-4000-8000-000000000001"
	var x libvirtxml.Domain
	if err := x.Unmarshal(`<domain><name>web1</name><devices>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/a'>` + encryptionXML(id) + `</source><target dev='vda' bus='virtio'/></disk>
<disk type='file' device='disk'><source file='/b'/><target dev='vdb' bus='virtio'/>` + encryptionXML(id) + `</disk>
<disk type='file' device='disk'><source file='/c'/><target dev='vdc' bus='virtio'/></disk></devices></domain>`); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{id, id, ""} {
		if got := diskKeyID(x.Devices.Disks[i]); got != want {
			t.Errorf("disk %d: %q", i, got)
		}
	}
	if ids := machineKeyIDs(&x); len(ids) != 1 {
		t.Errorf("ids %v", ids)
	}
	if refuseEncrypted(&x, "an export") == nil {
		t.Error("an export was let through")
	}
	d := &x.Devices.Disks[2]
	setDiskImage(d, "/n.qcow2")
	d.Source.Encryption = luks(id)
	doc, err := x.Marshal()
	if err != nil || !strings.Contains(doc, id) || diskKeyID(*d) != id {
		t.Errorf("%v\n%s", err, doc)
	}
	sec, _ := diskSecretXML(id)
	if !strings.Contains(sec, `ephemeral="yes"`) || !strings.Contains(sec, "<volume>virtomir/disk/"+id) {
		t.Error(sec)
	}
}

func TestKeyThatOpens(t *testing.T) {
	ctx := context.Background()
	src := plainImage(t)
	older, now, next := []byte("older-passphrase"), []byte("present-passphrase"), []byte("next-passphrase")
	enc := cryptImage{path: filepath.Join(filepath.Dir(src.path), "enc.qcow2"), format: "qcow2", pass: older}
	if err := convertCrypt(ctx, src, enc); err != nil {
		t.Fatal(err)
	}
	defer func(k DiskKeySource) { DiskKeys = k }(DiskKeys)
	DiskKeys = fakeKeys{[][]byte{now, older, next}}
	d := libvirtxml.DomainDisk{Driver: &libvirtxml.DomainDiskDriver{Type: "qcow2"}, Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: enc.path}}}
	got := keyThatOpens(d, "x", now)
	if string(got) != string(older) {
		t.Fatalf("got %q", got)
	}
	if err := rekeyImage(ctx, enc, got, next); err != nil {
		t.Fatal(err)
	}
	// Run again: the new key is the only one that opens it, and must stay.
	if err := rekeyImage(ctx, enc, keyThatOpens(d, "x", now), next); err != nil {
		t.Fatal(err)
	}
	if ok, err := enc.opens(ctx, next); !ok || err != nil {
		t.Errorf("the disk is lost: %v %v", ok, err)
	}
}
