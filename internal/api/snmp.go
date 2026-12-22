package api

// SNMP (#91): VirtoMir as an AgentX sub-agent of the host's snmpd. Traps are an alert channel
// (internal/alerts); this is the part network monitoring polls.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/hostsetup"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/snmp"
)

const snmpFile = "snmp.json"

// SNMPSettings is what the card on the settings page shows.
type SNMPSettings struct {
	Enabled bool `json:"enabled"`
	hostsetup.SNMPAccess
	// The rest is told, not set.
	Installed bool   `json:"installed"` // snmpd is
	Connected bool   `json:"connected"`
	Error     string `json:"error,omitempty"`
	// EngineID is the sender of SNMPv3 traps, for snmptrapd's createUser.
	EngineID string `json:"engineId"`
	Root     string `json:"root"`
}

const snmpRoot = ".1.3.6.1.4.1.8072.9999.9999.8420"

type snmpState struct {
	mu    sync.Mutex
	cfg   SNMPSettings
	agent *snmp.Agent
	stop  context.CancelFunc
	ctx   context.Context
	apply sync.Mutex // one save at a time
}

func (s *Server) snmpRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/host/snmp", s.getSNMP)
	mux.HandleFunc("PUT /api/v1/host/snmp", s.putSNMP)
}

// RunSNMP serves until ctx ends, when it is turned on.
func (s *Server) RunSNMP(ctx context.Context) {
	if s.stateDir != "" {
		raw, err := os.ReadFile(filepath.Join(s.stateDir, snmpFile))
		if err == nil {
			err = json.Unmarshal(raw, &s.snmp.cfg)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("SNMP settings", "err", err)
		}
	}
	s.snmp.mu.Lock()
	s.snmp.ctx = ctx
	s.startSNMP()
	s.snmp.mu.Unlock()
	<-ctx.Done()
}

// startSNMP starts or stops the agent as the settings say; the caller holds the lock.
func (s *Server) startSNMP() {
	if s.snmp.stop != nil {
		s.snmp.stop()
		s.snmp.stop, s.snmp.agent = nil, nil
	}
	if !s.snmp.cfg.Enabled || s.snmp.ctx == nil {
		return
	}
	ctx, stop := context.WithCancel(s.snmp.ctx)
	s.snmp.stop = stop
	s.snmp.agent = &snmp.Agent{Socket: snmp.DefaultSocket, Root: snmp.Root, Descr: "VirtoMir", Log: s.log, Walk: s.snmpVars}
	go s.snmp.agent.Run(ctx)
}

func (s *Server) snmpSettings() SNMPSettings {
	s.snmp.mu.Lock()
	defer s.snmp.mu.Unlock()
	v := s.snmp.cfg
	v.Installed = s.hostSetup != nil && s.hostSetup.Installed("snmp")
	v.EngineID, v.Root = "0x"+hex.EncodeToString([]byte(snmp.EngineID())), snmpRoot
	if s.snmp.agent != nil {
		var err error
		if v.Connected, err = s.snmp.agent.State(); err != nil {
			v.Error = err.Error()
		}
	}
	return v
}

func (s *Server) getSNMP(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.snmpSettings())
}

func (s *Server) putSNMP(w http.ResponseWriter, r *http.Request) {
	var v SNMPSettings
	if !s.decode(w, r, &v) {
		return
	}
	s.snmp.apply.Lock()
	defer s.snmp.apply.Unlock()
	next := SNMPSettings{Enabled: v.Enabled, SNMPAccess: hostsetup.SNMPAccess{Community: strings.TrimSpace(v.Community), From: strings.TrimSpace(v.From)}}
	if next.Enabled {
		if s.hostSetup == nil || !s.hostSetup.Installed("snmp") {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "snmpd is not installed on this host"})
			return
		}
		if next.Community != "" {
			next.Listen = addressTowards(next.From)
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		if err := s.hostSetup.ConfigureSNMP(ctx, next.SNMPAccess, snmpRoot); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if s.stateDir != "" {
		raw, err := json.MarshalIndent(map[string]any{"enabled": next.Enabled, "community": next.Community, "from": next.From, "listen": next.Listen}, "", "  ")
		if err == nil {
			err = atomicfile.Write(filepath.Join(s.stateDir, snmpFile), raw, 0o600)
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.snmp.mu.Lock()
	s.snmp.cfg = next
	s.startSNMP()
	agent := s.snmp.agent
	s.snmp.mu.Unlock()
	for t := time.Now(); agent != nil && time.Since(t) < 3*time.Second; time.Sleep(100 * time.Millisecond) {
		if ok, _ := agent.State(); ok { // so that the answer says how it went
			break
		}
	}
	s.writeJSON(w, http.StatusOK, s.snmpSettings())
}

// addressTowards is the address of this host that a network reaches it on: the one its own
// packets to there leave from. Nothing is sent.
func addressTowards(network string) string {
	addr, _, _ := strings.Cut(network, "/")
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return ""
	}
	if n := ip.Next(); n.IsValid() && strings.Contains(network, "/") {
		ip = n
	}
	c, err := net.Dial("udp", netip.AddrPortFrom(ip, 161).String())
	if err != nil {
		return ""
	}
	defer c.Close()
	if a := c.LocalAddr().(*net.UDPAddr).IP; !a.IsLoopback() { // snmpd is there already
		return a.String()
	}
	return ""
}

// snmpVars reads what the MIB shows.
func (s *Server) snmpVars() []snmp.Var {
	h := snmp.Host{Name: s.hostName, Version: s.version}
	var snap live.Snapshot
	backlog, _, unsubscribe := s.live.Subscribe()
	unsubscribe()
	const mib = 1024
	if len(backlog) > 0 && json.Unmarshal(backlog[len(backlog)-1], &snap) == nil && snap.Connected {
		h.Libvirt = true
		h.CPUPercent, h.MemTotalMiB, h.MemUsedMiB = snap.Host.CPUPercent, float64(snap.Host.MemTotalKiB)/mib, float64(snap.Host.MemUsedKiB)/mib
		if io := snap.Host.IO; io != nil {
			h.DiskReadKiBps, h.DiskWriteKiBps = io.DiskReadBps/mib, io.DiskWriteBps/mib
			h.NetReceiveKiBps, h.NetTransmitKiBps = io.NetRxBps/mib, io.NetTxBps/mib
		}
		for _, d := range snap.Domains {
			m := snmp.Machine{UUID: d.UUID, Name: d.Name, State: string(d.State), VCPUs: int(d.VCPUs), MemoryMiB: float64(d.MemoryKiB) / mib, CPUPercent: d.CPUPercent}
			for _, x := range d.Disks {
				m.DiskReadKiBps += x.ReadBps / mib
				m.DiskWriteKiBps += x.WriteBps / mib
			}
			for _, x := range d.Nets {
				m.NetReceiveKiBps += x.RxBps / mib
				m.NetTransmitKiBps += x.TxBps / mib
			}
			h.Machines = append(h.Machines, m)
		}
	}
	if pools, err := s.backend.ListPools(); err == nil {
		for _, p := range pools {
			x := snmp.Pool{Name: p.Name, Type: p.Type, Active: p.Active, SizeMiB: float64(p.CapacityBytes) / mib / mib, FreeMiB: float64(p.AvailableBytes) / mib / mib}
			if p.CapacityBytes > 0 {
				x.UsedPercent = 100 * (1 - float64(p.AvailableBytes)/float64(p.CapacityBytes))
			}
			h.Pools = append(h.Pools, x)
		}
	}
	if s.cluster != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // snmpd waits 5 s in all
		defer cancel()
		members, _ := s.memberStatuses(ctx)
		if len(members) > 1 {
			for _, m := range members {
				h.Members = append(h.Members, snmp.Member{ID: m.ID, Name: m.Name, Reachable: m.Reachable})
			}
		}
	}
	if s.haMgr != nil {
		st := s.haMgr.Status()
		h.HA, h.Quorum = st.Clustered && len(st.Machines) > 0, st.Quorum.Quorate
	}
	if s.alerts != nil {
		for _, a := range s.alerts.List() {
			switch {
			case a.Resolved != nil:
			case a.Severity == "critical":
				h.Criticals++
			default:
				h.Warnings++
			}
		}
	}
	return h.Vars()
}
