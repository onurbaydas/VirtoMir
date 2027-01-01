// Package gitops keeps machines as YAML files in a Git repository say they should be: it reads
// the files, compares them with what is there, and makes or changes what differs. Nothing is
// ever deleted or made anew by itself (docs/gitops.md).
package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Files are the YAML files by their path.
type Files map[string][]byte

// Limits of what is read.
const (
	maxFiles    = 500
	maxFileSize = 1 << 20
	maxObjects  = 2000
)

// Object is one document of a file.
type Object struct {
	File    string
	Line    int
	Machine *Machine
	Network *Network
}

// Machine is "kind: Machine". What is left out is left as it is on a machine that exists.
type Machine struct {
	Kind        string         `yaml:"kind"`
	Name        string         `yaml:"name"`
	Host        string         `yaml:"host,omitempty"` // a cluster member's name; empty: this host, or wherever it is
	Description *string        `yaml:"description,omitempty"`
	OS          string         `yaml:"os,omitempty"`    // linux (default), windows, other
	Image       string         `yaml:"image,omitempty"` // a name of the image catalogue, or a path on the host
	ISO         string         `yaml:"iso,omitempty"`
	Firmware    string         `yaml:"firmware,omitempty"`
	Project     string         `yaml:"project,omitempty"`
	Pool        string         `yaml:"pool,omitempty"`
	DiskGiB     uint64         `yaml:"diskGiB,omitempty"`
	VCPUs       uint           `yaml:"vcpus,omitempty"`
	MemoryMiB   uint64         `yaml:"memoryMiB,omitempty"`
	Network     string         `yaml:"network,omitempty"` // default: "default"; "none"
	Bridge      string         `yaml:"bridge,omitempty"`
	CloudInit   *CloudInit     `yaml:"cloudInit,omitempty"`
	Running     *bool          `yaml:"running,omitempty"`
	Autostart   *bool          `yaml:"autostart,omitempty"`
	Backup      *Backup        `yaml:"backup,omitempty"`
	Firewall    *FirewallRules `yaml:"firewall,omitempty"`
}

// CloudInit is used once, when the machine is made.
type CloudInit struct {
	Hostname string   `yaml:"hostname,omitempty"`
	User     string   `yaml:"user,omitempty"`
	SSHKeys  []string `yaml:"sshKeys,omitempty"`
	Packages []string `yaml:"packages,omitempty"`
	UserData string   `yaml:"userData,omitempty"`
}

type Backup struct {
	Every       string `yaml:"every,omitempty"` // daily (default), weekly, hours
	Hours       int    `yaml:"hours,omitempty"`
	At          string `yaml:"at,omitempty"`
	Weekday     int    `yaml:"weekday,omitempty"`
	Keep        int    `yaml:"keep,omitempty"`
	KeepDaily   int    `yaml:"keepDaily,omitempty"`
	KeepWeekly  int    `yaml:"keepWeekly,omitempty"`
	KeepMonthly int    `yaml:"keepMonthly,omitempty"`
	KeepYearly  int    `yaml:"keepYearly,omitempty"`
	FullEvery   int    `yaml:"fullEvery,omitempty"`
}

func (b Backup) schedule() schedule.Schedule {
	s := schedule.Schedule{Kind: schedule.Backups, Enabled: true, Every: orStr(b.Every, "daily"), Hours: b.Hours, At: b.At, Weekday: b.Weekday,
		Keep: b.Keep, KeepDaily: b.KeepDaily, KeepWeekly: b.KeepWeekly, KeepMonthly: b.KeepMonthly, KeepYearly: b.KeepYearly, FullEvery: b.FullEvery}
	if s.Every != "hours" {
		s.At = orStr(s.At, "02:00")
	}
	if s.Keep == 0 {
		s.Keep = 7
	}
	return s
}

// FirewallRules is a machine's firewall; being there switches it on unless enabled says no.
type FirewallRules struct {
	Enabled    *bool  `yaml:"enabled,omitempty"`
	DefaultIn  string `yaml:"defaultIn,omitempty"`  // drop (default) or accept
	DefaultOut string `yaml:"defaultOut,omitempty"` // accept (default) or drop
	AntiSpoof  *bool  `yaml:"antiSpoof,omitempty"`
	Rules      []Rule `yaml:"rules,omitempty"`
}

type Rule struct {
	Direction string `yaml:"direction,omitempty"` // in (default), out
	Action    string `yaml:"action,omitempty"`    // accept (default), drop, reject
	Protocol  string `yaml:"protocol,omitempty"`  // tcp (default), udp, icmp, all
	Ports     string `yaml:"ports,omitempty"`
	Remote    string `yaml:"remote,omitempty"`
	Comment   string `yaml:"comment,omitempty"`
}

func (f FirewallRules) firewall() virt.Firewall {
	w := virt.Firewall{Enabled: f.Enabled == nil || *f.Enabled, DefaultIn: orStr(f.DefaultIn, "drop"), DefaultOut: orStr(f.DefaultOut, "accept"),
		AntiSpoof: f.AntiSpoof != nil && *f.AntiSpoof, Rules: []virt.FirewallRule{}}
	for _, r := range f.Rules {
		w.Rules = append(w.Rules, virt.FirewallRule{Direction: orStr(r.Direction, "in"), Action: orStr(r.Action, "accept"), Protocol: orStr(r.Protocol, "tcp"),
			Ports: r.Ports, Remote: r.Remote, Comment: r.Comment})
	}
	return w
}

// Network is "kind: Network". One that exists is compared, never changed: machines hang on it.
type Network struct {
	Kind      string `yaml:"kind"`
	Name      string `yaml:"name"`
	Host      string `yaml:"host,omitempty"`
	Mode      string `yaml:"mode,omitempty"` // nat (default), route, isolated, bridge
	Subnet    string `yaml:"subnet,omitempty"`
	DHCP      *bool  `yaml:"dhcp,omitempty"` // default: yes, with a subnet
	DHCPStart string `yaml:"dhcpStart,omitempty"`
	DHCPEnd   string `yaml:"dhcpEnd,omitempty"`
	Bridge    string `yaml:"bridge,omitempty"`
}

var (
	nameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	unknownRE = regexp.MustCompile(`field (\S+) not found in type \S+`)
	lineRE    = regexp.MustCompile(`line (\d+): `)
)

// Parse reads every document. A problem names its file and line; with any problem nothing of
// the files may be applied.
func Parse(files Files) (objs []Object, problems []string) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	seen := map[string]string{}
	for _, name := range names {
		dec := yaml.NewDecoder(bytes.NewReader(files[name]))
		for {
			var doc yaml.Node
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				problems = append(problems, name+": "+strings.TrimPrefix(err.Error(), "yaml: "))
				break
			}
			if len(doc.Content) == 0 || doc.Content[0].Tag == "!!null" {
				continue
			}
			o, line, err := object(doc.Content[0])
			where := fmt.Sprintf("%s:%d", name, line)
			if err != nil {
				problems = append(problems, where+": "+err.Error())
				continue
			}
			o.File, o.Line = name, line
			if first, twice := seen[o.key()]; twice {
				problems = append(problems, fmt.Sprintf("%s: %s is already described at %s", where, o.key(), first))
				continue
			}
			seen[o.key()] = where
			if objs = append(objs, o); len(objs) > maxObjects {
				return nil, []string{fmt.Sprintf("more than %d machines and networks", maxObjects)}
			}
		}
	}
	return objs, problems
}

func (o Object) key() string {
	if o.Network != nil {
		return "Network " + o.Network.Host + "/" + o.Network.Name
	}
	return "Machine " + o.Machine.Name // wherever it is: a name belongs to one machine
}

func object(n *yaml.Node) (o Object, line int, err error) {
	if n.Kind != yaml.MappingNode {
		return o, n.Line, errors.New(`expected "kind: Machine" or "kind: Network" and its fields`)
	}
	kind := ""
	if k := find(n, "kind"); k != nil {
		kind = k.Value
	}
	// yaml.v3 looks for unknown fields only when it reads text.
	text, err := yaml.Marshal(n)
	if err != nil {
		return o, n.Line, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(text))
	dec.KnownFields(true)
	switch kind {
	case "Machine":
		o.Machine = new(Machine)
		err = dec.Decode(o.Machine)
	case "Network":
		o.Network = new(Network)
		err = dec.Decode(o.Network)
	default:
		return o, n.Line, fmt.Errorf("kind %q is not known; there are Machine and Network", kind)
	}
	if err != nil {
		if m := unknownRE.FindStringSubmatch(err.Error()); m != nil {
			line = n.Line
			if k := findKey(n, m[1]); k != nil {
				line = k.Line
			}
			if m[1] == "password" || m[1] == "rootPassword" {
				return o, line, errors.New("passwords do not belong in Git; give cloudInit.sshKeys instead")
			}
			return o, line, fmt.Errorf("the field %q is not known", m[1])
		}
		msg := strings.TrimSpace(strings.TrimPrefix(err.Error(), "yaml: unmarshal errors:"))
		return o, n.Line, errors.New(lineRE.ReplaceAllString(msg, ""))
	}
	if o.Machine != nil {
		err = o.Machine.check()
	} else {
		err = o.Network.check()
	}
	return o, n.Line, err
}

func find(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func findKey(n *yaml.Node, key string) *yaml.Node {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return n.Content[i]
			}
		}
	}
	for _, c := range n.Content {
		if k := findKey(c, key); k != nil {
			return k
		}
	}
	return nil
}

func (m *Machine) check() error {
	if !nameRE.MatchString(m.Name) {
		return errors.New("name: letters, digits, dots, dashes and underscores, at most 63")
	}
	m.OS = orStr(m.OS, "linux")
	if !slices.Contains([]string{"linux", "windows", "other"}, m.OS) {
		return errors.New("os: linux, windows or other")
	}
	if m.Firmware != "" && m.Firmware != "uefi" && m.Firmware != "bios" {
		return errors.New("firmware: uefi or bios")
	}
	if m.Network != "" && m.Bridge != "" {
		return errors.New("give network or bridge, not both")
	}
	if m.Image != "" && m.ISO != "" {
		return errors.New("give image or iso, not both")
	}
	for what, p := range map[string]string{"image": m.Image, "iso": m.ISO} {
		if strings.Contains(p, "/") && (!path.IsAbs(p) || path.Clean(p) != p) || what == "iso" && p != "" && !path.IsAbs(p) {
			return fmt.Errorf("%s: %s is no full path on the host", what, p)
		}
	}
	if m.CloudInit != nil {
		if m.Image == "" {
			return errors.New("cloudInit needs image")
		}
		if m.CloudInit.UserData == "" && len(m.CloudInit.SSHKeys) == 0 {
			return errors.New("cloudInit: give sshKeys, or nobody can sign in")
		}
		for _, k := range m.CloudInit.SSHKeys {
			if strings.Contains(k, "PRIVATE KEY") {
				return errors.New("cloudInit.sshKeys: this is a private key. Take it out of the repository and make a new one")
			}
		}
	}
	if m.Backup != nil {
		s := m.Backup.schedule()
		s.Domain = "new"
		if err := s.Check(); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	}
	if m.Firewall != nil {
		if err := m.Firewall.firewall().Check(); err != nil {
			return fmt.Errorf("firewall: %w", err)
		}
	}
	return nil
}

// newProblem tells what is missing to make the machine.
func (m *Machine) newProblem() string {
	switch {
	case m.VCPUs == 0 || m.MemoryMiB == 0:
		return "to make it, vcpus and memoryMiB are needed"
	case m.DiskGiB == 0:
		return "to make it, diskGiB is needed"
	case m.Image == "" && m.ISO == "":
		return "to make it, image or iso is needed"
	}
	return ""
}

func (m *Machine) spec() virt.CreateSpec {
	s := virt.CreateSpec{Name: m.Name, OS: m.OS, VCPUs: int(m.VCPUs), MemoryMiB: m.MemoryMiB, Firmware: m.Firmware, Pool: m.Pool, DiskGiB: m.DiskGiB, ISO: m.ISO, BaseImage: m.Image}
	if m.Image != "" && !strings.Contains(m.Image, "/") {
		s.BaseImage = "catalog:" + m.Image
	}
	if m.OS == "windows" && m.Firmware != "bios" {
		s.SecureBoot, s.TPM = true, true
	}
	switch {
	case m.Bridge != "":
		s.Network = &virt.NICSpec{Bridge: m.Bridge}
	case m.Network != "none":
		s.Network = &virt.NICSpec{Network: orStr(m.Network, "default")}
	}
	if c := m.CloudInit; c != nil {
		s.CloudInit = &virt.CloudInit{Hostname: orStr(c.Hostname, m.Name), User: orStr(c.User, "admin"), SSHKeys: c.SSHKeys, Packages: c.Packages, UserData: c.UserData}
	}
	return s
}

func (n *Network) check() error {
	if !nameRE.MatchString(n.Name) {
		return errors.New("name: letters, digits, dots, dashes and underscores, at most 63")
	}
	n.Mode = orStr(n.Mode, "nat")
	switch n.Mode {
	case "nat", "route", "isolated":
		if n.Subnet == "" {
			return errors.New("subnet is needed, such as 10.20.0.0/24")
		}
	case "bridge":
		if n.Bridge == "" {
			return errors.New("bridge is needed: the bridge of the host")
		}
	default:
		return errors.New("mode: nat, route, isolated or bridge")
	}
	return nil
}

func (n *Network) spec() virt.NetworkSpec {
	return virt.NetworkSpec{Name: n.Name, Mode: n.Mode, Subnet: n.Subnet, DHCP: n.Subnet != "" && (n.DHCP == nil || *n.DHCP), DHCPStart: n.DHCPStart, DHCPEnd: n.DHCPEnd, Bridge: n.Bridge}
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
