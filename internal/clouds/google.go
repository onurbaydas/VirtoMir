package clouds

// Google Compute Engine: the machines of the key's project. A zone is what other clouds call a
// region here.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type google struct {
	base
	types  kept[map[string]gcType]
	custom kept[gcType]
	prices kept[[]gcPrice]
}

func (g *google) project() string { return "/projects/" + esc(g.Project()) }

const googleAPI = "https://compute.googleapis.com/compute/v1"

func (g *google) call(ctx context.Context, method, at string, body, into any) error {
	if !strings.HasPrefix(at, "https://") {
		at = googleAPI + g.project() + at
	}
	_, err := g.JSON(ctx, method, at, body, into)
	return err
}

type gcOp struct {
	SelfLink string `json:"selfLink"`
	Status   string `json:"status"`
	Error    *struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"error"`
}

// do sends a change and waits until Google is through with it.
func (g *google) do(ctx context.Context, what, method, at string, body any) error {
	var op gcOp
	if err := g.call(ctx, method, at, body, &op); err != nil {
		return err
	}
	return wait(ctx, what, time.Hour, func() (bool, error) {
		if op.Status != "DONE" {
			// Newer answers name the host www.googleapis.com; the path is the same.
			_, p, ok := strings.Cut(op.SelfLink, "/compute/v1/")
			if !ok {
				return false, imports.Sourcef("Google did not say how %s goes on.", what)
			}
			if err := g.call(ctx, http.MethodGet, googleAPI+"/"+p, nil, &op); err != nil {
				return false, err
			}
		}
		if op.Error != nil && len(op.Error.Errors) > 0 {
			return false, imports.Sourcef("%s failed: %s", what, op.Error.Errors[0].Message)
		}
		return op.Status == "DONE", nil
	})
}

func gcAll[T any](ctx context.Context, g *google, at string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(at, "?") {
		sep = "&"
	}
	for next := ""; ; {
		var got struct {
			Items []T    `json:"items"`
			Next  string `json:"nextPageToken"`
		}
		if err := g.call(ctx, http.MethodGet, at+sep+"maxResults=500&pageToken="+url.QueryEscape(next), nil, &got); err != nil {
			return nil, err
		}
		all = append(all, got.Items...)
		if next = got.Next; next == "" {
			return all, nil
		}
	}
}

type gcType struct {
	Name string `json:"name"`
	CPUs int    `json:"guestCpus"`
	MiB  int64  `json:"memoryMb"`
	Arch string `json:"architecture"`
	GPUs []struct {
		Type string `json:"guestAcceleratorType"`
	} `json:"accelerators"`
	Shared bool `json:"isSharedCpu"`
}

type gcAttached struct {
	Device   string   `json:"deviceName"`
	Source   string   `json:"source"`
	Boot     bool     `json:"boot"`
	GiB      string   `json:"diskSizeGb"`
	Licenses []string `json:"licenses"`
}

type gcNIC struct {
	Name       string `json:"name"`
	Network    string `json:"network"`
	Subnetwork string `json:"subnetwork"`
	IP         string `json:"networkIP"`
	Outside    []struct {
		Name string `json:"name"`
		IP   string `json:"natIP"`
	} `json:"accessConfigs"`
}

type gcInstance struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Created string `json:"creationTimestamp"`
	Type    string `json:"machineType"`
	Zone    string `json:"zone"`
	Tags    struct {
		Items []string `json:"items"`
		Print string   `json:"fingerprint"`
	} `json:"tags"`
	Disks      []gcAttached `json:"disks"`
	NICs       []gcNIC      `json:"networkInterfaces"`
	Scheduling struct {
		Model string `json:"provisioningModel"`
	} `json:"scheduling"`
}

func (i gcInstance) at() string {
	return "/zones/" + esc(path.Base(i.Zone)) + "/instances/" + esc(i.Name)
}

func (i gcInstance) windows() bool {
	return len(i.Disks) > 0 && slices.ContainsFunc(i.Disks[0].Licenses, func(l string) bool { return strings.Contains(l, "windows") })
}

func (g *google) typesOf(ctx context.Context, zone string) (map[string]gcType, error) {
	return g.types.get(ctx, zone, func(ctx context.Context) (map[string]gcType, error) {
		ts, err := gcAll[gcType](ctx, g, "/zones/"+esc(zone)+"/machineTypes")
		out := map[string]gcType{}
		for _, t := range ts {
			out[t.Name] = t
		}
		return out, err
	})
}

// gcPrice is one line of the price list that machines are made of.
type gcPrice struct {
	family  string // "n2", "e2", "n2d" …
	what    string // core, ram
	regions []string
	usd     float64 // an hour, of a vCPU or a GiB
}

var (
	gcLine   = regexp.MustCompile(`^(\w+)( AMD| Arm| Predefined)* Instance (Core|Ram) running in`)
	gcLetter = regexp.MustCompile(`^[a-z]+\d+[a-z]*`)
)

// priceList needs the Cloud Billing API switched on in the project; without it there are no
// prices.
func (g *google) priceList(ctx context.Context) []gcPrice {
	return g.prices.maybe(ctx, "", func(ctx context.Context) ([]gcPrice, error) {
		var out []gcPrice
		for next := ""; ; {
			var got struct {
				SKUs []struct {
					Description string `json:"description"`
					Category    struct {
						Usage string `json:"usageType"`
					} `json:"category"`
					Regions []string `json:"serviceRegions"`
					Pricing []struct {
						Expression struct {
							Rates []struct {
								Price struct {
									Units string  `json:"units"`
									Nanos float64 `json:"nanos"`
								} `json:"unitPrice"`
							} `json:"tieredRates"`
						} `json:"pricingExpression"`
					} `json:"pricingInfo"`
				} `json:"skus"`
				Next string `json:"nextPageToken"`
			}
			if err := g.call(ctx, http.MethodGet, "https://cloudbilling.googleapis.com/v1/services/6F81-5844-456A/skus?pageSize=5000&pageToken="+url.QueryEscape(next), nil, &got); err != nil {
				return nil, err
			}
			for _, s := range got.SKUs {
				m := gcLine.FindStringSubmatch(s.Description)
				if m == nil || s.Category.Usage != "OnDemand" || len(s.Pricing) == 0 || len(s.Pricing[0].Expression.Rates) == 0 {
					continue
				}
				r := s.Pricing[0].Expression.Rates
				p := r[len(r)-1].Price
				out = append(out, gcPrice{strings.ToLower(m[1]), strings.ToLower(m[3]), s.Regions, number(p.Units) + p.Nanos/1e9})
			}
			if next = got.Next; next == "" {
				return out, nil
			}
		}
	})
}

// gcMonthly is what a size costs without its disk.
func gcMonthly(t gcType, region string, prices []gcPrice) float64 {
	family := gcLetter.FindString(t.Name)
	cpus := float64(t.CPUs)
	switch t.Name { // these have a part of their CPUs only
	case "e2-micro":
		cpus = 0.25
	case "e2-small":
		cpus = 0.5
	case "e2-medium":
		cpus = 1
	case "f1-micro", "g1-small":
		return 0
	}
	core, ram := 0.0, 0.0
	for _, p := range prices {
		if p.family == family && slices.Contains(p.regions, region) {
			if p.what == "core" {
				core = p.usd
			} else {
				ram = p.usd
			}
		}
	}
	if core == 0 || ram == 0 {
		return 0
	}
	return month(core*cpus + ram*float64(t.MiB)/1024)
}

func regionOf(zone string) string {
	if i := strings.LastIndex(zone, "-"); i > 0 {
		return zone[:i]
	}
	return zone
}

func (i gcInstance) machine(t gcType, prices []gcPrice) Machine {
	zone, size := path.Base(i.Zone), path.Base(i.Type)
	m := Machine{ID: zone + "~" + i.Name, Name: i.Name, Size: size, VCPUs: t.CPUs, MemoryMiB: t.MiB, Region: zone, Created: rfc(i.Created), Currency: "USD", Addresses: []string{},
		State: map[string]string{"PROVISIONING": "starting", "STAGING": "starting", "RUNNING": "running", "STOPPING": "running", "TERMINATED": "stopped", "SUSPENDED": "stopped", "REPAIRING": "failed"}[i.Status]}
	if m.State == "" {
		m.State = "unknown"
	}
	if len(i.Disks) > 0 && len(i.Disks[0].Licenses) > 0 {
		m.Image = path.Base(i.Disks[0].Licenses[0])
	}
	if i.Scheduling.Model != "SPOT" && !i.windows() {
		m.Monthly = gcMonthly(t, regionOf(zone), prices)
	}
	for _, n := range i.NICs {
		for _, o := range n.Outside {
			if o.IP != "" {
				m.Addresses = append(m.Addresses, o.IP)
			}
		}
	}
	for _, n := range i.NICs {
		m.Addresses = append(m.Addresses, n.IP)
	}
	return m
}

func (g *google) Check(ctx context.Context) error {
	return g.call(ctx, http.MethodGet, "/aggregated/instances?maxResults=1&returnPartialSuccess=true", nil, nil)
}

func (g *google) Machines(ctx context.Context) ([]Machine, error) {
	var all []gcInstance
	for next := ""; ; {
		var got struct {
			Items map[string]struct {
				Instances []gcInstance `json:"instances"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		if err := g.call(ctx, http.MethodGet, "/aggregated/instances?returnPartialSuccess=true&maxResults=500&pageToken="+url.QueryEscape(next), nil, &got); err != nil {
			return nil, err
		}
		for _, k := range sortedKeys(got.Items) {
			all = append(all, got.Items[k].Instances...)
		}
		if next = got.Next; next == "" {
			break
		}
	}
	out := []Machine{}
	if len(all) == 0 {
		return out, nil
	}
	prices := g.priceList(ctx)
	for _, i := range all {
		out = append(out, i.machine(g.typeOf(ctx, i), prices))
	}
	return out, nil
}

// typeOf the machine; sizes made to measure are not in the zone's list.
func (g *google) typeOf(ctx context.Context, i gcInstance) gcType {
	zone, size := path.Base(i.Zone), path.Base(i.Type)
	types, _ := g.typesOf(ctx, zone)
	if t, ok := types[size]; ok {
		return t
	}
	return g.custom.maybe(ctx, zone+"/"+size, func(ctx context.Context) (gcType, error) {
		var t gcType
		return t, g.call(ctx, http.MethodGet, "/zones/"+esc(zone)+"/machineTypes/"+esc(size), nil, &t)
	})
}

func (g *google) instance(ctx context.Context, id string) (both[gcInstance], error) {
	var got both[gcInstance]
	zone, name, err := split(id)
	if err != nil {
		return got, err
	}
	err = g.call(ctx, http.MethodGet, "/zones/"+esc(zone)+"/instances/"+esc(name), nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return got, err
}

type gcFirewall struct {
	Name     string `json:"name"`
	Network  string `json:"network"`
	Way      string `json:"direction"`
	Disabled bool   `json:"disabled"`
	Allowed  []struct {
		Protocol string   `json:"IPProtocol"`
		Ports    []string `json:"ports"`
	} `json:"allowed"`
	Sources     []string `json:"sourceRanges"`
	SourceTags  []string `json:"sourceTags"`
	Targets     []string `json:"targetTags"`
	Accounts    []string `json:"targetServiceAccounts"`
	Description string   `json:"description"`
}

func (i gcInstance) tag() string { return clip(mark+"-"+i.Name, 63) }

// rules that reach the machine. The ones VirtoMir made are for its tag alone.
func (i gcInstance) rules(all []gcFirewall) []Rule {
	out := []Rule{}
	for _, f := range all {
		if f.Way == "EGRESS" || f.Disabled || len(f.Allowed) == 0 || len(f.Accounts) > 0 ||
			!slices.ContainsFunc(i.NICs, func(n gcNIC) bool { return path.Base(n.Network) == path.Base(f.Network) }) ||
			len(f.Targets) > 0 && !slices.ContainsFunc(f.Targets, func(t string) bool { return slices.Contains(i.Tags.Items, t) }) {
			continue
		}
		own := len(f.Targets) == 1 && f.Targets[0] == i.tag() && len(f.Allowed) == 1
		for n, a := range f.Allowed {
			proto := strings.ToLower(a.Protocol)
			if proto == "all" {
				proto = "any"
			}
			src := f.Sources
			for _, t := range f.SourceTags {
				src = append(src, "tag "+t)
			}
			id := f.Name
			if n > 0 {
				id += fmt.Sprintf(".%d", n)
			}
			out = append(out, Rule{ID: id, Protocol: proto, Ports: strings.Join(a.Ports, ","), Source: strings.Join(src, ", "), Note: f.Description, Shared: !own})
		}
	}
	return out
}

func (g *google) snapshots(ctx context.Context, i gcInstance) ([]Snapshot, error) {
	ss, err := gcAll[struct {
		Name    string `json:"name"`
		Created string `json:"creationTimestamp"`
		Status  string `json:"status"`
		Note    string `json:"description"`
	}](ctx, g, "/global/snapshots?filter="+url.QueryEscape("labels."+mark+"="+i.ID))
	out := []Snapshot{}
	for _, s := range ss {
		if s.Status == "READY" {
			out = append(out, Snapshot{s.Name, s.Note, rfc(s.Created)})
		}
	}
	return out, err
}

func (g *google) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := g.instance(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	i := got.v
	d := Detail{Machine: i.machine(g.typeOf(ctx, i), g.priceList(ctx)), Raw: raw(got.raw), Disks: []Disk{}, NICs: []NIC{}}
	for _, k := range i.Disks {
		d.Disks = append(d.Disks, Disk{ID: path.Base(k.Source), Name: k.Device, GiB: int64(number(k.GiB)), Boot: k.Boot})
	}
	for _, n := range i.NICs {
		net := path.Base(n.Subnetwork)
		if n.Subnetwork == "" {
			net = path.Base(n.Network)
		}
		d.NICs = append(d.NICs, NIC{Name: n.Name, Network: net})
	}
	if a, err := g.address(ctx, i); err == nil {
		d.Fixed = a != ""
	}
	if d.Snapshots, err = g.snapshots(ctx, i); err != nil {
		return d, err
	}
	if fs, err := gcAll[gcFirewall](ctx, g, "/global/firewalls"); err == nil {
		d.Firewall = &Firewall{On: true, Rules: i.rules(fs)}
	}
	return d, nil
}

func (g *google) Power(ctx context.Context, id, action string) error {
	i, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	do := map[string]string{"start": "start", "shutdown": "stop", "poweroff": "stop", "reboot": "reset"}[action]
	if i.v.Status == "SUSPENDED" && do == "start" {
		do = "resume"
	}
	return g.do(ctx, "Google's "+do, http.MethodPost, i.v.at()+"/"+do, nil)
}

func (g *google) Delete(ctx context.Context, id string) error {
	i, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := g.do(ctx, "Deleting the machine", http.MethodDelete, i.v.at(), nil); err != nil {
		return err
	}
	fs, err := gcAll[gcFirewall](ctx, g, "/global/firewalls")
	if err != nil {
		return nil //nolint:nilerr // the machine is gone; a rule for nobody does no harm
	}
	for _, r := range i.v.rules(fs) {
		if !r.Shared {
			_ = g.do(ctx, "Deleting its firewall", http.MethodDelete, "/global/firewalls/"+esc(r.ID), nil)
		}
	}
	return nil
}

func (g *google) Regions(ctx context.Context) ([]Choice, error) {
	zs, err := gcAll[struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}](ctx, g, "/zones")
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, z := range zs {
		if z.Status == "UP" {
			out = append(out, Choice{ID: z.Name, Name: z.Name})
		}
	}
	first := g.c.Region
	if i := slices.IndexFunc(out, func(c Choice) bool { return first != "" && strings.HasPrefix(c.ID, first) }); i >= 0 { // a region, not a zone
		first = out[i].ID
	}
	return regionFirst(out, first), nil
}

var gcImages = []Choice{
	{"debian-cloud/debian-13", "Debian 13", "x86_64"}, {"debian-cloud/debian-12", "Debian 12", "x86_64"},
	{"ubuntu-os-cloud/ubuntu-2404-lts-amd64", "Ubuntu 24.04 LTS", "x86_64"}, {"ubuntu-os-cloud/ubuntu-2204-lts", "Ubuntu 22.04 LTS", "x86_64"},
	{"rocky-linux-cloud/rocky-linux-10", "Rocky Linux 10", "x86_64"}, {"rocky-linux-cloud/rocky-linux-9", "Rocky Linux 9", "x86_64"}, {"centos-cloud/centos-stream-10", "CentOS Stream 10", "x86_64"},
	{"debian-cloud/debian-13-arm64", "Debian 13 · ARM", "arm64"}, {"ubuntu-os-cloud/ubuntu-2404-lts-arm64", "Ubuntu 24.04 LTS · ARM", "arm64"},
}

func (g *google) Offer(ctx context.Context, zone string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "USD", Disk: true, MinDisk: 10, Images: slices.Clone(gcImages)}
	types, err := g.typesOf(ctx, zone)
	if err != nil {
		return o, err
	}
	prices := g.priceList(ctx)
	for _, t := range types {
		if len(t.GPUs) > 0 || strings.Contains(t.Name, "custom") || strings.Contains(t.Name, "metal") || strings.HasSuffix(t.Name, "lssd") {
			continue
		}
		o.Sizes = append(o.Sizes, Size{Name: t.Name, VCPUs: t.CPUs, MemoryMiB: t.MiB, Arch: arch(t.Arch), Monthly: gcMonthly(t, regionOf(zone), prices)})
	}
	own, err := gcAll[struct {
		Name string `json:"name"`
		Arch string `json:"architecture"`
	}](ctx, g, "/global/images")
	if err != nil {
		return o, err
	}
	for _, i := range own {
		o.Images = append(o.Images, Choice{ID: g.Project() + "/" + i.Name, Name: i.Name + " (own image)", Arch: arch(i.Arch)})
	}
	subs, err := gcAll[struct {
		Name    string `json:"name"`
		Network string `json:"network"`
		CIDR    string `json:"ipCidrRange"`
	}](ctx, g, "/regions/"+esc(regionOf(zone))+"/subnetworks")
	if err != nil {
		return o, err
	}
	for _, s := range subs {
		c := Choice{ID: s.Name, Name: path.Base(s.Network) + " / " + s.Name + " · " + s.CIDR}
		if s.Name == "default" {
			o.Networks = slices.Insert(o.Networks, 0, c)
		} else {
			o.Networks = append(o.Networks, c)
		}
	}
	if len(o.Networks) == 0 {
		o.Missing = "The project has no network in this region: make one in Google's console first."
	}
	return o, nil
}

// gcDisk is the disk type a family boots from; the newest take only Hyperdisk.
func gcDisk(size string) string {
	switch f := gcLetter.FindString(size); f {
	case "c4", "c4a", "c4d", "n4", "n4a", "n4d", "x4", "m4":
		return "hyperdisk-balanced"
	}
	return "pd-balanced"
}

func (g *google) Create(ctx context.Context, n New, report func(string)) (string, error) {
	proj, img, ok := strings.Cut(n.Image, "/")
	if !ok {
		return "", imports.Invalidf("Choose the image from the list.")
	}
	source := "projects/" + proj + "/global/images/family/" + img
	if proj == g.Project() {
		source = "projects/" + proj + "/global/images/" + img
	}
	zone := "zones/" + esc(n.Region)
	init := map[string]string{"sourceImage": source, "diskType": zone + "/diskTypes/" + gcDisk(n.Size)}
	if n.DiskGiB > 0 {
		init["diskSizeGb"] = fmt.Sprint(n.DiskGiB)
	}
	disks := []map[string]any{{"boot": true, "autoDelete": true, "initializeParams": init}}
	if proj == g.Project() {
		more, err := g.moreDisks(ctx, img)
		if err != nil {
			return "", err
		}
		for _, name := range more {
			disks = append(disks, map[string]any{"autoDelete": true, "initializeParams": map[string]string{"sourceImage": "projects/" + proj + "/global/images/" + name, "diskType": init["diskType"]}})
		}
	}
	x := gcInstance{Name: n.Name}
	body := map[string]any{"name": n.Name, "machineType": zone + "/machineTypes/" + n.Size, "labels": map[string]string{mark: "yes"}, "tags": map[string]any{"items": []string{x.tag()}},
		"disks": disks,
		"networkInterfaces": []map[string]any{{"subnetwork": "projects/" + g.Project() + "/regions/" + regionOf(n.Region) + "/subnetworks/" + n.Network,
			"accessConfigs": []map[string]string{{"type": "ONE_TO_ONE_NAT", "name": "External NAT"}}}}}
	if n.SSHKey != "" {
		body["metadata"] = map[string]any{"items": []map[string]string{{"key": "ssh-keys", "value": mark + ":" + n.SSHKey}}}
	}
	report("Google makes the machine…")
	if err := g.do(ctx, "Making the machine", http.MethodPost, "/"+zone+"/instances", body); err != nil {
		return "", err
	}
	id := n.Region + "~" + n.Name
	report("Opening SSH…")
	if err := g.openSSH(ctx, id); err != nil {
		return id, err
	}
	if !n.Start {
		return id, g.Power(ctx, id, "shutdown")
	}
	return id, nil
}

// moreDisks are the images of the other disks of a machine that was copied from here.
func (g *google) moreDisks(ctx context.Context, img string) (out []string, err error) {
	for name := img; ; name = fmt.Sprintf("%s-%d", img, len(out)+1) {
		var i struct {
			Description string `json:"description"`
		}
		err := g.call(ctx, http.MethodGet, "/global/images/"+esc(name), nil, &i)
		if notFound(err) || err == nil && i.Description != "From VirtoMir" {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if name != img {
			out = append(out, name)
		}
	}
}

// openSSH adds a rule when no rule of the network lets SSH in yet.
func (g *google) openSSH(ctx context.Context, id string) error {
	i, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	fs, err := gcAll[gcFirewall](ctx, g, "/global/firewalls")
	if err != nil {
		return err
	}
	for _, r := range i.v.rules(fs) {
		if (r.Protocol == "tcp" && (r.Ports == "" || slices.Contains(strings.Split(r.Ports, ","), "22")) || r.Protocol == "any") && strings.Contains(r.Source, "0.0.0.0/0") {
			return nil
		}
	}
	return g.Allow(ctx, id, Rule{Protocol: "tcp", Ports: "22", Source: "0.0.0.0/0"})
}

func (g *google) Resize(ctx context.Context, id, size string, report func(string)) error {
	i, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := i.v.machine(gcType{}, nil).off(); err != nil {
		return err
	}
	report("Google changes the size…")
	return g.do(ctx, "Changing the size", http.MethodPost, i.v.at()+"/setMachineType", map[string]string{"machineType": "zones/" + path.Base(i.v.Zone) + "/machineTypes/" + size})
}

func (g *google) Snapshot(ctx context.Context, id, do, name string) error {
	got, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	i := got.v
	b := slices.IndexFunc(i.Disks, func(d gcAttached) bool { return d.Boot })
	if b < 0 {
		return imports.Invalidf("The machine has no disk to boot from.")
	}
	boot, zone := i.Disks[b], "/zones/"+esc(path.Base(i.Zone))
	stamp := time.Now().UTC().Format("20060102150405")
	if do == "take" {
		return g.do(ctx, "The snapshot", http.MethodPost, zone+"/disks/"+esc(path.Base(boot.Source))+"/createSnapshot",
			map[string]any{"name": clip(i.Name, 45) + "-" + stamp, "description": name, "labels": map[string]string{mark: i.ID}})
	}
	have, err := g.snapshots(ctx, i)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "delete" {
		return g.do(ctx, "Deleting the snapshot", http.MethodDelete, "/global/snapshots/"+esc(s.ID), nil)
	}
	if err := i.machine(gcType{}, nil).off(); err != nil {
		return err
	}
	var old struct {
		Type string `json:"type"`
	}
	if err := g.call(ctx, http.MethodGet, zone+"/disks/"+esc(path.Base(boot.Source)), nil, &old); err != nil {
		return err
	}
	disk := clip(i.Name, 45) + "-" + stamp
	if err := g.do(ctx, "Making a disk of the snapshot", http.MethodPost, zone+"/disks", map[string]any{"name": disk, "type": old.Type, "sourceSnapshot": "global/snapshots/" + s.ID}); err != nil {
		return err
	}
	attach := func(name string) error {
		return g.do(ctx, "Attaching the disk", http.MethodPost, i.at()+"/attachDisk", map[string]any{"boot": true, "autoDelete": true, "deviceName": boot.Device, "source": strings.TrimPrefix(zone, "/") + "/disks/" + name})
	}
	if err := g.do(ctx, "Detaching the disk", http.MethodPost, i.at()+"/detachDisk?deviceName="+url.QueryEscape(boot.Device), nil); err != nil {
		_ = g.do(ctx, "Tidying up", http.MethodDelete, zone+"/disks/"+disk, nil)
		return err
	}
	if err := attach(disk); err != nil {
		return errors.Join(err, attach(path.Base(boot.Source))) // as it was
	}
	return g.do(ctx, "Deleting the old disk", http.MethodDelete, zone+"/disks/"+esc(path.Base(boot.Source)), nil)
}

func (g *google) Allow(ctx context.Context, id string, r Rule) error {
	got, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	i := got.v
	if len(i.NICs) == 0 {
		return imports.Invalidf("The machine has no network adapter.")
	}
	allowed := map[string]any{"IPProtocol": r.Protocol}
	if r.Protocol == "icmp" && v6(r.Source) {
		allowed["IPProtocol"] = "58"
	}
	if r.Ports != "" {
		allowed["ports"] = []string{r.Ports}
	}
	if err := g.do(ctx, "Changing the firewall", http.MethodPost, "/global/firewalls", map[string]any{"name": clip(mark+"-"+i.Name, 40) + "-" + strings.ToLower(time.Now().UTC().Format("20060102150405")),
		"description": r.Note, "network": i.NICs[0].Network, "direction": "INGRESS", "allowed": []any{allowed}, "sourceRanges": []string{r.Source}, "targetTags": []string{i.tag()}}); err != nil {
		return err
	}
	if slices.Contains(i.Tags.Items, i.tag()) {
		return nil
	}
	return g.do(ctx, "Changing the firewall", http.MethodPost, i.at()+"/setTags", map[string]any{"items": append(slices.Clone(i.Tags.Items), i.tag()), "fingerprint": i.Tags.Print})
}

func (g *google) Revoke(ctx context.Context, id, rule string) error {
	i, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	fs, err := gcAll[gcFirewall](ctx, g, "/global/firewalls")
	if err != nil {
		return err
	}
	r, err := find(i.v.rules(fs), rule)
	if err != nil {
		return err
	}
	return g.do(ctx, "Changing the firewall", http.MethodDelete, "/global/firewalls/"+esc(r.ID), nil)
}

// address is the name of the reserved address the machine uses, or "".
func (g *google) address(ctx context.Context, i gcInstance) (string, error) {
	if len(i.NICs) == 0 || len(i.NICs[0].Outside) == 0 || i.NICs[0].Outside[0].IP == "" {
		return "", nil
	}
	as, err := gcAll[struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	}](ctx, g, "/regions/"+esc(regionOf(path.Base(i.Zone)))+"/addresses")
	for _, a := range as {
		if a.Address == i.NICs[0].Outside[0].IP {
			return a.Name, nil
		}
	}
	return "", err
}

func (g *google) Fix(ctx context.Context, id string, on bool) error {
	got, err := g.instance(ctx, id)
	if err != nil {
		return err
	}
	i := got.v
	have, err := g.address(ctx, i)
	if err != nil || (have != "") == on {
		return err
	}
	if len(i.NICs) == 0 {
		return imports.Invalidf("The machine has no network adapter.")
	}
	n, region := i.NICs[0], "/regions/"+esc(regionOf(path.Base(i.Zone)))
	addAccess := func(ip string) error {
		c := map[string]string{"type": "ONE_TO_ONE_NAT", "name": "External NAT"}
		if ip != "" {
			c["natIP"] = ip
		}
		return g.do(ctx, "Giving it the address", http.MethodPost, i.at()+"/addAccessConfig?networkInterface="+url.QueryEscape(n.Name), c)
	}
	if on {
		body := map[string]any{"name": clip(i.Name, 40) + "-" + time.Now().UTC().Format("20060102150405"), "description": "Made by VirtoMir for " + i.Name}
		using := len(n.Outside) > 0 && n.Outside[0].IP != ""
		if using { // it keeps the one it has
			body["address"] = n.Outside[0].IP
		}
		if err := g.do(ctx, "Reserving the address", http.MethodPost, region+"/addresses", body); err != nil || using {
			return err
		}
		var a struct {
			Address string `json:"address"`
		}
		if err := g.call(ctx, http.MethodGet, region+"/addresses/"+fmt.Sprint(body["name"]), nil, &a); err != nil {
			return err
		}
		if len(n.Outside) > 0 {
			if err := g.do(ctx, "Changing the address", http.MethodPost, i.at()+"/deleteAccessConfig?networkInterface="+url.QueryEscape(n.Name)+"&accessConfig="+url.QueryEscape(n.Outside[0].Name), nil); err != nil {
				return err
			}
		}
		return addAccess(a.Address)
	}
	if err := g.do(ctx, "Changing the address", http.MethodPost, i.at()+"/deleteAccessConfig?networkInterface="+url.QueryEscape(n.Name)+"&accessConfig="+url.QueryEscape(n.Outside[0].Name), nil); err != nil {
		return err
	}
	if err := g.do(ctx, "Giving the address back", http.MethodDelete, region+"/addresses/"+esc(have), nil); err != nil {
		return err
	}
	return addAccess("")
}

func (g *google) Grow(ctx context.Context, id, disk string, gib int64) error {
	zone, _, err := split(id)
	if err != nil {
		return err
	}
	return g.do(ctx, "Growing the disk", http.MethodPost, "/zones/"+esc(zone)+"/disks/"+esc(disk)+"/resize", map[string]string{"sizeGb": fmt.Sprint(gib)})
}

func (g *google) CopyFrom(ctx context.Context, id string) (imports.Cloud, string, error) {
	i, err := g.instance(ctx, id)
	return g.c, i.v.ID, err
}

func (g *google) Link(id string) string {
	zone, name, err := split(id)
	if err != nil {
		return "https://console.cloud.google.com/compute/instances?project=" + url.QueryEscape(g.Project())
	}
	return "https://console.cloud.google.com/compute/instancesDetail/zones/" + zone + "/instances/" + name + "?project=" + url.QueryEscape(g.Project())
}
