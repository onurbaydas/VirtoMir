package clouds

// Scaleway: https://www.scaleway.com/en/developers/api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type scaleway struct {
	base
	prices kept[map[string]float64]
	sizes  kept[map[string]swType]
}

const scalewayAPI = "https://api.scaleway.com"

var swZones = []Choice{{ID: "fr-par-1", Name: "Paris 1"}, {ID: "fr-par-2", Name: "Paris 2"}, {ID: "fr-par-3", Name: "Paris 3"}, {ID: "nl-ams-1", Name: "Amsterdam 1"}, {ID: "nl-ams-2", Name: "Amsterdam 2"},
	{ID: "nl-ams-3", Name: "Amsterdam 3"}, {ID: "pl-waw-1", Name: "Warsaw 1"}, {ID: "pl-waw-2", Name: "Warsaw 2"}, {ID: "pl-waw-3", Name: "Warsaw 3"}, {ID: "it-mil-1", Name: "Milan 1"}}

func (s *scaleway) call(ctx context.Context, method, path string, body, into any) error {
	_, err := s.JSON(ctx, method, scalewayAPI+path, body, into)
	return err
}

func in(zone string) string  { return "/instance/v1/zones/" + esc(zone) }
func blk(zone string) string { return "/block/v1/zones/" + esc(zone) }

type swType struct {
	CPUs int    `json:"ncpus"`
	RAM  int64  `json:"ram"`
	Arch string `json:"arch"`
	SKU  string `json:"sku"`
	GPU  int    `json:"gpu"`
	End  bool   `json:"end_of_service"`
	// Local storage has to be given to the older sizes; those that need none boot from a volume.
	Volumes struct {
		Min int64 `json:"min_size"`
	} `json:"volumes_constraint"`
}

func (s *scaleway) typesOf(ctx context.Context, zone string) (map[string]swType, error) {
	return s.sizes.get(ctx, zone, func(ctx context.Context) (map[string]swType, error) {
		all := map[string]swType{}
		for page := 1; ; page++ {
			var got struct {
				Servers map[string]swType `json:"servers"`
			}
			if err := s.call(ctx, http.MethodGet, fmt.Sprintf("%s/products/servers?per_page=100&page=%d", in(zone), page), nil, &got); err != nil {
				return nil, err
			}
			for k, v := range got.Servers {
				all[k] = v
			}
			if len(got.Servers) < 100 {
				return all, nil
			}
		}
	})
}

// priceList is public: SKU → EUR an hour.
func (s *scaleway) priceList(ctx context.Context) map[string]float64 {
	return s.prices.maybe(ctx, "", func(ctx context.Context) (map[string]float64, error) {
		all := map[string]float64{}
		for page := 1; ; page++ {
			var got struct {
				Products []struct {
					SKU   string `json:"sku"`
					Price struct {
						Retail struct {
							Units float64 `json:"units"`
							Nanos float64 `json:"nanos"`
						} `json:"retail_price"`
					} `json:"price"`
				} `json:"products"`
				Total int `json:"total_count"`
			}
			if err := s.Public(ctx, fmt.Sprintf("%s/product-catalog/v2alpha1/public-catalog/products?product_types=instance&page_size=100&page=%d", scalewayAPI, page), &got); err != nil {
				return nil, err
			}
			for _, p := range got.Products {
				all[p.SKU] = p.Price.Retail.Units + p.Price.Retail.Nanos/1e9
			}
			if len(got.Products) == 0 || page*100 >= got.Total {
				return all, nil
			}
		}
	})
}

type swVolume struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"volume_type"`
	Boot bool   `json:"boot"`
}

type swAddress struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	Dynamic bool   `json:"dynamic"`
}

type swServer struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Type    string      `json:"commercial_type"`
	Created string      `json:"creation_date"`
	State   string      `json:"state"`
	Zone    string      `json:"zone"`
	IPs     []swAddress `json:"public_ips"`
	Image   *struct {
		Name string `json:"name"`
	} `json:"image"`
	Volumes map[string]swVolume `json:"volumes"`
	Group   struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"security_group"`
	NICs []struct {
		Network string `json:"private_network_id"`
		MAC     string `json:"mac_address"`
	} `json:"private_nics"`
}

func (x swServer) machine(types map[string]swType, prices map[string]float64) Machine {
	t := types[x.Type]
	m := Machine{ID: x.Zone + "~" + x.ID, Name: x.Name, Size: x.Type, VCPUs: t.CPUs, MemoryMiB: t.RAM >> 20, Region: x.Zone, Created: rfc(x.Created), Monthly: month(prices[t.SKU]), Currency: "EUR", Addresses: []string{},
		State: map[string]string{"running": "running", "stopped": "stopped", "stopped in place": "stopped", "starting": "starting", "stopping": "running", "locked": "failed"}[x.State]}
	if m.State == "" {
		m.State = "unknown"
	}
	if x.Image != nil {
		m.Image = x.Image.Name
	}
	for _, a := range x.IPs {
		m.Addresses = append(m.Addresses, a.Address)
	}
	return m
}

func (s *scaleway) Check(ctx context.Context) error {
	zone := s.c.Region
	if zone == "" {
		zone = "fr-par-1"
	}
	return s.call(ctx, http.MethodGet, in(zone)+"/servers?per_page=1&project="+url.QueryEscape(s.c.Project), nil, nil)
}

func (s *scaleway) Machines(ctx context.Context) ([]Machine, error) {
	prices := s.priceList(ctx)
	parts := make([][]Machine, len(swZones))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(5)
	for i, z := range swZones {
		g.Go(func() error {
			for page := 1; ; page++ {
				var got struct {
					Servers []swServer `json:"servers"`
				}
				if err := s.call(ctx, http.MethodGet, fmt.Sprintf("%s/servers?per_page=100&page=%d&project=%s", in(z.ID), page, url.QueryEscape(s.c.Project)), nil, &got); err != nil {
					return err
				}
				for _, x := range got.Servers {
					types, _ := s.typesOf(ctx, z.ID)
					parts[i] = append(parts[i], x.machine(types, prices))
				}
				if len(got.Servers) < 100 {
					return nil
				}
			}
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return append([]Machine{}, slices.Concat(parts...)...), nil
}

func (s *scaleway) server(ctx context.Context, id string) (zone string, x both[swServer], err error) {
	zone, name, err := split(id)
	if err != nil {
		return "", x, err
	}
	var got struct {
		Server both[swServer] `json:"server"`
	}
	err = s.call(ctx, http.MethodGet, in(zone)+"/servers/"+name, nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return zone, got.Server, err
}

type swRule struct {
	ID        string `json:"id,omitempty"`
	Protocol  string `json:"protocol"`
	Direction string `json:"direction"`
	Action    string `json:"action"`
	Range     string `json:"ip_range"`
	From      *int   `json:"dest_port_from"`
	To        *int   `json:"dest_port_to"`
	Editable  bool   `json:"editable"`
}

type swGroup struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Policy  string `json:"inbound_default_policy"`
	Default bool   `json:"project_default"`
	Servers []struct {
		ID string `json:"id"`
	} `json:"servers"`
}

func (g swGroup) shared() bool { return g.Default || len(g.Servers) > 1 }

func (s *scaleway) firewall(ctx context.Context, zone, id string) (swGroup, *Firewall, error) {
	var got struct {
		Group swGroup `json:"security_group"`
	}
	if err := s.call(ctx, http.MethodGet, in(zone)+"/security_groups/"+esc(id), nil, &got); err != nil {
		return got.Group, nil, err
	}
	var rs struct {
		Rules []swRule `json:"rules"`
	}
	if err := s.call(ctx, http.MethodGet, in(zone)+"/security_groups/"+esc(id)+"/rules?per_page=100", nil, &rs); err != nil {
		return got.Group, nil, err
	}
	f := &Firewall{On: got.Group.Policy == "drop", Rules: []Rule{}}
	for _, r := range rs.Rules {
		if r.Direction != "inbound" || r.Action != "accept" {
			continue
		}
		x := Rule{ID: r.ID, Protocol: strings.ToLower(r.Protocol), Source: r.Range, Shared: got.Group.shared() || !r.Editable}
		if r.From != nil {
			to := *r.From
			if r.To != nil {
				to = *r.To
			}
			x.Ports = span(*r.From, to)
		}
		if !strings.Contains(x.Source, "/") {
			x.Source += map[bool]string{true: "/128", false: "/32"}[v6(x.Source)]
		}
		f.Rules = append(f.Rules, x)
	}
	return got.Group, f, nil
}

// snapshots carry the machine in a tag: the volume they are of is another one after a restore.
func (s *scaleway) snapshots(ctx context.Context, zone, server string) ([]Snapshot, error) {
	var got struct {
		Snapshots []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Created string `json:"created_at"`
			Status  string `json:"status"`
		} `json:"snapshots"`
	}
	err := s.call(ctx, http.MethodGet, blk(zone)+"/snapshots?page_size=100&tags="+url.QueryEscape(mark+"="+server), nil, &got)
	out := []Snapshot{}
	for _, x := range got.Snapshots {
		if x.Status != "creating" && x.Status != "error" && x.Status != "deleting" {
			out = append(out, Snapshot{x.ID, x.Name, rfc(x.Created)})
		}
	}
	return out, err
}

func (x swServer) boot() (key string, v swVolume) {
	for k, v := range x.Volumes {
		if v.Boot {
			return k, v
		}
	}
	return "0", x.Volumes["0"]
}

func (s *scaleway) Machine(ctx context.Context, id string) (Detail, error) {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	x := got.v
	types, _ := s.typesOf(ctx, zone)
	d := Detail{Machine: x.machine(types, s.priceList(ctx)), Raw: raw(got.raw), Disks: []Disk{}, NICs: []NIC{}, Fixed: len(x.IPs) > 0 && !x.IPs[0].Dynamic}
	bootKey, _ := x.boot()
	for _, k := range sortedKeys(x.Volumes) {
		v := x.Volumes[k]
		if v.Type == "sbs_volume" { // the machine does not know its size
			var vol struct {
				Name string `json:"name"`
				Size int64  `json:"size"`
			}
			if s.call(ctx, http.MethodGet, blk(zone)+"/volumes/"+esc(v.ID), nil, &vol) == nil {
				v.Name, v.Size = vol.Name, vol.Size
			}
		}
		d.Disks = append(d.Disks, Disk{ID: v.ID, Name: v.Name, GiB: v.Size / 1e9, Boot: k == bootKey})
	}
	if len(x.IPs) > 0 {
		d.NICs = append(d.NICs, NIC{Name: "eth0", Network: "public"})
	}
	for i, n := range x.NICs {
		d.NICs = append(d.NICs, NIC{Name: fmt.Sprintf("private %d", i+1), Network: n.Network, MAC: n.MAC})
	}
	if d.Snapshots, err = s.snapshots(ctx, zone, x.ID); err != nil {
		return d, err
	}
	if _, f, err := s.firewall(ctx, zone, x.Group.ID); err == nil {
		d.Firewall = f
	}
	return d, nil
}

func (s *scaleway) act(ctx context.Context, id, action, want string) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	if err := s.call(ctx, http.MethodPost, in(zone)+"/servers/"+got.v.ID+"/action", map[string]string{"action": action}, nil); err != nil {
		return err
	}
	return wait(ctx, "The machine", time.Hour, func() (bool, error) {
		_, x, err := s.server(ctx, id)
		return x.v.State == want, err
	})
}

func (s *scaleway) Power(ctx context.Context, id, action string) error {
	switch action {
	case "start":
		return s.act(ctx, id, "poweron", "running")
	case "reboot":
		return s.act(ctx, id, "reboot", "running")
	}
	return s.act(ctx, id, "poweroff", "stopped") // asks the system; "in place" would go on costing the full price
}

func (s *scaleway) Delete(ctx context.Context, id string) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	if err := s.call(ctx, http.MethodDelete, in(zone)+"/servers/"+got.v.ID, nil, nil); err != nil {
		return err
	}
	_, v := got.v.boot() // stays otherwise, and costs
	at := in(zone) + "/volumes/"
	if v.Type == "sbs_volume" {
		at = blk(zone) + "/volumes/"
	}
	if v.ID != "" {
		err = wait(ctx, "Deleting the disk", 2*time.Minute, func() (bool, error) {
			err := s.call(ctx, http.MethodDelete, at+esc(v.ID), nil, nil)
			return err == nil || notFound(err), nil // still attached for a moment
		})
	}
	if g, _, e := s.firewall(ctx, zone, got.v.Group.ID); e == nil && g.Name == mark+"-"+got.v.ID {
		_ = s.call(ctx, http.MethodDelete, in(zone)+"/security_groups/"+esc(g.ID), nil, nil)
	}
	return err
}

func (s *scaleway) Regions(context.Context) ([]Choice, error) {
	return regionFirst(slices.Clone(swZones), s.c.Region), nil
}

func (s *scaleway) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "EUR", Disk: true, MinDisk: 10, Networks: []Choice{{ID: "public", Name: "Public addresses only"}}}
	types, err := s.typesOf(ctx, region)
	if err != nil {
		return o, err
	}
	prices := s.priceList(ctx)
	for name, t := range types {
		if t.GPU == 0 && !t.End && t.Volumes.Min == 0 && !strings.Contains(name, "WIN") {
			o.Sizes = append(o.Sizes, Size{Name: name, VCPUs: t.CPUs, MemoryMiB: t.RAM >> 20, Arch: arch(t.Arch), Monthly: month(prices[t.SKU])})
		}
	}
	var got struct {
		Images []struct {
			Label      string   `json:"label"`
			Name       string   `json:"name"`
			Categories []string `json:"categories"`
		} `json:"images"`
	}
	if err := s.Public(ctx, scalewayAPI+"/marketplace/v2/images?page_size=100", &got); err != nil {
		return o, err
	}
	for _, i := range got.Images {
		if slices.Contains(i.Categories, "distribution") && !strings.HasPrefix(i.Label, "windows") {
			o.Images = append(o.Images, Choice{ID: i.Label, Name: i.Name})
		}
	}
	slices.SortFunc(o.Images, byName)
	return o, nil
}

func (s *scaleway) Create(ctx context.Context, n New, report func(string)) (string, error) {
	if n.SSHKey == "" {
		return "", imports.Invalidf("Give an SSH key: without one nobody could sign in.")
	}
	types, err := s.typesOf(ctx, n.Region)
	if err != nil {
		return "", err
	}
	var local struct {
		Images []struct {
			ID    string   `json:"id"`
			Arch  string   `json:"arch"`
			Types []string `json:"compatible_commercial_types"`
		} `json:"local_images"`
	}
	if err := s.Public(ctx, scalewayAPI+"/marketplace/v2/local-images?page_size=100&type=instance_sbs&zone="+url.QueryEscape(n.Region)+"&image_label="+url.QueryEscape(n.Image), &local); err != nil {
		return "", err
	}
	image := ""
	for _, i := range local.Images {
		if arch(i.Arch) == arch(types[n.Size].Arch) && (len(i.Types) == 0 || slices.Contains(i.Types, n.Size)) {
			image = i.ID
		}
	}
	if image == "" {
		return "", imports.Invalidf("There is no %s for the size %s in this zone.", n.Image, n.Size)
	}
	body := map[string]any{"name": n.Name, "commercial_type": n.Size, "image": image, "project": s.c.Project, "dynamic_ip_required": true, "tags": []string{mark},
		"volumes": map[string]any{"0": map[string]any{"volume_type": "sbs_volume", "boot": true, "size": max(10, n.DiskGiB) * 1e9}}}
	var got struct {
		Server swServer `json:"server"`
	}
	report("Scaleway makes the machine…")
	if err := s.call(ctx, http.MethodPost, in(n.Region)+"/servers", body, &got); err != nil {
		return "", err
	}
	id := n.Region + "~" + got.Server.ID
	data := "#cloud-config\nhostname: " + n.Name + "\ndisable_root: false\nssh_authorized_keys:\n  - " + n.SSHKey + "\n"
	if err := s.call(ctx, http.MethodPatch, in(n.Region)+"/servers/"+got.Server.ID+"/user_data/cloud-init", imports.Text(data), nil); err != nil {
		return id, err
	}
	if n.Start {
		err = s.Power(ctx, id, "start")
	}
	return id, err
}

func (s *scaleway) Resize(ctx context.Context, id, size string, report func(string)) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	if err := got.v.machine(nil, nil).off(); err != nil {
		return err
	}
	report("Scaleway changes the size…")
	return s.call(ctx, http.MethodPatch, in(zone)+"/servers/"+got.v.ID, map[string]string{"commercial_type": size}, nil)
}

func (s *scaleway) Snapshot(ctx context.Context, id, do, name string) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	x := got.v
	key, boot := x.boot()
	if boot.Type != "sbs_volume" {
		return imports.Invalidf("This machine is on local storage; snapshots here need block storage.")
	}
	type part struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	ready := func(what, path string, p part) error {
		return wait(ctx, what, 2*time.Hour, func() (bool, error) {
			if p.Status == "error" {
				return false, imports.Sourcef("%s failed", what)
			}
			if p.Status == "available" || p.Status == "in_use" {
				return true, nil
			}
			return false, s.call(ctx, http.MethodGet, path+esc(p.ID), nil, &p)
		})
	}
	if do == "take" {
		var p part
		if err := s.call(ctx, http.MethodPost, blk(zone)+"/snapshots", map[string]any{"volume_id": boot.ID, "name": name, "project_id": s.c.Project, "tags": []string{mark + "=" + x.ID}}, &p); err != nil {
			return err
		}
		return ready("The snapshot", blk(zone)+"/snapshots/", p)
	}
	have, err := s.snapshots(ctx, zone, x.ID)
	if err != nil {
		return err
	}
	snap, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "delete" {
		return s.call(ctx, http.MethodDelete, blk(zone)+"/snapshots/"+esc(snap.ID), nil, nil)
	}
	if err := x.machine(nil, nil).off(); err != nil {
		return err
	}
	var p part
	if err := s.call(ctx, http.MethodPost, blk(zone)+"/volumes", map[string]any{"name": x.Name + "-" + name, "project_id": s.c.Project, "from_snapshot": map[string]string{"snapshot_id": snap.ID}}, &p); err != nil {
		return err
	}
	if err := ready("The disk", blk(zone)+"/volumes/", p); err != nil {
		return err
	}
	vols := map[string]any{}
	for k, v := range x.Volumes {
		vols[k] = map[string]any{"id": v.ID, "volume_type": v.Type, "boot": v.Boot}
	}
	vols[key] = map[string]any{"id": p.ID, "volume_type": "sbs_volume", "boot": true}
	if err := s.call(ctx, http.MethodPatch, in(zone)+"/servers/"+x.ID, map[string]any{"volumes": vols}, nil); err != nil {
		_ = s.call(ctx, http.MethodDelete, blk(zone)+"/volumes/"+esc(p.ID), nil, nil)
		return err
	}
	return s.call(ctx, http.MethodDelete, blk(zone)+"/volumes/"+esc(boot.ID), nil, nil)
}

func (s *scaleway) addRule(ctx context.Context, zone, group string, r Rule) error {
	x := map[string]any{"protocol": strings.ToUpper(r.Protocol), "direction": "inbound", "action": "accept", "ip_range": r.Source, "editable": true, "position": 1}
	if r.Protocol != "icmp" {
		from, to, _ := ports(r.Ports)
		if x["dest_port_from"] = from; to != from {
			x["dest_port_to"] = to
		}
		if r.Ports == "" {
			x["dest_port_from"], x["dest_port_to"] = nil, nil
		}
	}
	return s.call(ctx, http.MethodPost, in(zone)+"/security_groups/"+esc(group)+"/rules", x, nil)
}

func (s *scaleway) Allow(ctx context.Context, id string, r Rule) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	g, f, err := s.firewall(ctx, zone, got.v.Group.ID)
	if err != nil {
		return err
	}
	if !g.shared() && f.On {
		return s.addRule(ctx, zone, g.ID, r)
	}
	rules := starter(r)
	if f.On { // its own group allows what the shared one did
		rules = []Rule{r}
		for _, x := range f.Rules {
			if x.Protocol != "any" {
				rules = append(rules, x)
				continue
			}
			for _, p := range []string{"tcp", "udp", "icmp"} {
				rules = append(rules, Rule{Protocol: p, Source: x.Source})
			}
		}
	}
	var made struct {
		Group swGroup `json:"security_group"`
	}
	if err := s.call(ctx, http.MethodPost, in(zone)+"/security_groups", map[string]any{"name": mark + "-" + got.v.ID, "description": "Made by VirtoMir for " + got.v.Name, "project": s.c.Project, "stateful": true,
		"inbound_default_policy": "drop", "outbound_default_policy": "accept"}, &made); err != nil {
		return err
	}
	for _, x := range rules {
		if err := s.addRule(ctx, zone, made.Group.ID, x); err != nil {
			_ = s.call(ctx, http.MethodDelete, in(zone)+"/security_groups/"+esc(made.Group.ID), nil, nil)
			return err
		}
	}
	return s.call(ctx, http.MethodPatch, in(zone)+"/servers/"+got.v.ID, map[string]any{"security_group": map[string]string{"id": made.Group.ID, "name": mark + "-" + got.v.ID}}, nil)
}

func (s *scaleway) Revoke(ctx context.Context, id, rule string) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	g, f, err := s.firewall(ctx, zone, got.v.Group.ID)
	if err != nil {
		return err
	}
	if _, err := find(f.Rules, rule); err != nil {
		return err
	}
	return s.call(ctx, http.MethodDelete, in(zone)+"/security_groups/"+esc(g.ID)+"/rules/"+esc(rule), nil, nil)
}

func (s *scaleway) Fix(ctx context.Context, id string, on bool) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	x := got.v
	if on {
		if len(x.IPs) > 0 && !x.IPs[0].Dynamic {
			return nil
		}
		return s.call(ctx, http.MethodPost, in(zone)+"/ips", map[string]any{"project": s.c.Project, "server": x.ID, "type": "routed_ipv4", "tags": []string{mark}}, nil)
	}
	for _, a := range x.IPs {
		if !a.Dynamic {
			if err := s.call(ctx, http.MethodDelete, in(zone)+"/ips/"+esc(a.ID), nil, nil); err != nil {
				return err
			}
		}
	}
	return s.call(ctx, http.MethodPatch, in(zone)+"/servers/"+x.ID, map[string]any{"dynamic_ip_required": true}, nil)
}

func (s *scaleway) Grow(ctx context.Context, id, disk string, gib int64) error {
	zone, got, err := s.server(ctx, id)
	if err != nil {
		return err
	}
	for _, v := range got.v.Volumes {
		if v.ID == disk && v.Type == "sbs_volume" {
			return s.call(ctx, http.MethodPatch, blk(zone)+"/volumes/"+esc(disk), map[string]int64{"size": gib * 1e9}, nil)
		}
	}
	return imports.Invalidf("Only block storage can grow.")
}

func (s *scaleway) Link(id string) string {
	zone, name, err := split(id)
	if err != nil {
		return "https://console.scaleway.com/instance/servers"
	}
	return "https://console.scaleway.com/instance/servers/" + zone + "/" + name + "/overview"
}
