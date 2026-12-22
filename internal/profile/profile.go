// Package profile is reusable sets of settings that many machines share (#60): sizes, CPU
// limits, network adapters, extra disks, a firewall, an HA policy and cloud-init. A
// machine names its profiles in its <metadata>; changing a profile changes its machines.
package profile

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Net is a network adapter every machine of the profile has.
type Net struct {
	Name    string `json:"name"`
	Network string `json:"network,omitempty"`
	Bridge  string `json:"bridge,omitempty"`
	Model   string `json:"model,omitempty"`
	VLAN    uint   `json:"vlan,omitempty"`
	InMbps  uint   `json:"inMbps,omitempty"`
	OutMbps uint   `json:"outMbps,omitempty"`
}

// Disk is an empty disk every machine of the profile gets. It is never taken away again:
// there may be data on it.
type Disk struct {
	Name    string           `json:"name"`
	Pool    string           `json:"pool"`
	SizeGiB uint64           `json:"sizeGiB"`
	IoTune  *virt.DiskIoTune `json:"iotune,omitempty"`
}

// HA is the high-availability policy of the profile's machines.
type HA struct {
	Enabled  bool   `json:"enabled"`
	Priority string `json:"priority,omitempty"` // critical, high, normal (default), low
}

// CloudInit is added to what a new machine is set up with; machines that exist ran theirs.
type CloudInit struct {
	User     string   `json:"user,omitempty"`
	Packages []string `json:"packages,omitempty"`
	SSHKeys  []string `json:"sshKeys,omitempty"`
}

// Profile is a named set of settings; what it leaves out stays as the machine has it.
type Profile struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	VCPUs       uint           `json:"vcpus,omitempty"`
	MemoryMiB   uint64         `json:"memoryMiB,omitempty"`
	CPUWeight   uint           `json:"cpuWeight,omitempty"`
	CPULimit    uint           `json:"cpuLimit,omitempty"`
	Autostart   *bool          `json:"autostart,omitempty"`
	Networks    []Net          `json:"networks,omitempty"`
	Disks       []Disk         `json:"disks,omitempty"`
	Firewall    *virt.Firewall `json:"firewall,omitempty"`
	HA          *HA            `json:"ha,omitempty"`
	CloudInit   *CloudInit     `json:"cloudInit,omitempty"`
	Created     time.Time      `json:"created"`
	Updated     time.Time      `json:"updated"`
}

func (p Profile) Key() string   { return p.ID }
func (p Profile) Label() string { return p.Name }

// Store keeps the profiles.
type Store = sharedstore.Store[Profile]

// Open loads the profiles.
func Open(path string) (*Store, error) { return sharedstore.Open[Profile]("profile", path) }

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}[a-z0-9]$`)

// Validate checks a profile; the values themselves are checked again by the host that
// applies them.
func (p Profile) Validate() error {
	bad := sharedstore.Invalidf
	switch {
	case !slug.MatchString(p.ID):
		return bad("a profile ID is 2 to 40 lower-case letters, digits and dashes")
	case strings.TrimSpace(p.Name) == "":
		return bad("a profile needs a name")
	case p.VCPUs > 512:
		return bad("a machine has at most 512 virtual CPUs")
	case p.MemoryMiB != 0 && (p.MemoryMiB < 64 || p.MemoryMiB > 16<<20):
		return bad("memory is between 64 MiB and 16 TiB")
	case p.CPUWeight != 0 && (p.CPUWeight < 2 || p.CPUWeight > 10000):
		return bad("the CPU weight is 2 to 10000")
	case p.HA != nil && !slices.Contains([]string{"", "critical", "high", "normal", "low"}, p.HA.Priority):
		return bad("the HA priority is critical, high, normal or low")
	}
	names := map[string]bool{}
	for _, n := range p.Networks {
		if !slug.MatchString(n.Name) || names["n"+n.Name] {
			return bad("every adapter needs a short name of its own (lower-case letters, digits and dashes)")
		}
		names["n"+n.Name] = true
		if (n.Network == "") == (n.Bridge == "") {
			return bad("adapter %s goes to a virtual network or to a bridge", n.Name)
		}
	}
	for _, d := range p.Disks {
		if !slug.MatchString(d.Name) || names["d"+d.Name] {
			return bad("every disk needs a short name of its own (lower-case letters, digits and dashes)")
		}
		names["d"+d.Name] = true
		if d.Pool == "" || d.SizeGiB < 1 || d.SizeGiB > 64<<10 {
			return bad("disk %s needs a pool and a size between 1 GiB and 64 TiB", d.Name)
		}
	}
	if c := p.CloudInit; c != nil {
		for _, k := range c.SSHKeys {
			if strings.ContainsAny(k, "\r\n") || len(strings.Fields(k)) < 2 {
				return bad("write one SSH public key per line")
			}
		}
	}
	return nil
}

// Alias is the libvirt alias that marks a device as profile's: kind is "net" or "disk".
func Alias(profileID, kind, name string) string {
	return "ua-profile_" + profileID + "_" + kind + "_" + name
}

// ParseAlias is Alias backwards.
func ParseAlias(alias string) (profileID, kind, name string, ok bool) {
	rest, ok := strings.CutPrefix(alias, "ua-profile_")
	f := strings.Split(rest, "_")
	if !ok || len(f) != 3 {
		return "", "", "", false
	}
	return f[0], f[1], f[2], true
}

// Merge is the single values of several profiles; a later profile wins. Adapters and disks
// stay with their own profile and are not merged.
func Merge(ps []Profile) Profile {
	var m Profile
	for _, p := range ps {
		if p.VCPUs != 0 {
			m.VCPUs = p.VCPUs
		}
		if p.MemoryMiB != 0 {
			m.MemoryMiB = p.MemoryMiB
		}
		if p.CPUWeight != 0 {
			m.CPUWeight = p.CPUWeight
		}
		if p.CPULimit != 0 {
			m.CPULimit = p.CPULimit
		}
		if p.Autostart != nil {
			m.Autostart = p.Autostart
		}
		if p.Firewall != nil {
			m.Firewall = p.Firewall
		}
		if p.HA != nil {
			m.HA = p.HA
		}
		if c := p.CloudInit; c != nil {
			if m.CloudInit == nil {
				m.CloudInit = &CloudInit{}
			}
			if c.User != "" {
				m.CloudInit.User = c.User
			}
			m.CloudInit.Packages = union(m.CloudInit.Packages, c.Packages)
			m.CloudInit.SSHKeys = union(m.CloudInit.SSHKeys, c.SSHKeys)
		}
	}
	return m
}

func union(a, b []string) []string {
	for _, v := range b {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(a, v) {
			a = append(a, v)
		}
	}
	return a
}

// Settings puts the profile's sizes into a machine's settings form.
func (p Profile) Settings(s virt.Settings) virt.Settings {
	if p.VCPUs != 0 && p.VCPUs != s.VCPUs {
		s.VCPUs = p.VCPUs
		if p.VCPUs > s.MaxVCPUs { // room for more needs another topology; one socket suits every guest
			s.MaxVCPUs, s.Sockets, s.Cores, s.Threads = p.VCPUs, 1, int(p.VCPUs), 1
		}
	}
	if p.MemoryMiB != 0 && (p.MemoryMiB != s.MemoryMiB || p.MemoryMiB != s.CurrentMemoryMiB) {
		s.MemoryMiB, s.CurrentMemoryMiB = p.MemoryMiB, p.MemoryMiB
	}
	if p.CPUWeight != 0 {
		s.CPUWeight = p.CPUWeight
	}
	if p.CPULimit != 0 {
		s.CPULimit = p.CPULimit
	}
	return s
}
