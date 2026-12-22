package snmp

import (
	"hash/fnv"
)

// Root is virtomirMIB. VirtoMir has no enterprise number of its own yet; until then the
// objects are below Net-SNMP's number for local use (netSnmpPlaypen).
var Root = OID{1, 3, 6, 1, 4, 1, 8072, 9999, 9999, 8420}

// The parts of the MIB, in contrib/snmp/VIRTOMIR-MIB.txt.
var (
	notifications = Root.with(0)
	hostObjects   = Root.with(1, 1)
	machineEntry  = Root.with(1, 2, 1)
	poolEntry     = Root.with(1, 3, 1)
	memberEntry   = Root.with(1, 4, 1)
	alertObjects  = Root.with(1, 5)
)

// Host is what the agent tells about the host. Percentages are in hundredths.
type Host struct {
	Name, Version                                                    string
	Libvirt                                                          bool
	CPUPercent                                                       float64
	MemTotalMiB, MemUsedMiB                                          float64
	Warnings, Criticals                                              int
	DiskReadKiBps, DiskWriteKiBps, NetReceiveKiBps, NetTransmitKiBps float64
	Machines                                                         []Machine
	Pools                                                            []Pool
	Members                                                          []Member
	// HA is on, and then whether this side has the majority.
	HA     bool
	Quorum bool
}

type Machine struct {
	UUID, Name, State                                                string
	VCPUs                                                            int
	MemoryMiB, CPUPercent                                            float64
	DiskReadKiBps, DiskWriteKiBps, NetReceiveKiBps, NetTransmitKiBps float64
}

type Pool struct {
	Name, Type                    string
	Active                        bool
	SizeMiB, FreeMiB, UsedPercent float64
}

type Member struct {
	ID, Name  string
	Reachable bool
}

// states of virtomirMachineState.
var states = map[string]int32{"running": 1, "blocked": 1, "paused": 2, "pm-suspended": 2, "shutting-down": 3, "shutoff": 4, "crashed": 5}

func truth(b bool) int32 { // TruthValue
	if b {
		return 1
	}
	return 2
}

// indexer gives every row a number that stays the same as long as the thing exists, also
// after a restart: monitoring systems keep their history by it.
type indexer map[uint32]bool

func (x indexer) of(key string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	i := h.Sum32()&0x7fffffff | 1
	for x[i] {
		i = (i + 2) & 0x7fffffff
	}
	x[i] = true
	return i
}

// Vars lays the host out as MIB objects.
func (h Host) Vars() []Var {
	var out []Var
	scalar := func(n uint32, v any) { out = append(out, Var{hostObjects.with(n, 0), v}) }
	running := 0
	for _, m := range h.Machines {
		if m.State == "running" {
			running++
		}
	}
	scalar(1, h.Name)
	scalar(2, h.Version)
	scalar(3, truth(h.Libvirt))
	scalar(4, ToGauge(h.CPUPercent*100))
	scalar(5, ToGauge(h.MemTotalMiB))
	scalar(6, ToGauge(h.MemUsedMiB))
	scalar(7, ToGauge(float64(len(h.Machines))))
	scalar(8, ToGauge(float64(running)))
	scalar(9, ToGauge(float64(h.Warnings)))
	scalar(10, ToGauge(float64(h.Criticals)))
	scalar(11, ToGauge(float64(len(h.Members))))
	q := int32(3) // off
	if h.HA {
		q = truth(h.Quorum)
	}
	scalar(12, q)
	scalar(13, ToGauge(h.DiskReadKiBps))
	scalar(14, ToGauge(h.DiskWriteKiBps))
	scalar(15, ToGauge(h.NetReceiveKiBps))
	scalar(16, ToGauge(h.NetTransmitKiBps))
	row := func(entry OID, index uint32, cells ...any) {
		for i, v := range cells {
			out = append(out, Var{entry.with(uint32(i)+2, index), v})
		}
	}
	ids := indexer{}
	for _, m := range h.Machines {
		state := states[m.State]
		if state == 0 {
			state = 6 // unknown
		}
		row(machineEntry, ids.of(m.UUID), m.Name, m.UUID, state, ToGauge(float64(m.VCPUs)), ToGauge(m.MemoryMiB), ToGauge(m.CPUPercent*100),
			ToGauge(m.DiskReadKiBps), ToGauge(m.DiskWriteKiBps), ToGauge(m.NetReceiveKiBps), ToGauge(m.NetTransmitKiBps))
	}
	ids = indexer{}
	for _, p := range h.Pools {
		row(poolEntry, ids.of(p.Name), p.Name, p.Type, truth(p.Active), ToGauge(p.SizeMiB), ToGauge(p.FreeMiB), ToGauge(p.UsedPercent*100))
	}
	ids = indexer{}
	for _, m := range h.Members {
		row(memberEntry, ids.of(m.ID), m.Name, truth(m.Reachable))
	}
	return out
}
