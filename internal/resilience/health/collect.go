// Package health looks at the hardware of this host and says what will probably fail and
// how soon: disks (SMART), memory (EDAC), cooling and power supplies (hwmon, IPMI), pools
// (ZFS, mdadm) and network links. It keeps the numbers for months, because the trend says
// more than one value: a disk with eight replaced sectors since 2023 is fine, one with eight
// since yesterday is not. Everything is read-only.
package health

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/hostinfo"
)

// Parts of a host.
const (
	Disk    = "disk"
	Memory  = "memory"
	Cooling = "cooling"
	Power   = "power"
	Pool    = "pool"
	Link    = "network"
)

// Reading is one number of one part.
type Reading struct {
	Part   string  `json:"part"`
	Device string  `json:"device"` // stays the same over reboots: serial number, slot, interface
	Name   string  `json:"name"`   // for people
	Metric string  `json:"metric"`
	Value  float64 `json:"value"`
	// Limit is the part's own limit, where it names one (0: unknown).
	Limit float64 `json:"limit,omitempty"`
	// Counter only grows (until a reboot); its growth counts, not its value.
	Counter bool `json:"counter,omitempty"`
}

// Key names the series of a reading.
func (r Reading) Key() string { return r.Part + "/" + r.Device + "/" + r.Metric }

// Source is one place the numbers come from and whether it could be read.
type Source struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	// Note says why not, or what is missing.
	Note string `json:"note,omitempty"`
	// Package would make it readable (a tool that is not installed).
	Package string `json:"package,omitempty"`
}

// Look is everything read at one time.
type Look struct {
	At       time.Time `json:"at"`
	Readings []Reading `json:"readings"`
	Sources  []Source  `json:"sources"`
}

// Collector reads this host. Root is "/" on a real one; Run runs a program and returns what
// it printed even when it failed (smartctl's exit code is a set of flags).
type Collector struct {
	Root string
	Run  func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Host reads the real host.
func Host() *Collector {
	return &Collector{Root: "/", Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if _, err := exec.LookPath(name); err != nil {
			return nil, err
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(c, name, args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		return cmd.Output()
	}}
}

func missing(err error) bool { return errors.Is(err, exec.ErrNotFound) }

func (c *Collector) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(c.Root, rel))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (c *Collector) number(rel string) (float64, bool) {
	v, err := strconv.ParseFloat(c.read(rel), 64)
	return v, err == nil
}

func (c *Collector) glob(pattern string) []string {
	found, _ := filepath.Glob(filepath.Join(c.Root, pattern))
	out := make([]string, 0, len(found))
	for _, f := range found {
		if rel, err := filepath.Rel(c.Root, f); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

// Look reads everything once. A source that cannot be read is named in Sources; it is never
// an error, since hardly any host has all of them.
func (c *Collector) Look(ctx context.Context, now time.Time) Look {
	l := Look{At: now.UTC(), Readings: []Reading{}, Sources: []Source{}}
	for _, f := range []func(context.Context) ([]Reading, Source){c.disks, c.memory, c.sensors, c.ipmi, c.zfs, c.raid, c.links} {
		rs, src := f(ctx)
		l.Readings = append(l.Readings, rs...)
		if src.Name != "" {
			l.Sources = append(l.Sources, src)
		}
	}
	return l
}

// ---- Disks ----------------------------------------------------------------------------------

var (
	diskPath = regexp.MustCompile(`^/dev/[A-Za-z0-9][A-Za-z0-9/_-]*$`)
	diskType = regexp.MustCompile(`^[a-z0-9][a-z0-9,+._/-]*$`)
)

func (c *Collector) disks(ctx context.Context) ([]Reading, Source) {
	src := Source{Name: "SMART"}
	out, err := c.Run(ctx, "smartctl", "--scan", "-j")
	if missing(err) {
		rs := c.nvmeOnly(ctx)
		src.Package = "smartmontools"
		if len(rs) > 0 {
			src.OK, src.Note = true, "smartctl is not installed: only NVMe disks are read"
			return rs, src
		}
		src.Note = "smartctl is not installed: disks are not watched"
		return nil, src
	}
	var scan struct {
		Devices []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"devices"`
	}
	if json.Unmarshal(out, &scan) != nil {
		src.Note = "smartctl gave no list of disks (it needs version 7 or newer)"
		return nil, src
	}
	var rs []Reading
	asleep := 0
	for _, d := range scan.Devices {
		if !diskPath.MatchString(d.Name) || !diskType.MatchString(d.Type) {
			continue
		}
		// -n standby: a disk that sleeps is not woken for this.
		raw, _ := c.Run(ctx, "smartctl", "-j", "-i", "-H", "-A", "-n", "standby", "-d", d.Type, d.Name)
		got := ParseSmart(raw, strings.TrimPrefix(d.Name, "/dev/"))
		if len(got) == 0 {
			asleep++
		}
		rs = append(rs, got...)
	}
	src.OK = len(rs) > 0
	switch {
	case len(scan.Devices) == 0:
		src.Note = "no disk with SMART here (virtual disks and some RAID controllers have none)"
	case asleep > 0:
		src.Note = strconv.Itoa(asleep) + " of " + strconv.Itoa(len(scan.Devices)) + " disks said nothing (asleep, or without SMART)"
	}
	return rs, src
}

// ParseSmart reads smartctl's JSON for one disk; nothing when the disk said nothing.
func ParseSmart(raw []byte, dev string) []Reading {
	var x struct {
		Model  string `json:"model_name"`
		Vendor string `json:"scsi_model_name"`
		Serial string `json:"serial_number"`
		Status *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temp struct {
			Current float64 `json:"current"`
		} `json:"temperature"`
		ATA struct {
			Table []struct {
				ID     int     `json:"id"`
				Value  float64 `json:"value"`
				Thresh float64 `json:"thresh"`
				Failed string  `json:"when_failed"`
				Raw    struct {
					Value float64 `json:"value"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
		NVMe *struct {
			Warning    float64 `json:"critical_warning"`
			Spare      float64 `json:"available_spare"`
			SpareLimit float64 `json:"available_spare_threshold"`
			Used       float64 `json:"percentage_used"`
			MediaErrs  float64 `json:"media_errors"`
		} `json:"nvme_smart_health_information_log"`
		Defects *float64 `json:"scsi_grown_defect_list"`
		Errors  map[string]struct {
			Uncorrected float64 `json:"total_uncorrected_errors"`
		} `json:"scsi_error_counter_log"`
		Rotation float64 `json:"rotation_rate"`
	}
	if json.Unmarshal(raw, &x) != nil {
		return nil
	}
	name := x.Model
	if name == "" {
		name = x.Vendor
	}
	id := x.Serial
	if id == "" {
		id = dev
	}
	var rs []Reading
	add := func(metric string, v, limit float64, counter bool) {
		rs = append(rs, Reading{Part: Disk, Device: id, Name: diskName(name, dev), Metric: metric, Value: v, Limit: limit, Counter: counter})
	}
	if x.Status != nil {
		failing := 0.0
		if !x.Status.Passed {
			failing = 1
		}
		add("failing", failing, 0, false)
	}
	if x.Temp.Current > 0 {
		limit := 60.0
		if x.NVMe != nil {
			limit = 75
		}
		add("temperature", x.Temp.Current, limit, false)
	}
	names := map[int]string{5: "reallocated", 187: "unreadable", 197: "pending", 198: "uncorrectable", 199: "cable"}
	for _, a := range x.ATA.Table {
		if m, ok := names[a.ID]; ok && a.Raw.Value < 1e7 { // larger ones are several numbers packed into one
			add(m, a.Raw.Value, 0, a.ID != 197 && a.ID != 198)
		}
		// Wear of SATA flash: the normalised value goes from 100 to 0.
		if (a.ID == 177 || a.ID == 231 || a.ID == 233) && x.Rotation == 0 && a.Value > 0 && a.Value <= 100 &&
			!slices.ContainsFunc(rs, func(r Reading) bool { return r.Metric == "wear" }) {
			add("wear", 100-a.Value, 100, false)
		}
	}
	if n := x.NVMe; n != nil {
		add("warning", n.Warning, 0, false)
		add("spare", n.Spare, n.SpareLimit, false)
		add("wear", n.Used, 100, false)
		add("media", n.MediaErrs, 0, true)
	}
	if x.Defects != nil {
		add("reallocated", *x.Defects, 0, true)
	}
	if len(x.Errors) > 0 {
		sum := 0.0
		for _, e := range x.Errors {
			sum += e.Uncorrected
		}
		add("unreadable", sum, 0, true)
	}
	return rs
}

func diskName(model, dev string) string {
	if model == "" {
		return dev
	}
	return model + " (" + dev + ")"
}

// nvmeOnly reads NVMe disks with nvme-cli, for hosts without smartctl.
func (c *Collector) nvmeOnly(ctx context.Context) []Reading {
	var rs []Reading
	for _, dir := range c.glob("sys/class/nvme/nvme*") {
		dev := filepath.Base(dir)
		if !diskPath.MatchString("/dev/" + dev) {
			continue
		}
		out, _ := c.Run(ctx, "nvme", "smart-log", "-o", "json", "/dev/"+dev)
		var x struct {
			Warning    json.RawMessage `json:"critical_warning"` // a number, or an object in newer versions
			Kelvin     float64         `json:"temperature"`
			Spare      float64         `json:"avail_spare"`
			SpareLimit float64         `json:"spare_thresh"`
			Used       float64         `json:"percent_used"`
			Media      float64         `json:"media_errors"`
		}
		if json.Unmarshal(out, &x) != nil || x.Spare == 0 && x.Kelvin == 0 {
			continue
		}
		var w float64
		if json.Unmarshal(x.Warning, &w) != nil {
			var o struct {
				Value float64 `json:"value"`
			}
			_ = json.Unmarshal(x.Warning, &o)
			w = o.Value
		}
		id := c.read(dir + "/serial")
		if id == "" {
			id = dev
		}
		name := diskName(c.read(dir+"/model"), dev)
		add := func(metric string, v, limit float64, counter bool) {
			rs = append(rs, Reading{Part: Disk, Device: id, Name: name, Metric: metric, Value: v, Limit: limit, Counter: counter})
		}
		add("warning", w, 0, false)
		if x.Kelvin > 273 {
			add("temperature", x.Kelvin-273, 75, false)
		}
		add("spare", x.Spare, x.SpareLimit, false)
		add("wear", x.Used, 100, false)
		add("media", x.Media, 0, true)
	}
	return rs
}

// ---- Memory ---------------------------------------------------------------------------------

func (c *Collector) memory(context.Context) ([]Reading, Source) {
	src := Source{Name: "ECC memory"}
	var rs []Reading
	for _, mc := range c.glob("sys/devices/system/edac/mc/mc[0-9]*") {
		ctl := filepath.Base(mc)
		src.OK = true
		dimms := c.glob(filepath.ToSlash(mc) + "/dimm[0-9]*")
		dimms = append(dimms, c.glob(filepath.ToSlash(mc)+"/rank[0-9]*")...)
		named := false
		for _, d := range dimms {
			ce, ok1 := c.number(d + "/dimm_ce_count")
			ue, ok2 := c.number(d + "/dimm_ue_count")
			if !ok1 && !ok2 {
				continue
			}
			named = true
			id := ctl + "." + filepath.Base(d)
			name := c.read(d + "/dimm_label")
			if name == "" {
				name = id
			}
			rs = append(rs, Reading{Part: Memory, Device: id, Name: name, Metric: "corrected", Value: ce, Counter: true},
				Reading{Part: Memory, Device: id, Name: name, Metric: "uncorrected", Value: ue, Counter: true})
		}
		// What the controller could not blame on one module, or all of it on older kernels.
		ce, ue := "ce_count", "ue_count"
		if named {
			ce, ue = "ce_noinfo_count", "ue_noinfo_count"
		}
		for metric, file := range map[string]string{"corrected": ce, "uncorrected": ue} {
			if v, ok := c.number(mc + "/" + file); ok {
				rs = append(rs, Reading{Part: Memory, Device: ctl, Name: "memory controller " + strings.TrimPrefix(ctl, "mc"), Metric: metric, Value: v, Counter: true})
			}
		}
	}
	if !src.OK {
		src.Note = "the kernel reports no ECC memory here: memory errors stay unseen"
	}
	return rs, src
}

// ---- Sensors --------------------------------------------------------------------------------

func (c *Collector) sensors(context.Context) ([]Reading, Source) {
	src := Source{Name: "Sensors"}
	var rs []Reading
	n := map[string]int{}
	for _, s := range (&hostinfo.Reader{Root: c.Root}).Sensors() {
		if s.Chip == "nvme" || s.Chip == "drivetemp" {
			continue // the disks tell themselves
		}
		id := s.Chip + ":" + s.Label
		if n[id]++; n[id] > 1 {
			id += "#" + strconv.Itoa(n[id])
		}
		switch s.Kind {
		case "temperature":
			limit := s.Crit
			if limit == 0 {
				limit = s.Max
			}
			if s.Value > 0 && s.Value < 150 {
				rs = append(rs, Reading{Part: Cooling, Device: id, Name: s.Label, Metric: "temperature", Value: s.Value, Limit: limit})
			}
		case "fan":
			rs = append(rs, Reading{Part: Cooling, Device: id, Name: s.Label, Metric: "fan", Value: s.Value})
		}
	}
	src.OK = len(rs) > 0
	if !src.OK {
		src.Note = "this host reports no temperatures or fans"
	}
	return rs, src
}

func (c *Collector) ipmi(ctx context.Context) ([]Reading, Source) {
	if len(c.glob("dev/ipmi[0-9]*")) == 0 {
		return nil, Source{} // no management controller: nothing is missing
	}
	src := Source{Name: "IPMI"}
	out, err := c.Run(ctx, "ipmitool", "-c", "sdr", "list", "full")
	if missing(err) {
		src.Package = "ipmitool"
		src.Note = "ipmitool is not installed: fans and power supplies of the server are not watched"
		return nil, src
	}
	rs := ParseSDR(out)
	psu, _ := c.Run(ctx, "ipmitool", "sdr", "type", "Power Supply")
	rs = append(rs, ParsePSU(psu)...)
	src.OK = len(rs) > 0
	if !src.OK {
		src.Note = "the management controller gave no readings"
	}
	return rs, src
}

// ParseSDR reads `ipmitool -c sdr list full`: name,value,unit,status.
func ParseSDR(out []byte) []Reading {
	r := csv.NewReader(strings.NewReader(string(out)))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	rows, _ := r.ReadAll()
	var rs []Reading
	for _, row := range rows {
		if len(row) < 4 {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(row[1]), 64)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(row[0])
		add := func(metric string) {
			rs = append(rs, Reading{Part: Cooling, Device: "ipmi:" + name, Name: name, Metric: metric, Value: v})
			bad := 0.0
			if s := strings.TrimSpace(row[3]); s == "cr" || s == "nr" { // critical, non-recoverable
				bad = 1
			}
			rs = append(rs, Reading{Part: Cooling, Device: "ipmi:" + name, Name: name, Metric: "alarm", Value: bad})
		}
		switch strings.TrimSpace(row[2]) {
		case "RPM":
			add("fan")
		case "degrees C":
			add("temperature")
		}
	}
	return rs
}

// ParsePSU reads `ipmitool sdr type "Power Supply"`:
// PS1 Status | C8h | ok | 10.1 | Presence detected, Failure detected
func ParsePSU(out []byte) []Reading {
	var rs []Reading
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Split(line, "|")
		if len(f) < 5 {
			continue
		}
		name, state := strings.TrimSpace(f[0]), strings.ToLower(f[4])
		if !strings.Contains(state, "presence detected") {
			continue
		}
		bad := 0.0
		switch {
		case strings.Contains(state, "failure detected"):
			bad = 2
		case strings.Contains(state, "ac lost"), strings.Contains(state, "input lost"), strings.Contains(state, "predictive failure"):
			bad = 1
		}
		rs = append(rs, Reading{Part: Power, Device: "ipmi:" + name, Name: name, Metric: "supply", Value: bad})
	}
	return rs
}

// ---- Pools ----------------------------------------------------------------------------------

func (c *Collector) zfs(ctx context.Context) ([]Reading, Source) {
	out, err := c.Run(ctx, "zpool", "status", "-p")
	rs := ParseZpool(out)
	if err != nil && len(rs) == 0 || len(rs) == 0 {
		return nil, Source{} // no ZFS here
	}
	return rs, Source{Name: "ZFS", OK: true}
}

// poolStates: how bad a state of a pool or a device in it is.
var poolStates = map[string]float64{"ONLINE": 0, "AVAIL": 0, "INUSE": 0, "DEGRADED": 1, "OFFLINE": 1, "REMOVED": 1, "FAULTED": 2, "UNAVAIL": 2, "SUSPENDED": 2}

// ParseZpool reads `zpool status -p`: the state of every pool and the errors of its devices.
func ParseZpool(out []byte) []Reading {
	var rs []Reading
	pool, table := "", false
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) >= 2 && f[0] == "pool:":
			pool, table = f[1], false
		case len(f) >= 2 && f[0] == "state:":
			rs = append(rs, Reading{Part: Pool, Device: pool, Name: pool, Metric: "state", Value: poolStates[f[1]]})
		case len(f) >= 5 && f[0] == "NAME" && f[2] == "READ":
			table = true
		case len(f) == 0 || strings.HasPrefix(f[0], "errors:"):
			table = false
		case table && len(f) >= 5 && f[0] != pool:
			sum, ok := 0.0, true
			for _, n := range f[2:5] {
				v, err := strconv.ParseFloat(n, 64)
				ok = ok && err == nil
				sum += v
			}
			if ok {
				rs = append(rs, Reading{Part: Pool, Device: pool + "/" + f[0], Name: f[0] + " in " + pool, Metric: "errors", Value: sum, Counter: true})
			}
		}
	}
	return rs
}

func (c *Collector) raid(context.Context) ([]Reading, Source) {
	var rs []Reading
	for _, md := range c.glob("sys/block/md*/md") {
		name := filepath.Base(filepath.Dir(md))
		if v, ok := c.number(md + "/degraded"); ok {
			rs = append(rs, Reading{Part: Pool, Device: name, Name: name, Metric: "degraded", Value: v})
		}
		for _, d := range c.glob(md + "/dev-*") {
			if v, ok := c.number(d + "/errors"); ok {
				dev := strings.TrimPrefix(filepath.Base(d), "dev-")
				rs = append(rs, Reading{Part: Pool, Device: name + "/" + dev, Name: dev + " in " + name, Metric: "errors", Value: v, Counter: true})
			}
		}
	}
	if len(rs) == 0 {
		return nil, Source{}
	}
	return rs, Source{Name: "Linux RAID", OK: true}
}

// ---- Network links --------------------------------------------------------------------------

func (c *Collector) links(context.Context) ([]Reading, Source) {
	var rs []Reading
	for _, dir := range c.glob("sys/class/net/*") {
		name := filepath.Base(dir)
		if _, err := os.Stat(filepath.Join(c.Root, dir, "device")); err != nil {
			continue // bridges, bonds, taps
		}
		if _, err := os.Stat(filepath.Join(c.Root, dir, "wireless")); err == nil {
			continue // errors are normal on the air
		}
		errs, found := 0.0, false
		for _, f := range []string{"rx_crc_errors", "rx_frame_errors", "rx_length_errors", "tx_carrier_errors"} {
			if v, ok := c.number(dir + "/statistics/" + f); ok {
				errs, found = errs+v, true
			}
		}
		if found {
			rs = append(rs, Reading{Part: Link, Device: name, Name: name, Metric: "errors", Value: errs, Counter: true})
		}
		if v, ok := c.number(dir + "/statistics/rx_packets"); ok {
			rs = append(rs, Reading{Part: Link, Device: name, Name: name, Metric: "packets", Value: v, Counter: true})
		}
		if v, ok := c.number(dir + "/carrier_down_count"); ok {
			rs = append(rs, Reading{Part: Link, Device: name, Name: name, Metric: "drops", Value: v, Counter: true})
		}
	}
	src := Source{Name: "Network links", OK: len(rs) > 0}
	if !src.OK {
		src.Note = "no physical network interface found"
	}
	return rs, src
}
