package gitops

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/onurbaydas/virtomir/internal/virt"
)

const exportHead = `# The networks and virtual machines VirtoMir has now. Put this file into your Git repository:
# nothing changes until you change it. To have a new machine made from a copy of an entry, add
# where it starts from, such as "image: debian-13" and "cloudInit: {sshKeys: [...]}".
`

// Export writes what is there as files would describe it.
func (e *Engine) Export(ctx context.Context) ([]byte, error) {
	w := e.world(ctx, nil, nil)
	var out bytes.Buffer
	out.WriteString(exportHead)
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	names := map[string]bool{}
	for _, h := range w.hosts {
		if h.err != nil {
			return nil, fmt.Errorf("%s does not answer: %w", h.name, h.err)
		}
		host := ""
		if len(w.hosts) > 1 {
			host = h.name
		}
		for _, n := range h.networks {
			o := Network{Kind: "Network", Name: n.Name, Host: host, Mode: n.Mode, Subnet: netOf(n.Subnet), DHCPStart: n.DHCPStart, DHCPEnd: n.DHCPEnd}
			if n.Mode == "bridge" {
				o = Network{Kind: "Network", Name: n.Name, Host: host, Mode: n.Mode, Bridge: n.Bridge}
			} else if n.Subnet != "" && n.DHCPStart == "" {
				o.DHCP = new(bool)
			}
			if n.Name == "default" || n.VNI != 0 || (&o).check() != nil { // libvirt's own, or a kind files do not know
				continue
			}
			if err := enc.Encode(o); err != nil {
				return nil, err
			}
		}
		domains := slices.Clone(h.domains)
		slices.SortFunc(domains, func(a, b virt.Domain) int { return strings.Compare(a.Name, b.Name) })
		for _, d := range domains {
			if d.Template || d.Kind == "container" || !nameRE.MatchString(d.Name) || names[d.Name] {
				continue
			}
			now := e.machineNow(ctx, h.id, d.UUID)
			if now.err != nil {
				return nil, fmt.Errorf("%s: %w", d.Name, now.err)
			}
			names[d.Name] = true
			if err := enc.Encode(describe(d, now, host)); err != nil {
				return nil, err
			}
		}
	}
	return out.Bytes(), enc.Close()
}

func describe(d virt.Domain, now machineNow, host string) Machine {
	on := d.Autostart
	m := Machine{Kind: "Machine", Name: d.Name, Host: host, VCPUs: now.settings.VCPUs, MemoryMiB: now.settings.MemoryMiB, DiskGiB: now.diskBytes >> 30, Autostart: &on}
	if t := strings.TrimSpace(now.settings.Description); t != "" {
		m.Description = &t
	}
	if len(now.backups) == 1 && now.backups[0].Enabled {
		b := now.backups[0]
		m.Backup = &Backup{Every: b.Every, Hours: b.Hours, At: b.At, Weekday: b.Weekday, Keep: b.Keep, KeepDaily: b.KeepDaily, KeepWeekly: b.KeepWeekly, KeepMonthly: b.KeepMonthly, KeepYearly: b.KeepYearly, FullEvery: b.FullEvery}
		if b.Every == "hours" {
			m.Backup.At = ""
		}
	}
	if f := now.firewall; f.Enabled {
		m.Firewall = &FirewallRules{DefaultIn: orStr(f.DefaultIn, "accept"), DefaultOut: orStr(f.DefaultOut, "accept")}
		if f.AntiSpoof {
			yes := true
			m.Firewall.AntiSpoof = &yes
		}
		for _, r := range f.Rules {
			m.Firewall.Rules = append(m.Firewall.Rules, Rule{Direction: r.Direction, Action: r.Action, Protocol: r.Protocol, Ports: r.Ports, Remote: r.Remote, Comment: r.Comment})
		}
	}
	return m
}
