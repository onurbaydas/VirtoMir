package diagnose

import (
	"strings"
	"time"
)

// Inventory is what one host has and what depends on what. Members of a cluster send each other
// theirs, so nothing secret belongs in it.
type Inventory struct {
	HostID     string    `json:"hostId"`
	Host       string    `json:"host"`
	Time       time.Time `json:"time"`
	Version    string    `json:"version,omitempty"`
	CPUModel   string    `json:"cpuModel,omitempty"`
	Hypervisor string    `json:"hypervisor,omitempty"`
	Libvirt    string    `json:"libvirt,omitempty"`
	CPUs       int       `json:"cpus"`
	MemMiB     uint64    `json:"memMiB"`
	MemUsedMiB uint64    `json:"memUsedMiB"`
	// Addresses are the host's own.
	Addresses    []string      `json:"addresses,omitempty"`
	Machines     []Machine     `json:"machines"`
	Pools        []Pool        `json:"pools"`
	Networks     []Network     `json:"networks"`
	Forwards     []Forward     `json:"forwards"`
	Backups      Backups       `json:"backups"`
	Replications []Replication `json:"replications"`
	// Zone is the DNS zone this host answers for ("" = none).
	Zone string `json:"zone,omitempty"`
	// Missing names what could not be read.
	Missing []string `json:"missing,omitempty"`
}

// Machine is one machine with what it needs.
type Machine struct {
	UUID      string `json:"uuid"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Container bool   `json:"container,omitempty"`
	Template  bool   `json:"template,omitempty"`
	Linked    bool   `json:"linked,omitempty"` // a linked clone needs its template's disks
	Autostart bool   `json:"autostart,omitempty"`
	VCPUs     int    `json:"vcpus"`
	MemMiB    uint64 `json:"memMiB"`
	Owner     string `json:"owner,omitempty"`
	Project   string `json:"project,omitempty"`
	// Hostdevs are devices of this host it holds (PCI, USB, a virtual function).
	Hostdevs int    `json:"hostdevs,omitempty"`
	Firewall string `json:"firewall,omitempty"` // "", "on": it has a firewall
	Disks    []Disk `json:"disks"`
	NICs     []NIC  `json:"nics"`
}

// Running reports whether the machine is on.
func (m Machine) Running() bool {
	switch m.State {
	case "running", "blocked", "paused", "shutting-down", "pm-suspended":
		return true
	}
	return false
}

// OnShared reports whether every disk of the machine is on storage other hosts reach too.
func (m Machine) OnShared() bool {
	for _, d := range m.Disks {
		if !d.CDROM && !d.Shared {
			return false
		}
	}
	return !m.Container
}

// Disk is one disk of a machine.
type Disk struct {
	Target    string `json:"target"`
	Pool      string `json:"pool,omitempty"`
	Shared    bool   `json:"shared,omitempty"`
	CDROM     bool   `json:"cdrom,omitempty"`
	SizeBytes uint64 `json:"sizeBytes,omitempty"`
}

// NIC is one adapter of a machine.
type NIC struct {
	Network   string   `json:"network,omitempty"`
	Bridge    string   `json:"bridge,omitempty"`
	MAC       string   `json:"mac,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
}

// Pool is a storage pool.
type Pool struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Path          string `json:"path,omitempty"`
	Source        string `json:"source,omitempty"`
	Active        bool   `json:"active"`
	CapacityBytes uint64 `json:"capacityBytes"`
	FreeBytes     uint64 `json:"freeBytes"`
	Fills         bool   `json:"fills"`
	// ThinData and ThinMeta are how full a thin pool really is, in percent.
	ThinData float64 `json:"thinData,omitempty"`
	ThinMeta float64 `json:"thinMeta,omitempty"`
	Shared   bool    `json:"shared,omitempty"`
}

// SharedPool reports whether a pool of this type (and file system) is reached by several hosts.
func SharedPool(kind, fileSystem string) bool {
	switch kind {
	case "netfs", "rbd", "linstor", "iscsi", "iscsi-direct", "gluster":
		return true
	}
	switch fileSystem {
	case "cephfs", "smb", "nfs", "nfs4", "glusterfs":
		return true
	}
	return false
}

// SamePool reports whether two hosts' pools are the same storage.
func SamePool(a, b Pool) bool {
	return a.Shared && b.Shared && a.Type == b.Type && a.Name == b.Name && a.Source == b.Source
}

// Network is a virtual network.
type Network struct {
	Name        string `json:"name"`
	Mode        string `json:"mode"`
	Bridge      string `json:"bridge,omitempty"`
	Subnet      string `json:"subnet,omitempty"`
	Subnet6     string `json:"subnet6,omitempty"`
	DHCP        bool   `json:"dhcp,omitempty"`
	Active      bool   `json:"active"`
	VNI         uint   `json:"vni,omitempty"`
	ClusterWide bool   `json:"clusterWide,omitempty"`
}

// Forward is a port of the host that leads to a machine.
type Forward struct {
	Protocol string `json:"protocol"`
	HostPort string `json:"hostPort"`
	Address  string `json:"address,omitempty"` // of the host; "" = all
	Network  string `json:"network"`
	Machine  string `json:"machine,omitempty"` // UUID
	To       string `json:"to,omitempty"`
	Port     int    `json:"port,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

// Backups is where backups of a host's machines go and when they are made.
type Backups struct {
	Dir  string `json:"dir,omitempty"`
	Pool string `json:"pool,omitempty"` // the storage pool the folder is in
	// Remote: the folder is on network storage, so it outlives this host.
	Remote    bool       `json:"remote,omitempty"`
	Schedules []Schedule `json:"schedules"`
	// Last is the newest backup of each machine, by UUID.
	Last map[string]time.Time `json:"last,omitempty"`
	// Offsite says where copies go, without credentials ("" = nowhere).
	Offsite     string `json:"offsite,omitempty"`
	OffsiteTool string `json:"offsiteTool,omitempty"`
}

// Schedule is one automatic snapshot, backup or restore test.
type Schedule struct {
	Machine string `json:"machine"`
	Kind    string `json:"kind"`
	Enabled bool   `json:"enabled"`
	When    string `json:"when"`
	Failed  string `json:"failed,omitempty"`
}

// Replication copies a ZFS dataset to another host.
type Replication struct {
	Source     string    `json:"source"`
	TargetHost string    `json:"targetHost"`
	Target     string    `json:"target"`
	Enabled    bool      `json:"enabled"`
	Minutes    int       `json:"minutes"`
	LastSync   time.Time `json:"lastSync,omitzero"`
	Error      string    `json:"error,omitempty"`
}

// MachineByID finds a machine.
func (i Inventory) MachineByID(uuid string) (Machine, bool) {
	for _, m := range i.Machines {
		if m.UUID == uuid {
			return m, true
		}
	}
	return Machine{}, false
}

// PoolByName finds a pool.
func (i Inventory) PoolByName(name string) (Pool, bool) {
	for _, p := range i.Pools {
		if p.Name == name {
			return p, true
		}
	}
	return Pool{}, false
}

// NetworkFolder reports whether dir is on a network file system, by the lines of /proc/mounts.
func NetworkFolder(mounts, dir string) bool {
	at, kind := "", ""
	for line := range strings.Lines(mounts) {
		f := strings.Fields(line)
		if len(f) >= 3 && Below(dir, f[1]) && len(f[1]) >= len(at) {
			at, kind = f[1], f[2]
		}
	}
	switch kind {
	case "nfs", "nfs4", "cifs", "smb3", "ceph", "fuse.glusterfs", "fuse.sshfs", "fuse.ceph":
		return true
	}
	return false
}
