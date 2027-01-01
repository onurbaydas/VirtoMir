package virt

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestLiftDeny(t *testing.T) {
	old, oldReload := apparmorDir, reloadProfile
	defer func() { apparmorDir, reloadProfile = old, oldReload }()
	apparmorDir = t.TempDir()
	var loaded []string
	reloadProfile = func(p string) error { loaded = append(loaded, filepath.Base(p)); return nil }
	c := &Client{log: slog.New(slog.DiscardHandler)}
	c.liftDeny("u-1", "/p/a.qcow2") // no AppArmor here
	f := filepath.Join(apparmorDir, "libvirt-u-1.files")
	const keep = "  \"/p/a.qcow2\" rk,\n  # don't audit writes to readonly files\n"
	const rest = "  deny \"/p/a.qcow2.old\" w,\n  \"/p/b.iso\" r,\n  deny \"/p/b.iso\" w,\n"
	if err := os.WriteFile(f, []byte(keep+"  deny \"/p/a.qcow2\" w,\n"+rest), 0o600); err != nil {
		t.Fatal(err)
	}
	c.liftDeny("u-1", "/p/a.qcow2")
	c.liftDeny("u-1", "/p/a.qcow2")
	if b, _ := os.ReadFile(f); string(b) != keep+rest {
		t.Errorf("%s", b)
	}
	if len(loaded) != 1 || loaded[0] != "libvirt-u-1" {
		t.Errorf("loaded %v", loaded)
	}
}
