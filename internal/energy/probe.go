// Package energy measures how much electricity this host draws and which machine causes how
// much of it: kWh per day, cost and CO2. Nothing is sent anywhere (ADR-0105).
package energy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Where a reading comes from.
const (
	FromBMC      = "bmc"      // the power supplies, as the BMC reports them
	FromMeter    = "meter"    // the power meter of the mainboard (ACPI)
	FromPlatform = "platform" // the processor's sensor for the whole board
	FromParts    = "parts"    // processor, memory and graphics cards only
	FromEstimate = "estimate" // worked out from load and the two values an admin entered
)

// Reading is what the host draws now.
type Reading struct {
	Watts  float64 `json:"watts"`
	Source string  `json:"source"` // "": nothing here can be read
}

// Whole reports whether the reading covers the whole host.
func (r Reading) Whole() bool { return r.Source != "" && r.Source != FromParts }

// Probe reads the sensors of this host.
type Probe struct {
	Root string // "/" except in tests
	Run  func(ctx context.Context, name string, args ...string) (string, error)
	// GPUs is what the graphics cards draw together.
	GPUs func() float64

	last   map[string]uint64 // RAPL zone -> µJ
	lastAt time.Time
}

// NewProbe reads the host VirtoMir runs on.
func NewProbe(gpus func() float64) *Probe {
	return &Probe{Root: "/", GPUs: gpus, Run: func(ctx context.Context, name string, args ...string) (string, error) {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := exec.CommandContext(c, name, args...).Output()
		return string(out), err
	}}
}

var dcmiRE = regexp.MustCompile(`(?i)instantaneous power reading:\s*([0-9]+)\s*watts`)

// Read asks the best source there is. Counters need two reads: the first one has no answer.
func (p *Probe) Read(ctx context.Context, now time.Time) Reading {
	parts, platform, counted := p.counters(now)
	for _, dev := range []string{"dev/ipmi0", "dev/ipmi/0", "dev/ipmidev/0"} {
		if _, err := os.Stat(filepath.Join(p.Root, dev)); err != nil {
			continue
		}
		if out, err := p.Run(ctx, "ipmitool", "dcmi", "power", "reading"); err == nil {
			if m := dcmiRE.FindStringSubmatch(out); m != nil {
				// Some BMCs answer 0 when they cannot measure.
				if w, _ := strconv.ParseFloat(m[1], 64); w > 0 {
					return Reading{w, FromBMC}
				}
			}
		}
		break
	}
	if w := p.meter(); w > 0 {
		return Reading{w, FromMeter}
	}
	if !counted {
		return Reading{}
	}
	if platform > 0 {
		return Reading{platform, FromPlatform}
	}
	if parts > 0 {
		if p.GPUs != nil {
			parts += p.GPUs()
		}
		return Reading{parts, FromParts}
	}
	return Reading{}
}

func (p *Probe) meter() float64 {
	sum := 0.0
	dirs, _ := filepath.Glob(filepath.Join(p.Root, "sys/class/hwmon/hwmon*"))
	for _, d := range dirs {
		if text(filepath.Join(d, "name")) != "power_meter" {
			continue
		}
		for _, f := range []string{"power1_average", "power1_input"} {
			if v, ok := number(filepath.Join(d, f)); ok && v > 0 {
				sum += float64(v) / 1e6
				break
			}
		}
	}
	return sum
}

// counters reads the energy counters of the processors (RAPL; AMD's look the same). The
// zones below a package (cores, graphics) are part of it, memory is not.
func (p *Probe) counters(now time.Time) (parts, platform float64, ok bool) {
	cur := map[string]uint64{}
	zones, _ := filepath.Glob(filepath.Join(p.Root, "sys/class/powercap/intel-rapl:*"))
	sec := now.Sub(p.lastAt).Seconds()
	for _, z := range zones {
		name := text(filepath.Join(z, "name"))
		if !strings.HasPrefix(name, "package") && name != "dram" && name != "psys" {
			continue
		}
		uj, read := number(filepath.Join(z, "energy_uj"))
		if !read {
			continue
		}
		cur[z] = uj
		before, had := p.last[z]
		if !had || sec <= 0 {
			continue
		}
		if uj < before { // it starts again at 0
			top, _ := number(filepath.Join(z, "max_energy_range_uj"))
			if top < before {
				continue
			}
			uj += top
		}
		w := float64(uj-before) / 1e6 / sec
		ok = true
		if name == "psys" {
			platform += w
		} else {
			parts += w
		}
	}
	p.last, p.lastAt = cur, now
	// A board sensor that shows less than the processor alone is not wired up.
	if platform < parts {
		platform = 0
	}
	return parts, platform, ok
}

func text(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

func number(path string) (uint64, bool) {
	v, err := strconv.ParseUint(text(path), 10, 64)
	return v, err == nil
}
