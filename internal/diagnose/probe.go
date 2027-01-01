package diagnose

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Probe reads the counters that tell waiting from working and that the live view does not have:
// how long a machine's vCPUs waited for a processor, what of it is swapped out, how much the
// host stalls on CPU, memory and disks (PSI), and how full its network links are. It only reads
// files below Root; what a kernel does not offer stays unknown.
type Probe struct {
	Root string        // "" = /
	Wait time.Duration // between the two looks (default 1 s)
}

// Sample is one answer of Probe.
type Sample struct {
	// Waiting is the share (percent) of time the machine's vCPUs were ready to run but got no
	// processor: what a guest shows as "steal". Known tells whether it could be read.
	Waiting float64
	Known   bool
	// SwappedKiB of the machine's memory are in the host's swap.
	SwappedKiB uint64
	// SwapIn and SwapOut are pages per second the host brings back from and moves to swap.
	SwapIn, SwapOut float64
	// Stall is the share of the last 10 s in which something on the host waited for it.
	StallCPU, StallMemory, StallIO float64
	Links                          []Link
}

// Link is a physical network port of the host.
type Link struct {
	Name         string
	Mbps         float64
	RxBps, TxBps float64 // bytes per second
}

func (p Probe) path(parts ...string) string {
	root := p.Root
	if root == "" {
		root = "/"
	}
	return filepath.Join(append([]string{root}, parts...)...)
}

type counters struct {
	at            time.Time
	waited        uint64 // ns over all vCPU threads
	vcpus         int
	swapIn, swpOu uint64
	links         map[string][2]uint64
}

// Look samples the host and, with a UUID, the machine's process.
func (p Probe) Look(ctx context.Context, uuid string) Sample {
	pid := ""
	if uuid != "" {
		pid = p.process(uuid)
	}
	a := p.count(pid)
	wait := p.Wait
	if wait <= 0 {
		wait = time.Second
	}
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
	b := p.count(pid)
	s := Sample{}
	sec := b.at.Sub(a.at).Seconds()
	if sec <= 0 {
		return s
	}
	if a.vcpus > 0 && a.vcpus == b.vcpus && b.waited >= a.waited {
		s.Known = true
		s.Waiting = min(float64(b.waited-a.waited)/1e9/sec/float64(b.vcpus)*100, 100)
	}
	s.SwapIn, s.SwapOut = rate(a.swapIn, b.swapIn, sec), rate(a.swpOu, b.swpOu, sec)
	if pid != "" {
		s.SwappedKiB = p.field(p.path("proc", pid, "status"), "VmSwap:")
	}
	s.StallCPU, s.StallMemory, s.StallIO = p.stall("cpu"), p.stall("memory"), p.stall("io")
	for name, n := range b.links {
		o, ok := a.links[name]
		mbps, err := strconv.ParseFloat(p.read(p.path("sys/class/net", name, "speed")), 64)
		if !ok || err != nil || mbps <= 0 {
			continue
		}
		s.Links = append(s.Links, Link{Name: name, Mbps: mbps, RxBps: rate(o[0], n[0], sec), TxBps: rate(o[1], n[1], sec)})
	}
	return s
}

func rate(a, b uint64, sec float64) float64 {
	if b < a {
		return 0
	}
	return float64(b-a) / sec
}

func (p Probe) read(file string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// field reads the number after a name in a file like /proc/vmstat or /proc/<pid>/status.
func (p Probe) field(file, name string) uint64 {
	for line := range strings.Lines(p.read(file)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == name {
			n, _ := strconv.ParseUint(f[1], 10, 64)
			return n
		}
	}
	return 0
}

// process finds the QEMU process of a machine by the UUID on its command line.
func (p Probe) process(uuid string) string {
	files, _ := filepath.Glob(p.path("proc/[0-9]*/cmdline"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		args := bytes.Split(b, []byte{0})
		for i := 0; i+1 < len(args); i++ {
			if string(args[i]) == "-uuid" && strings.EqualFold(string(args[i+1]), uuid) {
				return filepath.Base(filepath.Dir(f))
			}
		}
	}
	return ""
}

func (p Probe) count(pid string) counters {
	c := counters{links: map[string][2]uint64{}}
	if pid != "" {
		tasks, _ := filepath.Glob(p.path("proc", pid, "task/*/comm"))
		for _, f := range tasks {
			if name := p.read(f); !strings.HasPrefix(name, "CPU ") {
				continue // QEMU's own threads
			}
			// schedstat: time on a processor, time waiting for one (ns), times run.
			if v := strings.Fields(p.read(filepath.Join(filepath.Dir(f), "schedstat"))); len(v) == 3 {
				n, _ := strconv.ParseUint(v[1], 10, 64)
				c.waited += n
				c.vcpus++
			}
		}
	}
	vm := p.path("proc/vmstat")
	c.swapIn, c.swpOu = p.field(vm, "pswpin"), p.field(vm, "pswpout")
	nics, _ := filepath.Glob(p.path("sys/class/net/*/device")) // only real hardware has one
	for _, f := range nics {
		dir := filepath.Dir(f)
		rx, err1 := strconv.ParseUint(p.read(filepath.Join(dir, "statistics/rx_bytes")), 10, 64)
		tx, err2 := strconv.ParseUint(p.read(filepath.Join(dir, "statistics/tx_bytes")), 10, 64)
		if err1 == nil && err2 == nil && p.read(filepath.Join(dir, "operstate")) == "up" {
			c.links[filepath.Base(dir)] = [2]uint64{rx, tx}
		}
	}
	c.at = time.Now()
	return c
}

// stall reads "some avg10=1.23 …" of /proc/pressure.
func (p Probe) stall(what string) float64 {
	line, _, _ := strings.Cut(p.read(p.path("proc/pressure", what)), "\n")
	for _, f := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(f, "avg10="); ok {
			n, _ := strconv.ParseFloat(v, 64)
			return n
		}
	}
	return 0
}
