package energy

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, root, name, text string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestProbe(t *testing.T) {
	root := t.TempDir()
	zone := func(z, name, uj string) {
		write(t, root, "sys/class/powercap/"+z+"/name", name)
		write(t, root, "sys/class/powercap/"+z+"/energy_uj", uj)
		write(t, root, "sys/class/powercap/"+z+"/max_energy_range_uj", "1000000000")
	}
	zone("intel-rapl:0", "package-0", "990000000")
	zone("intel-rapl:0:0", "core", "1")
	zone("intel-rapl:0:1", "dram", "0")
	zone("intel-rapl-mmio:0", "package-0", "0") // the same processor once more
	answer, fail := "", error(errors.New("no BMC"))
	p := &Probe{Root: root, GPUs: func() float64 { return 50 }, Run: func(context.Context, string, ...string) (string, error) { return answer, fail }}
	now := time.Unix(1e9, 0)
	if r := p.Read(t.Context(), now); r.Source != "" {
		t.Errorf("one look at a counter says nothing: %+v", r)
	}
	zone("intel-rapl:0", "package-0", "590000000") // 600 J in 10 s, past its end
	zone("intel-rapl:0:0", "core", "500000000")
	zone("intel-rapl:0:1", "dram", "100000000")
	zone("intel-rapl-mmio:0", "package-0", "500000000")
	now = now.Add(10 * time.Second)
	if r := p.Read(t.Context(), now); r.Source != FromParts || !near(r.Watts, 60+10+50) || r.Whole() {
		t.Errorf("parts: %+v", r)
	}
	// The sensor for the board counts more than the processor alone.
	zone("intel-rapl:1", "psys", "0")
	now = now.Add(10 * time.Second)
	p.Read(t.Context(), now)
	zone("intel-rapl:1", "psys", "900000000")
	now = now.Add(10 * time.Second)
	if r := p.Read(t.Context(), now); r.Source != FromPlatform || !near(r.Watts, 90) {
		t.Errorf("platform: %+v", r)
	}
	write(t, root, "sys/class/hwmon/hwmon3/name", "power_meter")
	write(t, root, "sys/class/hwmon/hwmon3/power1_average", "180000000")
	if r := p.Read(t.Context(), now.Add(time.Second)); r.Source != FromMeter || !near(r.Watts, 180) {
		t.Errorf("meter: %+v", r)
	}
	write(t, root, "dev/ipmi0", "")
	fail, answer = nil, "    Instantaneous power reading:                   220 Watts\n    Minimum during sampling period:                  4 Watts\n"
	if r := p.Read(t.Context(), now.Add(2*time.Second)); r.Source != FromBMC || !near(r.Watts, 220) {
		t.Errorf("BMC: %+v", r)
	}
	answer = "    Instantaneous power reading:                     0 Watts\n"
	if r := p.Read(t.Context(), now.Add(3*time.Second)); r.Source != FromMeter {
		t.Errorf("a BMC that says 0 cannot measure: %+v", r)
	}
}

func TestMeter(t *testing.T) {
	dir := t.TempDir()
	m := NewMeter(dir)
	now := time.Date(2027, 1, 31, 23, 0, 0, 0, time.UTC)
	step := func(w float64, src string, l Load) {
		t.Helper()
		now = now.Add(time.Minute)
		if err := m.Step(now, Reading{w, src}, HostWatts{}, l); err != nil {
			t.Fatal(err)
		}
	}
	step(100, FromBMC, Load{CPUs: 8, MemKiB: 100}) // the first step has no time behind it
	step(100, FromBMC, Load{CPUs: 8, MemKiB: 100})
	busy := Load{CPUPct: 50, CPUs: 8, MemKiB: 100, Machines: []MachineLoad{{"a", "web", 3, 40}, {"b", "db", 0, 10}}}
	step(300, FromBMC, busy)
	// 100 W idle by memory, 200 W of load by CPU time: a has 3 of the 4 busy CPUs.
	n := m.Current()
	if !near(n.Machines["a"], 40+150) || !near(n.Machines["b"], 10) {
		t.Errorf("split: %+v", n.Machines)
	}
	// A day's low from the BMC says nothing about a reading of the processor alone.
	step(20, FromParts, busy)
	if n = m.Current(); !near(n.Machines["a"], 8) {
		t.Errorf("other source: %+v", n.Machines)
	}
	// Two hours off are not counted.
	now = now.Add(2 * time.Hour)
	step(300, FromBMC, busy)
	step(300, FromBMC, busy)
	if n = m.Current(); !near(n.Machines["a"], 190) {
		t.Errorf("the low of last month: %+v", n.Machines)
	}
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	m = NewMeter(dir)
	step(300, FromBMC, busy)
	step(300, FromBMC, busy)
	if got := m.Months(); len(got) != 2 || got[0] != "2027-02" {
		t.Errorf("months %v", got)
	}
	jan, names, err := m.Month("2027-01")
	if err != nil || len(jan) != 1 || !near(jan[0].Wh, 420.0/60) || jan[0].LowW != 100 || jan[0].HighW != 300 || names["a"] != "web" {
		t.Errorf("January %+v %v %v", jan, names, err)
	}
	feb, _, err := m.Month("2027-02")
	if err != nil || len(feb) != 1 || !near(feb[0].Wh, 10) || !near(feb[0].Machines["a"], 190.0/30) || !near(feb[0].Minutes, 2) {
		t.Errorf("February %+v %v", feb, err)
	}
	if _, _, err := m.Month("../x"); err == nil {
		t.Error("not a month")
	}

	// Entered values stand in where no sensor covers the host, and only there.
	known := HostWatts{Idle: 60, Full: 200}
	_ = m.Step(now.Add(time.Minute), Reading{30, FromParts}, known, Load{CPUPct: 50, CPUs: 8, MemKiB: 100, Machines: []MachineLoad{{"a", "web", 4, 0}}})
	if n := m.Current(); n.Source != FromEstimate || !near(n.Watts, 130) || !near(n.Machines["a"], 70) {
		t.Errorf("estimate %+v", n)
	}
	_ = m.Step(now.Add(2*time.Minute), Reading{90, FromBMC}, known, Load{CPUPct: 50, CPUs: 8})
	if n := m.Current(); n.Source != FromBMC {
		t.Errorf("a sensor beats an estimate: %+v", n)
	}
	_ = m.Step(now.Add(3*time.Minute), Reading{}, HostWatts{}, Load{})
	if n := m.Current(); n.Source != "" || n.Watts != 0 {
		t.Errorf("nothing to read: %+v", n)
	}
}

func TestSettings(t *testing.T) {
	s := Settings{Country: "TUR", Hosts: map[string]HostWatts{"a": {}, "b": {50, 200}}}
	if err := Check(&s); err != nil || s.Currency != "EUR" || s.Overhead != 1 || len(s.Hosts) != 1 || s.Grams() < 100 {
		t.Errorf("%+v %v", s, err)
	}
	s.GramsPerKWh = 12
	if s.Grams() != 12 {
		t.Error("an entered value beats the country's")
	}
	for _, bad := range []Settings{{PricePerKWh: -1}, {Currency: "euro"}, {Overhead: 0.5}, {Country: "XXX"}, {GramsPerKWh: 1e5}, {PricePerKWh: math.NaN()},
		{Hosts: map[string]HostWatts{"a": {Idle: 200, Full: 50}}}, {Hosts: map[string]HostWatts{"a": {Full: 50}}}} {
		if Check(&bad) == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}
