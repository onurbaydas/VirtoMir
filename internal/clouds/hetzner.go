package clouds

// Hetzner Cloud: https://docs.hetzner.cloud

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

type hetzner struct{ base }

const hetznerAPI = "https://api.hetzner.cloud/v1"

func (h *hetzner) call(ctx context.Context, method, path string, body, into any) error {
	_, err := h.JSON(ctx, method, hetznerAPI+path, body, into)
	return err
}

type hzPage struct {
	Pagination struct {
		Next *int `json:"next_page"`
	} `json:"pagination"`
}

// hzAll reads every page of a list; key is its name in the answer.
func hzAll[T any](ctx context.Context, h *hetzner, path, key string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; {
		var got map[string]json.RawMessage
		if err := h.call(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=50&page=%d", path, sep, page), nil, &got); err != nil {
			return nil, err
		}
		var part []T
		var meta hzPage
		if err := json.Unmarshal(got[key], &part); err != nil {
			return nil, imports.Sourcef("Hetzner's answer cannot be read: %v", err)
		}
		_ = json.Unmarshal(got["meta"], &meta)
		all = append(all, part...)
		if meta.Pagination.Next == nil || *meta.Pagination.Next <= page {
			return all, nil
		}
		page = *meta.Pagination.Next
	}
}

type hzType struct {
	Name   string  `json:"name"`
	Cores  float64 `json:"cores"`
	Memory float64 `json:"memory"` // GB, really GiB
	Disk   float64 `json:"disk"`
	Arch   string  `json:"architecture"`
	Prices []struct {
		Location string `json:"location"`
		Monthly  struct {
			Net string `json:"net"`
		} `json:"price_monthly"`
	} `json:"prices"`
	Locations []hzPlace `json:"locations"`
}

type hzPlace struct {
	Name        string `json:"name"`
	Available   bool   `json:"available"`
	Deprecation *struct {
		After string `json:"unavailable_after"`
	} `json:"deprecation"`
}

func (t hzType) price(location string) float64 {
	for _, p := range t.Prices {
		if p.Location == location {
			return round(number(p.Monthly.Net))
		}
	}
	return 0
}

type hzImage struct {
	ID          int64  `json:"id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Arch        string `json:"architecture"`
	Created     string `json:"created"`
	Status      string `json:"status"`
	From        *struct {
		ID int64 `json:"id"`
	} `json:"created_from"`
	Labels map[string]string `json:"labels"`
}

type hzServer struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Created string `json:"created"`
	Public  struct {
		V4 *struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
		V6 *struct {
			IP string `json:"ip"`
		} `json:"ipv6"`
		Firewalls []struct {
			ID int64 `json:"id"`
		} `json:"firewalls"`
	} `json:"public_net"`
	Private []struct {
		Network int64  `json:"network"`
		IP      string `json:"ip"`
		MAC     string `json:"mac_address"`
	} `json:"private_net"`
	Type     hzType `json:"server_type"`
	Location struct {
		Name string `json:"name"`
	} `json:"location"`
	Image   *hzImage `json:"image"`
	Volumes []int64  `json:"volumes"`
	Disk    int64    `json:"primary_disk_size"`
}

func (s hzServer) machine() Machine {
	m := Machine{ID: strconv.FormatInt(s.ID, 10), Name: s.Name, Size: s.Type.Name, VCPUs: int(s.Type.Cores), MemoryMiB: int64(s.Type.Memory * 1024), Region: s.Location.Name,
		Created: rfc(s.Created), Monthly: s.Type.price(s.Location.Name), Currency: "EUR", Addresses: []string{}}
	switch s.Status {
	case "running", "stopping":
		m.State = "running"
	case "off":
		m.State = "stopped"
	case "initializing", "starting", "migrating", "rebuilding":
		m.State = "starting"
	default:
		m.State = "unknown"
	}
	if s.Image != nil {
		m.Image = s.Image.Description
	}
	if s.Public.V4 != nil {
		m.Addresses = append(m.Addresses, s.Public.V4.IP)
	}
	if s.Public.V6 != nil {
		m.Addresses = append(m.Addresses, s.Public.V6.IP)
	}
	for _, p := range s.Private {
		m.Addresses = append(m.Addresses, p.IP)
	}
	return m
}

func (h *hetzner) Check(ctx context.Context) error {
	return h.call(ctx, http.MethodGet, "/servers?per_page=1", nil, nil)
}

func (h *hetzner) Machines(ctx context.Context) ([]Machine, error) {
	ss, err := hzAll[hzServer](ctx, h, "/servers", "servers")
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, s := range ss {
		out = append(out, s.machine())
	}
	return out, nil
}

func (h *hetzner) server(ctx context.Context, id string) (both[hzServer], error) {
	var got struct {
		Server both[hzServer] `json:"server"`
	}
	if err := digits(id); err != nil {
		return got.Server, err
	}
	err := h.call(ctx, http.MethodGet, "/servers/"+id, nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return got.Server, err
}

type hzRule struct {
	Description string   `json:"description,omitempty"`
	Direction   string   `json:"direction"`
	Sources     []string `json:"source_ips,omitempty"`
	Targets     []string `json:"destination_ips,omitempty"`
	Protocol    string   `json:"protocol"`
	Port        string   `json:"port,omitempty"`
}

type hzFirewall struct {
	ID      int64    `json:"id"`
	Rules   []hzRule `json:"rules"`
	Applied []struct {
		Type   string `json:"type"`
		Server *struct {
			ID int64 `json:"id"`
		} `json:"server"`
	} `json:"applied_to"`
}

func (f hzFirewall) shared() bool { return len(f.Applied) != 1 || f.Applied[0].Type != "server" }

func (h *hetzner) firewalls(ctx context.Context, s hzServer) ([]hzFirewall, error) {
	var out []hzFirewall
	for _, f := range s.Public.Firewalls {
		var got struct {
			Firewall hzFirewall `json:"firewall"`
		}
		if err := h.call(ctx, http.MethodGet, fmt.Sprintf("/firewalls/%d", f.ID), nil, &got); err != nil {
			return nil, err
		}
		out = append(out, got.Firewall)
	}
	return out, nil
}

// rules are those that let something in, one for every source.
func (f hzFirewall) rules() (out []Rule) {
	for _, r := range f.Rules {
		if r.Direction != "in" {
			continue
		}
		p := r.Port
		if p == "any" {
			p = ""
		} else if from, to, err := ports(p); err == nil {
			p = span(from, to)
		}
		for _, src := range r.Sources {
			x := Rule{Protocol: r.Protocol, Ports: p, Source: src, Note: r.Description, Shared: f.shared()}
			x.ID = fmt.Sprintf("%d-%s", f.ID, x.ruleID())
			out = append(out, x)
		}
	}
	return out
}

func toHz(r Rule) hzRule {
	x := hzRule{Direction: "in", Protocol: r.Protocol, Port: r.Ports, Sources: []string{r.Source}, Description: r.Note}
	if x.Port == "" && r.Protocol != "icmp" {
		x.Port = "any"
	}
	return x
}

func (h *hetzner) snapshots(ctx context.Context, id string) ([]Snapshot, error) {
	is, err := hzAll[hzImage](ctx, h, "/images?type=snapshot&sort=created:desc", "images")
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, i := range is {
		if i.From != nil && strconv.FormatInt(i.From.ID, 10) == id {
			out = append(out, Snapshot{ID: strconv.FormatInt(i.ID, 10), Name: i.Description, Created: rfc(i.Created)})
		}
	}
	return out, nil
}

func (h *hetzner) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := h.server(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	s := got.v
	d := Detail{Machine: s.machine(), Raw: raw(got.raw), Fixed: true, Disks: []Disk{{ID: "", Name: "disk", GiB: s.Disk, Boot: true}}, NICs: []NIC{}}
	for _, v := range s.Volumes {
		var vol struct {
			Volume struct {
				Name string `json:"name"`
				Size int64  `json:"size"`
			} `json:"volume"`
		}
		if h.call(ctx, http.MethodGet, fmt.Sprintf("/volumes/%d", v), nil, &vol) == nil {
			d.Disks = append(d.Disks, Disk{ID: strconv.FormatInt(v, 10), Name: vol.Volume.Name, GiB: vol.Volume.Size})
		}
	}
	if s.Public.V4 != nil || s.Public.V6 != nil {
		d.NICs = append(d.NICs, NIC{Name: "eth0", Network: "public"})
	}
	for i, p := range s.Private {
		d.NICs = append(d.NICs, NIC{Name: fmt.Sprintf("private %d", i+1), Network: strconv.FormatInt(p.Network, 10), MAC: p.MAC})
	}
	if d.Snapshots, err = h.snapshots(ctx, id); err != nil {
		return d, err
	}
	if fs, err := h.firewalls(ctx, s); err == nil {
		d.Firewall = &Firewall{On: len(fs) > 0, Rules: []Rule{}}
		for _, f := range fs {
			d.Firewall.Rules = append(d.Firewall.Rules, f.rules()...)
		}
	}
	return d, nil
}

type hzAction struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (h *hetzner) finish(ctx context.Context, what string, a hzAction) error {
	if a.ID == 0 {
		return nil
	}
	return wait(ctx, what, time.Hour, func() (bool, error) {
		if a.Status == "running" {
			var got struct {
				Action hzAction `json:"action"`
			}
			if err := h.call(ctx, http.MethodGet, fmt.Sprintf("/actions/%d", a.ID), nil, &got); err != nil {
				return false, err
			}
			a = got.Action
		}
		if a.Status == "error" {
			why := ""
			if a.Error != nil {
				why = ": " + a.Error.Message
			}
			return false, imports.Sourcef("%s failed%s", what, why)
		}
		return a.Status == "success", nil
	})
}

func (h *hetzner) act(ctx context.Context, id, action string, body any) error {
	if err := digits(id); err != nil {
		return err
	}
	var got struct {
		Action hzAction `json:"action"`
	}
	if err := h.call(ctx, http.MethodPost, "/servers/"+id+"/actions/"+action, body, &got); err != nil {
		if notFound(err) {
			return noMachine()
		}
		return err
	}
	return h.finish(ctx, "Hetzner's "+strings.ReplaceAll(action, "_", " "), got.Action)
}

func (h *hetzner) Power(ctx context.Context, id, action string) error {
	return h.act(ctx, id, map[string]string{"start": "poweron", "shutdown": "shutdown", "poweroff": "poweroff", "reboot": "reboot"}[action], nil)
}

func (h *hetzner) Delete(ctx context.Context, id string) error {
	got, err := h.server(ctx, id)
	if err != nil {
		return err
	}
	var own []int64 // firewalls VirtoMir made for this one machine
	if fs, err := h.firewalls(ctx, got.v); err == nil {
		for _, f := range fs {
			if !f.shared() {
				own = append(own, f.ID)
			}
		}
	}
	var gone struct {
		Action hzAction `json:"action"`
	}
	if err := h.call(ctx, http.MethodDelete, "/servers/"+id, nil, &gone); err != nil {
		return err
	}
	if err := h.finish(ctx, "Deleting the machine", gone.Action); err != nil {
		return err
	}
	for _, f := range own {
		var one struct {
			Firewall struct {
				Labels map[string]string `json:"labels"`
			} `json:"firewall"`
		}
		if h.call(ctx, http.MethodGet, fmt.Sprintf("/firewalls/%d", f), nil, &one) == nil && one.Firewall.Labels[mark] == id {
			_ = h.call(ctx, http.MethodDelete, fmt.Sprintf("/firewalls/%d", f), nil, nil)
		}
	}
	return nil
}

func (h *hetzner) Regions(ctx context.Context) ([]Choice, error) {
	ls, err := hzAll[struct {
		Name    string `json:"name"`
		City    string `json:"city"`
		Country string `json:"country"`
	}](ctx, h, "/locations", "locations")
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, l := range ls {
		out = append(out, Choice{ID: l.Name, Name: l.City + ", " + l.Country + " (" + l.Name + ")"})
	}
	return regionFirst(out, h.c.Region), nil
}

func (h *hetzner) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "EUR"}
	ts, err := hzAll[hzType](ctx, h, "/server_types", "server_types")
	if err != nil {
		return o, err
	}
	for _, t := range ts {
		if slices.ContainsFunc(t.Locations, func(l hzPlace) bool { return l.Name == region && l.Available && l.Deprecation == nil }) {
			o.Sizes = append(o.Sizes, Size{Name: t.Name, VCPUs: int(t.Cores), MemoryMiB: int64(t.Memory * 1024), DiskGiB: int64(t.Disk), Arch: arch(t.Arch), Monthly: t.price(region)})
		}
	}
	is, err := hzAll[hzImage](ctx, h, "/images?status=available&type=system&type=snapshot", "images")
	if err != nil {
		return o, err
	}
	for _, i := range is {
		name := i.Description
		if i.Type == "snapshot" {
			name += " (snapshot)"
		}
		if arch(i.Arch) == "arm64" {
			name += " · ARM"
		}
		o.Images = append(o.Images, Choice{ID: strconv.FormatInt(i.ID, 10), Name: name, Arch: arch(i.Arch)})
	}
	slices.SortStableFunc(o.Images, byName)
	ns, err := hzAll[struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}](ctx, h, "/networks", "networks")
	if err != nil {
		return o, err
	}
	o.Networks = []Choice{{ID: "public", Name: "Public addresses only"}}
	for _, n := range ns {
		o.Networks = append(o.Networks, Choice{ID: strconv.FormatInt(n.ID, 10), Name: "Public and " + n.Name})
	}
	return o, nil
}

func arch(a string) string {
	switch strings.ToLower(a) {
	case "arm", "arm64", "aarch64":
		return "arm64"
	}
	return "x86_64"
}

func (h *hetzner) Create(ctx context.Context, n New, report func(string)) (string, error) {
	body := map[string]any{"name": n.Name, "server_type": n.Size, "image": n.Image, "location": n.Region, "start_after_create": n.Start, "labels": map[string]string{mark: "yes"}}
	if n.SSHKey != "" {
		// Without a key of the account Hetzner makes a password that has to be changed first.
		keys, err := hzAll[struct {
			ID  int64  `json:"id"`
			Key string `json:"public_key"`
		}](ctx, h, "/ssh_keys", "ssh_keys")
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
			if err := h.call(ctx, http.MethodPost, "/ssh_keys", map[string]string{"name": fmt.Sprintf("%s %d", keyName(n.SSHKey), time.Now().Unix()), "public_key": n.SSHKey}, &made); err != nil {
				return "", err
			}
			id = made.Key.ID
		}
		body["ssh_keys"] = []string{strconv.FormatInt(id, 10)}
	}
	if n.Network != "" && n.Network != "public" {
		id, err := strconv.ParseInt(n.Network, 10, 64)
		if err != nil {
			return "", imports.Invalidf("Choose the network from the list.")
		}
		body["networks"] = []int64{id}
	}
	var got struct {
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
		Action hzAction   `json:"action"`
		Next   []hzAction `json:"next_actions"`
	}
	report("Hetzner makes the machine…")
	if err := h.call(ctx, http.MethodPost, "/servers", body, &got); err != nil {
		return "", err
	}
	id := strconv.FormatInt(got.Server.ID, 10)
	for _, a := range append([]hzAction{got.Action}, got.Next...) {
		if err := h.finish(ctx, "Making the machine", a); err != nil {
			return id, err
		}
	}
	return id, nil
}

func (h *hetzner) Resize(ctx context.Context, id, size string, report func(string)) error {
	got, err := h.server(ctx, id)
	if err != nil {
		return err
	}
	if err := got.v.machine().off(); err != nil {
		return err
	}
	report("Hetzner changes the size…")
	// The disk stays as it is, so that the machine can become smaller again.
	return h.act(ctx, id, "change_type", map[string]any{"server_type": size, "upgrade_disk": false})
}

func (h *hetzner) Snapshot(ctx context.Context, id, do, name string) error {
	if err := digits(id); err != nil {
		return err
	}
	have, err := h.snapshots(ctx, id)
	if err != nil {
		return err
	}
	if do == "take" {
		return h.act(ctx, id, "create_image", map[string]any{"type": "snapshot", "description": name})
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "restore" {
		return h.act(ctx, id, "rebuild", map[string]string{"image": s.ID})
	}
	return h.call(ctx, http.MethodDelete, "/images/"+s.ID, nil, nil)
}

func (h *hetzner) setRules(ctx context.Context, f int64, rules []hzRule) error {
	var got struct {
		Actions []hzAction `json:"actions"`
	}
	if err := h.call(ctx, http.MethodPost, fmt.Sprintf("/firewalls/%d/actions/set_rules", f), map[string]any{"rules": rules}, &got); err != nil {
		return err
	}
	for _, a := range got.Actions {
		if err := h.finish(ctx, "Changing the firewall", a); err != nil {
			return err
		}
	}
	return nil
}

func (h *hetzner) Allow(ctx context.Context, id string, r Rule) error {
	s, err := h.server(ctx, id)
	if err != nil {
		return err
	}
	fs, err := h.firewalls(ctx, s.v)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if !f.shared() {
			return h.setRules(ctx, f.ID, append(f.Rules, toHz(r)))
		}
	}
	first := []Rule{r}
	if len(fs) == 0 { // everything was open
		first = starter(r)
	}
	var rules []hzRule
	for _, x := range first {
		rules = append(rules, toHz(x))
	}
	var got struct {
		Actions []hzAction `json:"actions"`
	}
	if err := h.call(ctx, http.MethodPost, "/firewalls", map[string]any{"name": mark + "-" + id, "labels": map[string]string{mark: id}, "rules": rules,
		"apply_to": []map[string]any{{"type": "server", "server": map[string]int64{"id": s.v.ID}}}}, &got); err != nil {
		return err
	}
	for _, a := range got.Actions {
		if err := h.finish(ctx, "Switching the firewall on", a); err != nil {
			return err
		}
	}
	return nil
}

func (h *hetzner) Revoke(ctx context.Context, id, rule string) error {
	s, err := h.server(ctx, id)
	if err != nil {
		return err
	}
	fs, err := h.firewalls(ctx, s.v)
	if err != nil {
		return err
	}
	for _, f := range fs {
		r, err := find(f.rules(), rule)
		if gone, ok := err.(*gone); ok && gone != nil { //nolint:errorlint // find returns it bare
			continue
		} else if err != nil {
			return err
		}
		var rest []hzRule
		for _, x := range f.Rules {
			if x.Direction == "in" && x.Protocol == r.Protocol && (hzFirewall{Rules: []hzRule{x}}).has(r) {
				x.Sources = slices.DeleteFunc(slices.Clone(x.Sources), func(s string) bool { return s == r.Source })
				if len(x.Sources) == 0 {
					continue
				}
			}
			rest = append(rest, x)
		}
		if rest == nil {
			rest = []hzRule{}
		}
		return h.setRules(ctx, f.ID, rest)
	}
	return missing("this rule")
}

func (f hzFirewall) has(r Rule) bool { return slices.ContainsFunc(f.rules(), r.same) }

func (h *hetzner) Grow(ctx context.Context, id, disk string, gib int64) error {
	if err := digits(disk); err != nil {
		return imports.Invalidf("The machine's own disk grows with its size; volumes can grow alone.")
	}
	var got struct {
		Action hzAction `json:"action"`
	}
	if err := h.call(ctx, http.MethodPost, "/volumes/"+disk+"/actions/resize", map[string]int64{"size": gib}, &got); err != nil {
		return err
	}
	return h.finish(ctx, "Growing the volume", got.Action)
}

// Link: the address of a machine needs the project's number, which the API does not tell.
func (h *hetzner) Link(string) string { return "https://console.hetzner.cloud/projects" }
