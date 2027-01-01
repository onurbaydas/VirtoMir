package clouds

// Oracle Cloud Infrastructure: the instances of one compartment in the account's region.

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type oracle struct {
	base
	prices kept[map[string]float64]
}

func (o *oracle) core(p string) string {
	return "https://iaas." + o.c.Region + ".oraclecloud.com/20160918" + p
}

func (o *oracle) call(ctx context.Context, method, p string, body, into any) error {
	_, err := o.JSON(ctx, method, o.core(p), body, into)
	return err
}

func ocAll[T any](ctx context.Context, o *oracle, address string) ([]T, error) {
	var all []T
	for page := ""; ; {
		at := address
		if page != "" {
			at += "&page=" + url.QueryEscape(page)
		}
		var got []T
		h, err := o.JSON(ctx, http.MethodGet, at, nil, &got)
		if err != nil {
			return nil, err
		}
		if all = append(all, got...); h.Get("Opc-Next-Page") == "" {
			return all, nil
		}
		page = h.Get("Opc-Next-Page")
	}
}

func ocList[T any](ctx context.Context, o *oracle, p string, q ...string) ([]T, error) {
	v := url.Values{"compartmentId": {o.c.Project}, "limit": {"100"}}
	for i := 0; i+1 < len(q); i += 2 {
		v.Set(q[i], q[i+1])
	}
	return ocAll[T](ctx, o, o.core(p+"?"+v.Encode()))
}

type ocInstance struct {
	ID      string            `json:"id"`
	Name    string            `json:"displayName"`
	State   string            `json:"lifecycleState"`
	Shape   string            `json:"shape"`
	AD      string            `json:"availabilityDomain"`
	Created string            `json:"timeCreated"`
	Tags    map[string]string `json:"freeformTags"`
	Size    struct {
		OCPUs  float64 `json:"ocpus"`
		VCPUs  int     `json:"vcpus"`
		Memory float64 `json:"memoryInGBs"`
	} `json:"shapeConfig"`
}

type ocVNIC struct {
	ID     string   `json:"id"`
	Name   string   `json:"displayName"`
	MAC    string   `json:"macAddress"`
	Subnet string   `json:"subnetId"`
	Public string   `json:"publicIp"`
	IP     string   `json:"privateIp"`
	First  bool     `json:"isPrimary"`
	Groups []string `json:"nsgIds"`
}

type ocAttached struct {
	Instance string `json:"instanceId"`
	VNIC     string `json:"vnicId"`
	Boot     string `json:"bootVolumeId"`
	Volume   string `json:"volumeId"`
	State    string `json:"lifecycleState"`
	Device   string `json:"device"`
	Name     string `json:"displayName"`
}

func ocARM(shape string) bool {
	return strings.Contains(shape, ".A1") || strings.Contains(shape, ".A2") || strings.Contains(shape, ".A4")
}

var ocFamily = regexp.MustCompile(`^(?:VM|BM)\.Standard\.?([A-Z]\d+)`)

// priceList is public: "e4 ocpu" and "e4 memory", USD an hour.
func (o *oracle) priceList(ctx context.Context) map[string]float64 {
	return o.prices.maybe(ctx, "", func(ctx context.Context) (map[string]float64, error) {
		var got struct {
			Items []struct {
				Name   string `json:"displayName"`
				Metric string `json:"metricName"`
				Money  []struct {
					Prices []struct {
						Value float64 `json:"value"`
					} `json:"prices"`
				} `json:"currencyCodeLocalizations"`
			} `json:"items"`
		}
		if err := o.Public(ctx, "https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?currencyCode=USD", &got); err != nil {
			return nil, err
		}
		out := map[string]float64{}
		for _, i := range got.Items {
			m := ocPriceLine.FindStringSubmatch(i.Name)
			if m == nil || len(i.Money) == 0 || !strings.HasSuffix(i.Metric, "Per Hour") {
				continue
			}
			for _, p := range i.Money[0].Prices { // the price behind the free part
				out[strings.ToLower(m[1]+" "+m[2])] = max(out[strings.ToLower(m[1]+" "+m[2])], p.Value)
			}
		}
		return out, nil
	})
}

var ocPriceLine = regexp.MustCompile(`^(?:OCI - )?Compute - Standard - ([A-Z]\d+)(?: -)?\s+(?:- )?(OCPU|Memory)$`)

func ocMonthly(shape string, ocpus, memory float64, prices map[string]float64) float64 {
	m := ocFamily.FindStringSubmatch(shape)
	if m == nil {
		return 0
	}
	f := strings.ToLower(m[1])
	c, r := prices[f+" ocpu"], prices[f+" memory"]
	if c == 0 || r == 0 {
		return 0
	}
	return month(c*ocpus + r*memory)
}

func (i ocInstance) machine(prices map[string]float64) Machine {
	m := Machine{ID: i.ID, Name: i.Name, Size: i.Shape, VCPUs: i.Size.VCPUs, MemoryMiB: int64(i.Size.Memory * 1024), Region: i.AD, Created: rfc(i.Created), Monthly: ocMonthly(i.Shape, i.Size.OCPUs, i.Size.Memory, prices), Currency: "USD", Addresses: []string{},
		State: map[string]string{"PROVISIONING": "starting", "STARTING": "starting", "RUNNING": "running", "STOPPING": "running", "STOPPED": "stopped", "MOVING": "starting", "CREATING_IMAGE": "stopped"}[i.State]}
	if m.State == "" {
		m.State = "unknown"
	}
	if strings.HasSuffix(i.Shape, ".Flex") {
		m.Size = ocSize(i.Shape, i.Size.OCPUs, i.Size.Memory)
	}
	if m.VCPUs == 0 { // an OCPU is a core with two threads on x86
		m.VCPUs = int(i.Size.OCPUs)
		if !strings.Contains(i.Shape, ".A1") {
			m.VCPUs *= 2
		}
	}
	return m
}

func ocSize(shape string, ocpus, memory float64) string {
	return fmt.Sprintf("%s:%g:%g", shape, ocpus, memory)
}

// shapeOf takes the name of a size apart again.
func shapeOf(size string) (map[string]any, error) {
	p := strings.Split(size, ":")
	body := map[string]any{"shape": p[0]}
	if len(p) == 3 {
		c, e1 := strconv.ParseFloat(p[1], 64)
		m, e2 := strconv.ParseFloat(p[2], 64)
		if e1 != nil || e2 != nil {
			return nil, imports.Invalidf("Choose the size from the list.")
		}
		body["shapeConfig"] = map[string]float64{"ocpus": c, "memoryInGBs": m}
	}
	return body, nil
}

func (m *Machine) at(vs []ocVNIC) {
	for _, v := range vs {
		if v.Public != "" {
			m.Addresses = append([]string{v.Public}, m.Addresses...)
		}
		if v.IP != "" {
			m.Addresses = append(m.Addresses, v.IP)
		}
	}
}

func (o *oracle) Check(ctx context.Context) error {
	return o.call(ctx, http.MethodGet, "/instances?limit=1&compartmentId="+url.QueryEscape(o.c.Project), nil, nil)
}

func (o *oracle) vnics(ctx context.Context, instance string) (map[string][]ocVNIC, error) {
	var q []string
	if instance != "" {
		q = []string{"instanceId", instance}
	}
	as, err := ocList[ocAttached](ctx, o, "/vnicAttachments", q...)
	if err != nil {
		return nil, err
	}
	got := make([]ocVNIC, len(as))
	g, up := errgroup.WithContext(ctx)
	g.SetLimit(6)
	for i, a := range as {
		if a.State == "ATTACHED" && a.VNIC != "" {
			g.Go(func() error { return o.call(up, http.MethodGet, "/vnics/"+esc(a.VNIC), nil, &got[i]) })
		}
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := map[string][]ocVNIC{}
	for i, a := range as {
		if got[i].ID != "" {
			out[a.Instance] = append(out[a.Instance], got[i])
		}
	}
	return out, nil
}

func (o *oracle) Machines(ctx context.Context) ([]Machine, error) {
	is, err := ocList[ocInstance](ctx, o, "/instances")
	if err != nil {
		return nil, err
	}
	is = slices.DeleteFunc(is, func(i ocInstance) bool { return i.State == "TERMINATED" || i.State == "TERMINATING" })
	out := []Machine{}
	if len(is) == 0 {
		return out, nil
	}
	vs, err := o.vnics(ctx, "")
	if err != nil {
		return nil, err
	}
	prices := o.priceList(ctx)
	for _, i := range is {
		m := i.machine(prices)
		m.at(vs[i.ID])
		out = append(out, m)
	}
	return out, nil
}

func (o *oracle) instance(ctx context.Context, id string) (both[ocInstance], error) {
	var got both[ocInstance]
	if err := plainOnly(id); err != nil {
		return got, err
	}
	err := o.call(ctx, http.MethodGet, "/instances/"+id, nil, &got)
	if notFound(err) || err == nil && got.v.State == "TERMINATED" {
		err = noMachine()
	}
	return got, err
}

type ocRule struct {
	ID        string   `json:"id,omitempty"`
	Way       string   `json:"direction,omitempty"`
	Protocol  string   `json:"protocol"`
	Source    string   `json:"source"`
	Kind      string   `json:"sourceType,omitempty"`
	Stateless bool     `json:"isStateless"`
	Note      string   `json:"description,omitempty"`
	TCP       *ocPorts `json:"tcpOptions,omitempty"`
	UDP       *ocPorts `json:"udpOptions,omitempty"`
}

type ocPorts struct {
	To *struct {
		Min int `json:"min"`
		Max int `json:"max"`
	} `json:"destinationPortRange,omitempty"`
}

func (r ocRule) rule(id string, shared bool) Rule {
	x := Rule{ID: id, Source: r.Source, Note: r.Note, Shared: shared, Protocol: map[string]string{"6": "tcp", "17": "udp", "1": "icmp", "58": "icmp", "all": "any"}[r.Protocol]}
	if x.Protocol == "" {
		x.Protocol = "protocol " + r.Protocol
	}
	for _, p := range []*ocPorts{r.TCP, r.UDP} {
		if p != nil && p.To != nil {
			x.Ports = span(p.To.Min, p.To.Max)
		}
	}
	return x
}

func toOracle(r Rule) ocRule {
	x := ocRule{Way: "INGRESS", Protocol: map[string]string{"tcp": "6", "udp": "17", "icmp": "1"}[r.Protocol], Source: r.Source, Kind: "CIDR_BLOCK", Note: r.Note}
	if r.Protocol == "icmp" && v6(r.Source) {
		x.Protocol = "58"
	}
	if r.Ports != "" {
		from, to, _ := ports(r.Ports)
		p := &ocPorts{To: &struct {
			Min int `json:"min"`
			Max int `json:"max"`
		}{from, to}}
		if r.Protocol == "tcp" {
			x.TCP = p
		} else {
			x.UDP = p
		}
	}
	return x
}

// ownGroup is the security group VirtoMir made for this machine alone.
func (o *oracle) ownGroup(ctx context.Context, v ocVNIC, instance string) (string, error) {
	for _, g := range v.Groups {
		var got struct {
			Tags map[string]string `json:"freeformTags"`
		}
		if err := o.call(ctx, http.MethodGet, "/networkSecurityGroups/"+esc(g), nil, &got); err != nil {
			return "", err
		}
		if got.Tags[mark] == instance {
			return g, nil
		}
	}
	return "", nil
}

func (o *oracle) firewall(ctx context.Context, i ocInstance, vs []ocVNIC) (*Firewall, error) {
	f := &Firewall{On: true, Rules: []Rule{}}
	for _, v := range vs {
		own, err := o.ownGroup(ctx, v, i.ID)
		if err != nil {
			return nil, err
		}
		for _, g := range v.Groups {
			rs, err := ocAll[ocRule](ctx, o, o.core("/networkSecurityGroups/"+esc(g)+"/securityRules?direction=INGRESS&limit=100"))
			if err != nil {
				return nil, err
			}
			for _, r := range rs {
				f.Rules = append(f.Rules, r.rule(r.ID, g != own))
			}
		}
		var sub struct {
			Lists []string `json:"securityListIds"`
		}
		if err := o.call(ctx, http.MethodGet, "/subnets/"+esc(v.Subnet), nil, &sub); err != nil {
			return nil, err
		}
		for _, l := range sub.Lists {
			var list struct {
				In []ocRule `json:"ingressSecurityRules"`
			}
			if err := o.call(ctx, http.MethodGet, "/securityLists/"+esc(l), nil, &list); err != nil {
				return nil, err
			}
			for n, r := range list.In {
				f.Rules = append(f.Rules, r.rule(fmt.Sprintf("subnet-%d", n), true))
			}
		}
	}
	return f, nil
}

func (o *oracle) bootVolume(ctx context.Context, i ocInstance) (string, error) {
	as, err := ocList[ocAttached](ctx, o, "/bootVolumeAttachments", "instanceId", i.ID, "availabilityDomain", i.AD)
	if err != nil {
		return "", err
	}
	for _, a := range as {
		if a.State == "ATTACHED" {
			return a.Boot, nil
		}
	}
	return "", imports.Invalidf("The machine has no boot volume.")
}

func (o *oracle) snapshots(ctx context.Context, instance string) ([]Snapshot, error) {
	bs, err := ocList[struct {
		ID      string            `json:"id"`
		State   string            `json:"lifecycleState"`
		Created string            `json:"timeCreated"`
		Tags    map[string]string `json:"freeformTags"`
	}](ctx, o, "/bootVolumeBackups")
	out := []Snapshot{}
	for _, b := range bs {
		if b.State == "AVAILABLE" && b.Tags[mark] == instance {
			out = append(out, Snapshot{b.ID, b.Tags["name"], rfc(b.Created)})
		}
	}
	return out, err
}

func (o *oracle) Machine(ctx context.Context, id string) (Detail, error) {
	got, err := o.instance(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	i := got.v
	d := Detail{Machine: i.machine(o.priceList(ctx)), Raw: raw(got.raw), Disks: []Disk{}, NICs: []NIC{}}
	type volume struct {
		Name string `json:"displayName"`
		GiB  int64  `json:"sizeInGBs"`
	}
	if b, err := o.bootVolume(ctx, i); err == nil {
		var v volume
		if o.call(ctx, http.MethodGet, "/bootVolumes/"+esc(b), nil, &v) == nil {
			d.Disks = append(d.Disks, Disk{ID: b, Name: "boot volume", GiB: v.GiB, Boot: true})
		}
	}
	as, err := ocList[ocAttached](ctx, o, "/volumeAttachments", "instanceId", i.ID)
	if err != nil {
		return d, err
	}
	for _, a := range as {
		var v volume
		if a.State == "ATTACHED" && o.call(ctx, http.MethodGet, "/volumes/"+esc(a.Volume), nil, &v) == nil {
			d.Disks = append(d.Disks, Disk{ID: a.Volume, Name: v.Name, GiB: v.GiB})
		}
	}
	vs, err := o.vnics(ctx, i.ID)
	if err != nil {
		return d, err
	}
	mine := vs[i.ID]
	d.at(mine)
	for _, v := range mine {
		d.NICs = append(d.NICs, NIC{Name: v.Name, Network: v.Subnet[strings.LastIndex(v.Subnet, ".")+1:], MAC: v.MAC})
	}
	if ip, err := o.address(ctx, mine); err == nil {
		d.Fixed = ip.Life == "RESERVED"
	}
	if d.Snapshots, err = o.snapshots(ctx, i.ID); err != nil {
		return d, err
	}
	d.Firewall, _ = o.firewall(ctx, i, mine)
	return d, nil
}

func (o *oracle) state(ctx context.Context, id, want string) error {
	return wait(ctx, "The machine", 30*time.Minute, func() (bool, error) {
		i, err := o.instance(ctx, id)
		return i.v.State == want, err
	})
}

func (o *oracle) Power(ctx context.Context, id, action string) error {
	if _, err := o.instance(ctx, id); err != nil {
		return err
	}
	do := map[string]string{"start": "START", "shutdown": "SOFTSTOP", "poweroff": "STOP", "reboot": "SOFTRESET"}[action]
	if err := o.call(ctx, http.MethodPost, "/instances/"+id+"?action="+do, nil, nil); err != nil {
		return err
	}
	switch action {
	case "start":
		return o.state(ctx, id, "RUNNING")
	case "reboot":
		return nil
	}
	return o.state(ctx, id, "STOPPED")
}

func (o *oracle) Delete(ctx context.Context, id string) error {
	if _, err := o.instance(ctx, id); err != nil {
		return err
	}
	group := ""
	if vs, err := o.vnics(ctx, id); err == nil {
		for _, v := range vs[id] {
			if g, _ := o.ownGroup(ctx, v, id); g != "" {
				group = g
			}
		}
	}
	if err := o.call(ctx, http.MethodDelete, "/instances/"+id+"?preserveBootVolume=false", nil, nil); err != nil || group == "" {
		return err
	}
	return wait(ctx, "Deleting the machine", 30*time.Minute, func() (bool, error) {
		_, err := o.instance(ctx, id)
		if _, ok := err.(*gone); ok { //nolint:errorlint // instance returns it bare
			_ = o.call(ctx, http.MethodDelete, "/networkSecurityGroups/"+esc(group), nil, nil)
			return true, nil
		}
		return false, err
	})
}

func (o *oracle) Regions(ctx context.Context) ([]Choice, error) {
	ads, err := ocAll[struct {
		Name string `json:"name"`
	}](ctx, o, "https://identity."+o.c.Region+".oraclecloud.com/20160918/availabilityDomains?compartmentId="+url.QueryEscape(o.c.Project))
	if err != nil {
		return nil, err
	}
	var out []Choice
	for _, a := range ads {
		out = append(out, Choice{ID: a.Name, Name: a.Name[strings.Index(a.Name, ":")+1:]})
	}
	slices.SortFunc(out, byName)
	return out, nil
}

type ocShape struct {
	Name   string  `json:"shape"`
	OCPUs  float64 `json:"ocpus"`
	Memory float64 `json:"memoryInGBs"`
	Flex   bool    `json:"isFlexible"`
	GPUs   int     `json:"gpus"`
	Range  *struct {
		Min float64 `json:"min"`
		Max float64 `json:"max"`
	} `json:"ocpuOptions"`
	Mem *struct {
		Min float64 `json:"minInGBs"`
		Max float64 `json:"maxInGBs"`
		Per float64 `json:"maxPerOcpuInGBs"`
	} `json:"memoryOptions"`
}

// sizes of a shape: a flexible one is offered in the usual steps.
func (s ocShape) sizes(prices map[string]float64) (out []Size) {
	arm := ocARM(s.Name)
	add := func(name string, c, m float64) {
		x := Size{Name: name, VCPUs: int(c), MemoryMiB: int64(m * 1024), Arch: "arm64", Monthly: ocMonthly(s.Name, c, m, prices)}
		if !arm {
			x.Arch = "x86_64"
		}
		if !strings.Contains(s.Name, ".A1") { // only there a core is one CPU
			x.VCPUs = int(math.Max(1, c*2))
		}
		out = append(out, x)
	}
	if !s.Flex || s.Range == nil || s.Mem == nil {
		add(s.Name, s.OCPUs, s.Memory)
		return out
	}
	for _, c := range []float64{1, 2, 4, 8, 16, 32} {
		for _, per := range []float64{2, 4, 8, 16} {
			m := c * per
			if c >= s.Range.Min && c <= s.Range.Max && m >= s.Mem.Min && m <= s.Mem.Max && (s.Mem.Per == 0 || per <= s.Mem.Per) {
				add(ocSize(s.Name, c, m), c, m)
			}
		}
	}
	return out
}

func (o *oracle) Offer(ctx context.Context, ad string) (Offer, error) {
	ctx = patiently(ctx)
	f := Offer{Currency: "USD", Disk: true, MinDisk: 50}
	shapes, err := ocList[ocShape](ctx, o, "/shapes", "availabilityDomain", ad)
	if err != nil {
		return f, err
	}
	prices := o.priceList(ctx)
	seen := map[string]bool{}
	for _, s := range shapes {
		if s.GPUs > 0 || seen[s.Name] || !strings.HasPrefix(s.Name, "VM.") {
			continue
		}
		seen[s.Name] = true
		f.Sizes = append(f.Sizes, s.sizes(prices)...)
	}
	is, err := ocList[struct {
		ID          string `json:"id"`
		Name        string `json:"displayName"`
		OS          string `json:"operatingSystem"`
		Version     string `json:"operatingSystemVersion"`
		Compartment string `json:"compartmentId"`
	}](ctx, o, "/images", "sortBy", "TIMECREATED", "sortOrder", "DESC", "lifecycleState", "AVAILABLE")
	if err != nil {
		return f, err
	}
	have := map[string]bool{}
	for _, i := range is {
		if strings.Contains(i.OS, "Windows") || strings.Contains(i.Name, "GPU") {
			continue
		}
		c := Choice{ID: i.ID, Name: i.OS + " " + i.Version, Arch: "x86_64"}
		if strings.Contains(i.Name, "aarch64") {
			c.Name, c.Arch = c.Name+" · ARM", "arm64"
		}
		if i.Compartment != "" {
			c.Name = i.Name + " (own image)"
		} else if have[c.Name] { // an older build
			continue
		}
		have[c.Name] = true
		f.Images = append(f.Images, c)
	}
	slices.SortStableFunc(f.Images, byName)
	subs, err := ocList[struct {
		ID      string `json:"id"`
		Name    string `json:"displayName"`
		CIDR    string `json:"cidrBlock"`
		AD      string `json:"availabilityDomain"`
		Private bool   `json:"prohibitPublicIpOnVnic"`
	}](ctx, o, "/subnets")
	if err != nil {
		return f, err
	}
	for _, s := range subs {
		if s.AD == "" || s.AD == ad {
			c := Choice{ID: s.ID, Name: s.Name + " · " + s.CIDR}
			if s.Private {
				c.ID, c.Name = "private:"+s.ID, c.Name+" (no public address)"
			}
			f.Networks = append(f.Networks, c)
		}
	}
	if len(f.Networks) == 0 {
		f.Networks = []Choice{{ID: "new", Name: "A new network"}}
	}
	return f, nil
}

// network makes a network with a way to the internet, as Oracle's own wizard does.
func (o *oracle) network(ctx context.Context) (string, error) {
	tags := map[string]string{mark: "yes"}
	var vcn struct {
		ID    string `json:"id"`
		Route string `json:"defaultRouteTableId"`
		State string `json:"lifecycleState"`
	}
	if err := o.call(ctx, http.MethodPost, "/vcns", map[string]any{"compartmentId": o.c.Project, "displayName": mark, "cidrBlocks": []string{"10.77.0.0/16"}, "dnsLabel": mark, "freeformTags": tags}, &vcn); err != nil {
		return "", err
	}
	if err := wait(ctx, "The network", 5*time.Minute, func() (bool, error) {
		if vcn.State == "AVAILABLE" {
			return true, nil
		}
		return false, o.call(ctx, http.MethodGet, "/vcns/"+esc(vcn.ID), nil, &vcn)
	}); err != nil {
		return "", err
	}
	var gw struct {
		ID string `json:"id"`
	}
	if err := o.call(ctx, http.MethodPost, "/internetGateways", map[string]any{"compartmentId": o.c.Project, "vcnId": vcn.ID, "displayName": mark, "isEnabled": true, "freeformTags": tags}, &gw); err != nil {
		return "", err
	}
	if err := o.call(ctx, http.MethodPut, "/routeTables/"+esc(vcn.Route), map[string]any{"routeRules": []map[string]string{{"destination": "0.0.0.0/0", "destinationType": "CIDR_BLOCK", "networkEntityId": gw.ID}}}, nil); err != nil {
		return "", err
	}
	var sub struct {
		ID    string `json:"id"`
		State string `json:"lifecycleState"`
	}
	if err := o.call(ctx, http.MethodPost, "/subnets", map[string]any{"compartmentId": o.c.Project, "vcnId": vcn.ID, "displayName": mark, "cidrBlock": "10.77.0.0/24", "dnsLabel": "default", "freeformTags": tags}, &sub); err != nil {
		return "", err
	}
	err := wait(ctx, "The network", 5*time.Minute, func() (bool, error) {
		if sub.State == "AVAILABLE" {
			return true, nil
		}
		return false, o.call(ctx, http.MethodGet, "/subnets/"+esc(sub.ID), nil, &sub)
	})
	return sub.ID, err
}

func (o *oracle) Create(ctx context.Context, n New, report func(string)) (string, error) {
	body, err := shapeOf(n.Size)
	if err != nil {
		return "", err
	}
	subnet, private := strings.CutPrefix(n.Network, "private:")
	if subnet == "new" {
		report("Making a network…")
		if subnet, err = o.network(ctx); err != nil {
			return "", err
		}
	}
	source := map[string]any{"sourceType": "image", "imageId": n.Image}
	var img struct {
		Tags map[string]string `json:"freeformTags"`
	}
	if err := o.call(ctx, http.MethodGet, "/images/"+esc(n.Image), nil, &img); err != nil {
		return "", err
	}
	if img.Tags["uefi"] == "true" { // a copy from here: Oracle would start it with a BIOS
		body["launchOptions"] = map[string]string{"firmware": "UEFI_64"}
	}
	if n.DiskGiB > 0 {
		source["bootVolumeSizeInGBs"] = max(50, n.DiskGiB)
	}
	meta := map[string]string{"user_data": base64.StdEncoding.EncodeToString([]byte("#cloud-config\nhostname: " + n.Name + "\n"))}
	if n.SSHKey != "" {
		meta["ssh_authorized_keys"] = n.SSHKey
	}
	body["compartmentId"], body["availabilityDomain"], body["displayName"], body["sourceDetails"], body["metadata"], body["freeformTags"] = o.c.Project, n.Region, n.Name, source, meta, map[string]string{mark: "yes"}
	body["createVnicDetails"] = map[string]any{"subnetId": subnet, "assignPublicIp": !private}
	var got struct {
		ID string `json:"id"`
	}
	report("Oracle makes the machine…")
	if err := o.call(ctx, http.MethodPost, "/instances", body, &got); err != nil {
		return "", err
	}
	err = o.state(ctx, got.ID, "RUNNING")
	if err == nil && !n.Start {
		err = o.Power(ctx, got.ID, "shutdown")
	}
	return got.ID, err
}

func (o *oracle) Resize(ctx context.Context, id, size string, report func(string)) error {
	i, err := o.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := i.v.machine(nil).off(); err != nil {
		return err
	}
	body, err := shapeOf(size)
	if err != nil {
		return err
	}
	report("Oracle changes the size…")
	return o.call(ctx, http.MethodPut, "/instances/"+id, body, nil)
}

func (o *oracle) Snapshot(ctx context.Context, id, do, name string) error {
	got, err := o.instance(ctx, id)
	if err != nil {
		return err
	}
	i := got.v
	type part struct {
		ID    string `json:"id"`
		State string `json:"lifecycleState"`
	}
	ready := func(what, at string, p part) error {
		return wait(ctx, what, 2*time.Hour, func() (bool, error) {
			if p.State == "AVAILABLE" {
				return true, nil
			}
			if p.State == "FAULTY" || p.State == "TERMINATED" {
				return false, imports.Sourcef("%s failed", what)
			}
			return false, o.call(ctx, http.MethodGet, at+esc(p.ID), nil, &p)
		})
	}
	if do == "take" {
		boot, err := o.bootVolume(ctx, i)
		if err != nil {
			return err
		}
		var p part
		if err := o.call(ctx, http.MethodPost, "/bootVolumeBackups", map[string]any{"bootVolumeId": boot, "displayName": i.Name + "-" + name, "type": "INCREMENTAL", "freeformTags": map[string]string{mark: id, "name": name}}, &p); err != nil {
			return err
		}
		return ready("The snapshot", "/bootVolumeBackups/", p)
	}
	have, err := o.snapshots(ctx, id)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "delete" {
		return o.call(ctx, http.MethodDelete, "/bootVolumeBackups/"+esc(s.ID), nil, nil)
	}
	if err := i.machine(nil).off(); err != nil {
		return err
	}
	var p part
	if err := o.call(ctx, http.MethodPost, "/bootVolumes", map[string]any{"compartmentId": o.c.Project, "availabilityDomain": i.AD, "displayName": i.Name + "-" + name, "sourceDetails": map[string]string{"type": "bootVolumeBackup", "id": s.ID}}, &p); err != nil {
		return err
	}
	if err := ready("Making a disk of the snapshot", "/bootVolumes/", p); err != nil {
		return err
	}
	err = o.call(ctx, http.MethodPut, "/instances/"+id, map[string]any{"sourceDetails": map[string]any{"sourceType": "bootVolume", "bootVolumeId": p.ID, "isPreserveBootVolumeEnabled": false}}, nil)
	if err != nil {
		_ = o.call(ctx, http.MethodDelete, "/bootVolumes/"+esc(p.ID), nil, nil)
	}
	return err
}

func (o *oracle) Allow(ctx context.Context, id string, r Rule) error {
	if _, err := o.instance(ctx, id); err != nil {
		return err
	}
	vs, err := o.vnics(ctx, id)
	if err != nil {
		return err
	}
	if len(vs[id]) == 0 {
		return imports.Invalidf("The machine has no network adapter.")
	}
	v := vs[id][0]
	group, err := o.ownGroup(ctx, v, id)
	if err != nil {
		return err
	}
	made := group == ""
	if made {
		var sub, g struct {
			ID  string `json:"id"`
			VCN string `json:"vcnId"`
		}
		if err := o.call(ctx, http.MethodGet, "/subnets/"+esc(v.Subnet), nil, &sub); err != nil {
			return err
		}
		if err := o.call(ctx, http.MethodPost, "/networkSecurityGroups", map[string]any{"compartmentId": o.c.Project, "vcnId": sub.VCN, "displayName": mark, "freeformTags": map[string]string{mark: id}}, &g); err != nil {
			return err
		}
		group = g.ID
	}
	if err := o.call(ctx, http.MethodPost, "/networkSecurityGroups/"+esc(group)+"/actions/addSecurityRules", map[string]any{"securityRules": []ocRule{toOracle(r)}}, nil); err != nil || !made {
		return err
	}
	return o.call(ctx, http.MethodPut, "/vnics/"+esc(v.ID), map[string]any{"nsgIds": append(slices.Clone(v.Groups), group)}, nil)
}

func (o *oracle) Revoke(ctx context.Context, id, rule string) error {
	i, err := o.instance(ctx, id)
	if err != nil {
		return err
	}
	vs, err := o.vnics(ctx, id)
	if err != nil {
		return err
	}
	f, err := o.firewall(ctx, i.v, vs[id])
	if err != nil {
		return err
	}
	if _, err := find(f.Rules, rule); err != nil {
		return err
	}
	for _, v := range vs[id] {
		g, err := o.ownGroup(ctx, v, id)
		if err != nil {
			return err
		}
		if g != "" {
			return o.call(ctx, http.MethodPost, "/networkSecurityGroups/"+esc(g)+"/actions/removeSecurityRules", map[string]any{"securityRuleIds": []string{rule}}, nil)
		}
	}
	return missing("this rule")
}

type ocAddress struct {
	ID      string `json:"id"`
	Life    string `json:"lifetime"`
	Private string `json:"-"`
}

// address is the public address of the first adapter; its ID is empty when there is none.
func (o *oracle) address(ctx context.Context, vs []ocVNIC) (ocAddress, error) {
	var a ocAddress
	if len(vs) == 0 {
		return a, imports.Invalidf("The machine has no network adapter.")
	}
	ps, err := ocAll[struct {
		ID    string `json:"id"`
		First bool   `json:"isPrimary"`
	}](ctx, o, o.core("/privateIps?limit=100&vnicId="+url.QueryEscape(vs[0].ID)))
	if err != nil {
		return a, err
	}
	for _, p := range ps {
		if p.First {
			a.Private = p.ID
		}
	}
	err = o.call(ctx, http.MethodPost, "/publicIps/actions/getByPrivateIpId", map[string]string{"privateIpId": a.Private}, &a)
	if notFound(err) {
		err = nil
	}
	return a, err
}

func (o *oracle) Fix(ctx context.Context, id string, on bool) error {
	i, err := o.instance(ctx, id)
	if err != nil {
		return err
	}
	vs, err := o.vnics(ctx, id)
	if err != nil {
		return err
	}
	a, err := o.address(ctx, vs[id])
	if err != nil || (a.Life == "RESERVED") == on {
		return err
	}
	if a.ID != "" { // an address of the other kind cannot be kept: the machine gets a new one
		if err := o.call(ctx, http.MethodDelete, "/publicIps/"+esc(a.ID), nil, nil); err != nil {
			return err
		}
		if err := wait(ctx, "Giving the address back", 5*time.Minute, func() (bool, error) {
			x, err := o.address(ctx, vs[id])
			return x.ID == "", err
		}); err != nil {
			return err
		}
	}
	return o.call(ctx, http.MethodPost, "/publicIps", map[string]any{"compartmentId": o.c.Project, "displayName": i.v.Name, "lifetime": map[bool]string{true: "RESERVED", false: "EPHEMERAL"}[on], "privateIpId": a.Private}, nil)
}

func (o *oracle) Grow(ctx context.Context, _, disk string, gib int64) error {
	at := "/volumes/"
	if strings.Contains(disk, ".bootvolume.") {
		at = "/bootVolumes/"
	}
	return o.call(ctx, http.MethodPut, at+esc(disk), map[string]int64{"sizeInGBs": gib}, nil)
}

func (o *oracle) CopyFrom(_ context.Context, id string) (imports.Cloud, string, error) {
	return o.c, id, plainOnly(id)
}

func (o *oracle) Link(id string) string {
	return "https://cloud.oracle.com/compute/instances/" + esc(id) + "?region=" + url.QueryEscape(o.c.Region)
}
