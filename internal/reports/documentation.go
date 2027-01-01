package reports

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The documentation of an installation: every host, network, pool and machine in one document
// somebody can read who has never seen it, and what changed since the last one (ADR-0103).

// Network is what the documentation says about one.
type Network struct {
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	Bridge string `json:"bridge,omitempty"`
	Subnet string `json:"subnet,omitempty"`
	DHCP   string `json:"dhcp,omitempty"`
	Active bool   `json:"active"`
}

// Drive is a disk of a machine; Card an adapter.
type Drive struct {
	Target string `json:"target"`
	Source string `json:"source,omitempty"`
	Bytes  uint64 `json:"bytes"`
}

type Card struct {
	MAC       string   `json:"mac,omitempty"`
	Network   string   `json:"network,omitempty"` // the name, without libvirt's words around it
	Addresses []string `json:"addresses,omitempty"`
}

const lastDocumentation = "documentation.json"

type documented struct {
	At    time.Time   `json:"at"`
	Hosts []HostFacts `json:"hosts"`
}

// previous is what the last documentation was made of; nil the first time.
func (s *Store) previous() *documented {
	raw, err := os.ReadFile(filepath.Join(s.dir, lastDocumentation))
	if err != nil {
		return nil
	}
	var d documented
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	return &d
}

// remember keeps what the next one is compared with. Hosts that did not answer stay as they
// were: otherwise everything on them would be new the next time.
func (s *Store) remember(f Facts, old *documented, now time.Time) error {
	d := documented{At: now.UTC()}
	for _, h := range f.Hosts {
		h.Backups, h.Compliance = nil, nil
		d.Hosts = append(d.Hosts, h)
	}
	if old != nil {
		for _, h := range old.Hosts {
			if slices.Contains(f.Missing, h.Name) {
				d.Hosts = append(d.Hosts, h)
			}
		}
	}
	return s.write(lastDocumentation, d)
}

func several(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprint(n, " ", noun)
}

type placed struct {
	Machine
	host string
}

func machinesOf(hosts []HostFacts) map[string]placed {
	out := map[string]placed{}
	for _, h := range hosts {
		for _, m := range h.Machines {
			out[strings.ToLower(m.UUID)] = placed{m, h.Name}
		}
	}
	return out
}

// changes says in sentences what is different. Hosts that did not answer are left out.
func changes(old *documented, f Facts) []string {
	out := []string{}
	if old == nil {
		return out
	}
	silent := func(host string) bool { return slices.Contains(f.Missing, host) }
	was, is := map[string]HostFacts{}, map[string]HostFacts{}
	for _, h := range old.Hosts {
		was[h.Name] = h
	}
	for _, h := range f.Hosts {
		is[h.Name] = h
		o, ok := was[h.Name]
		if !ok {
			out = append(out, "Host "+h.Name+" is new")
			continue
		}
		if o.CPUs != h.CPUs || o.MemoryKiB>>20 != h.MemoryKiB>>20 {
			out = append(out, fmt.Sprintf("Host %s: %d CPUs and %s of memory, was %d and %s", h.Name, h.CPUs, gib(h.MemoryKiB<<10), o.CPUs, gib(o.MemoryKiB<<10)))
		}
		out = append(out, named("Network", h.Name, o.Networks, h.Networks, func(n Network) string { return n.Name })...)
		out = append(out, named("Storage pool", h.Name, o.Pools, h.Pools, func(p Pool) string { return p.Name })...)
	}
	for name := range was {
		if _, ok := is[name]; !ok && !silent(name) {
			out = append(out, "Host "+name+" is gone")
		}
	}
	before, now := machinesOf(old.Hosts), machinesOf(f.Hosts)
	for id, m := range now {
		o, ok := before[id]
		if !ok {
			out = append(out, "Machine "+m.Name+" is new on "+m.host)
			continue
		}
		var d []string
		if o.Name != m.Name {
			d = append(d, "was called "+o.Name)
		}
		if o.host != m.host {
			d = append(d, "moved from "+o.host+" to "+m.host)
		}
		if o.VCPUs != m.VCPUs {
			d = append(d, fmt.Sprintf("%s, was %d", several(m.VCPUs, "vCPU"), o.VCPUs))
		}
		if o.MemoryMiB != m.MemoryMiB {
			d = append(d, fmt.Sprintf("%d MiB of memory, was %d", m.MemoryMiB, o.MemoryMiB))
		}
		if o.DiskBytes != m.DiskBytes || o.Disks != m.Disks {
			d = append(d, fmt.Sprintf("%s on %s, was %s on %d", gib(m.DiskBytes), several(m.Disks, "disk"), gib(o.DiskBytes), o.Disks))
		}
		if len(d) > 0 {
			out = append(out, "Machine "+m.Name+": "+strings.Join(d, ", "))
		}
	}
	for id, m := range before {
		if _, ok := now[id]; !ok && !silent(m.host) {
			out = append(out, "Machine "+m.Name+" is gone from "+m.host)
		}
	}
	slices.Sort(out)
	return out
}

func named[T any](what, host string, was, is []T, name func(T) string) (out []string) {
	has := func(list []T, n string) bool {
		return slices.ContainsFunc(list, func(x T) bool { return name(x) == n })
	}
	for _, x := range is {
		if !has(was, name(x)) {
			out = append(out, what+" "+name(x)+" is new on "+host)
		}
	}
	for _, x := range was {
		if !has(is, name(x)) {
			out = append(out, what+" "+name(x)+" is gone from "+host)
		}
	}
	return out
}

// Documentation is the JSON form.
type Documentation struct {
	GeneratedAt time.Time   `json:"generatedAt"`
	Since       *time.Time  `json:"since,omitempty"`
	Changes     []string    `json:"changes"`
	Hosts       []HostFacts `json:"hosts"`
	Missing     []string    `json:"missing,omitempty"`
}

func documentation(f Facts, format Format, title string, now time.Time, old *documented) (string, []byte, error) {
	f.Hosts = slices.Clone(f.Hosts)
	slices.SortFunc(f.Hosts, func(a, b HostFacts) int { return cmp.Compare(a.Name, b.Name) })
	n := 0
	for i := range f.Hosts {
		h := &f.Hosts[i]
		h.Machines = slices.Clone(h.Machines)
		slices.SortFunc(h.Machines, func(a, b Machine) int { return cmp.Compare(a.Name, b.Name) })
		n += len(h.Machines)
	}
	ch := changes(old, f)
	summary := several(len(f.Hosts), "host") + ", " + several(n, "machine")
	if old != nil {
		summary += " · " + several(len(ch), "change") + " since " + old.At.Local().Format("2006-01-02")
	}
	if format == JSON {
		d := Documentation{GeneratedAt: now.UTC(), Changes: ch, Hosts: f.Hosts, Missing: f.Missing}
		if old != nil {
			d.Since = &old.At
		}
		b, err := json.MarshalIndent(d, "", "  ")
		return summary, b, err
	}
	var w writer
	if format == Markdown {
		w = &markdown{}
	} else {
		w = &htmlDoc{}
	}
	document(w, f, ch, old, now)
	if format == Markdown {
		return summary, []byte("# " + mdText(title) + "\n\n" + mdText(summary) + "\n" + w.String()), nil
	}
	return summary, []byte(page(title, summary, w.String()+missingNote(f))), nil
}

// writer is the little both forms need.
type writer interface {
	heading(level int, text string)
	para(text string)
	list(items []string)
	table(head []string, rows [][]string)
	String() string
}

func document(w writer, f Facts, ch []string, old *documented, now time.Time) {
	if old != nil {
		w.heading(2, "What changed since "+old.At.Local().Format("2006-01-02 15:04"))
		if len(ch) == 0 {
			w.para("Nothing.")
		} else {
			w.list(ch)
		}
	}
	w.heading(2, "Hosts")
	var rows [][]string
	for _, h := range f.Hosts {
		rows = append(rows, []string{h.Name, strings.TrimSpace(fmt.Sprintf("%d × %s", h.CPUs, orDash(h.CPUModel))), gib(h.MemoryKiB << 10), orDash(h.Software), fmt.Sprint(len(h.Machines))})
	}
	w.table([]string{"Host", "CPUs", "Memory", "Software", "Machines"}, rows)
	for _, h := range f.Hosts {
		w.heading(2, h.Name)
		if len(h.Networks) > 0 {
			w.heading(3, "Networks")
			rows = nil
			for _, x := range h.Networks {
				var on []string
				for _, m := range h.Machines {
					for _, c := range m.Cards {
						if c.Network == x.Name {
							on = append(on, strings.TrimSpace(m.Name+" "+strings.Join(c.Addresses, " ")))
						}
					}
				}
				mode := x.Mode
				if !x.Active {
					mode += ", off"
				}
				rows = append(rows, []string{x.Name, mode, orDash(x.Bridge), orDash(x.Subnet), orDash(x.DHCP), orDash(strings.Join(on, ", "))})
			}
			w.table([]string{"Network", "Kind", "Bridge", "Addresses", "Handed out", "Machines"}, rows)
		}
		if len(h.Pools) > 0 {
			w.heading(3, "Storage")
			rows = nil
			for _, p := range h.Pools {
				size := "off"
				if p.Active {
					size = gib(p.CapacityBytes) + ", " + gib(p.AvailableBytes) + " free"
				}
				rows = append(rows, []string{p.Name, p.Type, orDash(p.Path), size})
			}
			w.table([]string{"Pool", "Type", "Path", "Size"}, rows)
		}
		if len(h.Machines) == 0 {
			continue
		}
		w.heading(3, "Machines")
		for _, m := range h.Machines {
			name := m.Name
			if m.Template {
				name += " (template)"
			}
			w.heading(4, name)
			if m.Description != "" {
				w.para(m.Description)
			}
			rows = [][]string{{"Size", fmt.Sprintf("%s, %d MiB of memory", several(m.VCPUs, "vCPU"), m.MemoryMiB)}}
			for _, d := range m.Drives {
				rows = append(rows, []string{"Disk " + d.Target, strings.TrimSpace(gib(d.Bytes) + " " + d.Source)})
			}
			for _, c := range m.Cards {
				rows = append(rows, []string{"Network", joinNonEmpty(", ", c.Network, strings.Join(c.Addresses, " "), c.MAC)})
			}
			if m.Owner != "" {
				rows = append(rows, []string{"Owner", m.Owner})
			}
			if m.Project != "" {
				rows = append(rows, []string{"Project", m.Project})
			}
			start := "by hand"
			if m.Autostart {
				start = "with the host"
			}
			if !m.Template {
				rows = append(rows, []string{"Starts", start}, []string{"Backup", backupOf(h, m.UUID, now)})
			}
			rows = append(rows, []string{"UUID", m.UUID})
			w.table(nil, rows)
		}
	}
}

func backupOf(h HostFacts, uuid string, now time.Time) string {
	out := "not automatic"
	for _, sc := range h.Schedules {
		if strings.EqualFold(sc.DomainUUID, uuid) {
			switch {
			case sc.Interval%(24*time.Hour) != 0:
				out = fmt.Sprintf("every %d hours", int(sc.Interval.Hours()))
			case sc.Interval == 24*time.Hour:
				out = "every day"
			default:
				out = fmt.Sprintf("every %d days", int(sc.Interval.Hours()/24))
			}
		}
	}
	var last time.Time
	for _, b := range h.Backups {
		if strings.EqualFold(b.DomainUUID, uuid) && b.Created.After(last) {
			last = b.Created
		}
	}
	if last.IsZero() {
		return out + ", there is none yet"
	}
	return out + ", the newest is from " + last.Local().Format("2006-01-02 15:04")
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

type htmlDoc struct{ b strings.Builder }

func (d *htmlDoc) String() string { return d.b.String() }
func (d *htmlDoc) heading(level int, text string) {
	fmt.Fprintf(&d.b, "<h%d>%s</h%d>", level, html.EscapeString(text), level)
}
func (d *htmlDoc) para(text string) {
	d.b.WriteString(`<p style="white-space:pre-wrap">` + html.EscapeString(text) + "</p>")
}
func (d *htmlDoc) list(items []string) {
	d.b.WriteString("<ul>")
	for _, x := range items {
		d.b.WriteString("<li>" + html.EscapeString(x) + "</li>")
	}
	d.b.WriteString("</ul>")
}
func (d *htmlDoc) table(head []string, rows [][]string) {
	d.b.WriteString("<table>")
	if len(head) > 0 {
		d.b.WriteString("<thead><tr>")
		for _, h := range head {
			d.b.WriteString("<th>" + html.EscapeString(h) + "</th>")
		}
		d.b.WriteString("</tr></thead>")
	}
	d.b.WriteString("<tbody>")
	for _, r := range rows {
		d.b.WriteString("<tr>")
		for i, c := range r {
			if i == 0 {
				c = "<strong>" + html.EscapeString(c) + "</strong>"
			} else {
				c = html.EscapeString(c)
			}
			d.b.WriteString("<td>" + c + "</td>")
		}
		d.b.WriteString("</tr>")
	}
	d.b.WriteString("</tbody></table>")
}

type markdown struct{ b strings.Builder }

// mdText keeps a name from becoming markup; HTML in it stays text too.
func mdText(s string) string {
	s = strings.NewReplacer("\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;", "|", "\\|", "#", "\\#").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func (d *markdown) String() string { return d.b.String() }
func (d *markdown) heading(level int, text string) {
	d.b.WriteString("\n" + strings.Repeat("#", level) + " " + mdText(text) + "\n\n")
}
func (d *markdown) para(text string) { d.b.WriteString(mdText(text) + "\n\n") }
func (d *markdown) list(items []string) {
	for _, x := range items {
		d.b.WriteString("- " + mdText(x) + "\n")
	}
}
func (d *markdown) table(head []string, rows [][]string) {
	if len(head) == 0 {
		head = []string{"", ""}
	}
	line := func(cells []string) {
		d.b.WriteString("|")
		for _, c := range cells {
			d.b.WriteString(" " + mdText(c) + " |")
		}
		d.b.WriteString("\n")
	}
	line(head)
	d.b.WriteString("|" + strings.Repeat("---|", len(head)) + "\n")
	for _, r := range rows {
		line(r)
	}
}
