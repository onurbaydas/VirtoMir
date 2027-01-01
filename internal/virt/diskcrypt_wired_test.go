package virt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

type awayKeys struct{}

func (awayKeys) DiskKey(context.Context, string) ([]byte, error) { return nil, errors.New("away") }
func (awayKeys) DiskKeys(context.Context, string) ([][]byte, error) {
	return nil, errors.New("away")
}

func TestEncryptedBackupFiles(t *testing.T) {
	ctx, quiet := context.Background(), func(string) {}
	const key = "00000000-0000-4000-8000-000000000001"
	t.Cleanup(func() { DiskKeys = nil })
	src := plainImage(t)
	pass := []byte("first-passphrase")
	DiskKeys = fakeKeys{all: [][]byte{pass}}
	dir := t.TempDir()
	if err := convertCrypt(ctx, src, cryptImage{path: filepath.Join(dir, "vda.qcow2"), format: "qcow2", pass: pass}); err != nil {
		t.Fatal(err)
	}
	b := Backup{Disks: []BackupDisk{{Target: "vda", File: "vda.qcow2", KeyID: key}}}
	if err := verifyBackupFiles(ctx, dir, &b, true, quiet); err != nil {
		t.Fatal(err)
	}
	DiskKeys = awayKeys{}
	if err := verifyBackupFiles(ctx, dir, &b, false, quiet); err != nil || b.CheckError != "" {
		t.Errorf("a key service that is away makes the backup look damaged: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "vda.qcow2"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteAt([]byte("x"), 3<<20)
	_ = f.Close()
	if verifyBackupFiles(ctx, dir, &b, false, quiet) == nil {
		t.Error("a changed encrypted backup passes while the key is away")
	}
	fresh := Backup{Disks: []BackupDisk{{Target: "vda", File: "vda.qcow2", KeyID: key}}}
	if verifyBackupFiles(ctx, dir, &fresh, true, quiet) == nil {
		t.Error("a new backup passes without its key")
	}
	if _, err := backupChains(ctx, dir, b); err == nil {
		t.Error("a machine could be started from an encrypted backup")
	}
	if doc := backupXML("/b", b.Disks); !strings.Contains(doc, "<target file='/b/vda.qcow2'><encryption format='luks'>") || !strings.Contains(doc, key) {
		t.Errorf("the live backup is written readable: %s", doc)
	}
	if _, err := (&Client{}).openDisks(ctx, nil, libvirt.Domain{}, []libvirtxml.DomainDisk{{Target: &libvirtxml.DomainDiskTarget{Dev: "vda"}, Encryption: luks(key)}}, "", nil); err == nil {
		t.Error("an encrypted disk is handed out readable")
	}
}
