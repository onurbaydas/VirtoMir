package linstor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeLinstor is a controller with two storage nodes; hv3 has no storage.
type fakeLinstor struct {
	calls  []string
	groups []string
	defs   map[string]map[string]string
	placed [][2]string // resource, node
	fail   string
}

func (f *fakeLinstor) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "linstor" {
		return nil, errors.New("what is " + name)
	}
	line := strings.Join(args, " ")
	if f.fail != "" && strings.HasPrefix(line, f.fail) {
		return nil, errors.New("refused")
	}
	wrap := func(v any) ([]byte, error) { return json.Marshal([]any{v}) }
	type m = map[string]any
	if rest, ok := strings.CutPrefix(line, "-m --output-version v1 "); ok {
		out := []m{}
		switch rest {
		case "node list":
			out = []m{{"name": "hv1"}, {"name": "hv2"}, {"name": "HV3"}}
		case "storage-pool list":
			for _, n := range []string{"hv2", "hv1"} {
				out = append(out, m{"storage_pool_name": "nvme", "node_name": n, "provider_kind": "LVM_THIN", "total_capacity": 1000, "free_capacity": 600})
			}
			out = append(out, m{"storage_pool_name": "DfltDisklessStorPool", "node_name": "hv3", "provider_kind": "DISKLESS"})
		case "resource-group list":
			for _, g := range f.groups {
				out = append(out, m{"name": g})
			}
		case "resource-definition list":
			for n, p := range f.defs {
				out = append(out, m{"name": n, "props": p})
			}
		case "resource list":
			for _, p := range f.placed {
				out = append(out, m{"name": p[0], "node_name": p[1]})
			}
		default:
			return nil, errors.New("unexpected " + rest)
		}
		return wrap(out)
	}
	f.calls = append(f.calls, line)
	switch a := args; a[0] + " " + a[1] {
	case "resource-group create":
		f.groups = append(f.groups, a[2])
	case "resource-group delete":
		f.groups = slices.DeleteFunc(f.groups, func(g string) bool { return g == a[2] })
	case "resource-group spawn-resources":
		f.defs[a[3]] = map[string]string{}
		f.placed = append(f.placed, [2]string{a[3], "hv1"}, [2]string{a[3], "hv2"})
	case "resource-definition set-property":
		f.defs[a[3]]["Aux/"+a[4]] = a[5]
	case "resource-definition delete":
		delete(f.defs, a[2])
	case "resource make-available":
		f.placed = append(f.placed, [2]string{a[3], a[2]})
	}
	return nil, nil
}

func manager(t *testing.T, f *fakeLinstor, node string) *Manager {
	t.Helper()
	old := lookPath
	lookPath = func(string) (string, error) { return "/usr/bin/linstor", nil }
	t.Cleanup(func() { lookPath = old })
	dir := t.TempDir()
	m := &Manager{Runner: f, Log: slog.New(slog.DiscardHandler), Path: filepath.Join(dir, "pools.json"), Base: filepath.Join(dir, "dev"), Tmpfiles: filepath.Join(dir, "tmpfiles.conf"), Node: node}
	if err := m.Open(); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPoolAndVolumes(t *testing.T) {
	f := &fakeLinstor{defs: map[string]map[string]string{}}
	m := manager(t, f, "hv1")
	ctx := t.Context()
	for name, c := range map[string]struct {
		pool, sp string
		copies   int
	}{"a bad name": {"../x", "nvme", 2}, "no such storage": {"fast", "ssd", 2}, "more copies than hosts": {"fast", "nvme", 3}, "no copy": {"fast", "nvme", 0}} {
		if err := m.Add(ctx, c.pool, c.sp, c.copies); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var refreshed []string
	m.Refresh = func(p string) error { refreshed = append(refreshed, p); return nil }
	if err := m.Add(ctx, "fast", "nvme", 2); err != nil {
		t.Fatal(err)
	}
	if !m.Has("fast") || !slices.Contains(f.calls, "resource-group drbd-options --allow-two-primaries yes virtomir-fast") {
		t.Errorf("%v", f.calls)
	}
	if total, free, err := m.Space("fast"); err != nil || total != 1000<<10 || free != 600<<10 {
		t.Errorf("space of two copies: %d %d %v", total, free, err)
	}

	res := ResourceName("fast", "web.img")
	f.defs[res] = map[string]string{"Aux/virtomir/pool": "fast", "Aux/virtomir/volume": "web.img"}
	f.defs["vm-evil"] = map[string]string{"Aux/virtomir/pool": "fast", "Aux/virtomir/volume": "../../etc/passwd"}
	f.defs["other"] = map[string]string{}
	f.placed = [][2]string{{res, "hv2"}, {"vm-evil", "hv1"}}
	if err := m.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(m.Base, "fast", "web.img")
	if dev, err := os.Readlink(link); err != nil || dev != "/dev/drbd/by-res/"+res+"/0" {
		t.Errorf("%s %v", dev, err)
	}
	if f.calls[len(f.calls)-1] != "resource make-available hv1 "+res {
		t.Errorf("this host did not get the device: %v", f.calls)
	}
	if e, _ := os.ReadDir(filepath.Join(m.Base, "fast")); len(e) != 1 {
		t.Errorf("links: %v", e)
	}
	if b, _ := os.ReadFile(m.Tmpfiles); !strings.Contains(string(b), "L "+link+" - - - - /dev/drbd/by-res/"+res+"/0") {
		t.Errorf("nothing makes the links at boot:\n%s", b)
	}
	if !slices.Contains(refreshed, "fast") {
		t.Error("libvirt was not told")
	}

	if err := m.Resize("fast", "web.img", 5<<30+1); err != nil || f.calls[len(f.calls)-1] != "volume-definition set-size "+res+" 0 5242881KiB" {
		t.Errorf("%v %v", err, f.calls)
	}
	if err := m.Resize("fast", "nope", 1); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if err := m.Delete("fast", "web.img"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Error("the link of a deleted volume stays")
	}

	// It is still there after a restart; removing it keeps nothing here.
	again := &Manager{Runner: f, Log: m.Log, Path: m.Path, Base: m.Base}
	if err := again.Open(); err != nil || !again.Has("fast") {
		t.Errorf("after a restart: %v", err)
	}
	if err := m.Remove(ctx, "fast"); err != nil || m.Has("fast") {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.Tmpfiles); !os.IsNotExist(err) {
		t.Error("tmpfiles stays")
	}
}

// A volume that cannot be finished leaves nothing in the cluster.
func TestCreateUndo(t *testing.T) {
	f := &fakeLinstor{defs: map[string]map[string]string{}}
	m := manager(t, f, "hv3")
	if err := m.Add(t.Context(), "fast", "nvme", 2); err != nil {
		t.Fatal(err)
	}
	f.fail = "resource make-available"
	if err := m.Create("fast", "db", 1<<30); err == nil || len(f.defs) != 0 {
		t.Errorf("%v left %v", err, f.defs)
	}
	if err := m.Create("slow", "db", 1<<30); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func TestStatusAndNames(t *testing.T) {
	m := manager(t, &fakeLinstor{}, "hv9")
	st := m.Status(t.Context())
	if !st.Installed || st.ThisNode || len(st.StoragePools) != 1 || !slices.Equal(st.StoragePools[0].Nodes, []string{"hv1", "hv2"}) {
		t.Errorf("%+v", st)
	}
	if err := m.Add(t.Context(), "fast", "nvme", 2); !errors.Is(err, ErrInvalid) {
		t.Errorf("a host outside the cluster: %v", err)
	}
	if ResourceName("p", "a.b") == ResourceName("p", "a-b") {
		t.Error("two volumes with one name")
	}
	if n := ResourceName("p", strings.Repeat("x", 200)); len(n) > 48 {
		t.Errorf("LINSTOR takes at most 48 characters: %d", len(n))
	}
}
