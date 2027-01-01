package diagnose

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/insights"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/virt"
)

var now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func calm() Subject {
	return Subject{UUID: "u1", Name: "web", State: "running", NamePeers: true,
		Config: Config{KVM: true, VCPUs: 4, MaxVCPUs: 4, MemKiB: 8 << 20, CurKiB: 8 << 20, Balloon: true, Pinning: map[int]string{},
			Disks: []DiskConfig{{Target: "vda", Bus: "virtio", Path: "/data/web.qcow2", Chain: 1}},
			NICs:  []NICConfig{{MAC: "52:54:00:00:00:01", Model: "virtio", Network: "default", Dev: "vnet0"}}},
		Load: Load{Samples: 60, CPU: 10, VCPU: []float64{10, 10, 10, 10}, Disks: map[string]DiskLoad{"vda": {ReadBps: 1 << 20, ReadIOPS: 50, LatencyMs: 0.4}},
			NICs: map[string]NICLoad{"vnet0": {RxBps: 1000}}, GuestUsed: 2 << 20, GuestOf: 8 << 20},
		Host: Host{CPUs: 16, VCPUs: 12, Load: HostLoad{Samples: 60, CPU: 20, MemKiB: 64 << 20, UsedKiB: 20 << 20}, Sample: Sample{Known: true},
			Pools: []Pool{{Name: "default", Type: "dir", Path: "/data", Active: true, Fills: true, CapacityBytes: 100 << 30, FreeBytes: 50 << 30}}}}
}

func TestForMachine(t *testing.T) {
	neighbour := Peer{UUID: "u2", Name: "backup-box", VCPUs: 4, Load: Load{CPU: 80, Disks: map[string]DiskLoad{"vda": {WriteBps: 200 << 20, WriteIOPS: 900}}},
		Config: Config{Disks: []DiskConfig{{Target: "vda", Path: "/data/b.qcow2"}}, Pinning: map[int]string{0: "2-3"}}}
	cases := []struct {
		name   string
		change func(*Subject)
		code   string // "" = nothing found
		action string
	}{
		{"calm", func(*Subject) {}, "", ""},
		{"no kvm", func(s *Subject) { s.Config.KVM = false }, "no-kvm", "link"},
		{"waits for a processor", func(s *Subject) { s.Host.Sample.Waiting = 25 }, "cpu-wait", "link"},
		{"own cpu limit", func(s *Subject) { s.Config.CPULimit, s.Load.CPU = 50, 49 }, "cpu-limit", "settings"},
		{"busy itself", func(s *Subject) { s.Load.CPU = 97 }, "cpu-full", "link"},
		{"busy itself, more to give", func(s *Subject) { s.Load.CPU, s.Config.MaxVCPUs = 97, 8 }, "cpu-full", "settings"},
		{"one thread", func(s *Subject) { s.Load.CPU, s.Load.VCPU = 26, []float64{99, 2, 2, 1} }, "one-thread", ""},
		{"pinned together", func(s *Subject) {
			s.Config.Pinning, s.Peers, s.Host.Sample.Waiting = map[int]string{0: "0-2"}, []Peer{neighbour}, 30
		}, "pinning", "link"},
		{"pinned together but idle", func(s *Subject) { s.Config.Pinning, s.Peers = map[int]string{0: "0-2"}, []Peer{neighbour} }, "", ""},
		{"ballooned", func(s *Subject) { s.Config.CurKiB, s.Load.GuestOf, s.Load.GuestUsed = 2<<20, 2<<20, 2<<20 }, "balloon", "settings"},
		{"ballooned on a full host", func(s *Subject) {
			s.Config.CurKiB, s.Load.GuestOf, s.Load.GuestUsed, s.Host.Load.UsedKiB = 2<<20, 2<<20, 2<<20, 62<<20
		}, "balloon", ""},
		{"memory full", func(s *Subject) { s.Load.GuestUsed = 8 << 20 }, "memory-full", "link"},
		{"swapped by the host", func(s *Subject) { s.Host.Sample.SwappedKiB, s.Host.Sample.SwapIn = 1<<20, 900 }, "host-swap", "link"},
		{"own disk limit", func(s *Subject) { s.Config.Disks[0].Tune = &virt.DiskIoTune{TotalIopsSec: 52} }, "disk-limit", "call"},
		{"pool full", func(s *Subject) { s.Host.Pools[0].FreeBytes = 1 << 28 }, "pool-full", "link"},
		{"slow storage", func(s *Subject) { slowed(s) }, "disk-slow", "link"},
		{"noisy neighbour", func(s *Subject) { slowed(s); s.Peers = []Peer{neighbour} }, "noisy-neighbour", "link"},
		{"emulated disk", func(s *Subject) { slowed(s); s.Config.Disks[0].Bus = "ide" }, "disk-bus", "link"},
		{"cache mode", func(s *Subject) { slowed(s); s.Config.Disks[0].Cache = "directsync" }, "disk-cache", "link"},
		{"snapshot chain", func(s *Subject) { slowed(s); s.Config.Disks[0].Chain = 9 }, "snapshot-chain", "link"},
		{"backup now", func(s *Subject) { slowed(s); s.Host.Jobs = []Job{{"backup", "Automatic backup"}} }, "job", "link"},
		{"adapter limit", func(s *Subject) { s.Config.NICs[0].InMbps = 100; s.Load.NICs["vnet0"] = NICLoad{RxBps: 12.4e6} }, "nic-limit", "call"},
		{"emulated adapter", func(s *Subject) { s.Config.NICs[0].Model = "e1000e"; s.Load.NICs["vnet0"] = NICLoad{RxBps: 60e6} }, "nic-model", "link"},
		{"uplink", func(s *Subject) { s.Host.Sample.Links = []Link{{"eth0", 1000, 1000, 122e6}} }, "link-full", "link"},
		{"changed before", func(s *Subject) {
			s.UsualCPU = Usual{Median: 3, Since: now.Add(-time.Hour)}
			s.Changes = []Change{{Time: now.Add(-70 * time.Minute), User: "ada"}, {Time: now.Add(-9 * time.Hour)}}
		}, "change-before", "link"},
		{"paused by its storage", func(s *Subject) { s.State, s.Why = "paused", "ioerror" }, "paused-storage", "link"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := calm()
			c.change(&s)
			a := ForMachine(s, now)
			if c.code == "" {
				if a.State != "nothing" || len(a.Causes) != 0 {
					t.Fatalf("state %s, causes %+v", a.State, a.Causes)
				}
				return
			}
			if a.State != "found" || len(a.Causes) == 0 || a.Causes[0].Code != c.code {
				t.Fatalf("state %s, causes %+v", a.State, a.Causes)
			}
			kind := ""
			if x := a.Causes[0].Action; x != nil {
				kind = x.Kind
			}
			if kind != c.action {
				t.Errorf("action %q, want %q", kind, c.action)
			}
		})
	}
}

func slowed(s *Subject) {
	s.Load.Disks["vda"] = DiskLoad{ReadBps: 1 << 20, WriteBps: 1 << 20, ReadIOPS: 40, WriteIOPS: 40, LatencyMs: 85}
}

func TestSlowSettingsAreOnlyHintsWithoutASlowDisk(t *testing.T) {
	s := calm()
	s.Config.Disks[0].Bus, s.Config.Disks[0].Chain = "sata", 6
	a := ForMachine(s, now)
	if a.State != "nothing" || len(a.Hints) != 2 {
		t.Fatalf("%s %+v", a.State, a.Hints)
	}
}

func TestOffAndNamesOfOthers(t *testing.T) {
	s := calm()
	s.State = "shutoff"
	if a := ForMachine(s, now); a.State != "off" || len(a.Causes) != 0 {
		t.Fatalf("%+v", a)
	}
	s = calm()
	slowed(&s)
	s.NamePeers = false
	s.Peers = []Peer{{UUID: "u2", Name: "secret-name", Load: Load{Disks: map[string]DiskLoad{"vda": {WriteBps: 1 << 30}}}, Config: Config{Disks: []DiskConfig{{Target: "vda", Pool: "default"}}}}}
	a := ForMachine(s, now)
	if a.Causes[0].Code != "noisy-neighbour" || a.Causes[0].Action != nil || a.Causes[0].Cause.V["name"] != "—" {
		t.Fatalf("%+v", a.Causes[0])
	}
}

func TestForHost(t *testing.T) {
	h := calm().Host
	busy := []Peer{{UUID: "a", Name: "small", VCPUs: 1, Load: Load{CPU: 100}}, {UUID: "b", Name: "build", VCPUs: 12, Load: Load{CPU: 99}}}
	if a := ForHost(h, busy, nil, Usual{}, now); a.State != "nothing" {
		t.Fatalf("%+v", a.Causes)
	}
	h.Load.CPU = 92
	a := ForHost(h, busy, nil, Usual{}, now)
	if a.Causes[0].Code != "noisy-cpu" || a.Causes[0].Cause.String() != "build alone uses 74 % of the host's processors." {
		t.Fatalf("%+v %s", a.Causes[0], a.Causes[0].Cause)
	}
	h.Load.CPU, h.Sample.SwapIn, h.Sample.StallIO = 10, 500, 40
	if a = ForHost(h, nil, nil, Usual{}, now); len(a.Causes) != 2 || a.Causes[0].Code != "host-memory" || a.Causes[1].Code != "host-disk" {
		t.Fatalf("%+v", a.Causes)
	}
}

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig(`<domain type='kvm'><name>x</name><memory unit='MiB'>4096</memory><currentMemory unit='KiB'>2097152</currentMemory>
<vcpu current='2'>4</vcpu><cputune><vcpupin vcpu='0' cpuset='2-3'/><period>100000</period><quota>50000</quota></cputune>
<devices><disk type='file' device='disk'><driver name='qemu' type='qcow2' cache='writethrough'/><source file='/data/x.snap2'/>
<backingStore type='file'><format type='qcow2'/><source file='/data/x.snap1'/><backingStore type='file'><format type='qcow2'/><source file='/data/x.qcow2'/><backingStore/></backingStore></backingStore>
<target dev='sda' bus='sata'/><iotune><total_iops_sec>500</total_iops_sec></iotune></disk>
<disk type='network' device='disk'><source protocol='rbd' name='vms/x'/><target dev='vdb' bus='virtio'/></disk>
<interface type='network'><mac address='52:54:00:AA:00:01'/><source network='default' bridge='virbr0'/><target dev='vnet3'/><model type='e1000e'/><bandwidth><inbound average='12207'/></bandwidth></interface>
<memballoon model='virtio'/></devices></domain>`)
	if err != nil {
		t.Fatal(err)
	}
	if !c.KVM || c.VCPUs != 2 || c.MaxVCPUs != 4 || c.CPULimit != 50 || c.Pinning[0] != "2-3" || c.MemKiB != 4<<20 || c.CurKiB != 2<<20 || !c.Balloon {
		t.Errorf("%+v", c)
	}
	d := c.Disks[0]
	if d.Chain != 3 || d.Bus != "sata" || d.Cache != "writethrough" || d.Tune == nil || d.Tune.TotalIopsSec != 500 {
		t.Errorf("%+v", d)
	}
	pools := []Pool{{Name: "root", Path: "/"}, {Name: "data", Path: "/data"}, {Name: "ceph", Type: "rbd", Source: "vms"}}
	if d.PoolOf(pools) != "data" || c.Disks[1].PoolOf(pools) != "ceph" {
		t.Errorf("pools %q %q", d.PoolOf(pools), c.Disks[1].PoolOf(pools))
	}
	if n := c.NICs[0]; n.MAC != "52:54:00:aa:00:01" || n.InMbps != 100 || n.Dev != "vnet3" || n.Network != "default" {
		t.Errorf("%+v", n)
	}
	if s := CPUSet("0-3,8,^2"); len(s) != 4 || s[2] || !s[8] {
		t.Errorf("%v", s)
	}
}

func TestAverageAndUsual(t *testing.T) {
	snap := func(lat float64) live.Snapshot {
		d := live.DomainLive{Domain: virt.Domain{UUID: "u"}, CPUPercent: 50, Disks: []live.DiskLive{{Name: "vda", ReadIops: 10, ReadLatencyMs: lat}}}
		return live.Snapshot{Connected: true, Host: live.HostLive{CPUPercent: 40, MemTotalKiB: 100, MemUsedKiB: 25}, Domains: []live.DomainLive{d}}
	}
	h, m := Average([]live.Snapshot{snap(10), snap(30), {Connected: false}})
	if h.CPU != 40 || h.Mem() != 25 || h.Samples != 2 || m["u"].CPU != 50 || m["u"].Disks["vda"].LatencyMs != 20 {
		t.Fatalf("%+v %+v", h, m)
	}
	var pts []insights.Point
	for i := 600; i >= 0; i-- {
		v := 5.0
		if i <= 42 && i != 20 { // busy for 42 minutes with one dip
			v = 90
		}
		pts = append(pts, insights.Point{T: now.Add(-time.Duration(i) * time.Minute), V: v})
	}
	if u := UsualOf(pts, 20, now); u.Median != 5 || !u.Since.Equal(now.Add(-42*time.Minute)) {
		t.Fatalf("%+v", u)
	}
	if u := UsualOf(pts[:500], 20, now); !u.Since.IsZero() {
		t.Fatalf("%+v", u)
	}
}

func TestProbe(t *testing.T) {
	root := t.TempDir()
	put := func(file, text string) {
		p := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const id = "11111111-2222-3333-4444-555555555555"
	put("proc/77/cmdline", "qemu-system-x86_64\x00-name\x00web\x00-uuid\x00"+id+"\x00")
	put("proc/77/status", "Name:\tqemu\nVmSwap:\t  2048 kB\n")
	put("proc/77/task/77/comm", "qemu-system-x86\n")
	put("proc/77/task/77/schedstat", "1 999999999999 1\n")
	put("proc/77/task/78/comm", "CPU 0/KVM\n")
	put("proc/77/task/78/schedstat", "1000 0 1\n")
	put("proc/vmstat", "pswpin 100\npswpout 5\n")
	put("proc/pressure/io", "some avg10=12.50 avg60=1.00 avg300=0.00 total=1\nfull avg10=1.00 avg60=0 avg300=0 total=1\n")
	put("sys/class/net/eth0/device/x", "")
	put("sys/class/net/eth0/speed", "1000\n")
	put("sys/class/net/eth0/operstate", "up\n")
	put("sys/class/net/eth0/statistics/rx_bytes", "0\n")
	put("sys/class/net/eth0/statistics/tx_bytes", "0\n")
	put("sys/class/net/virbr0/speed", "1000\n")
	go func() {
		time.Sleep(60 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(root, "proc/77/task/78/schedstat"), []byte("2000 100000000 2\n"), 0o644)
		_ = os.WriteFile(filepath.Join(root, "proc/vmstat"), []byte("pswpin 200\npswpout 5\n"), 0o644)
	}()
	s := Probe{Root: root, Wait: 200 * time.Millisecond}.Look(context.Background(), id)
	if !s.Known || s.Waiting < 25 || s.Waiting > 51 || s.SwappedKiB != 2048 || s.SwapIn < 200 || s.SwapOut != 0 || s.StallIO != 12.5 || len(s.Links) != 1 {
		t.Fatalf("%+v", s)
	}
	if s := (Probe{Root: t.TempDir(), Wait: time.Millisecond}).Look(context.Background(), id); s.Known || len(s.Links) != 0 {
		t.Fatalf("%+v", s)
	}
}
