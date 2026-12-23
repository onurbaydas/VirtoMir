package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type pickyBackend struct {
	fakeBackend
	pools []virt.Pool
}

var errPlace = errors.New("not there")

func (*pickyBackend) CheckPool(string, string) (string, error) { return "", errPlace }
func (b *pickyBackend) ListPools() ([]virt.Pool, error)        { return b.pools, nil }

// A refused place must not have been written to.
func TestBtrfsPoolChecksThePlaceFirst(t *testing.T) {
	s := &Server{backend: &pickyBackend{}}
	at := filepath.Join(t.TempDir(), "a", "b")
	if err := s.createBtrfsPool(t.Context(), virt.PoolSpec{Name: "x", Path: at}); !errors.Is(err, errPlace) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(at)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a folder was made: %v", err)
	}
}

func TestBundleDir(t *testing.T) {
	s := &Server{backend: &pickyBackend{pools: []virt.Pool{{Path: "/srv/vms/"}}}}
	for address, want := range map[string]string{
		"/srv/vms/" + bundlePrefix + "1":        "/srv/vms/" + bundlePrefix + "1",
		"/srv/vms/x/../" + bundlePrefix + "1/":  "/srv/vms/" + bundlePrefix + "1",
		"/srv/vms/web":                          "",
		"/etc/" + bundlePrefix + "1":            "",
		"/srv/vms/" + bundlePrefix + "1/../../": "",
		"/srv/vms/" + bundlePrefix + "1/deeper": "",
		"":                                      "",
	} {
		if got := s.bundleDir(address); got != want {
			t.Errorf("%q: %q, want %q", address, got, want)
		}
	}
}
