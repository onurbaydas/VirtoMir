package clouds

// Microsoft Azure: the machines of one subscription. New ones go to the account's resource group.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type azure struct {
	base
	sizes  kept[[]azSize]
	prices kept[map[string]float64]
}

const (
	azureAPI   = "https://management.azure.com"
	azCompute  = "api-version=2024-07-01"
	azDisks    = "api-version=2024-03-02"
	azNetworks = "api-version=2024-05-01"
	azureUser  = "azureuser"
)

func (a *azure) call(ctx context.Context, method, path string, body, into any) (http.Header, error) {
	if !strings.HasPrefix(path, "https://") {
		path = azureAPI + path
	}
	return a.JSON(ctx, method, path, body, into)
}

// do sends a change and waits until Azure is through with it.
func (a *azure) do(ctx context.Context, what, method, path string, body, into any) error {
	h, err := a.call(ctx, method, path, body, into)
	if err != nil {
		return err
	}
	at := h.Get("Azure-Asyncoperation")
	if at == "" {
		at = h.Get("Location")
	}
	if at == "" {
		return nil
	}
	if !strings.HasPrefix(at, azureAPI+"/") {
		return imports.Sourcef("Azure continues at another address.")
	}
	return wait(ctx, what, time.Hour, func() (bool, error) {
		var now struct {
			Status string `json:"status"`
			Error  struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if _, err := a.call(ctx, http.MethodGet, at, nil, &now); err != nil {
			return false, err
		}
		switch now.Status {
		case "Failed", "Canceled":
			return false, imports.Sourcef("%s failed: %s", what, now.Error.Message)
		case "InProgress", "Running", "Accepted", "Updating", "Creating":
			return false, nil
		}
		return true, nil
	})
}

func azAll[T any](ctx context.Context, a *azure, path string) ([]T, error) {
	var all []T
	for path != "" {
		var got struct {
			Value []T    `json:"value"`
			Next  string `json:"nextLink"`
		}
		if _, err := a.call(ctx, http.MethodGet, path, nil, &got); err != nil {
			return nil, err
		}
		all = append(all, got.Value...)
		if path = got.Next; path != "" && !strings.HasPrefix(path, azureAPI+"/") {
			return nil, imports.Sourcef("Azure continues a list at another address.")
		}
	}
	return all, nil
}

func (a *azure) sub() string { return "/subscriptions/" + esc(a.c.Project) }
func (a *azure) in(group, kind, name string) string {
	return a.sub() + "/resourceGroups/" + esc(group) + "/providers/" + kind + "/" + esc(name)
}

type azRef struct {
	ID string `json:"id"`
}

type azVMDisk struct {
	Name    string `json:"name"`
	OS      string `json:"osType"`
	GiB     int64  `json:"diskSizeGB"`
	Managed struct {
		ID   string `json:"id"`
		Type string `json:"storageAccountType"`
	} `json:"managedDisk"`
}

type azVM struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Location   string   `json:"location"`
	Zones      []string `json:"zones"`
	Properties struct {
		Created  string `json:"timeCreated"`
		Hardware struct {
			Size string `json:"vmSize"`
		} `json:"hardwareProfile"`
		Storage struct {
			Image struct {
				Offer string `json:"offer"`
				SKU   string `json:"sku"`
			} `json:"imageReference"`
			OS   azVMDisk   `json:"osDisk"`
			Data []azVMDisk `json:"dataDisks"`
		} `json:"storageProfile"`
		Network struct {
			NICs []azRef `json:"networkInterfaces"`
		} `json:"networkProfile"`
		View     azView `json:"instanceView"`
		Priority string `json:"priority"`
	} `json:"properties"`
}

type azView struct {
	Statuses []struct {
		Code string `json:"code"`
	} `json:"statuses"`
}

// group of a resource, from its ID.
func group(id string) string {
	p := strings.Split(id, "/")
	for i := range p {
		if strings.EqualFold(p[i], "resourceGroups") && i+1 < len(p) {
			return p[i+1]
		}
	}
	return ""
}

type azNIC struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		MAC string `json:"macAddress"`
		NSG *azRef `json:"networkSecurityGroup"`
		IPs []struct {
			Properties struct {
				Private string `json:"privateIPAddress"`
				Public  *azRef `json:"publicIPAddress"`
				Subnet  *azRef `json:"subnet"`
			} `json:"properties"`
		} `json:"ipConfigurations"`
	} `json:"properties"`
}

type azIP struct {
	ID         string `json:"id"`
	Properties struct {
		Address string `json:"ipAddress"`
		How     string `json:"publicIPAllocationMethod"`
	} `json:"properties"`
}

type azSize struct {
	Name  string `json:"name"`
	Cores int    `json:"numberOfCores"`
	MiB   int64  `json:"memoryInMB"`
}

var azureARM = regexp.MustCompile(`^Standard_[A-Z]+\d+(-\d+)?[a-z]*p[a-z]*_v\d`)

func (a *azure) sizeList(ctx context.Context, location string) ([]azSize, error) {
	return a.sizes.get(ctx, location, func(ctx context.Context) ([]azSize, error) {
		return azAll[azSize](ctx, a, a.sub()+"/providers/Microsoft.Compute/locations/"+esc(location)+"/vmSizes?"+azCompute)
	})
}

// priceList is public: sizes ("standard_b2s", USD an hour) and disks ("P10", USD a month).
func (a *azure) priceList(ctx context.Context, location string) map[string]float64 {
	return a.prices.maybe(ctx, location, func(ctx context.Context) (map[string]float64, error) {
		out := map[string]float64{}
		for _, q := range []string{"serviceName eq 'Virtual Machines'", "serviceName eq 'Storage' and (productName eq 'Premium SSD Managed Disks' or productName eq 'Standard SSD Managed Disks' or productName eq 'Standard HDD Managed Disks')"} {
			at := "https://prices.azure.com/api/retail/prices?$filter=" + url.PathEscape(q+" and armRegionName eq '"+strings.ReplaceAll(location, "'", "")+"' and priceType eq 'Consumption'")
			for at != "" {
				var got struct {
					Items []azPrice `json:"Items"`
					Next  string    `json:"NextPageLink"`
				}
				if err := a.Public(ctx, at, &got); err != nil {
					return nil, err
				}
				for _, p := range got.Items {
					if k := p.key(); k != "" {
						out[k] = p.Price
					}
				}
				if at = got.Next; at != "" && !strings.HasPrefix(at, "https://prices.azure.com") {
					return nil, imports.Sourcef("Azure continues its prices at another address.")
				}
			}
		}
		return out, nil
	})
}

type azPrice struct {
	Price   float64 `json:"retailPrice"`
	Meter   string  `json:"meterName"`
	Product string  `json:"productName"`
	SKU     string  `json:"skuName"`
	Size    string  `json:"armSkuName"`
	Unit    string  `json:"unitOfMeasure"`
}

func (p azPrice) key() string {
	if tier, ok := strings.CutSuffix(p.Meter, " LRS Disk"); ok && strings.HasSuffix(p.Product, "Managed Disks") && p.Unit == "1/Month" {
		return tier
	}
	if p.Unit != "1 Hour" || p.Size == "" || strings.Contains(p.Product, "Windows") || strings.Contains(p.SKU, "Spot") || strings.Contains(p.SKU, "Low Priority") || strings.Contains(p.Product, "CloudServices") || strings.Contains(p.Product, "Cloud Services") {
		return ""
	}
	return strings.ToLower(p.Size)
}

// azTier is the price step of a disk: P10 is a Premium SSD of up to 128 GiB.
func azTier(kind string, gib int64) string {
	letter := map[string]string{"Premium_LRS": "P", "StandardSSD_LRS": "E", "Standard_LRS": "S"}[kind]
	if letter == "" || gib == 0 {
		return ""
	}
	for _, t := range []struct{ gib, n int64 }{{4, 1}, {8, 2}, {16, 3}, {32, 4}, {64, 6}, {128, 10}, {256, 15}, {512, 20}, {1024, 30}, {2048, 40}, {4096, 50}, {8192, 60}, {16384, 70}} {
		if gib <= t.gib {
			if letter == "S" && t.n < 4 {
				t.n = 4
			}
			return fmt.Sprintf("%s%d", letter, t.n)
		}
	}
	return letter + "80"
}

func (v azVM) machine(sizes []azSize, prices map[string]float64) Machine {
	p := v.Properties
	m := Machine{ID: group(v.ID) + "~" + v.Name, Name: v.Name, Size: p.Hardware.Size, Region: v.Location, Image: strings.TrimSpace(p.Storage.Image.Offer + " " + p.Storage.Image.SKU), Created: rfc(p.Created), Currency: "USD", Addresses: []string{}, State: "unknown"}
	for _, s := range p.View.Statuses {
		if x, ok := strings.CutPrefix(s.Code, "PowerState/"); ok {
			m.State = map[string]string{"running": "running", "starting": "starting", "stopping": "running", "deallocating": "running", "stopped": "stopped", "deallocated": "stopped"}[x]
		}
	}
	if m.State == "" {
		m.State = "unknown"
	}
	for _, s := range sizes {
		if strings.EqualFold(s.Name, m.Size) {
			m.VCPUs, m.MemoryMiB = s.Cores, s.MiB
		}
	}
	if h := prices[strings.ToLower(m.Size)]; h > 0 && p.Storage.OS.OS != "Windows" && p.Priority != "Spot" {
		m.Monthly = h * 730
		for _, d := range append([]azVMDisk{p.Storage.OS}, p.Storage.Data...) {
			m.Monthly += prices[azTier(d.Managed.Type, d.GiB)]
		}
		m.Monthly = round(m.Monthly)
	}
	return m
}

func (v azVM) addresses(nics []azNIC, ips []azIP) []string {
	pub, priv := []string{}, []string{}
	for _, r := range v.Properties.Network.NICs {
		for _, n := range nics {
			if !strings.EqualFold(n.ID, r.ID) {
				continue
			}
			for _, c := range n.Properties.IPs {
				if c.Properties.Private != "" {
					priv = append(priv, c.Properties.Private)
				}
				for _, i := range ips {
					if c.Properties.Public != nil && strings.EqualFold(i.ID, c.Properties.Public.ID) && i.Properties.Address != "" {
						pub = append(pub, i.Properties.Address)
					}
				}
			}
		}
	}
	return append(pub, priv...)
}

func (a *azure) Check(ctx context.Context) error {
	_, err := a.call(ctx, http.MethodGet, a.sub()+"/providers/Microsoft.Compute/virtualMachines?$top=1&"+azCompute, nil, nil)
	return err
}

func (a *azure) Machines(ctx context.Context) ([]Machine, error) {
	at := a.sub() + "/providers/Microsoft.Compute/virtualMachines?"
	vms, err := azAll[azVM](ctx, a, at+azCompute)
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	if len(vms) == 0 {
		return out, nil
	}
	states, err := azAll[azVM](ctx, a, at+"statusOnly=true&"+azCompute)
	if err != nil {
		return nil, err
	}
	nics, err := azAll[azNIC](ctx, a, a.sub()+"/providers/Microsoft.Network/networkInterfaces?"+azNetworks)
	if err != nil {
		return nil, err
	}
	ips, err := azAll[azIP](ctx, a, a.sub()+"/providers/Microsoft.Network/publicIPAddresses?"+azNetworks)
	if err != nil {
		return nil, err
	}
	for _, v := range vms {
		for _, s := range states {
			if strings.EqualFold(s.ID, v.ID) {
				v.Properties.View = s.Properties.View
			}
		}
		sizes, _ := a.sizeList(ctx, v.Location)
		m := v.machine(sizes, a.priceList(ctx, v.Location))
		m.Addresses = v.addresses(nics, ips)
		out = append(out, m)
	}
	return out, nil
}

func (a *azure) vm(ctx context.Context, id string) (both[azVM], error) {
	var got both[azVM]
	g, name, err := split(id)
	if err != nil {
		return got, err
	}
	_, err = a.call(ctx, http.MethodGet, a.in(g, "Microsoft.Compute/virtualMachines", name)+"?$expand=instanceView&"+azCompute, nil, &got)
	if notFound(err) {
		err = noMachine()
	}
	return got, err
}

func (a *azure) nics(ctx context.Context, v azVM) ([]azNIC, []azIP, error) {
	var ns []azNIC
	var ips []azIP
	for _, r := range v.Properties.Network.NICs {
		var n azNIC
		if _, err := a.call(ctx, http.MethodGet, r.ID+"?"+azNetworks, nil, &n); err != nil {
			return nil, nil, err
		}
		ns = append(ns, n)
		for _, c := range n.Properties.IPs {
			if p := c.Properties.Public; p != nil {
				var i azIP
				if _, err := a.call(ctx, http.MethodGet, p.ID+"?"+azNetworks, nil, &i); err != nil {
					return nil, nil, err
				}
				ips = append(ips, i)
			}
		}
	}
	return ns, ips, nil
}

type azRule struct {
	Name       string `json:"name,omitempty"`
	Properties struct {
		Protocol string   `json:"protocol"`
		Source   string   `json:"sourceAddressPrefix,omitempty"`
		Sources  []string `json:"sourceAddressPrefixes,omitempty"`
		Ports    string   `json:"destinationPortRange,omitempty"`
		Many     []string `json:"destinationPortRanges,omitempty"`
		Access   string   `json:"access"`
		Priority int      `json:"priority"`
		Way      string   `json:"direction"`
		Note     string   `json:"description,omitempty"`
		From     string   `json:"sourcePortRange"`
		To       string   `json:"destinationAddressPrefix"`
	} `json:"properties"`
}

type azNSG struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		Rules   []azRule `json:"securityRules"`
		NICs    []azRef  `json:"networkInterfaces"`
		Subnets []azRef  `json:"subnets"`
	} `json:"properties"`
}

func (g azNSG) shared() bool { return len(g.Properties.NICs) != 1 || len(g.Properties.Subnets) > 0 }

func (g azNSG) rules() []Rule {
	out := []Rule{}
	for _, r := range g.Properties.Rules {
		p := r.Properties
		if p.Way != "Inbound" || p.Access != "Allow" {
			continue
		}
		srcs, prts := p.Sources, p.Many
		if p.Source != "" {
			srcs = append([]string{p.Source}, srcs...)
		}
		if p.Ports != "" {
			prts = append([]string{p.Ports}, prts...)
		}
		proto := strings.ToLower(p.Protocol)
		if proto == "*" {
			proto = "any"
		}
		for i := range prts {
			if prts[i] == "*" || proto == "icmp" {
				prts[i] = ""
			}
		}
		for i := range srcs {
			if srcs[i] == "*" {
				srcs[i] = "0.0.0.0/0"
			}
		}
		out = append(out, Rule{ID: r.Name, Protocol: proto, Ports: strings.Join(prts, ","), Source: strings.Join(srcs, ", "), Note: p.Note, Shared: g.shared()})
	}
	return out
}

func (a *azure) nsg(ctx context.Context, id string) (azNSG, error) {
	var g azNSG
	_, err := a.call(ctx, http.MethodGet, id+"?"+azNetworks, nil, &g)
	return g, err
}

type azSnapshot struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Tags       map[string]string `json:"tags"`
	Properties struct {
		Created string `json:"timeCreated"`
	} `json:"properties"`
}

func (a *azure) snapshots(ctx context.Context, v azVM) ([]Snapshot, error) {
	ss, err := azAll[azSnapshot](ctx, a, a.sub()+"/resourceGroups/"+esc(group(v.ID))+"/providers/Microsoft.Compute/snapshots?"+azDisks)
	out := []Snapshot{}
	for _, s := range ss {
		if strings.EqualFold(s.Tags[mark], v.Name) {
			out = append(out, Snapshot{s.ID, s.Tags["name"], rfc(s.Properties.Created)})
		}
	}
	return out, err
}

func (a *azure) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := a.vm(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	v := got.v
	sizes, _ := a.sizeList(ctx, v.Location)
	d := Detail{Machine: v.machine(sizes, a.priceList(ctx, v.Location)), Raw: raw(got.raw), Disks: []Disk{}, NICs: []NIC{}}
	st := v.Properties.Storage
	for i, k := range append([]azVMDisk{st.OS}, st.Data...) {
		if k.GiB == 0 && k.Managed.ID != "" { // not told while it is switched off
			var disk struct {
				Properties struct {
					GiB int64 `json:"diskSizeGB"`
				} `json:"properties"`
			}
			if _, err := a.call(ctx, http.MethodGet, k.Managed.ID+"?"+azDisks, nil, &disk); err == nil {
				k.GiB = disk.Properties.GiB
			}
		}
		d.Disks = append(d.Disks, Disk{ID: k.Name, Name: k.Name, GiB: k.GiB, Boot: i == 0})
	}
	nics, ips, err := a.nics(ctx, v)
	if err != nil {
		return d, err
	}
	d.Addresses = v.addresses(nics, ips)
	d.Fixed = slices.ContainsFunc(ips, func(i azIP) bool { return i.Properties.How == "Static" })
	d.Firewall = &Firewall{On: true, Rules: []Rule{}}
	for _, n := range nics {
		net := ""
		if len(n.Properties.IPs) > 0 && n.Properties.IPs[0].Properties.Subnet != nil {
			net = n.Properties.IPs[0].Properties.Subnet.ID
			net = net[strings.LastIndex(net, "/virtualNetworks/")+1:]
		}
		d.NICs = append(d.NICs, NIC{Name: n.Name, Network: strings.TrimPrefix(net, "virtualNetworks/"), MAC: n.Properties.MAC})
		if n.Properties.NSG != nil {
			if g, err := a.nsg(ctx, n.Properties.NSG.ID); err == nil {
				d.Firewall.Rules = append(d.Firewall.Rules, g.rules()...)
			}
		}
	}
	d.Snapshots, err = a.snapshots(ctx, v)
	return d, err
}

func (a *azure) Power(ctx context.Context, id, action string) error {
	v, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	at := v.v.ID + "/"
	switch action {
	case "start":
		return a.do(ctx, "Starting", http.MethodPost, at+"start?"+azCompute, nil, nil)
	case "reboot":
		return a.do(ctx, "Restarting", http.MethodPost, at+"restart?"+azCompute, nil, nil)
	case "poweroff":
		if err := a.do(ctx, "Switching off", http.MethodPost, at+"powerOff?skipShutdown=true&"+azCompute, nil, nil); err != nil {
			return err
		}
	}
	// A machine that is only switched off costs as much as a running one.
	return a.do(ctx, "Stopping", http.MethodPost, at+"deallocate?"+azCompute, nil, nil)
}

func (a *azure) Delete(ctx context.Context, id string) error {
	v, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	nics, _, _ := a.nics(ctx, v.v)
	if err := a.do(ctx, "Deleting the machine", http.MethodDelete, v.v.ID+"?"+azCompute, nil, nil); err != nil {
		return err
	}
	for _, n := range nics {
		if n.Properties.NSG != nil && strings.HasSuffix(strings.ToLower(n.Properties.NSG.ID), "/"+strings.ToLower(mark+"-"+v.v.Name)) {
			_ = a.do(ctx, "Deleting its firewall", http.MethodDelete, n.Properties.NSG.ID+"?"+azNetworks, nil, nil)
		}
	}
	// Its own disk goes with it when it was made here; Azure keeps the others.
	os := v.v.Properties.Storage.OS.Managed.ID
	if os == "" {
		return nil
	}
	err = a.do(ctx, "Deleting its disk", http.MethodDelete, os+"?"+azDisks, nil, nil)
	if notFound(err) {
		err = nil
	}
	return err
}

func (a *azure) Regions(ctx context.Context) ([]Choice, error) {
	ls, err := azAll[struct {
		Name     string `json:"name"`
		Label    string `json:"displayName"`
		Metadata struct {
			Type string `json:"regionType"`
		} `json:"metadata"`
	}](ctx, a, a.sub()+"/locations?api-version=2022-12-01")
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, l := range ls {
		if l.Metadata.Type != "Logical" {
			out = append(out, Choice{ID: l.Name, Name: l.Label})
		}
	}
	return regionFirst(out, a.c.Region), nil
}

// The images offered: publisher:offer:sku; Azure takes the newest version.
var azImages = []Choice{
	{"Debian:debian-13:13-gen2", "Debian 13", "x86_64"}, {"Debian:debian-12:12-gen2", "Debian 12", "x86_64"},
	{"Canonical:ubuntu-24_04-lts:server", "Ubuntu 24.04 LTS", "x86_64"}, {"Canonical:0001-com-ubuntu-server-jammy:22_04-lts-gen2", "Ubuntu 22.04 LTS", "x86_64"},
	{"almalinux:almalinux-x86_64:9-gen2", "AlmaLinux 9", "x86_64"},
	{"Debian:debian-12:12-arm64", "Debian 12 · ARM", "arm64"}, {"Canonical:ubuntu-24_04-lts:server-arm64", "Ubuntu 24.04 LTS · ARM", "arm64"},
}

func (a *azure) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "USD", Disk: true, MinDisk: 30, Images: azImages}
	sizes, err := a.sizeList(ctx, region)
	if err != nil {
		return o, err
	}
	prices := a.priceList(ctx, region)
	for _, s := range sizes {
		if strings.HasPrefix(s.Name, "Standard_N") || strings.HasPrefix(s.Name, "Basic_") {
			continue // graphics cards; retired sizes
		}
		x := Size{Name: s.Name, VCPUs: s.Cores, MemoryMiB: s.MiB, Arch: "x86_64", Monthly: month(prices[strings.ToLower(s.Name)])}
		if azureARM.MatchString(s.Name) {
			x.Arch = "arm64"
		}
		o.Sizes = append(o.Sizes, x)
	}
	nets, err := azAll[struct {
		Name       string `json:"name"`
		Location   string `json:"location"`
		Properties struct {
			Subnets []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				Properties struct {
					CIDR string `json:"addressPrefix"`
				} `json:"properties"`
			} `json:"subnets"`
		} `json:"properties"`
	}](ctx, a, a.sub()+"/providers/Microsoft.Network/virtualNetworks?"+azNetworks)
	if err != nil {
		return o, err
	}
	for _, n := range nets {
		if n.Location != region {
			continue
		}
		for _, s := range n.Properties.Subnets {
			if !strings.HasPrefix(s.Name, "Azure") && s.Name != "GatewaySubnet" {
				o.Networks = append(o.Networks, Choice{ID: s.ID, Name: strings.TrimSpace(n.Name + " / " + s.Name + " · " + s.Properties.CIDR)})
			}
		}
	}
	own, _ := a.copies(ctx, region) // an account that may not see disks can still make machines
	o.Images = append(slices.Clone(o.Images), own...)
	if len(o.Networks) == 0 {
		o.Networks = []Choice{{ID: "new", Name: "A new network"}}
	}
	return o, nil
}

const azVNets = "Microsoft.Network/virtualNetworks"

// azCopied is a disk that internal/imports made here.
type azCopied struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Location   string            `json:"location"`
	Tags       map[string]string `json:"tags"`
	Properties struct {
		OS       string `json:"osType"`
		Security *struct {
			Type string `json:"securityType"`
		} `json:"securityProfile"`
		Can struct {
			Arch string `json:"architecture"`
		} `json:"supportedCapabilities"`
	} `json:"properties"`
}

func (a *azure) copiedDisks(ctx context.Context) ([]azCopied, error) {
	return azAll[azCopied](ctx, a, a.sub()+"/resourceGroups/"+esc(a.c.Group)+"/providers/Microsoft.Compute/disks?"+azDisks)
}

// copies are the boot disks of machines copied from here: what other clouds keep as images.
func (a *azure) copies(ctx context.Context, region string) (out []Choice, err error) {
	ds, err := a.copiedDisks(ctx)
	for _, d := range ds {
		if d.Tags["made-by"] == "virtomir" && d.Properties.OS != "" && strings.EqualFold(d.Location, region) {
			out = append(out, Choice{ID: d.ID, Name: d.Name + " (own copy)", Arch: map[bool]string{true: "arm64", false: "x86_64"}[strings.EqualFold(d.Properties.Can.Arch, "arm64")]})
		}
	}
	return out, err
}

// fromCopy makes the disks of a new machine from a copy, which stays as it is.
func (a *azure) fromCopy(ctx context.Context, n New, put func(what, kind, name, version string, body map[string]any) (string, error)) (storage map[string]any, trusted bool, err error) {
	all, err := a.copiedDisks(ctx)
	if err != nil {
		return nil, false, err
	}
	i := slices.IndexFunc(all, func(d azCopied) bool { return strings.EqualFold(d.ID, n.Image) })
	if i < 0 || all[i].Tags["made-by"] != "virtomir" || all[i].Properties.OS == "" {
		return nil, false, imports.Invalidf("Choose the image from the list.")
	}
	boot, data := all[i], []map[string]any{}
	trusted = boot.Properties.Security != nil && boot.Properties.Security.Type == "TrustedLaunch"
	stamp := strconv.FormatInt(time.Now().Unix(), 36) // never the name of a disk that is there
	copyOf := func(d azCopied, no int) (azRef, error) {
		id, err := put("Making its disks…", "Microsoft.Compute/disks", fmt.Sprintf("%s-%s-disk%d", n.Name, stamp, no), azDisks, map[string]any{"sku": map[string]string{"name": "StandardSSD_LRS"},
			"properties": map[string]any{"creationData": map[string]string{"createOption": "Copy", "sourceResourceId": d.ID}}})
		return azRef{id}, err
	}
	first, err := copyOf(boot, 0)
	if err != nil {
		return nil, false, err
	}
	base := strings.TrimSuffix(boot.Name, "-0")
	for no := 1; base != boot.Name; no++ {
		j := slices.IndexFunc(all, func(d azCopied) bool {
			return d.Name == fmt.Sprintf("%s-%d", base, no) && d.Tags["made-by"] == "virtomir"
		})
		if j < 0 {
			break
		}
		ref, err := copyOf(all[j], no)
		if err != nil {
			return nil, false, err
		}
		data = append(data, map[string]any{"lun": no - 1, "createOption": "Attach", "managedDisk": ref, "deleteOption": "Delete"})
	}
	return map[string]any{"osDisk": map[string]any{"createOption": "Attach", "osType": boot.Properties.OS, "managedDisk": first, "deleteOption": "Delete"}, "dataDisks": data}, trusted, nil
}

func (a *azure) Create(ctx context.Context, n New, report func(string)) (string, error) {
	whole := strings.HasPrefix(n.Image, "/subscriptions/")
	if n.SSHKey == "" && !whole {
		return "", imports.Invalidf("Give an SSH key: without one nobody could sign in.")
	}
	img := strings.Split(n.Image, ":")
	if len(img) != 3 && !whole {
		return "", imports.Invalidf("Choose the image from the list.")
	}
	g := a.c.Group
	id := g + "~" + n.Name
	if _, err := a.vm(ctx, id); err == nil {
		return "", imports.Invalidf("There is already a machine called %s in this resource group.", n.Name)
	}
	tags := map[string]string{mark: "yes"}
	var made []string // to take back when a later step fails, the last first
	put := func(what, kind, name, version string, body map[string]any) (string, error) {
		at := a.in(g, kind, name)
		report(what)
		// A PUT would change what somebody else made under this name, and undo would delete it.
		var there struct {
			Tags map[string]string `json:"tags"`
		}
		switch _, err := a.call(ctx, http.MethodGet, at+"?"+version, nil, &there); {
		case err == nil && there.Tags[mark] == "":
			return "", imports.Invalidf("There is already a %s called %s in this resource group; choose another name for the machine.", path.Base(kind), name)
		case err == nil && kind == azVNets:
			return at, nil
		case err != nil && !notFound(err):
			return "", err
		}
		body["location"], body["tags"] = n.Region, tags
		made = append(made, at+"?"+version) // also when it fails: Azure keeps what is half made
		return at, a.do(ctx, what, http.MethodPut, at+"?"+version, body, nil)
	}
	undo := func(err error) (string, error) {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		for _, at := range slices.Backward(made) {
			_ = a.do(clean, "Tidying up", http.MethodDelete, at, nil, nil)
		}
		return "", err
	}
	subnet := n.Network
	if subnet == "new" {
		at, err := put("Making a network…", azVNets, mark+"-"+n.Region, azNetworks, map[string]any{"properties": map[string]any{
			"addressSpace": map[string]any{"addressPrefixes": []string{"10.77.0.0/16"}}, "subnets": []map[string]any{{"name": "default", "properties": map[string]string{"addressPrefix": "10.77.0.0/24"}}}}})
		if err != nil {
			return undo(err)
		}
		subnet, made = at+"/subnets/default", nil // stays for the next machine
	}
	nsg, err := put("Making its firewall…", "Microsoft.Network/networkSecurityGroups", mark+"-"+n.Name, azNetworks, map[string]any{"properties": map[string]any{"securityRules": []azRule{toAzure(Rule{Protocol: "tcp", Ports: "22", Source: "0.0.0.0/0"}, 1000)}}})
	if err != nil {
		return undo(err)
	}
	ip, err := put("Getting an address…", "Microsoft.Network/publicIPAddresses", n.Name+"-ip", azNetworks, map[string]any{"sku": map[string]string{"name": "Standard"}, "properties": map[string]string{"publicIPAllocationMethod": "Static"}})
	if err != nil {
		return undo(err)
	}
	nic, err := put("Making its network adapter…", "Microsoft.Network/networkInterfaces", n.Name+"-nic", azNetworks, map[string]any{"properties": map[string]any{"networkSecurityGroup": azRef{nsg},
		"ipConfigurations": []map[string]any{{"name": "main", "properties": map[string]any{"subnet": azRef{subnet}, "publicIPAddress": map[string]any{"id": ip, "properties": map[string]string{"deleteOption": "Delete"}}}}}}})
	if err != nil {
		return undo(err)
	}
	props := map[string]any{"hardwareProfile": map[string]string{"vmSize": n.Size},
		"networkProfile": map[string]any{"networkInterfaces": []map[string]any{{"id": nic, "properties": map[string]any{"primary": true, "deleteOption": "Delete"}}}}}
	if whole {
		storage, trusted, err := a.fromCopy(ctx, n, put)
		if err != nil {
			return undo(err)
		}
		props["storageProfile"] = storage
		if trusted {
			props["securityProfile"] = map[string]any{"securityType": "TrustedLaunch", "uefiSettings": map[string]bool{"secureBootEnabled": false, "vTpmEnabled": true}}
		}
	} else {
		disk := map[string]any{"createOption": "FromImage", "deleteOption": "Delete", "managedDisk": map[string]string{"storageAccountType": "StandardSSD_LRS"}}
		if n.DiskGiB > 0 {
			disk["diskSizeGB"] = n.DiskGiB
		}
		props["storageProfile"] = map[string]any{"imageReference": map[string]string{"publisher": img[0], "offer": img[1], "sku": img[2], "version": "latest"}, "osDisk": disk}
		props["osProfile"] = map[string]any{"computerName": n.Name, "adminUsername": azureUser, "linuxConfiguration": map[string]any{"disablePasswordAuthentication": true,
			"ssh": map[string]any{"publicKeys": []map[string]string{{"path": "/home/" + azureUser + "/.ssh/authorized_keys", "keyData": n.SSHKey}}}}}
	}
	_, err = put("Azure makes the machine…", "Microsoft.Compute/virtualMachines", n.Name, azCompute, map[string]any{"properties": props})
	if err != nil {
		return undo(err)
	}
	if !n.Start {
		err = a.Power(ctx, id, "shutdown")
	}
	return id, err
}

func (a *azure) Resize(ctx context.Context, id, size string, report func(string)) error {
	v, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	if err := v.v.machine(nil, nil).off(); err != nil {
		return err
	}
	report("Azure changes the size…")
	return a.do(ctx, "Changing the size", http.MethodPatch, v.v.ID+"?"+azCompute, map[string]any{"properties": map[string]any{"hardwareProfile": map[string]string{"vmSize": size}}}, nil)
}

func (a *azure) Snapshot(ctx context.Context, id, do, name string) error {
	got, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	v := got.v
	os := v.Properties.Storage.OS
	stamp := time.Now().UTC().Format("20060102150405")
	if do == "take" {
		if os.Managed.ID == "" {
			return imports.Invalidf("This machine has no managed disk; it cannot have snapshots here.")
		}
		return a.do(ctx, "The snapshot", http.MethodPut, a.in(group(v.ID), "Microsoft.Compute/snapshots", clip(v.Name, 40)+"-"+clip(name, 20)+"-"+stamp)+"?"+azDisks, map[string]any{"location": v.Location,
			"tags": map[string]string{mark: v.Name, "name": name}, "properties": map[string]any{"incremental": true, "creationData": map[string]string{"createOption": "Copy", "sourceResourceId": os.Managed.ID}}}, nil)
	}
	have, err := a.snapshots(ctx, v)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "delete" {
		return a.do(ctx, "Deleting the snapshot", http.MethodDelete, s.ID+"?"+azDisks, nil, nil)
	}
	if err := v.machine(nil, nil).off(); err != nil {
		return err
	}
	kind := os.Managed.Type
	if kind == "" {
		var old struct {
			SKU struct {
				Name string `json:"name"`
			} `json:"sku"`
		}
		if _, err := a.call(ctx, http.MethodGet, os.Managed.ID+"?"+azDisks, nil, &old); err != nil {
			return err
		}
		kind = old.SKU.Name
	}
	disk := clip(v.Name, 50) + "-" + stamp
	at := a.in(group(v.ID), "Microsoft.Compute/disks", disk)
	body := map[string]any{"location": v.Location, "tags": map[string]string{mark: "yes"}, "sku": map[string]string{"name": kind}, "properties": map[string]any{"creationData": map[string]string{"createOption": "Copy", "sourceResourceId": s.ID}}}
	if len(v.Zones) > 0 {
		body["zones"] = v.Zones
	}
	if err := a.do(ctx, "Making a disk of the snapshot", http.MethodPut, at+"?"+azDisks, body, nil); err != nil {
		return err
	}
	if err := a.do(ctx, "Changing the disk", http.MethodPatch, v.ID+"?"+azCompute, map[string]any{"properties": map[string]any{"storageProfile": map[string]any{"osDisk": map[string]any{"createOption": "FromImage", "name": disk, "managedDisk": azRef{at}}}}}, nil); err != nil {
		_ = a.do(ctx, "Tidying up", http.MethodDelete, at+"?"+azDisks, nil, nil)
		return err
	}
	return a.do(ctx, "Deleting the old disk", http.MethodDelete, os.Managed.ID+"?"+azDisks, nil, nil)
}

func clip(s string, n int) string { return strings.Trim(s[:min(n, len(s))], "-_.") }

func toAzure(r Rule, priority int) azRule {
	x := azRule{Name: fmt.Sprintf("%s-%d", mark, priority)}
	p := &x.Properties
	p.Protocol, p.Source, p.Ports, p.Access, p.Priority, p.Way, p.Note, p.From, p.To = strings.ToUpper(r.Protocol[:1])+r.Protocol[1:], r.Source, r.Ports, "Allow", priority, "Inbound", r.Note, "*", "*"
	if p.Ports == "" {
		p.Ports = "*"
	}
	return x
}

func (a *azure) Allow(ctx context.Context, id string, r Rule) error {
	got, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	nics, _, err := a.nics(ctx, got.v)
	if err != nil {
		return err
	}
	if len(nics) == 0 {
		return imports.Invalidf("The machine has no network adapter.")
	}
	n := nics[0]
	rules := []azRule{}
	if n.Properties.NSG != nil {
		g, err := a.nsg(ctx, n.Properties.NSG.ID)
		if err != nil {
			return err
		}
		if !g.shared() {
			free := 1000
			for slices.ContainsFunc(g.Properties.Rules, func(x azRule) bool {
				return x.Properties.Way == "Inbound" && x.Properties.Priority == free || x.Name == fmt.Sprintf("%s-%d", mark, free)
			}) {
				free++
			}
			x := toAzure(r, free)
			return a.do(ctx, "Changing the firewall", http.MethodPut, g.ID+"/securityRules/"+x.Name+"?"+azNetworks, map[string]any{"properties": x.Properties}, nil)
		}
		rules = g.Properties.Rules // its own group allows and refuses what the shared one did
	}
	free := 1000
	for slices.ContainsFunc(rules, func(x azRule) bool { return x.Properties.Way == "Inbound" && x.Properties.Priority == free }) {
		free++
	}
	rules = append(slices.Clone(rules), toAzure(r, free))
	at := a.in(group(got.v.ID), "Microsoft.Network/networkSecurityGroups", mark+"-"+got.v.Name)
	if err := a.do(ctx, "Making its firewall", http.MethodPut, at+"?"+azNetworks, map[string]any{"location": got.v.Location, "tags": map[string]string{mark: "yes"}, "properties": map[string]any{"securityRules": rules}}, nil); err != nil {
		return err
	}
	return a.changeNIC(ctx, n.ID, func(p map[string]any) error { p["networkSecurityGroup"] = azRef{at}; return nil })
}

// changeNIC writes an adapter back whole, as Azure wants it.
func (a *azure) changeNIC(ctx context.Context, id string, change func(properties map[string]any) error) error {
	var nic map[string]json.RawMessage
	if _, err := a.call(ctx, http.MethodGet, id+"?"+azNetworks, nil, &nic); err != nil {
		return err
	}
	var p map[string]any
	if err := json.Unmarshal(nic["properties"], &p); err != nil {
		return imports.Sourcef("Azure's answer cannot be read: %v", err)
	}
	if err := change(p); err != nil {
		return err
	}
	body := map[string]any{"properties": p}
	for k, v := range maps.All(nic) {
		if k == "location" || k == "tags" || k == "extendedLocation" {
			body[k] = v
		}
	}
	return a.do(ctx, "Changing the network adapter", http.MethodPut, id+"?"+azNetworks, body, nil)
}

func (a *azure) Revoke(ctx context.Context, id, rule string) error {
	got, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	nics, _, err := a.nics(ctx, got.v)
	if err != nil {
		return err
	}
	for _, n := range nics {
		if n.Properties.NSG == nil {
			continue
		}
		g, err := a.nsg(ctx, n.Properties.NSG.ID)
		if err != nil {
			return err
		}
		r, err := find(g.rules(), rule)
		if _, ok := err.(*gone); ok { //nolint:errorlint // find returns it bare
			continue
		} else if err != nil {
			return err
		}
		return a.do(ctx, "Changing the firewall", http.MethodDelete, g.ID+"/securityRules/"+esc(r.ID)+"?"+azNetworks, nil, nil)
	}
	return missing("this rule")
}

func (a *azure) Fix(ctx context.Context, id string, on bool) error {
	got, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	nics, ips, err := a.nics(ctx, got.v)
	if err != nil {
		return err
	}
	if len(nics) == 0 {
		return imports.Invalidf("The machine has no network adapter.")
	}
	first := func(p map[string]any) (map[string]any, error) {
		cs, _ := p["ipConfigurations"].([]any)
		if len(cs) > 0 {
			if c, ok := cs[0].(map[string]any); ok {
				if x, ok := c["properties"].(map[string]any); ok {
					return x, nil
				}
			}
		}
		return nil, imports.Invalidf("The network adapter has no address.")
	}
	if !on {
		if len(ips) == 0 {
			return nil
		}
		if err := a.changeNIC(ctx, nics[0].ID, func(p map[string]any) error {
			c, err := first(p)
			delete(c, "publicIPAddress")
			return err
		}); err != nil {
			return err
		}
		return a.do(ctx, "Giving the address back", http.MethodDelete, ips[0].ID+"?"+azNetworks, nil, nil)
	}
	if len(ips) > 0 {
		if ips[0].Properties.How == "Static" {
			return nil
		}
		var now map[string]any
		if _, err := a.call(ctx, http.MethodGet, ips[0].ID+"?"+azNetworks, nil, &now); err != nil {
			return err
		}
		if p, ok := now["properties"].(map[string]any); ok {
			p["publicIPAllocationMethod"] = "Static"
		}
		return a.do(ctx, "Keeping the address", http.MethodPut, ips[0].ID+"?"+azNetworks, now, nil)
	}
	at := a.in(group(got.v.ID), "Microsoft.Network/publicIPAddresses", got.v.Name+"-ip")
	if err := a.do(ctx, "Getting an address", http.MethodPut, at+"?"+azNetworks, map[string]any{"location": got.v.Location, "sku": map[string]string{"name": "Standard"}, "properties": map[string]string{"publicIPAllocationMethod": "Static"}}, nil); err != nil {
		return err
	}
	return a.changeNIC(ctx, nics[0].ID, func(p map[string]any) error {
		c, err := first(p)
		if err == nil {
			c["publicIPAddress"] = azRef{at}
		}
		return err
	})
}

func (a *azure) Grow(ctx context.Context, id, disk string, gib int64) error {
	got, err := a.vm(ctx, id)
	if err != nil {
		return err
	}
	st := got.v.Properties.Storage
	if st.OS.Name == disk {
		if err := got.v.machine(nil, nil).off(); err != nil {
			return err
		}
	}
	for _, d := range append([]azVMDisk{st.OS}, st.Data...) {
		if d.Name == disk {
			return a.do(ctx, "Growing the disk", http.MethodPatch, d.Managed.ID+"?"+azDisks, map[string]any{"properties": map[string]int64{"diskSizeGB": gib}}, nil)
		}
	}
	return missing("this disk")
}

func (a *azure) CopyFrom(ctx context.Context, id string) (imports.Cloud, string, error) {
	v, err := a.vm(ctx, id)
	return a.c, v.v.ID, err
}

func (a *azure) Link(id string) string {
	g, name, err := split(id)
	if err != nil {
		return "https://portal.azure.com"
	}
	return "https://portal.azure.com/#@" + a.c.Tenant + "/resource" + a.in(g, "Microsoft.Compute/virtualMachines", name) + "/overview"
}
