package profile

import (
	"slices"
	"testing"

	"github.com/onurbaydas/virtomir/internal/virt"
)

func TestValidate(t *testing.T) {
	ok := Profile{ID: "web", Name: "Web", VCPUs: 2, MemoryMiB: 2048, Networks: []Net{{Name: "lan", Network: "default"}}, Disks: []Disk{{Name: "data", Pool: "p", SizeGiB: 5}},
		CloudInit: &CloudInit{SSHKeys: []string{"ssh-ed25519 AAAA me"}}, HA: &HA{Enabled: true, Priority: "high"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(p *Profile){
		"id":            func(p *Profile) { p.ID = "a_b" },
		"name":          func(p *Profile) { p.Name = " " },
		"memory":        func(p *Profile) { p.MemoryMiB = 10 },
		"weight":        func(p *Profile) { p.CPUWeight = 1 },
		"priority":      func(p *Profile) { p.HA = &HA{Priority: "urgent"} },
		"two networks":  func(p *Profile) { p.Networks = []Net{{Name: "lan", Network: "a", Bridge: "b"}} },
		"same name":     func(p *Profile) { p.Networks = append(slices.Clone(p.Networks), p.Networks[0]) },
		"disk size":     func(p *Profile) { p.Disks = []Disk{{Name: "d1", Pool: "p"}} },
		"key injection": func(p *Profile) { p.CloudInit = &CloudInit{SSHKeys: []string{"ssh-rsa AAAA\nruncmd: x"}} },
	} {
		p := ok
		f(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAliasBothWays(t *testing.T) {
	if id, kind, name, ok := ParseAlias(Alias("web-1", "net", "lan-2")); !ok || id != "web-1" || kind != "net" || name != "lan-2" {
		t.Error(id, kind, name, ok)
	}
	for _, s := range []string{"ua-mine", "net0", "ua-profile_x_net"} {
		if _, _, _, ok := ParseAlias(s); ok {
			t.Errorf("%s is no profile's device", s)
		}
	}
}

func TestMergeAndSettings(t *testing.T) {
	yes, no := true, false
	m := Merge([]Profile{
		{VCPUs: 2, MemoryMiB: 1024, Autostart: &yes, CloudInit: &CloudInit{User: "a", Packages: []string{"vim"}}},
		{VCPUs: 8, Autostart: &no, CloudInit: &CloudInit{Packages: []string{"vim", " nginx "}}},
	})
	if m.VCPUs != 8 || m.MemoryMiB != 1024 || *m.Autostart || m.CloudInit.User != "a" || !slices.Equal(m.CloudInit.Packages, []string{"vim", "nginx"}) {
		t.Errorf("%+v %+v", m, m.CloudInit)
	}
	s := m.Settings(virt.Settings{VCPUs: 1, MaxVCPUs: 4, Sockets: 1, Cores: 2, Threads: 2, MemoryMiB: 512, CurrentMemoryMiB: 512, CPUWeight: 7})
	if s.VCPUs != 8 || s.MaxVCPUs != 8 || s.Cores != 8 || s.Threads != 1 || s.MemoryMiB != 1024 || s.CurrentMemoryMiB != 1024 || s.CPUWeight != 7 {
		t.Errorf("%+v", s)
	}
	if s := (Profile{VCPUs: 2}).Settings(virt.Settings{VCPUs: 1, MaxVCPUs: 4, Sockets: 1, Cores: 2, Threads: 2}); s.MaxVCPUs != 4 || s.Threads != 2 {
		t.Errorf("the topology changed without need: %+v", s)
	}
}
