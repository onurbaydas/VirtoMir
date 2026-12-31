package clouds

// DigitalOcean: https://docs.digitalocean.com/reference/api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type digitalocean struct{ base }

const doAPI = "https://api.digitalocean.com"

func (d *digitalocean) call(ctx context.Context, method, path string, body, into any) error {
	_, err := d.JSON(ctx, method, doAPI+path, body, into)
	return err
}

func doAll[T any](ctx context.Context, d *digitalocean, path, key string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		var got map[string]json.RawMessage
		if err := d.call(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=200&page=%d", path, sep, page), nil, &got); err != nil {
			return nil, err
		}
		var part []T
		if err := json.Unmarshal(got[key], &part); err != nil {
			return nil, imports.Sourcef("DigitalOcean's answer cannot be read: %v", err)
		}
		all = append(all, part...)
		var links struct {
			Pages struct {
				Next string `json:"next"`
			} `json:"pages"`
		}
		_ = json.Unmarshal(got["links"], &links)
		if links.Pages.Next == "" || len(part) == 0 {
			return all, nil
		}
	}
}

type doImage struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Distribution string   `json:"distribution"`
	Slug         string   `json:"slug"`
	Type         string   `json:"type"`
	Regions      []string `json:"regions"`
	Status       string   `json:"status"`
}

type droplet struct {
	ID      int64   `json:"id"`
	Name    string  `json:"name"`
	Memory  int64   `json:"memory"`
	VCPUs   int     `json:"vcpus"`
	Disk    int64   `json:"disk"`
	Status  string  `json:"status"`
	Created string  `json:"created_at"`
	Image   doImage `json:"image"`
	Slug    string  `json:"size_slug"`
	Size    struct {
		Monthly float64 `json:"price_monthly"`
	} `json:"size"`
	Networks struct {
		V4 []doAddress `json:"v4"`
		V6 []doAddress `json:"v6"`
	} `json:"networks"`
	Region struct {
		Slug string `json:"slug"`
	} `json:"region"`
	Volumes []string `json:"volume_ids"`
	VPC     string   `json:"vpc_uuid"`
}

type doAddress struct {
	IP   string `json:"ip_address"`
	Type string `json:"type"`
}

func (x droplet) machine() Machine {
	m := Machine{ID: strconv.FormatInt(x.ID, 10), Name: x.Name, Size: x.Slug, VCPUs: x.VCPUs, MemoryMiB: x.Memory, Image: strings.TrimSpace(x.Image.Distribution + " " + x.Image.Name),
		Region: x.Region.Slug, Created: rfc(x.Created), Monthly: x.Size.Monthly, Currency: "USD", Addresses: []string{},
		State: map[string]string{"new": "starting", "active": "running", "off": "stopped", "archive": "stopped"}[x.Status]}
	if m.State == "" {
		m.State = "unknown"
	}
	for _, kind := range []string{"public", "private"} {
		for _, a := range append(slices.Clone(x.Networks.V4), x.Networks.V6...) {
			if a.Type == kind {
				m.Addresses = append(m.Addresses, a.IP)
			}
		}
	}
	return m
}

func (d *digitalocean) Check(ctx context.Context) error {
	return d.call(ctx, http.MethodGet, "/v2/droplets?per_page=1", nil, nil)
}

func (d *digitalocean) Machines(ctx context.Context) ([]Machine, error) {
	xs, err := doAll[droplet](ctx, d, "/v2/droplets", "droplets")
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, x := range xs {
		out = append(out, x.machine())
	}
	return out, nil
}

func (d *digitalocean) droplet(ctx context.Context, id string) (both[droplet], error) {
	var got struct {
		Droplet both[droplet] `json:"droplet"`
	}
	if err := digits(id); err != nil {
		return got.Droplet, err
	}
	err := d.call(ctx, http.MethodGet, "/v2/droplets/"+id, nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return got.Droplet, err
}

type doRule struct {
	Protocol string     `json:"protocol"`
	Ports    string     `json:"ports,omitempty"`
	Sources  *doSources `json:"sources,omitempty"`
}

type doSources struct {
	Addresses []string `json:"addresses,omitempty"`
	Droplets  []int64  `json:"droplet_ids,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Balancers []string `json:"load_balancer_uids,omitempty"`
	Clusters  []string `json:"kubernetes_ids,omitempty"`
}

type doFirewall struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Droplets []int64  `json:"droplet_ids"`
	Tags     []string `json:"tags"`
	In       []doRule `json:"inbound_rules"`
}

func (f doFirewall) shared() bool { return len(f.Droplets) != 1 || len(f.Tags) > 0 }

func (f doFirewall) rules() (out []Rule) {
	for _, r := range f.In {
		p := r.Ports
		if p == "0" || p == "all" {
			p = ""
		}
		add := func(source string, shared bool) {
			x := Rule{Protocol: r.Protocol, Ports: p, Source: source, Note: f.Name, Shared: f.shared() || shared}
			x.ID = f.ID + "." + x.ruleID()
			out = append(out, x)
		}
		if r.Sources == nil {
			continue
		}
		for _, a := range r.Sources.Addresses {
			add(a, false)
		}
		for _, t := range r.Sources.Tags {
			add("tag "+t, true)
		}
		if len(r.Sources.Droplets)+len(r.Sources.Balancers)+len(r.Sources.Clusters) > 0 {
			add("other machines of the account", true)
		}
	}
	return out
}

func (d *digitalocean) firewalls(ctx context.Context, x droplet) ([]doFirewall, error) {
	return doAll[doFirewall](ctx, d, fmt.Sprintf("/v2/droplets/%d/firewalls", x.ID), "firewalls")
}

func (d *digitalocean) snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	xs, err := doAll[struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Created string `json:"created_at"`
	}](ctx, d, "/v2/droplets/"+id+"/snapshots", "snapshots")
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, x := range xs {
		out = append(out, Snapshot{strconv.FormatInt(x.ID, 10), x.Name, rfc(x.Created)})
	}
	return out, nil
}

func (d *digitalocean) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := d.droplet(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	x := got.v
	out := Detail{Machine: x.machine(), Raw: raw(got.raw), Fixed: true, Disks: []Disk{{Name: "disk", GiB: x.Disk, Boot: true}}, NICs: []NIC{}}
	for _, v := range x.Volumes {
		var vol struct {
			Volume struct {
				Name string `json:"name"`
				Size int64  `json:"size_gigabytes"`
			} `json:"volume"`
		}
		if d.call(ctx, http.MethodGet, "/v2/volumes/"+esc(v), nil, &vol) == nil {
			out.Disks = append(out.Disks, Disk{ID: v, Name: vol.Volume.Name, GiB: vol.Volume.Size})
		}
	}
	for _, a := range x.Networks.V4 {
		n := NIC{Name: "eth0", Network: "public"}
		if a.Type == "private" {
			n = NIC{Name: "eth1", Network: x.VPC}
		}
		if !slices.Contains(out.NICs, n) {
			out.NICs = append(out.NICs, n)
		}
	}
	if out.Snapshots, err = d.snapshots(ctx, id); err != nil {
		return out, err
	}
	if fs, err := d.firewalls(ctx, x); err == nil {
		out.Firewall = &Firewall{On: len(fs) > 0, Rules: []Rule{}}
		for _, f := range fs {
			out.Firewall.Rules = append(out.Firewall.Rules, f.rules()...)
		}
	}
	return out, nil
}

func (d *digitalocean) act(ctx context.Context, id string, body map[string]any) error {
	if err := digits(id); err != nil {
		return err
	}
	return d.follow(ctx, "/v2/droplets/"+id+"/actions", body)
}

// follow starts an action and waits for its end.
func (d *digitalocean) follow(ctx context.Context, path string, body map[string]any) error {
	var got struct {
		Action struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"action"`
	}
	if err := d.call(ctx, http.MethodPost, path, body, &got); err != nil {
		if notFound(err) {
			return noMachine()
		}
		return err
	}
	what := fmt.Sprint("DigitalOcean's ", strings.ReplaceAll(fmt.Sprint(body["type"]), "_", " "))
	return wait(ctx, what, time.Hour, func() (bool, error) {
		if got.Action.Status == "in-progress" {
			if err := d.call(ctx, http.MethodGet, fmt.Sprintf("/v2/actions/%d", got.Action.ID), nil, &got); err != nil {
				return false, err
			}
		}
		if got.Action.Status == "errored" {
			return false, imports.Sourcef("%s failed", what)
		}
		return got.Action.Status == "completed", nil
	})
}

func (d *digitalocean) Power(ctx context.Context, id, action string) error {
	return d.act(ctx, id, map[string]any{"type": map[string]string{"start": "power_on", "shutdown": "shutdown", "poweroff": "power_off", "reboot": "reboot"}[action]})
}

func (d *digitalocean) Delete(ctx context.Context, id string) error {
	got, err := d.droplet(ctx, id)
	if err != nil {
		return err
	}
	fs, _ := d.firewalls(ctx, got.v)
	if err := d.call(ctx, http.MethodDelete, "/v2/droplets/"+id, nil, nil); err != nil {
		return err
	}
	for _, f := range fs {
		if !f.shared() && f.Name == mark+"-"+id {
			_ = d.call(ctx, http.MethodDelete, "/v2/firewalls/"+esc(f.ID), nil, nil)
		}
	}
	return nil
}

func (d *digitalocean) Regions(ctx context.Context) ([]Choice, error) {
	rs, err := doAll[struct {
		Name      string `json:"name"`
		Slug      string `json:"slug"`
		Available bool   `json:"available"`
	}](ctx, d, "/v2/regions", "regions")
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, r := range rs {
		if r.Available {
			out = append(out, Choice{ID: r.Slug, Name: r.Name})
		}
	}
	return regionFirst(out, d.c.Region), nil
}

func (d *digitalocean) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "USD"}
	ss, err := doAll[struct {
		Slug      string   `json:"slug"`
		Memory    int64    `json:"memory"`
		VCPUs     int      `json:"vcpus"`
		Disk      int64    `json:"disk"`
		Monthly   float64  `json:"price_monthly"`
		Regions   []string `json:"regions"`
		Available bool     `json:"available"`
	}](ctx, d, "/v2/sizes", "sizes")
	if err != nil {
		return o, err
	}
	for _, s := range ss {
		if s.Available && slices.Contains(s.Regions, region) {
			o.Sizes = append(o.Sizes, Size{Name: s.Slug, VCPUs: s.VCPUs, MemoryMiB: s.Memory, DiskGiB: s.Disk, Arch: "x86_64", Monthly: s.Monthly})
		}
	}
	for _, q := range []string{"?type=distribution", "?private=true"} {
		is, err := doAll[doImage](ctx, d, "/v2/images"+q, "images")
		if err != nil {
			return o, err
		}
		for _, i := range is {
			if slices.Contains(i.Regions, region) && (i.Status == "" || i.Status == "available") {
				name := i.Distribution + " " + i.Name
				if i.Type == "snapshot" || i.Type == "custom" {
					name = i.Name + " (" + i.Type + ")"
				}
				o.Images = append(o.Images, Choice{ID: strconv.FormatInt(i.ID, 10), Name: name})
			}
		}
	}
	slices.SortStableFunc(o.Images, byName)
	vs, err := doAll[struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Region  string `json:"region"`
		Default bool   `json:"default"`
	}](ctx, d, "/v2/vpcs", "vpcs")
	if err != nil {
		return o, err
	}
	for _, v := range vs {
		if v.Region != region {
			continue
		}
		c := Choice{ID: v.ID, Name: v.Name}
		if v.Default {
			o.Networks = slices.Insert(o.Networks, 0, c)
		} else {
			o.Networks = append(o.Networks, c)
		}
	}
	if len(o.Networks) == 0 { // the first machine of a region makes its network
		o.Networks = []Choice{{ID: "default", Name: "The region's own"}}
	}
	return o, nil
}

func (d *digitalocean) Create(ctx context.Context, n New, report func(string)) (string, error) {
	image, err := strconv.ParseInt(n.Image, 10, 64)
	if err != nil {
		return "", imports.Invalidf("Choose the image from the list.")
	}
	body := map[string]any{"name": n.Name, "region": n.Region, "size": n.Size, "image": image, "ipv6": true, "monitoring": true, "tags": []string{mark}}
	if n.Network != "" && n.Network != "default" {
		body["vpc_uuid"] = n.Network
	}
	if n.SSHKey != "" {
		keys, err := doAll[struct {
			ID  int64  `json:"id"`
			Key string `json:"public_key"`
		}](ctx, d, "/v2/account/keys", "ssh_keys")
		if err != nil {
			return "", err
		}
		var id int64
		for _, k := range keys {
			if sameKey(k.Key, n.SSHKey) {
				id = k.ID
			}
		}
		if id == 0 {
			var made struct {
				Key struct {
					ID int64 `json:"id"`
				} `json:"ssh_key"`
			}
			if err := d.call(ctx, http.MethodPost, "/v2/account/keys", map[string]string{"name": keyName(n.SSHKey), "public_key": n.SSHKey}, &made); err != nil {
				return "", err
			}
			id = made.Key.ID
		}
		body["ssh_keys"] = []int64{id}
	}
	var got struct {
		Droplet struct {
			ID int64 `json:"id"`
		} `json:"droplet"`
	}
	report("DigitalOcean makes the machine…")
	if err := d.call(ctx, http.MethodPost, "/v2/droplets", body, &got); err != nil {
		return "", err
	}
	id := strconv.FormatInt(got.Droplet.ID, 10)
	err = wait(ctx, "The machine", 20*time.Minute, func() (bool, error) {
		x, err := d.droplet(ctx, id)
		return x.v.Status == "active", err
	})
	if err == nil && !n.Start {
		err = d.Power(ctx, id, "poweroff")
	}
	return id, err
}

func (d *digitalocean) Resize(ctx context.Context, id, size string, report func(string)) error {
	got, err := d.droplet(ctx, id)
	if err != nil {
		return err
	}
	if err := got.v.machine().off(); err != nil {
		return err
	}
	report("DigitalOcean changes the size…")
	return d.act(ctx, id, map[string]any{"type": "resize", "size": size, "disk": false}) // it can become smaller again
}

func (d *digitalocean) Snapshot(ctx context.Context, id, do, name string) error {
	if err := digits(id); err != nil {
		return err
	}
	if do == "take" {
		return d.act(ctx, id, map[string]any{"type": "snapshot", "name": name})
	}
	have, err := d.snapshots(ctx, id)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "restore" {
		n, _ := strconv.ParseInt(s.ID, 10, 64)
		return d.act(ctx, id, map[string]any{"type": "restore", "image": n})
	}
	return d.call(ctx, http.MethodDelete, "/v2/snapshots/"+s.ID, nil, nil)
}

func toDO(r Rule) doRule {
	x := doRule{Protocol: r.Protocol, Ports: r.Ports, Sources: &doSources{Addresses: []string{r.Source}}}
	if x.Ports == "" && r.Protocol != "icmp" {
		x.Ports = "all"
	}
	return x
}

func (d *digitalocean) Allow(ctx context.Context, id string, r Rule) error {
	got, err := d.droplet(ctx, id)
	if err != nil {
		return err
	}
	fs, err := d.firewalls(ctx, got.v)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if !f.shared() {
			return d.call(ctx, http.MethodPost, "/v2/firewalls/"+esc(f.ID)+"/rules", map[string]any{"inbound_rules": []doRule{toDO(r)}}, nil)
		}
	}
	first := []Rule{r}
	if len(fs) == 0 {
		first = starter(r)
	}
	var in []doRule
	for _, x := range first {
		in = append(in, toDO(x))
	}
	all := map[string]any{"addresses": []string{"0.0.0.0/0", "::/0"}}
	return d.call(ctx, http.MethodPost, "/v2/firewalls", map[string]any{"name": mark + "-" + id, "droplet_ids": []int64{got.v.ID}, "inbound_rules": in,
		"outbound_rules": []map[string]any{{"protocol": "tcp", "ports": "all", "destinations": all}, {"protocol": "udp", "ports": "all", "destinations": all}, {"protocol": "icmp", "destinations": all}}}, nil)
}

func (d *digitalocean) Revoke(ctx context.Context, id, rule string) error {
	got, err := d.droplet(ctx, id)
	if err != nil {
		return err
	}
	fs, err := d.firewalls(ctx, got.v)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if !strings.HasPrefix(rule, f.ID+".") {
			continue
		}
		r, err := find(f.rules(), rule)
		if err != nil {
			return err
		}
		return d.call(ctx, http.MethodDelete, "/v2/firewalls/"+esc(f.ID)+"/rules", map[string]any{"inbound_rules": []doRule{toDO(r)}}, nil)
	}
	return missing("this rule")
}

func (d *digitalocean) Grow(ctx context.Context, id, disk string, gib int64) error {
	if disk == "" {
		return imports.Invalidf("The machine's own disk grows with its size; volumes can grow alone.")
	}
	got, err := d.droplet(ctx, id)
	if err != nil {
		return err
	}
	return d.follow(ctx, "/v2/volumes/"+esc(disk)+"/actions", map[string]any{"type": "resize", "size_gigabytes": gib, "region": got.v.Region.Slug})
}

func (d *digitalocean) Link(id string) string { return "https://cloud.digitalocean.com/droplets/" + id }
