package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/profile"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// profiledBackend is one switched-off machine that remembers what is done to it.
type profiledBackend struct {
	fakeBackend
	set virt.Settings
	ids []string
	n   int
}

func (b *profiledBackend) GetSettings(string) (virt.SettingsView, error) {
	return virt.SettingsView{Settings: b.set}, nil
}

func (b *profiledBackend) SaveSettings(_ string, s virt.Settings) (virt.SaveResult, error) {
	b.set = s
	return virt.SaveResult{}, nil
}

func (b *profiledBackend) SetAutostart(_ string, on bool) error { b.detail.Autostart = on; return nil }

func (b *profiledBackend) SetProfiles(_ string, ids []string) error { b.ids = ids; return nil }

func (b *profiledBackend) AttachInterface(_ string, n virt.NICSpec) error {
	b.detail.Devices = append(b.detail.Devices, virt.Device{Alias: n.Alias, MAC: n.MAC,
		Props: []virt.Prop{{Label: "Connected to", Value: "Virtual network " + n.Network}}})
	return nil
}

func (b *profiledBackend) AttachDisk(_ string, d virt.DiskSpec) (string, error) {
	b.n++
	b.detail.Devices = append(b.detail.Devices, virt.Device{Alias: d.Alias})
	return "vdb", nil
}

func (b *profiledBackend) DetachDevice(_ string, ref virt.DeviceRef) (virt.DeviceResult, error) {
	b.detail.Devices = slices.DeleteFunc(b.detail.Devices, func(d virt.Device) bool { return d.MAC != "" && d.MAC == ref.MAC })
	return virt.DeviceResult{}, nil
}

func kinds(ch []ProfileChange) string {
	var out []string
	for _, c := range ch {
		out = append(out, c.Kind)
	}
	return strings.Join(out, " ")
}

func TestProfilesOnAMachine(t *testing.T) {
	store, err := profile.Open(t.TempDir() + "/profiles.json")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	web := profile.Profile{ID: "web", Name: "Web", VCPUs: 2, MemoryMiB: 2048, Autostart: &yes,
		Networks: []profile.Net{{Name: "lan", Network: "default"}}, Disks: []profile.Disk{{Name: "data", Pool: "default", SizeGiB: 10}}}
	small := profile.Profile{ID: "small", Name: "Small", MemoryMiB: 512}
	for _, p := range []profile.Profile{web, small} {
		if err := store.Create(p); err != nil {
			t.Fatal(err)
		}
	}
	b := &profiledBackend{set: virt.Settings{VCPUs: 1, MaxVCPUs: 1, MemoryMiB: 1024, CurrentMemoryMiB: 1024}}
	b.detail.UUID, b.detail.State = "u1", virt.StateShutoff
	s := &Server{backend: b, profiles: store}

	res, err := s.setProfiles("u1", []string{"web", "small"})
	if err != nil || res.failed() != nil {
		t.Fatal(err, res.Errors)
	}
	if got := kinds(res.Changes); got != "vcpus memory autostart network disk" {
		t.Errorf("changes: %s", got)
	}
	// The one given last wins where two set the same thing.
	if b.set.VCPUs != 2 || b.set.MemoryMiB != 512 || !b.detail.Autostart || !slices.Equal(b.ids, []string{"web", "small"}) {
		t.Errorf("machine: %+v, %v", b.set, b.ids)
	}
	if res, _ = s.setProfiles("u1", []string{"web", "small"}); len(res.Changes) != 0 {
		t.Errorf("a second time changes %+v", res.Changes)
	}
	// Without the profile its adapter goes, and its disk stays: there may be data on it.
	res, _ = s.setProfiles("u1", []string{"small"})
	if got := kinds(res.Changes); got != "networkRemoved" || len(b.detail.Devices) != 1 || b.n != 1 {
		t.Errorf("changes: %s, devices %+v", got, b.detail.Devices)
	}
	if _, err := s.setProfiles("u1", []string{"nope"}); err == nil {
		t.Error("an unknown profile was taken")
	}
	b.detail.Kind = "container"
	if _, err := s.setProfiles("u1", []string{"small"}); err == nil {
		t.Error("a container took a profile")
	}
}
