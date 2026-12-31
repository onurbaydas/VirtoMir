package clouds

// Akamai Cloud (Linode): https://techdocs.akamai.com/linode-api

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type linode struct {
	base
	types kept[[]lnType]
}

const linodeAPI = "https://api.linode.com/v4"

func (l *linode) call(ctx context.Context, method, path string, body, into any) error {
	_, err := l.JSON(ctx, method, linodeAPI+path, body, into)
	return err
}

func lnAll[T any](ctx context.Context, l *linode, path string) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var got struct {
			Data  []T `json:"data"`
			Pages int `json:"pages"`
		}
		if err := l.call(ctx, http.MethodGet, fmt.Sprintf("%s?page_size=500&page=%d", path, page), nil, &got); err != nil {
			return nil, err
		}
		if all = append(all, got.Data...); page >= got.Pages {
			return all, nil
		}
	}
}

type lnType struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Price struct {
		Monthly float64 `json:"monthly"`
	} `json:"price"`
	Regional []struct {
		ID      string  `json:"id"`
		Monthly float64 `json:"monthly"`
	} `json:"region_prices"`
	Memory int64  `json:"memory"`
	Disk   int64  `json:"disk"` // MiB
	VCPUs  int    `json:"vcpus"`
	Class  string `json:"class"`
}

func (t lnType) monthly(region string) float64 {
	for _, r := range t.Regional {
		if r.ID == region {
			return r.Monthly
		}
	}
	return t.Price.Monthly
}

type lnInstance struct {
	ID      int64    `json:"id"`
	Label   string   `json:"label"`
	Status  string   `json:"status"`
	Created string   `json:"created"`
	Image   string   `json:"image"`
	Region  string   `json:"region"`
	Type    string   `json:"type"`
	V4      []string `json:"ipv4"`
	V6      string   `json:"ipv6"`
	Specs   struct {
		Memory int64 `json:"memory"`
		VCPUs  int   `json:"vcpus"`
		Disk   int64 `json:"disk"`
	} `json:"specs"`
	Backups struct {
		Enabled bool `json:"enabled"`
	} `json:"backups"`
}

func (l *linode) typeList(ctx context.Context) []lnType {
	return l.types.maybe(ctx, "", func(ctx context.Context) ([]lnType, error) { return lnAll[lnType](ctx, l, "/linode/types") })
}

func (x lnInstance) machine(types []lnType) Machine {
	m := Machine{ID: strconv.FormatInt(x.ID, 10), Name: x.Label, Size: x.Type, VCPUs: x.Specs.VCPUs, MemoryMiB: x.Specs.Memory, Image: strings.TrimPrefix(x.Image, "linode/"), Region: x.Region,
		Created: rfc(x.Created), Currency: "USD", Addresses: []string{}, State: "unknown"}
	switch x.Status {
	case "running":
		m.State = "running"
	case "offline", "stopped", "billing_suspension":
		m.State = "stopped"
	case "booting", "rebooting", "shutting_down", "provisioning", "migrating", "rebuilding", "cloning", "restoring", "busy":
		m.State = "starting"
	}
	for _, private := range []bool{false, true} {
		for _, a := range x.V4 {
			if strings.HasPrefix(a, "192.168.") == private {
				m.Addresses = append(m.Addresses, a)
			}
		}
	}
	if a, _, _ := strings.Cut(x.V6, "/"); a != "" {
		m.Addresses = append(m.Addresses, a)
	}
	if i := slices.IndexFunc(types, func(t lnType) bool { return t.ID == x.Type }); i >= 0 {
		m.Monthly = types[i].monthly(x.Region)
	}
	return m
}

func (l *linode) Check(ctx context.Context) error {
	return l.call(ctx, http.MethodGet, "/linode/instances?page_size=25", nil, nil)
}

func (l *linode) Machines(ctx context.Context) ([]Machine, error) {
	xs, err := lnAll[lnInstance](ctx, l, "/linode/instances")
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	types := l.typeList(ctx)
	for _, x := range xs {
		out = append(out, x.machine(types))
	}
	return out, nil
}

func (l *linode) instance(ctx context.Context, id string) (both[lnInstance], error) {
	var got both[lnInstance]
	if err := digits(id); err != nil {
		return got, err
	}
	err := l.call(ctx, http.MethodGet, "/linode/instances/"+id, nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return got, err
}

type lnRule struct {
	Action    string `json:"action"`
	Label     string `json:"label,omitempty"`
	Protocol  string `json:"protocol"`
	Ports     string `json:"ports,omitempty"`
	Addresses struct {
		V4 []string `json:"ipv4,omitempty"`
		V6 []string `json:"ipv6,omitempty"`
	} `json:"addresses"`
	Description string `json:"description,omitempty"`
}

type lnFirewall struct {
	ID       int64  `json:"id"`
	Label    string `json:"label"`
	Status   string `json:"status"`
	Entities []struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"entities"`
	Rules struct {
		In        []lnRule `json:"inbound"`
		InPolicy  string   `json:"inbound_policy"`
		Out       []lnRule `json:"outbound"`
		OutPolicy string   `json:"outbound_policy"`
	} `json:"rules"`
}

func (f lnFirewall) rules() (out []Rule) {
	for _, r := range f.Rules.In {
		if r.Action != "ACCEPT" {
			continue
		}
		p := strings.ReplaceAll(r.Ports, " ", "")
		if p == "1-65535" {
			p = ""
		}
		for _, src := range append(slices.Clone(r.Addresses.V4), r.Addresses.V6...) {
			x := Rule{Protocol: strings.ToLower(r.Protocol), Ports: p, Source: src, Note: r.Label, Shared: len(f.Entities) > 1}
			x.ID = fmt.Sprintf("%d.%s", f.ID, x.ruleID())
			out = append(out, x)
		}
	}
	return out
}

func toLinode(r Rule) lnRule {
	x := lnRule{Action: "ACCEPT", Protocol: strings.ToUpper(r.Protocol), Ports: r.Ports, Label: "virtomir-" + r.Protocol}
	if r.Ports == "" && r.Protocol != "icmp" {
		x.Ports = "1-65535"
	}
	if v6(r.Source) {
		x.Addresses.V6 = []string{r.Source}
	} else {
		x.Addresses.V4 = []string{r.Source}
	}
	return x
}

func (l *linode) firewalls(ctx context.Context, id string) ([]lnFirewall, error) {
	fs, err := lnAll[lnFirewall](ctx, l, "/linode/instances/"+id+"/firewalls")
	return slices.DeleteFunc(fs, func(f lnFirewall) bool { return f.Status != "enabled" }), err
}

type lnBackup struct {
	ID      int64  `json:"id"`
	Label   string `json:"label"`
	Created string `json:"created"`
	Status  string `json:"status"`
}

// snapshots: the backup service keeps one that was taken by hand, next to its own.
func (l *linode) snapshots(ctx context.Context, x lnInstance) ([]Snapshot, error) {
	out := []Snapshot{}
	if !x.Backups.Enabled {
		return out, nil
	}
	var got struct {
		Automatic []lnBackup `json:"automatic"`
		Snapshot  struct {
			Current *lnBackup `json:"current"`
		} `json:"snapshot"`
	}
	if err := l.call(ctx, http.MethodGet, fmt.Sprintf("/linode/instances/%d/backups", x.ID), nil, &got); err != nil {
		return nil, err
	}
	if c := got.Snapshot.Current; c != nil {
		out = append(out, Snapshot{strconv.FormatInt(c.ID, 10), c.Label, rfc(c.Created)})
	}
	for _, a := range got.Automatic {
		if a.Status == "successful" {
			t := rfc(a.Created)
			out = append(out, Snapshot{strconv.FormatInt(a.ID, 10), "automatic-" + t.Format("20060102-1504"), t})
		}
	}
	return out, nil
}

func (l *linode) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := l.instance(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	x := got.v
	d := Detail{Machine: x.machine(l.typeList(ctx)), Raw: raw(got.raw), Fixed: true, Disks: []Disk{}, NICs: []NIC{{Name: "eth0", Network: "public"}}}
	ds, err := lnAll[struct {
		ID    int64  `json:"id"`
		Label string `json:"label"`
		Size  int64  `json:"size"`
		FS    string `json:"filesystem"`
	}](ctx, l, "/linode/instances/"+id+"/disks")
	if err != nil {
		return d, err
	}
	for i, k := range ds {
		d.Disks = append(d.Disks, Disk{ID: "disk-" + strconv.FormatInt(k.ID, 10), Name: k.Label, GiB: (k.Size + 1023) / 1024, Boot: i == 0})
	}
	vs, err := lnAll[struct {
		ID    int64  `json:"id"`
		Label string `json:"label"`
		Size  int64  `json:"size"`
	}](ctx, l, "/linode/instances/"+id+"/volumes")
	if err != nil {
		return d, err
	}
	for _, v := range vs {
		d.Disks = append(d.Disks, Disk{ID: strconv.FormatInt(v.ID, 10), Name: v.Label, GiB: v.Size})
	}
	if d.Snapshots, err = l.snapshots(ctx, x); err != nil {
		return d, err
	}
	if fs, err := l.firewalls(ctx, id); err == nil {
		d.Firewall = &Firewall{On: len(fs) > 0, Rules: []Rule{}}
		for _, f := range fs {
			d.Firewall.Rules = append(d.Firewall.Rules, f.rules()...)
		}
	}
	return d, nil
}

func (l *linode) state(ctx context.Context, id, want string) error {
	return wait(ctx, "The machine", time.Hour, func() (bool, error) {
		x, err := l.instance(ctx, id)
		return err == nil && x.v.machine(nil).State == want, err
	})
}

func (l *linode) Power(ctx context.Context, id, action string) error {
	if _, err := l.instance(ctx, id); err != nil {
		return err
	}
	// Its shutdown asks the system first and cuts the power when that takes too long.
	do := map[string]string{"start": "boot", "shutdown": "shutdown", "poweroff": "shutdown", "reboot": "reboot"}[action]
	if err := l.call(ctx, http.MethodPost, "/linode/instances/"+id+"/"+do, nil, nil); err != nil {
		return err
	}
	return l.state(ctx, id, map[bool]string{true: "stopped", false: "running"}[do == "shutdown"])
}

func (l *linode) Delete(ctx context.Context, id string) error {
	if _, err := l.instance(ctx, id); err != nil {
		return err
	}
	fs, _ := l.firewalls(ctx, id)
	if err := l.call(ctx, http.MethodDelete, "/linode/instances/"+id, nil, nil); err != nil {
		return err
	}
	for _, f := range fs {
		if len(f.Entities) == 1 && f.Label == mark+"-"+id {
			_ = l.call(ctx, http.MethodDelete, fmt.Sprintf("/networking/firewalls/%d", f.ID), nil, nil)
		}
	}
	return nil
}

func (l *linode) Regions(ctx context.Context) ([]Choice, error) {
	rs, err := lnAll[struct {
		ID     string   `json:"id"`
		Label  string   `json:"label"`
		Status string   `json:"status"`
		Can    []string `json:"capabilities"`
	}](ctx, l, "/regions")
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, r := range rs {
		if slices.Contains(r.Can, "Linodes") {
			out = append(out, Choice{ID: r.ID, Name: r.Label})
		}
	}
	return regionFirst(out, l.c.Region), nil
}

func (l *linode) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "USD"}
	types, err := l.types.get(ctx, "", func(ctx context.Context) ([]lnType, error) { return lnAll[lnType](ctx, l, "/linode/types") })
	if err != nil {
		return o, err
	}
	for _, t := range types {
		if t.Class != "gpu" && t.Class != "accelerated" {
			o.Sizes = append(o.Sizes, Size{Name: t.ID, VCPUs: t.VCPUs, MemoryMiB: t.Memory, DiskGiB: t.Disk / 1024, Arch: "x86_64", Monthly: t.monthly(region)})
		}
	}
	is, err := lnAll[struct {
		ID         string `json:"id"`
		Label      string `json:"label"`
		Deprecated bool   `json:"deprecated"`
		Status     string `json:"status"`
		Public     bool   `json:"is_public"`
	}](ctx, l, "/images")
	if err != nil {
		return o, err
	}
	for _, i := range is {
		if i.Deprecated || i.Status != "available" || strings.Contains(i.ID, "-kube-") {
			continue
		}
		name := i.Label
		if !i.Public {
			name += " (own image)"
		}
		o.Images = append(o.Images, Choice{ID: i.ID, Name: name})
	}
	slices.SortStableFunc(o.Images, byName)
	return o, nil
}

func (l *linode) Create(ctx context.Context, n New, report func(string)) (string, error) {
	if n.SSHKey == "" {
		return "", imports.Invalidf("Give an SSH key: without one nobody could sign in.")
	}
	body := map[string]any{"label": n.Name, "region": n.Region, "type": n.Size, "image": n.Image, "booted": n.Start, "authorized_keys": []string{n.SSHKey}, "tags": []string{mark},
		"metadata": map[string]string{"user_data": base64.StdEncoding.EncodeToString([]byte("#cloud-config\nhostname: " + n.Name + "\nssh_pwauth: false\n"))}}
	var got lnInstance
	report("Linode makes the machine…")
	if err := l.call(ctx, http.MethodPost, "/linode/instances", body, &got); err != nil {
		return "", err
	}
	id := strconv.FormatInt(got.ID, 10)
	return id, l.state(ctx, id, map[bool]string{true: "running", false: "stopped"}[n.Start])
}

func (l *linode) Resize(ctx context.Context, id, size string, report func(string)) error {
	got, err := l.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := got.v.machine(nil).off(); err != nil {
		return err
	}
	report("Linode moves the machine to the new size…")
	if err := l.call(ctx, http.MethodPost, "/linode/instances/"+id+"/resize", map[string]any{"type": size, "allow_auto_disk_resize": false, "migration_type": "cold"}, nil); err != nil {
		return err
	}
	return wait(ctx, "The new size", 3*time.Hour, func() (bool, error) {
		x, err := l.instance(ctx, id)
		return err == nil && x.v.Type == size && (x.v.Status == "offline" || x.v.Status == "running"), err
	})
}

func (l *linode) Snapshot(ctx context.Context, id, do, name string) error {
	got, err := l.instance(ctx, id)
	if err != nil {
		return err
	}
	if !got.v.Backups.Enabled {
		return imports.Invalidf("Linode's snapshots are part of its backup service, which costs extra: switch it on for this machine in Linode's console first.")
	}
	if do == "take" {
		if err := l.call(ctx, http.MethodPost, "/linode/instances/"+id+"/backups", map[string]string{"label": name}, nil); err != nil {
			return err
		}
		return wait(ctx, "The snapshot", 3*time.Hour, func() (bool, error) {
			have, err := l.snapshots(ctx, got.v)
			return slices.ContainsFunc(have, func(s Snapshot) bool { return s.Name == name }), err
		})
	}
	have, err := l.snapshots(ctx, got.v)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "delete" {
		return imports.Invalidf("Linode deletes snapshots itself: a new one takes the place of the old one.")
	}
	if err := got.v.machine(nil).off(); err != nil {
		return err
	}
	return l.call(ctx, http.MethodPost, "/linode/instances/"+id+"/backups/"+s.ID+"/restore", map[string]any{"linode_id": got.v.ID, "overwrite": true}, nil)
}

func (l *linode) put(ctx context.Context, f lnFirewall) error {
	in, out := f.Rules.In, f.Rules.Out
	if in == nil {
		in = []lnRule{}
	}
	if out == nil {
		out = []lnRule{}
	}
	return l.call(ctx, http.MethodPut, fmt.Sprintf("/networking/firewalls/%d/rules", f.ID), map[string]any{"inbound": in, "inbound_policy": f.Rules.InPolicy, "outbound": out, "outbound_policy": f.Rules.OutPolicy}, nil)
}

func (l *linode) Allow(ctx context.Context, id string, r Rule) error {
	got, err := l.instance(ctx, id)
	if err != nil {
		return err
	}
	fs, err := l.firewalls(ctx, id)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if len(f.Entities) <= 1 {
			f.Rules.In = append([]lnRule{toLinode(r)}, f.Rules.In...) // before rules that drop
			return l.put(ctx, f)
		}
	}
	if len(fs) > 0 { // one machine has one firewall there
		return imports.Invalidf("Other machines use this machine's firewall too: change it in Linode's console.")
	}
	var in []lnRule
	for _, x := range starter(r) {
		in = append(in, toLinode(x))
	}
	return l.call(ctx, http.MethodPost, "/networking/firewalls", map[string]any{"label": mark + "-" + id, "devices": map[string]any{"linodes": []int64{got.v.ID}},
		"rules": map[string]any{"inbound": in, "inbound_policy": "DROP", "outbound": []lnRule{}, "outbound_policy": "ACCEPT"}}, nil)
}

func (l *linode) Revoke(ctx context.Context, id, rule string) error {
	if err := digits(id); err != nil {
		return err
	}
	fs, err := l.firewalls(ctx, id)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if !strings.HasPrefix(rule, fmt.Sprintf("%d.", f.ID)) {
			continue
		}
		r, err := find(f.rules(), rule)
		if err != nil {
			return err
		}
		var rest []lnRule
		for _, x := range f.Rules.In {
			one := lnFirewall{}
			one.Rules.In = []lnRule{x}
			if slices.ContainsFunc(one.rules(), r.same) {
				drop := func(s string) bool { return s == r.Source }
				x.Addresses.V4 = slices.DeleteFunc(slices.Clone(x.Addresses.V4), drop)
				x.Addresses.V6 = slices.DeleteFunc(slices.Clone(x.Addresses.V6), drop)
				if len(x.Addresses.V4)+len(x.Addresses.V6) == 0 {
					continue
				}
			}
			rest = append(rest, x)
		}
		f.Rules.In = rest
		return l.put(ctx, f)
	}
	return missing("this rule")
}

func (l *linode) Grow(ctx context.Context, _, disk string, gib int64) error {
	if digits(disk) != nil {
		return imports.Invalidf("The machine's own disks grow in Linode's console; volumes can grow here.")
	}
	return l.call(ctx, http.MethodPost, "/volumes/"+disk+"/resize", map[string]int64{"size": gib}, nil)
}

func (l *linode) Link(id string) string { return "https://cloud.linode.com/linodes/" + id }
