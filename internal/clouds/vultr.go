package clouds

// Vultr: https://www.vultr.com/api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type vultr struct {
	base
	plans kept[[]vtPlan]
}

const vultrAPI = "https://api.vultr.com/v2"

func (v *vultr) call(ctx context.Context, method, path string, body, into any) error {
	_, err := v.JSON(ctx, method, vultrAPI+path, body, into)
	return err
}

func vtAll[T any](ctx context.Context, v *vultr, path, key string) ([]T, error) {
	var all []T
	for cursor := ""; ; {
		var got map[string]json.RawMessage
		if err := v.call(ctx, http.MethodGet, path+"?per_page=500&cursor="+url.QueryEscape(cursor), nil, &got); err != nil {
			return nil, err
		}
		var part []T
		if err := json.Unmarshal(got[key], &part); err != nil {
			return nil, imports.Sourcef("Vultr's answer cannot be read: %v", err)
		}
		all = append(all, part...)
		var meta struct {
			Links struct {
				Next string `json:"next"`
			} `json:"links"`
		}
		_ = json.Unmarshal(got["meta"], &meta)
		if meta.Links.Next == "" || meta.Links.Next == cursor {
			return all, nil
		}
		cursor = meta.Links.Next
	}
}

type vtPlan struct {
	ID        string   `json:"id"`
	VCPUs     int      `json:"vcpu_count"`
	RAM       int64    `json:"ram"`
	Disk      int64    `json:"disk"`
	Monthly   float64  `json:"monthly_cost"`
	Locations []string `json:"locations"`
	OnDemand  *bool    `json:"deploy_ondemand"`
}

type vtInstance struct {
	ID       string `json:"id"`
	OS       string `json:"os"`
	RAM      int64  `json:"ram"`
	Disk     int64  `json:"disk"`
	Plan     string `json:"plan"`
	IP       string `json:"main_ip"`
	Internal string `json:"internal_ip"`
	V6       string `json:"v6_main_ip"`
	VCPUs    int    `json:"vcpu_count"`
	Region   string `json:"region"`
	Created  string `json:"date_created"`
	Status   string `json:"status"`
	Power    string `json:"power_status"`
	Server   string `json:"server_status"`
	Label    string `json:"label"`
	Hostname string `json:"hostname"`
	Firewall string `json:"firewall_group_id"`
}

func (v *vultr) planList(ctx context.Context) []vtPlan {
	return v.plans.maybe(ctx, "", func(ctx context.Context) ([]vtPlan, error) { return vtAll[vtPlan](ctx, v, "/plans", "plans") })
}

func (x vtInstance) machine(plans []vtPlan) Machine {
	m := Machine{ID: x.ID, Name: x.Label, Size: x.Plan, VCPUs: x.VCPUs, MemoryMiB: x.RAM, Image: x.OS, Region: x.Region, Created: rfc(x.Created), Currency: "USD", Addresses: []string{}, State: "unknown"}
	if m.Name == "" {
		m.Name = x.Hostname
	}
	if m.Name == "" {
		m.Name = x.ID[:min(8, len(x.ID))]
	}
	switch {
	case x.Status == "pending" || x.Status == "resizing" || x.Server == "installingbooting":
		m.State = "starting"
	case x.Power == "running":
		m.State = "running"
	case x.Power == "stopped":
		m.State = "stopped"
	}
	for _, a := range []string{x.IP, x.V6, x.Internal} {
		if a != "" && a != "0.0.0.0" {
			m.Addresses = append(m.Addresses, a)
		}
	}
	if i := slices.IndexFunc(plans, func(p vtPlan) bool { return p.ID == x.Plan }); i >= 0 {
		m.Monthly = plans[i].Monthly
	}
	return m
}

func (v *vultr) Check(ctx context.Context) error {
	return v.call(ctx, http.MethodGet, "/instances?per_page=1", nil, nil)
}

func (v *vultr) Machines(ctx context.Context) ([]Machine, error) {
	xs, err := vtAll[vtInstance](ctx, v, "/instances", "instances")
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	plans := v.planList(ctx)
	for _, x := range xs {
		out = append(out, x.machine(plans))
	}
	return out, nil
}

func (v *vultr) instance(ctx context.Context, id string) (both[vtInstance], error) {
	var got struct {
		Instance both[vtInstance] `json:"instance"`
	}
	if err := plainOnly(id); err != nil {
		return got.Instance, err
	}
	err := v.call(ctx, http.MethodGet, "/instances/"+id, nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return got.Instance, err
}

type vtRule struct {
	ID       int    `json:"id"`
	Protocol string `json:"protocol"`
	Port     string `json:"port"`
	Subnet   string `json:"subnet"`
	Size     int    `json:"subnet_size"`
	Source   string `json:"source"`
	Notes    string `json:"notes"`
}

type vtGroup struct {
	ID        string `json:"id"`
	Instances int    `json:"instance_count"`
	Name      string `json:"description"`
}

func (v *vultr) firewall(ctx context.Context, group string) (vtGroup, []Rule, error) {
	var got struct {
		Group vtGroup `json:"firewall_group"`
	}
	if err := v.call(ctx, http.MethodGet, "/firewalls/"+esc(group), nil, &got); err != nil {
		return got.Group, nil, err
	}
	rs, err := vtAll[vtRule](ctx, v, "/firewalls/"+esc(group)+"/rules", "firewall_rules")
	if err != nil {
		return got.Group, nil, err
	}
	out := []Rule{}
	for _, r := range rs {
		x := Rule{ID: strconv.Itoa(r.ID), Protocol: strings.ToLower(r.Protocol), Ports: strings.ReplaceAll(r.Port, ":", "-"), Source: fmt.Sprintf("%s/%d", r.Subnet, r.Size), Note: r.Notes, Shared: got.Group.Instances > 1}
		if r.Source != "" {
			x.Source = r.Source
		}
		out = append(out, x)
	}
	return got.Group, out, nil
}

// snapshots of Vultr do not say what they are of, so VirtoMir writes it into their description.
func (v *vultr) snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	xs, err := vtAll[struct {
		ID          string `json:"id"`
		Created     string `json:"date_created"`
		Description string `json:"description"`
	}](ctx, v, "/snapshots", "snapshots")
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, x := range xs {
		if name, ok := strings.CutPrefix(x.Description, mark+" "+id+" "); ok {
			out = append(out, Snapshot{x.ID, name, rfc(x.Created)})
		}
	}
	return out, nil
}

func (v *vultr) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := v.instance(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	x := got.v
	d := Detail{Machine: x.machine(v.planList(ctx)), Raw: raw(got.raw), Fixed: true, Disks: []Disk{{Name: "disk", GiB: x.Disk, Boot: true}}, NICs: []NIC{{Name: "eth0", Network: "public"}}}
	bs, err := vtAll[struct {
		ID       string `json:"id"`
		Label    string `json:"label"`
		Size     int64  `json:"size_gb"`
		Attached string `json:"attached_to_instance"`
	}](ctx, v, "/blocks", "blocks")
	if err == nil {
		for _, b := range bs {
			if b.Attached == id {
				d.Disks = append(d.Disks, Disk{ID: b.ID, Name: b.Label, GiB: b.Size})
			}
		}
	}
	if x.Internal != "" {
		d.NICs = append(d.NICs, NIC{Name: "eth1", Network: "private"})
	}
	if d.Snapshots, err = v.snapshots(ctx, id); err != nil {
		return d, err
	}
	if x.Firewall == "" {
		d.Firewall = &Firewall{Rules: []Rule{}}
	} else if _, rs, err := v.firewall(ctx, x.Firewall); err == nil {
		d.Firewall = &Firewall{On: true, Rules: rs}
	}
	return d, nil
}

func (v *vultr) state(ctx context.Context, id, want string) error {
	return wait(ctx, "The machine", 30*time.Minute, func() (bool, error) {
		x, err := v.instance(ctx, id)
		return err == nil && x.v.machine(nil).State == want, err
	})
}

func (v *vultr) Power(ctx context.Context, id, action string) error {
	if _, err := v.instance(ctx, id); err != nil {
		return err
	}
	// Vultr knows no soft shutdown: halt cuts the power.
	do := map[string]string{"start": "start", "shutdown": "halt", "poweroff": "halt", "reboot": "reboot"}[action]
	if err := v.call(ctx, http.MethodPost, "/instances/"+id+"/"+do, nil, nil); err != nil {
		return err
	}
	return v.state(ctx, id, map[bool]string{true: "stopped", false: "running"}[do == "halt"])
}

func (v *vultr) Delete(ctx context.Context, id string) error {
	got, err := v.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := v.call(ctx, http.MethodDelete, "/instances/"+id, nil, nil); err != nil {
		return err
	}
	if g := got.v.Firewall; g != "" {
		if f, _, err := v.firewall(ctx, g); err == nil && f.Name == mark+"-"+id {
			_ = v.call(ctx, http.MethodDelete, "/firewalls/"+esc(g), nil, nil)
		}
	}
	return nil
}

func (v *vultr) Regions(ctx context.Context) ([]Choice, error) {
	rs, err := vtAll[struct {
		ID      string `json:"id"`
		City    string `json:"city"`
		Country string `json:"country"`
	}](ctx, v, "/regions", "regions")
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, r := range rs {
		out = append(out, Choice{ID: r.ID, Name: r.City + ", " + r.Country})
	}
	return regionFirst(out, v.c.Region), nil
}

func (v *vultr) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "USD", Networks: []Choice{{ID: "public", Name: "Public addresses only"}}}
	plans, err := v.plans.get(ctx, "", func(ctx context.Context) ([]vtPlan, error) { return vtAll[vtPlan](ctx, v, "/plans", "plans") })
	if err != nil {
		return o, err
	}
	for _, p := range plans {
		// Some plans have IPv6 only ("-v6"); their machines cannot be reached from everywhere.
		if slices.Contains(p.Locations, region) && (p.OnDemand == nil || *p.OnDemand) && !strings.HasSuffix(p.ID, "-v6") {
			o.Sizes = append(o.Sizes, Size{Name: p.ID, VCPUs: p.VCPUs, MemoryMiB: p.RAM, DiskGiB: p.Disk, Arch: "x86_64", Monthly: p.Monthly})
		}
	}
	oss, err := vtAll[struct {
		ID     int    `json:"id"`
		Name   string `json:"name"`
		Family string `json:"family"`
	}](ctx, v, "/os", "os")
	if err != nil {
		return o, err
	}
	for _, x := range oss {
		if !slices.Contains([]string{"iso", "snapshot", "backup", "application", "windows"}, x.Family) {
			o.Images = append(o.Images, Choice{ID: strconv.Itoa(x.ID), Name: x.Name})
		}
	}
	slices.SortStableFunc(o.Images, byName)
	ns, err := vtAll[struct {
		ID          string `json:"id"`
		Region      string `json:"region"`
		Description string `json:"description"`
		Subnet      string `json:"v4_subnet"`
	}](ctx, v, "/vpcs", "vpcs")
	if err != nil {
		return o, err
	}
	for _, n := range ns {
		if n.Region == region {
			o.Networks = append(o.Networks, Choice{ID: n.ID, Name: strings.TrimSpace("Public and " + n.Description + " " + n.Subnet)})
		}
	}
	return o, nil
}

func (v *vultr) Create(ctx context.Context, n New, report func(string)) (string, error) {
	image, err := strconv.Atoi(n.Image)
	if err != nil {
		return "", imports.Invalidf("Choose the image from the list.")
	}
	body := map[string]any{"region": n.Region, "plan": n.Size, "os_id": image, "label": n.Name, "hostname": n.Name, "enable_ipv6": true, "backups": "disabled", "activation_email": false, "tags": []string{mark}}
	if n.Network != "" && n.Network != "public" {
		body["attach_vpc"] = []string{n.Network}
	}
	if n.SSHKey != "" {
		keys, err := vtAll[struct {
			ID  string `json:"id"`
			Key string `json:"ssh_key"`
		}](ctx, v, "/ssh-keys", "ssh_keys")
		if err != nil {
			return "", err
		}
		id := ""
		for _, k := range keys {
			if sameKey(k.Key, n.SSHKey) {
				id = k.ID
			}
		}
		if id == "" {
			var made struct {
				Key struct {
					ID string `json:"id"`
				} `json:"ssh_key"`
			}
			if err := v.call(ctx, http.MethodPost, "/ssh-keys", map[string]string{"name": keyName(n.SSHKey), "ssh_key": n.SSHKey}, &made); err != nil {
				return "", err
			}
			id = made.Key.ID
		}
		body["sshkey_id"] = []string{id}
		body["user_data"] = base64.StdEncoding.EncodeToString([]byte("#cloud-config\nssh_pwauth: false\n"))
	}
	var got struct {
		Instance struct {
			ID string `json:"id"`
		} `json:"instance"`
	}
	report("Vultr makes the machine…")
	if err := v.call(ctx, http.MethodPost, "/instances", body, &got); err != nil {
		return "", err
	}
	id := got.Instance.ID
	if err := v.state(ctx, id, "running"); err != nil || n.Start {
		return id, err
	}
	return id, v.Power(ctx, id, "poweroff")
}

func (v *vultr) Resize(ctx context.Context, id, size string, report func(string)) error {
	got, err := v.instance(ctx, id)
	if err != nil {
		return err
	}
	plans := v.planList(ctx)
	for _, p := range plans {
		if p.ID == size && p.Disk < got.v.Disk {
			return imports.Invalidf("Vultr cannot make a disk smaller: choose a size with at least %d GiB.", got.v.Disk)
		}
	}
	report("Vultr changes the size; the machine restarts…")
	return v.call(ctx, http.MethodPatch, "/instances/"+id, map[string]any{"plan": size}, nil)
}

func (v *vultr) Snapshot(ctx context.Context, id, do, name string) error {
	if _, err := v.instance(ctx, id); err != nil {
		return err
	}
	if do == "take" {
		var got struct {
			Snapshot struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"snapshot"`
		}
		if err := v.call(ctx, http.MethodPost, "/snapshots", map[string]string{"instance_id": id, "description": mark + " " + id + " " + name}, &got); err != nil {
			return err
		}
		return wait(ctx, "The snapshot", 2*time.Hour, func() (bool, error) {
			if got.Snapshot.Status == "pending" {
				if err := v.call(ctx, http.MethodGet, "/snapshots/"+esc(got.Snapshot.ID), nil, &got); err != nil {
					return false, err
				}
			}
			return got.Snapshot.Status != "pending", nil
		})
	}
	have, err := v.snapshots(ctx, id)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "restore" {
		return v.call(ctx, http.MethodPost, "/instances/"+id+"/restore", map[string]string{"snapshot_id": s.ID}, nil)
	}
	return v.call(ctx, http.MethodDelete, "/snapshots/"+esc(s.ID), nil, nil)
}

func (v *vultr) addRule(ctx context.Context, group string, r Rule) error {
	p, err := netip.ParsePrefix(r.Source)
	if err != nil {
		return imports.Invalidf("Where from is an address or a network like 203.0.113.0/24.")
	}
	body := map[string]any{"ip_type": "v4", "protocol": r.Protocol, "subnet": p.Addr().String(), "subnet_size": p.Bits(), "notes": r.Note}
	if p.Addr().Is6() {
		body["ip_type"] = "v6"
	}
	if r.Protocol != "icmp" {
		from, to, _ := ports(r.Ports)
		if body["port"] = strconv.Itoa(from); from != to {
			body["port"] = fmt.Sprintf("%d:%d", from, to)
		}
	}
	return v.call(ctx, http.MethodPost, "/firewalls/"+esc(group)+"/rules", body, nil)
}

func (v *vultr) Allow(ctx context.Context, id string, r Rule) error {
	got, err := v.instance(ctx, id)
	if err != nil {
		return err
	}
	rules := starter(r)
	if g := got.v.Firewall; g != "" {
		f, have, err := v.firewall(ctx, g)
		if err != nil {
			return err
		}
		if f.Instances <= 1 {
			return v.addRule(ctx, g, r)
		}
		// A machine has one group: it gets its own, with everything the shared one allows.
		rules = append(slices.DeleteFunc(have, func(x Rule) bool { _, err := netip.ParsePrefix(x.Source); return err != nil }), r)
	}
	var made struct {
		Group vtGroup `json:"firewall_group"`
	}
	if err := v.call(ctx, http.MethodPost, "/firewalls", map[string]string{"description": mark + "-" + id}, &made); err != nil {
		return err
	}
	for _, x := range rules {
		if err := v.addRule(ctx, made.Group.ID, x); err != nil {
			_ = v.call(ctx, http.MethodDelete, "/firewalls/"+esc(made.Group.ID), nil, nil)
			return err
		}
	}
	return v.call(ctx, http.MethodPatch, "/instances/"+id, map[string]string{"firewall_group_id": made.Group.ID}, nil)
}

func (v *vultr) Revoke(ctx context.Context, id, rule string) error {
	got, err := v.instance(ctx, id)
	if err != nil {
		return err
	}
	if got.v.Firewall == "" {
		return missing("this rule")
	}
	_, rs, err := v.firewall(ctx, got.v.Firewall)
	if err != nil {
		return err
	}
	if _, err := find(rs, rule); err != nil {
		return err
	}
	return v.call(ctx, http.MethodDelete, "/firewalls/"+esc(got.v.Firewall)+"/rules/"+rule, nil, nil)
}

func (v *vultr) Grow(ctx context.Context, _, disk string, gib int64) error {
	if disk == "" {
		return imports.Invalidf("The machine's own disk grows with its size; block storage can grow alone.")
	}
	return v.call(ctx, http.MethodPatch, "/blocks/"+esc(disk), map[string]int64{"size_gb": gib}, nil)
}

func (v *vultr) Link(id string) string { return "https://my.vultr.com/subs/?id=" + id }
