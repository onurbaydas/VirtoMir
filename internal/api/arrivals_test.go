//go:build unix

package api

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// A disk made for a machine that never arrived goes, and nothing else does.
func TestLeftoversOfMachinesThatNeverArrived(t *testing.T) {
	state, pool := t.TempDir(), t.TempDir()
	disk := func(n string) string { return filepath.Join(pool, n) }
	write := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	there := func(p string) bool { _, err := os.Stat(p); return err == nil }
	var here []virt.Domain
	var broken error
	domains := func() ([]virt.Domain, error) { return here, broken }
	open := func() *arrivals { return openArrivals(state, slog.New(slog.DiscardHandler)) }

	a := open()
	write(disk("users.qcow2"), "was here before")
	a.expect("web", []string{disk("web.qcow2"), disk("users.qcow2")})
	write(disk("web.qcow2"), "half a disk")
	a.sweep(domains, os.Remove)
	if !there(disk("web.qcow2")) {
		t.Fatal("removed while it was being made")
	}
	a.prepared("web")

	a = open() // this host restarted
	here = []virt.Domain{{Name: "web"}}
	a.sweep(domains, os.Remove)
	here, broken = nil, errors.New("no libvirt")
	a.sweep(domains, os.Remove)
	if !there(disk("web.qcow2")) {
		t.Fatal("removed while the machine is here, or nobody knows")
	}
	broken = nil
	a.sweep(domains, os.Remove)
	if there(disk("web.qcow2")) || !there(disk("users.qcow2")) {
		t.Fatal("the leftover stays, or a file of the user went")
	}
	if len(a.list) != 0 || len(open().list) != 0 {
		t.Error("not forgotten")
	}

	// It arrived: its disks are nobody's leftovers, even after the machine is deleted here.
	a.expect("db", []string{disk("db.qcow2")})
	write(disk("db.qcow2"), "a whole disk")
	a.prepared("db")
	if err := a.arrived("db"); err != nil {
		t.Fatal(err)
	}
	open().sweep(domains, os.Remove)
	if !there(disk("db.qcow2")) {
		t.Error("removed the disk of a machine that arrived")
	}

	// Somebody put another file there since.
	a.expect("mail", []string{disk("mail.qcow2")})
	write(disk("mail.qcow2"), "half a disk")
	a.prepared("mail")
	write(disk("other"), "theirs")
	if err := os.Rename(disk("other"), disk("mail.qcow2")); err != nil {
		t.Fatal(err)
	}
	a.sweep(domains, os.Remove)
	if !there(disk("mail.qcow2")) {
		t.Error("removed another file at the same path")
	}
}

func TestOwnDisks(t *testing.T) {
	xml := `<domain><name>web</name><devices>
<disk type="file" device="disk"><source file="/p/a.qcow2"/><target dev="vda"/></disk>
<disk type="file" device="disk"><source file="/p/shared.qcow2"/><target dev="vdb"/></disk>
<disk type="file" device="disk"><source file="/p/../etc/passwd"/><target dev="vdc"/></disk>
<disk type="file" device="cdrom"><target dev="sda"/></disk></devices></domain>`
	if got := ownDisks(xml, []string{"vda", "vdc", "sda"}); !slices.Equal(got, []string{"/p/a.qcow2"}) {
		t.Errorf("%v", got)
	}
}
