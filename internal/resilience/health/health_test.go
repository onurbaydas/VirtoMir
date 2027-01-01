package health

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

const ataDisk = `{"device":{"name":"/dev/sda"},"model_name":"WDC WD40","serial_number":"WD-1","rotation_rate":5400,"smart_status":{"passed":true},
 "temperature":{"current":34},"ata_smart_attributes":{"table":[
 {"id":5,"value":200,"thresh":140,"raw":{"value":8}},{"id":187,"value":100,"raw":{"value":0}},{"id":188,"value":100,"raw":{"value":4295032833}},
 {"id":197,"value":200,"raw":{"value":2}},{"id":198,"value":100,"raw":{"value":2}},{"id":199,"value":200,"raw":{"value":0}}]}}`

const nvmeDisk = `{"model_name":"Samsung 980","serial_number":"S1","smart_status":{"passed":true},"temperature":{"current":41},
 "nvme_smart_health_information_log":{"critical_warning":0,"available_spare":100,"available_spare_threshold":10,"percentage_used":12,"media_errors":0}}`

func values(rs []Reading) map[string]float64 {
	m := map[string]float64{}
	for _, r := range rs {
		m[r.Metric] = r.Value
	}
	return m
}

func TestParseSmart(t *testing.T) {
	v := values(ParseSmart([]byte(ataDisk), "sda"))
	if v["reallocated"] != 8 || v["pending"] != 2 || v["temperature"] != 34 || v["failing"] != 0 {
		t.Errorf("ATA: %v", v)
	}
	if _, ok := v["wear"]; ok {
		t.Error("a disk with platters has wear")
	}
	rs := ParseSmart([]byte(nvmeDisk), "nvme0")
	if v = values(rs); v["wear"] != 12 || v["spare"] != 100 || rs[0].Device != "S1" || rs[0].Name != "Samsung 980 (nvme0)" {
		t.Errorf("NVMe: %v %+v", v, rs[0])
	}
	if rs := ParseSmart([]byte(`{"smartctl":{"exit_status":2}}`), "sdb"); len(rs) != 0 {
		t.Errorf("a sleeping disk: %+v", rs)
	}
	if rs := ParseSmart([]byte(`not json`), "sdb"); rs != nil {
		t.Errorf("garbage: %+v", rs)
	}
}

func TestParseServerTools(t *testing.T) {
	sdr := "CPU1 Temp,45,degrees C,ok\nFAN1,0,RPM,cr\nFAN2,4200,RPM,ok\nPSU1 In,,Watts,ns\n12V,12.1,Volts,ok\n"
	rs := ParseSDR([]byte(sdr))
	if len(rs) != 6 {
		t.Fatalf("SDR: %+v", rs)
	}
	psu := ParsePSU([]byte("PS1 Status | C8h | ok | 10.1 | Presence detected\nPS2 Status | C9h | ok | 10.2 | Presence detected, Failure detected\nPS3 | CAh | ns | 10.3 | No Reading\n"))
	if len(psu) != 2 || psu[0].Value != 0 || psu[1].Value != 2 {
		t.Errorf("PSU: %+v", psu)
	}
	z := ParseZpool([]byte(`  pool: tank
 state: DEGRADED
status: One or more devices could not be used
config:

	NAME        STATE     READ WRITE CKSUM
	tank        DEGRADED     0     0     0
	  mirror-0  DEGRADED     0     0     0
	    sda     ONLINE       0     0    12
	    sdb     UNAVAIL      3     1     0  cannot open

errors: No known data errors
`))
	if len(z) != 4 || z[0].Metric != "state" || z[0].Value != 1 || z[2].Value != 12 || z[3].Value != 4 {
		t.Errorf("zpool: %+v", z)
	}
}

func write(t *testing.T, root, rel, text string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLookAtAHost(t *testing.T) {
	root := t.TempDir()
	mc := "sys/devices/system/edac/mc/mc0/"
	write(t, root, mc+"ce_noinfo_count", "0")
	write(t, root, mc+"ue_noinfo_count", "0")
	write(t, root, mc+"dimm0/dimm_ce_count", "7")
	write(t, root, mc+"dimm0/dimm_ue_count", "0")
	write(t, root, mc+"dimm0/dimm_label", "DIMM_A1")
	write(t, root, "sys/class/hwmon/hwmon0/name", "coretemp")
	write(t, root, "sys/class/hwmon/hwmon0/temp1_input", "52000")
	write(t, root, "sys/class/hwmon/hwmon0/temp1_crit", "100000")
	write(t, root, "sys/class/hwmon/hwmon0/temp1_label", "Package id 0")
	write(t, root, "sys/block/md0/md/degraded", "1")
	write(t, root, "sys/class/net/eno1/device/vendor", "x")
	write(t, root, "sys/class/net/eno1/statistics/rx_crc_errors", "3")
	write(t, root, "sys/class/net/eno1/statistics/rx_packets", "1000")
	write(t, root, "sys/class/net/eno1/carrier_down_count", "1")
	write(t, root, "sys/class/net/br0/statistics/rx_crc_errors", "9")
	write(t, root, "dev/ipmi0", "")

	var ran []string
	c := &Collector{Root: root, Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		ran = append(ran, line)
		switch {
		case line == "smartctl --scan -j":
			return []byte(`{"devices":[{"name":"/dev/sda","type":"sat"},{"name":"/dev/sdb; rm -rf /","type":"sat"},{"name":"/dev/sdc","type":"sat"}]}`), nil
		case name == "smartctl" && strings.HasSuffix(line, "/dev/sda"):
			return []byte(ataDisk), &exec.ExitError{} // flags in the exit code
		case name == "smartctl":
			return []byte(`{}`), &exec.ExitError{}
		}
		return nil, exec.ErrNotFound
	}}
	l := c.Look(t.Context(), t0)
	keys := map[string]float64{}
	for _, r := range l.Readings {
		keys[r.Key()] = r.Value
	}
	for k, want := range map[string]float64{"disk/WD-1/reallocated": 8, "memory/mc0.dimm0/corrected": 7, "cooling/coretemp:Package id 0/temperature": 52,
		"pool/md0/degraded": 1, "network/eno1/errors": 3, "network/eno1/drops": 1} {
		if v, ok := keys[k]; !ok || v != want {
			t.Errorf("%s = %v %v, want %v", k, v, ok, want)
		}
	}
	if _, ok := keys["network/br0/errors"]; ok {
		t.Error("a bridge counts as a link")
	}
	for _, line := range ran {
		if strings.Contains(line, "rm -rf") {
			t.Errorf("ran %q", line)
		}
	}
	src := map[string]Source{}
	for _, s := range l.Sources {
		src[s.Name] = s
	}
	if !src["SMART"].OK || !strings.HasPrefix(src["SMART"].Note, "1 of 3") || src["IPMI"].Package != "ipmitool" {
		t.Errorf("sources %+v", l.Sources)
	}
}

// feed gives the store one value of one number after the other, step apart.
func feed(t *testing.T, r Reading, step time.Duration, vs ...float64) []Finding {
	t.Helper()
	s, _ := Open("")
	var all []Finding
	for i, v := range vs {
		r.Value = v
		var err error
		if all, _, err = s.Add(Look{At: t0.Add(time.Duration(i) * step), Readings: []Reading{r}}); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

func repeat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestTrendsDecide(t *testing.T) {
	const d = 24 * time.Hour
	disk := Reading{Part: Disk, Device: "X", Name: "disk X"}
	of := func(r Reading, metric string, limit float64) Reading { r.Metric, r.Limit = metric, limit; return r }
	mem := Reading{Part: Memory, Device: "D1", Name: "DIMM_A1"}
	cool := Reading{Part: Cooling, Device: "f", Name: "FAN1"}
	wear := make([]float64, 60)
	for i := range wear {
		wear[i] = 40 + float64(i)/2 // half a percent a day
	}
	for _, c := range []struct {
		name string
		r    Reading
		step time.Duration
		vs   []float64
		want Urgency // "" = nothing found
		text string
	}{
		{"old replaced sectors", of(disk, "reallocated", 0), d, repeat(8, 30), Watch, "not growing"},
		{"first look at replaced sectors", of(disk, "reallocated", 0), d, []float64{8}, Watch, "not growing"},
		{"a few new ones", of(disk, "reallocated", 0), d, append(repeat(8, 30), 10), Weeks, "2 bad sectors"},
		{"many new ones", of(disk, "reallocated", 0), d, append(repeat(8, 30), 40), Days, "32 bad sectors"},
		{"pending and growing", of(disk, "pending", 0), d, []float64{0, 0, 3}, Days, "cannot read 3"},
		{"pending and quiet", of(disk, "pending", 0), d, repeat(3, 20), Weeks, "not more than a week ago"},
		{"the disk says so", of(disk, "failing", 0), d, []float64{1}, Now, "failing"},
		{"read-only NVMe", of(disk, "warning", 0), d, []float64{8}, Now, "read-only"},
		{"spare", of(disk, "spare", 10), d, []float64{9}, Days, "spare"},
		{"wear with a date", of(disk, "wear", 100), d, wear, Watch, "around"},
		{"little wear", of(disk, "wear", 100), d, repeat(12, 40), "", ""},
		{"cable", of(disk, "cable", 0), d, []float64{0, 40}, Weeks, "cable"},
		{"uncorrected memory error", of(mem, "uncorrected", 0), d, []float64{0, 1}, Now, "could not correct"},
		{"a corrected error now and then", of(mem, "corrected", 0), d, []float64{0, 1, 1, 2}, "", ""},
		{"corrected errors take off", of(mem, "corrected", 0), d, append(repeat(1, 20), 60), Weeks, "59 corrected"},
		{"corrected errors flood", of(mem, "corrected", 0), d, append(repeat(1, 20), 5000), Days, "probably fail"},
		{"too hot", of(cool, "temperature", 90), time.Hour, []float64{91}, Now, "limit is 90"},
		{"normal", of(cool, "temperature", 90), time.Hour, repeat(60, 200), "", ""},
		{"slowly warmer", of(cool, "temperature", 100), 8 * time.Hour, append(repeat(50, 120), repeat(62, 30)...), "", ""},
		{"fan stopped", of(cool, "fan", 0), time.Hour, append(repeat(1200, 40), 0), Days, "has stopped"},
		{"fan that rests when cool", of(cool, "fan", 0), time.Hour, append(append(repeat(1200, 20), 0), append(repeat(1200, 20), 0)...), "", ""},
		{"fan worn", of(cool, "fan", 0), time.Hour, append(repeat(1200, 40), 600), Weeks, "slower than ever"},
		{"pool degraded", Reading{Part: Pool, Device: "tank", Name: "tank", Metric: "state"}, d, []float64{1}, Days, "redundancy"},
		{"link flaps", Reading{Part: Link, Device: "eno1", Name: "eno1", Metric: "drops"}, time.Hour, []float64{1, 5}, Days, "4 times"},
	} {
		got := feed(t, c.r, c.step, c.vs...)
		if c.name == "slowly warmer" { // needs a closer look below
			continue
		}
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: found %+v", c.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Urgency != c.want || !strings.Contains(got[0].Text, c.text) {
			t.Errorf("%s: %+v, want %s with %q", c.name, got, c.want, c.text)
		}
	}
	// Fifty degrees for weeks, then 62 for three days, looked at every hour.
	s, _ := Open("")
	r := of(cool, "temperature", 100)
	var got []Finding
	for h := 0; h < 40*24; h++ {
		r.Value = 50
		if h > 36*24 {
			r.Value = 62
		}
		got, _, _ = s.Add(Look{At: t0.Add(time.Duration(h) * time.Hour), Readings: []Reading{r}})
	}
	if len(got) != 1 || !strings.Contains(got[0].Text, "12 °C warmer") {
		t.Errorf("slowly warmer: %+v", got)
	}
}

func TestPowerSupplies(t *testing.T) {
	ps := func(id string, v float64) Reading {
		return Reading{Part: Power, Device: id, Name: id, Metric: "supply", Value: v}
	}
	got := Judge(Look{At: t0, Readings: []Reading{ps("PS1", 0), ps("PS2", 2)}}, nil)
	if len(got) != 1 || got[0].Urgency != Days || got[0].HostAtRisk {
		t.Errorf("one of two: %+v", got)
	}
	got = Judge(Look{At: t0, Readings: []Reading{ps("PS1", 1), ps("PS2", 2)}}, nil)
	if len(got) != 2 || got[0].Urgency != Now || !got[0].HostAtRisk {
		t.Errorf("both: %+v", got)
	}
}

func TestHistory(t *testing.T) {
	s := Series{}
	for h := 0; h < 100*24; h++ {
		s = s.add(Point{T: t0.Add(time.Duration(h) * time.Hour).Unix(), V: float64(h)})
	}
	if len(s) > 72+100+2 || len(s) < 72+90 {
		t.Errorf("%d points kept", len(s))
	}
	now := time.Unix(s[len(s)-1].T, 0)
	if g := s.Growth(now.Add(-24 * time.Hour)); g < 24 || g > 25 {
		t.Errorf("growth of a day %v", g)
	}
	reset := Series{{T: 1000, V: 90}, {T: 2000, V: 100}, {T: 3000, V: 4}} // a reboot in between
	if g := reset.Growth(time.Unix(1000, 0)); g != 14 {
		t.Errorf("growth over a reboot %v", g)
	}
}

func TestFreshFindingsAndTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := Reading{Part: Disk, Device: "X", Name: "X", Metric: "pending", Value: 1}
	look := func(h int, v float64) []Finding {
		r.Value = v
		_, fresh, err := s.Add(Look{At: t0.Add(time.Duration(h) * time.Hour), Readings: []Reading{r}})
		if err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	if len(look(0, 1)) != 1 || len(look(1, 1)) != 0 {
		t.Error("the same finding was new twice")
	}
	if f := look(2, 5); len(f) != 1 || f[0].Urgency != Days || !f[0].Since.Equal(t0) {
		t.Errorf("more urgent now: %+v", f)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, f := again.State(); len(f) != 1 || len(again.History("disk/X/pending")) != 3 {
		t.Errorf("reopened: %+v", f)
	}
}
