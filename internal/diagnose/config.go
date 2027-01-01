package diagnose

import (
	"path"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// Config is what of a machine's definition matters for its speed and for what it depends on.
type Config struct {
	KVM      bool
	VCPUs    int
	MaxVCPUs int
	// CPULimit caps every vCPU at this percent of a processor; 0: no limit.
	CPULimit int
	// Pinning is the host CPU set of each vCPU that has one.
	Pinning  map[int]string
	MemKiB   uint64
	CurKiB   uint64
	Balloon  bool
	Disks    []DiskConfig
	NICs     []NICConfig
	Hostdevs int
}

// DiskConfig is one disk or drive.
type DiskConfig struct {
	Target, Bus, Cache string
	Pool, Volume       string // a disk of a storage pool
	Path               string // a file or block device
	Network            string // the protocol of a network disk: rbd, iscsi …
	CDROM              bool
	// Chain is how many images are read one on top of the other: 1 is a plain image.
	Chain int
	// Tune holds its I/O limits; nil: none.
	Tune *virt.DiskIoTune
}

// NICConfig is one network adapter.
type NICConfig struct {
	MAC, Model, Network, Bridge, Dev string
	InMbps, OutMbps                  uint
}

func num(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func kib(v uint64, unit string) uint64 {
	switch strings.ToLower(unit) {
	case "b", "bytes":
		return v >> 10
	case "m", "mib":
		return v << 10
	case "g", "gib":
		return v << 20
	case "t", "tib":
		return v << 30
	}
	return v
}

// ParseConfig reads a machine's definition (of a running one: with its backing chains).
func ParseConfig(doc string) (Config, error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(doc); err != nil {
		return Config{}, err
	}
	c := Config{KVM: x.Type != "qemu", Pinning: map[int]string{}}
	if v := x.VCPU; v != nil {
		c.VCPUs, c.MaxVCPUs = int(v.Value), int(v.Value)
		if v.Current > 0 {
			c.VCPUs = int(v.Current)
		}
	}
	if x.Memory != nil {
		c.MemKiB = kib(uint64(x.Memory.Value), x.Memory.Unit)
		c.CurKiB = c.MemKiB
	}
	if x.CurrentMemory != nil {
		c.CurKiB = kib(uint64(x.CurrentMemory.Value), x.CurrentMemory.Unit)
	}
	if t := x.CPUTune; t != nil {
		if q := t.Quota; q != nil && q.Value > 0 {
			period := uint64(100000)
			if t.Period != nil && t.Period.Value > 0 {
				period = t.Period.Value
			}
			c.CPULimit = int(uint64(q.Value) * 100 / period)
		}
		for _, p := range t.VCPUPin {
			c.Pinning[int(p.VCPU)] = p.CPUSet
		}
	}
	d := x.Devices
	if d == nil {
		return c, nil
	}
	c.Balloon = d.MemBalloon != nil && d.MemBalloon.Model != "none"
	c.Hostdevs = len(d.Hostdevs)
	for _, v := range d.Disks {
		if v.Target == nil {
			continue
		}
		k := DiskConfig{Target: v.Target.Dev, Bus: v.Target.Bus, CDROM: v.Device == "cdrom" || v.Device == "floppy"}
		if v.Driver != nil {
			k.Cache = v.Driver.Cache
		}
		k.source(v.Source)
		if v.Source != nil {
			k.Chain = 1
			for b := v.BackingStore; b != nil && hasImage(b.Source); b = b.BackingStore {
				k.Chain++
			}
		}
		if t := v.IOTune; t != nil {
			q := virt.DiskIoTune{TotalBytesSec: t.TotalBytesSec, ReadBytesSec: t.ReadBytesSec, WriteBytesSec: t.WriteBytesSec,
				TotalIopsSec: t.TotalIopsSec, ReadIopsSec: t.ReadIopsSec, WriteIopsSec: t.WriteIopsSec,
				TotalIopsSecMax: t.TotalIopsSecMax, TotalBytesSecMax: t.TotalBytesSecMax}
			if q != (virt.DiskIoTune{}) {
				k.Tune = &q
			}
		}
		c.Disks = append(c.Disks, k)
	}
	for _, v := range d.Interfaces {
		n := NICConfig{}
		if v.MAC != nil {
			n.MAC = strings.ToLower(v.MAC.Address)
		}
		if v.Model != nil {
			n.Model = v.Model.Type
		}
		if v.Target != nil {
			n.Dev = v.Target.Dev
		}
		if s := v.Source; s != nil {
			switch {
			case s.Network != nil:
				n.Network, n.Bridge = s.Network.Network, s.Network.Bridge
			case s.Bridge != nil:
				n.Bridge = s.Bridge.Bridge
			case s.Hostdev != nil:
				c.Hostdevs++
			}
		}
		if b := v.Bandwidth; b != nil {
			mbps := func(k *int) uint { return uint((uint64(num(k))*1024*8 + 500_000) / 1_000_000) }
			if b.Inbound != nil {
				n.InMbps = mbps(b.Inbound.Average)
			}
			if b.Outbound != nil {
				n.OutMbps = mbps(b.Outbound.Average)
			}
		}
		c.NICs = append(c.NICs, n)
	}
	return c, nil
}

// hasImage: the last <backingStore/> of a chain is empty.
func hasImage(s *libvirtxml.DomainDiskSource) bool {
	return s != nil && (s.File != nil && s.File.File != "" || s.Block != nil || s.Volume != nil || s.Network != nil)
}

func (k *DiskConfig) source(s *libvirtxml.DomainDiskSource) {
	switch {
	case s == nil:
	case s.File != nil:
		k.Path = s.File.File
	case s.Block != nil:
		k.Path = s.Block.Dev
	case s.Volume != nil:
		k.Pool, k.Volume = s.Volume.Pool, s.Volume.Volume
	case s.Network != nil:
		k.Network = s.Network.Protocol
		k.Path, _, _ = strings.Cut(s.Network.Name, "/") // the Ceph pool or the target
	}
}

// PoolOf names the storage pool a disk is in ("" when none of them holds it).
func (k DiskConfig) PoolOf(pools []Pool) string {
	if k.Pool != "" {
		return k.Pool
	}
	best, depth := "", -1
	for _, p := range pools {
		switch {
		case k.Path == "":
		case k.Network != "":
			if p.Type == k.Network && p.Source == k.Path {
				return p.Name
			}
		case p.Path != "" && Below(k.Path, p.Path) && len(p.Path) > depth:
			best, depth = p.Name, len(p.Path)
		}
	}
	return best
}

// Below reports whether file is in dir or a folder of it.
func Below(file, dir string) bool {
	file, dir = path.Clean(file), path.Clean(dir)
	return dir == "/" || file == dir || strings.HasPrefix(file, dir+"/")
}

// CPUSet reads "0-3,8,^2" into the processors it names.
func CPUSet(s string) map[int]bool {
	out := map[int]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		part, not := strings.CutPrefix(part, "^")
		from, to, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(from)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(to); err != nil || b-a > 4096 {
				continue
			}
		}
		for i := a; i <= b; i++ {
			if not {
				delete(out, i)
			} else {
				out[i] = true
			}
		}
	}
	return out
}
