package clouds

// Amazon EC2. The account's region is where new machines go first; machines of every region the
// account has switched on are shown.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/onurbaydas/virtomir/internal/imports"
)

type aws struct {
	base
	types  kept[map[string]awsType]
	prices kept[map[string]float64]

	mu    sync.Mutex
	used  []string  // regions with machines
	since time.Time // when all regions were last looked at
}

type awsType struct {
	Name string   `xml:"instanceType"`
	CPUs int      `xml:"vCpuInfo>defaultVCpus"`
	MiB  int64    `xml:"memoryInfo>sizeInMiB"`
	Arch []string `xml:"processorInfo>supportedArchitectures>item"`
	GPUs []struct {
		Name string `xml:"name"`
	} `xml:"gpuInfo>gpus>item"`
}

type awsTag struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

func tag(ts []awsTag, key string) string {
	for _, t := range ts {
		if t.Key == key {
			return t.Value
		}
	}
	return ""
}

type awsInstance struct {
	ID       string    `xml:"instanceId" json:"instanceId"`
	Image    string    `xml:"imageId" json:"imageId"`
	State    string    `xml:"instanceState>name" json:"state"`
	Type     string    `xml:"instanceType" json:"instanceType"`
	Launch   time.Time `xml:"launchTime" json:"launchTime"`
	Zone     string    `xml:"placement>availabilityZone" json:"availabilityZone"`
	Platform string    `xml:"platformDetails" json:"platform"`
	Arch     string    `xml:"architecture" json:"architecture"`
	Public   string    `xml:"ipAddress" json:"publicIp,omitempty"`
	Private  string    `xml:"privateIpAddress" json:"privateIp,omitempty"`
	V6       string    `xml:"ipv6Address" json:"ipv6,omitempty"`
	VPC      string    `xml:"vpcId" json:"vpcId,omitempty"`
	Root     string    `xml:"rootDeviceName" json:"rootDevice"`
	Cores    int       `xml:"cpuOptions>coreCount" json:"cores"`
	Threads  int       `xml:"cpuOptions>threadsPerCore" json:"threadsPerCore"`
	Spot     string    `xml:"instanceLifecycle" json:"lifecycle,omitempty"`
	Tags     []awsTag  `xml:"tagSet>item" json:"tags"`
	Volumes  []struct {
		Device string `xml:"deviceName" json:"device"`
		ID     string `xml:"ebs>volumeId" json:"volumeId"`
	} `xml:"blockDeviceMapping>item" json:"volumes"`
	NICs []struct {
		ID     string `xml:"networkInterfaceId" json:"networkInterfaceId"`
		MAC    string `xml:"macAddress" json:"mac"`
		Subnet string `xml:"subnetId" json:"subnetId"`
		Owner  string `xml:"association>ipOwnerId" json:"publicIpOwner,omitempty"`
		Groups []struct {
			ID   string `xml:"groupId" json:"groupId"`
			Name string `xml:"groupName" json:"groupName"`
		} `xml:"groupSet>item" json:"securityGroups"`
	} `xml:"networkInterfaceSet>item" json:"networkInterfaces"`
}

type awsVolume struct {
	ID       string `xml:"volumeId"`
	GiB      int64  `xml:"size"`
	Type     string `xml:"volumeType"`
	Attached []struct {
		Instance string `xml:"instanceId"`
	} `xml:"attachmentSet>item"`
}

func filter(q url.Values, i int, name string, values ...string) {
	q.Set(fmt.Sprintf("Filter.%d.Name", i), name)
	for n, v := range values {
		q.Set(fmt.Sprintf("Filter.%d.Value.%d", i, n+1), v)
	}
}

// awsAll reads every page; one gives the items and the token of the next.
func awsAll[T, A any](ctx context.Context, a *aws, region, action string, q url.Values, one func(*A) ([]T, string)) ([]T, error) {
	var all []T
	if q == nil {
		q = url.Values{}
	}
	for {
		var got A
		if err := a.EC2(ctx, region, action, q, &got); err != nil {
			return nil, err
		}
		part, next := one(&got)
		if all = append(all, part...); next == "" {
			return all, nil
		}
		q.Set("NextToken", next)
	}
}

type awsReservations struct {
	Next  string `xml:"nextToken"`
	Items []struct {
		Instances []awsInstance `xml:"instancesSet>item"`
	} `xml:"reservationSet>item"`
}

func (r *awsReservations) all() (out []awsInstance, next string) {
	for _, x := range r.Items {
		out = append(out, x.Instances...)
	}
	return out, r.Next
}

func (a *aws) Check(ctx context.Context) error {
	return a.EC2(ctx, "", "DescribeInstances", url.Values{"MaxResults": {"5"}}, nil)
}

func (a *aws) regionNames(ctx context.Context) ([]string, error) {
	var got struct {
		Names []string `xml:"regionInfo>item>regionName"`
	}
	err := a.EC2(ctx, "", "DescribeRegions", nil, &got)
	return got.Names, err
}

// instances of the regions that have some. The others are looked at every ten minutes.
func (a *aws) instances(ctx context.Context) (map[string][]awsInstance, error) {
	a.mu.Lock()
	regions, fresh := slices.Clone(a.used), time.Since(a.since) < 10*time.Minute
	a.mu.Unlock()
	if !fresh {
		var err error
		if regions, err = a.regionNames(ctx); err != nil {
			regions = []string{a.c.Region} // the account may not list them
		}
	}
	if !slices.Contains(regions, a.c.Region) {
		regions = append(regions, a.c.Region)
	}
	var mu sync.Mutex
	out := map[string][]awsInstance{}
	g, up := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for _, r := range regions {
		g.Go(func() error {
			is, err := awsAll(up, a, r, "DescribeInstances", nil, (*awsReservations).all)
			if err != nil {
				if r != a.c.Region && imports.StatusOf(err) == 403 { // a policy for some regions only
					return nil
				}
				return err
			}
			is = slices.DeleteFunc(is, func(i awsInstance) bool { return i.State == "terminated" || i.State == "shutting-down" })
			if len(is) > 0 {
				mu.Lock()
				out[r] = is
				mu.Unlock()
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.used = sortedKeys(out)
	if !fresh {
		a.since = time.Now()
	}
	a.mu.Unlock()
	return out, nil
}

func (a *aws) typesOf(ctx context.Context, region string) (map[string]awsType, error) {
	return a.types.get(ctx, region, func(ctx context.Context) (map[string]awsType, error) {
		type answer struct {
			Next  string    `xml:"nextToken"`
			Types []awsType `xml:"instanceTypeSet>item"`
		}
		ts, err := awsAll(ctx, a, region, "DescribeInstanceTypes", url.Values{"MaxResults": {"100"}}, func(x *answer) ([]awsType, string) { return x.Types, x.Next })
		out := map[string]awsType{}
		for _, t := range ts {
			out[t.Name] = t
		}
		return out, err
	})
}

// awsAddress is what a public IPv4 address costs an hour, everywhere.
const awsAddress = 0.005

// priceList is what the sizes ("m7i.large", USD an hour) and volumes ("gp3", USD a GiB and
// month) of a region cost; empty when the account may not read prices.
func (a *aws) priceList(ctx context.Context, region string) map[string]float64 {
	return a.prices.maybe(ctx, region, func(ctx context.Context) (map[string]float64, error) {
		out := map[string]float64{}
		type f struct{ Type, Field, Value string }
		term := func(k, v string) f { return f{"TERM_MATCH", k, v} }
		read := func(key string, fs ...f) error {
			for next := ""; ; {
				var got struct {
					Prices []string `json:"PriceList"`
					Next   string   `json:"NextToken"`
				}
				body := map[string]any{"ServiceCode": "AmazonEC2", "Filters": append(fs, term("regionCode", region)), "FormatVersion": "aws_v1", "MaxResults": 100}
				if next != "" {
					body["NextToken"] = next
				}
				if err := a.AWSPrices(ctx, body, &got); err != nil {
					return err
				}
				for _, p := range got.Prices {
					name, usd := awsPrice(p, key)
					if name != "" && usd > 0 {
						out[name] = usd
					}
				}
				if next = got.Next; next == "" {
					return nil
				}
			}
		}
		if err := read("instanceType", term("operatingSystem", "Linux"), term("tenancy", "Shared"), term("preInstalledSw", "NA"), term("capacitystatus", "Used"), term("licenseModel", "No License required")); err != nil {
			return nil, err
		}
		return out, read("volumeApiName", term("productFamily", "Storage"))
	})
}

// awsPrice reads one product: attribute key's value and the first price on demand.
func awsPrice(text, key string) (string, float64) {
	var p struct {
		Product struct {
			Attributes map[string]string `json:"attributes"`
		} `json:"product"`
		Terms struct {
			OnDemand map[string]struct {
				Dimensions map[string]struct {
					Price map[string]string `json:"pricePerUnit"`
				} `json:"priceDimensions"`
			} `json:"OnDemand"`
		} `json:"terms"`
	}
	if json.Unmarshal([]byte(text), &p) != nil {
		return "", 0
	}
	for _, t := range p.Terms.OnDemand {
		for _, d := range t.Dimensions {
			return p.Product.Attributes[key], number(d.Price["USD"])
		}
	}
	return "", 0
}

func (i awsInstance) name() string {
	if n := tag(i.Tags, "Name"); n != "" {
		return n
	}
	return i.ID
}

func (i awsInstance) machine(region string, types map[string]awsType, prices map[string]float64, vols []awsVolume) Machine {
	t := types[i.Type]
	m := Machine{ID: region + "~" + i.ID, Name: i.name(), Size: i.Type, VCPUs: i.Cores * max(1, i.Threads), MemoryMiB: t.MiB, Image: i.Platform, Region: region, Created: i.Launch, Currency: "USD", Addresses: []string{},
		State: map[string]string{"pending": "starting", "running": "running", "stopping": "running", "stopped": "stopped"}[i.State]}
	if m.State == "" {
		m.State = "unknown"
	}
	if m.VCPUs == 0 {
		m.VCPUs = t.CPUs
	}
	for _, x := range []string{i.Public, i.V6, i.Private} {
		if x != "" {
			m.Addresses = append(m.Addresses, x)
		}
	}
	// Windows and spot machines have other prices.
	if h := prices[i.Type]; h > 0 && i.Spot == "" && !strings.Contains(i.Platform, "Windows") {
		m.Monthly = h * 730
		if i.Public != "" {
			m.Monthly += awsAddress * 730
		}
		for _, v := range vols {
			if len(v.Attached) > 0 && v.Attached[0].Instance == i.ID {
				m.Monthly += float64(v.GiB) * prices[v.Type]
			}
		}
		m.Monthly = round(m.Monthly)
	}
	return m
}

type awsVolumes struct {
	Next  string      `xml:"nextToken"`
	Items []awsVolume `xml:"volumeSet>item"`
}

func (a *aws) Machines(ctx context.Context) ([]Machine, error) {
	all, err := a.instances(ctx)
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, r := range sortedKeys(all) {
		types, _ := a.typesOf(ctx, r)
		vols, _ := awsAll(ctx, a, r, "DescribeVolumes", nil, func(x *awsVolumes) ([]awsVolume, string) { return x.Items, x.Next })
		prices := a.priceList(ctx, r)
		for _, i := range all[r] {
			out = append(out, i.machine(r, types, prices, vols))
		}
	}
	return out, nil
}

func (a *aws) instance(ctx context.Context, id string) (string, awsInstance, error) {
	region, name, err := split(id)
	if err != nil {
		return "", awsInstance{}, err
	}
	var got awsReservations
	err = a.EC2(ctx, region, "DescribeInstances", url.Values{"InstanceId.1": {name}}, &got)
	if notFound(err) {
		return region, awsInstance{}, noMachine()
	}
	if err != nil {
		return region, awsInstance{}, err
	}
	is, _ := got.all()
	if len(is) == 0 || is[0].State == "terminated" {
		return region, awsInstance{}, noMachine()
	}
	return region, is[0], nil
}

func (i awsInstance) groups() (out []string) {
	for _, n := range i.NICs {
		for _, g := range n.Groups {
			if !slices.Contains(out, g.ID) {
				out = append(out, g.ID)
			}
		}
	}
	return out
}

func (i awsInstance) ownGroup() string {
	for _, n := range i.NICs {
		for _, g := range n.Groups {
			if g.Name == mark+"-"+i.ID || strings.HasPrefix(g.Name, mark+"-new-") {
				return g.ID
			}
		}
	}
	return ""
}

func (a *aws) firewall(ctx context.Context, region string, i awsInstance) (*Firewall, error) {
	gs := i.groups()
	f := &Firewall{On: true, Rules: []Rule{}}
	if len(gs) == 0 {
		return f, nil
	}
	q := url.Values{}
	filter(q, 1, "group-id", gs...)
	type rule struct {
		ID       string `xml:"securityGroupRuleId"`
		Group    string `xml:"groupId"`
		Out      bool   `xml:"isEgress"`
		Protocol string `xml:"ipProtocol"`
		From     int    `xml:"fromPort"`
		To       int    `xml:"toPort"`
		V4       string `xml:"cidrIpv4"`
		V6       string `xml:"cidrIpv6"`
		Other    string `xml:"referencedGroupInfo>groupId"`
		List     string `xml:"prefixListId"`
		Note     string `xml:"description"`
	}
	type answer struct {
		Next  string `xml:"nextToken"`
		Rules []rule `xml:"securityGroupRuleSet>item"`
	}
	rs, err := awsAll(ctx, a, region, "DescribeSecurityGroupRules", q, func(x *answer) ([]rule, string) { return x.Rules, x.Next })
	if err != nil {
		return nil, err
	}
	var used struct {
		NICs []struct {
			ID     string   `xml:"networkInterfaceId"`
			Groups []string `xml:"groupSet>item>groupId"`
		} `xml:"networkInterfaceSet>item"`
	}
	q = url.Values{}
	filter(q, 1, "group-id", gs...)
	if err := a.EC2(ctx, region, "DescribeNetworkInterfaces", q, &used); err != nil {
		return nil, err
	}
	shared := func(group string) bool {
		n := 0
		for _, x := range used.NICs {
			if slices.Contains(x.Groups, group) {
				n++
			}
		}
		return n > len(i.NICs)
	}
	for _, r := range rs {
		if r.Out {
			continue
		}
		x := Rule{ID: r.ID, Protocol: r.Protocol, Source: r.V4 + r.V6, Note: r.Note, Shared: shared(r.Group)}
		switch r.Protocol {
		case "-1":
			x.Protocol = "any"
		case "icmpv6":
			x.Protocol = "icmp"
		case "tcp", "udp":
			x.Ports = span(r.From, r.To)
		}
		if x.Source == "" {
			x.Source = r.Other + r.List
		}
		f.Rules = append(f.Rules, x)
	}
	return f, nil
}

func (a *aws) snapshots(ctx context.Context, region, instance string) ([]Snapshot, error) {
	q := url.Values{"Owner.1": {"self"}}
	filter(q, 1, "tag:"+mark, instance)
	type snap struct {
		ID    string    `xml:"snapshotId"`
		Start time.Time `xml:"startTime"`
		Tags  []awsTag  `xml:"tagSet>item"`
	}
	type answer struct {
		Next  string `xml:"nextToken"`
		Items []snap `xml:"snapshotSet>item"`
	}
	ss, err := awsAll(ctx, a, region, "DescribeSnapshots", q, func(x *answer) ([]snap, string) { return x.Items, x.Next })
	out := []Snapshot{}
	for _, s := range ss {
		out = append(out, Snapshot{s.ID, tag(s.Tags, "Name"), s.Start})
	}
	return out, err
}

func (i awsInstance) rootVolume() string {
	for _, v := range i.Volumes {
		if v.Device == i.Root {
			return v.ID
		}
	}
	return ""
}

func (a *aws) Machine(ctx context.Context, id string) (Detail, error) {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	q := url.Values{}
	filter(q, 1, "attachment.instance-id", i.ID)
	vols, err := awsAll(ctx, a, region, "DescribeVolumes", q, func(x *awsVolumes) ([]awsVolume, string) { return x.Items, x.Next })
	if err != nil {
		return Detail{}, err
	}
	types, _ := a.typesOf(ctx, region)
	d := Detail{Machine: i.machine(region, types, a.priceList(ctx, region), vols), Raw: i, Disks: []Disk{}, NICs: []NIC{}}
	for _, v := range i.Volumes {
		x := Disk{ID: v.ID, Name: v.Device, Boot: v.Device == i.Root}
		for _, o := range vols {
			if o.ID == v.ID {
				x.GiB = o.GiB
			}
		}
		d.Disks = append(d.Disks, x)
	}
	for n, x := range i.NICs {
		d.NICs = append(d.NICs, NIC{Name: fmt.Sprintf("eth%d", n), Network: x.Subnet, MAC: x.MAC})
		d.Fixed = d.Fixed || x.Owner != "" && x.Owner != "amazon"
	}
	if d.Snapshots, err = a.snapshots(ctx, region, i.ID); err != nil {
		return d, err
	}
	d.Firewall, _ = a.firewall(ctx, region, i)
	return d, nil
}

func (a *aws) state(ctx context.Context, id, want string) error {
	return wait(ctx, "The machine", 20*time.Minute, func() (bool, error) {
		_, i, err := a.instance(ctx, id)
		return i.State == want, err
	})
}

func (a *aws) Power(ctx context.Context, id, action string) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	q := url.Values{"InstanceId.1": {i.ID}}
	switch action {
	case "start":
		if err := a.EC2(ctx, region, "StartInstances", q, nil); err != nil {
			return err
		}
		return a.state(ctx, id, "running")
	case "reboot":
		return a.EC2(ctx, region, "RebootInstances", q, nil)
	case "poweroff":
		q.Set("Force", "true")
	}
	if err := a.EC2(ctx, region, "StopInstances", q, nil); err != nil {
		return err
	}
	return a.state(ctx, id, "stopped")
}

func (a *aws) Delete(ctx context.Context, id string) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := a.EC2(ctx, region, "TerminateInstances", url.Values{"InstanceId.1": {i.ID}}, nil); err != nil {
		return err
	}
	own := i.ownGroup()
	if own == "" {
		return nil
	}
	// Its firewall can go when the machine has let go of it.
	return wait(ctx, "Deleting the machine's firewall", 10*time.Minute, func() (bool, error) {
		err := a.EC2(ctx, region, "DeleteSecurityGroup", url.Values{"GroupId": {own}}, nil)
		if err != nil && !notFound(err) && strings.Contains(err.Error(), "DependencyViolation") {
			return false, nil
		}
		return true, nil
	})
}

var awsRegions = map[string]string{"us-east-1": "N. Virginia", "us-east-2": "Ohio", "us-west-1": "N. California", "us-west-2": "Oregon", "ca-central-1": "Canada", "sa-east-1": "São Paulo", "eu-central-1": "Frankfurt", "eu-central-2": "Zurich",
	"eu-west-1": "Ireland", "eu-west-2": "London", "eu-west-3": "Paris", "eu-north-1": "Stockholm", "eu-south-1": "Milan", "eu-south-2": "Spain", "me-south-1": "Bahrain", "me-central-1": "UAE", "il-central-1": "Tel Aviv", "af-south-1": "Cape Town",
	"ap-south-1": "Mumbai", "ap-south-2": "Hyderabad", "ap-southeast-1": "Singapore", "ap-southeast-2": "Sydney", "ap-southeast-3": "Jakarta", "ap-northeast-1": "Tokyo", "ap-northeast-2": "Seoul", "ap-northeast-3": "Osaka", "ap-east-1": "Hong Kong"}

func (a *aws) Regions(ctx context.Context) ([]Choice, error) {
	rs, err := a.regionNames(ctx)
	if err != nil {
		rs = []string{a.c.Region}
	}
	var out []Choice
	for _, r := range rs {
		c := Choice{ID: r, Name: r}
		if n := awsRegions[r]; n != "" {
			c.Name = n + " (" + r + ")"
		}
		out = append(out, c)
	}
	return regionFirst(out, a.c.Region), nil
}

// The images offered: the newest of each, from those who make them.
var awsImages = []struct{ name, owner, pattern, arch string }{
	{"Debian 13", "136693071363", "debian-13-amd64-*", ""},
	{"Debian 12", "136693071363", "debian-12-amd64-*", ""},
	{"Ubuntu 26.04 LTS", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-amd64-server-*", ""},
	{"Ubuntu 24.04 LTS", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-amd64-server-*", ""},
	{"Ubuntu 22.04 LTS", "099720109477", "ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-amd64-server-*", ""},
	{"Amazon Linux 2023", "137112412989", "al2023-ami-2023.*-x86_64", ""},
	{"Debian 13 · ARM", "136693071363", "debian-13-arm64-*", "arm64"},
	{"Ubuntu 26.04 LTS · ARM", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-arm64-server-*", "arm64"},
	{"Ubuntu 24.04 LTS · ARM", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-arm64-server-*", "arm64"},
	{"Amazon Linux 2023 · ARM", "137112412989", "al2023-ami-2023.*-arm64", "arm64"},
}

type awsImage struct {
	ID      string `xml:"imageId"`
	Name    string `xml:"name"`
	Created string `xml:"creationDate"`
	Arch    string `xml:"architecture"`
	Owner   string `xml:"imageOwnerId"`
	Root    string `xml:"rootDeviceName"`
	State   string `xml:"imageState"`
}

type awsImageList struct {
	Next  string     `xml:"nextToken"`
	Items []awsImage `xml:"imagesSet>item"`
}

func (l *awsImageList) all() ([]awsImage, string) { return l.Items, l.Next }

func (a *aws) Offer(ctx context.Context, region string) (Offer, error) {
	ctx = patiently(ctx)
	o := Offer{Currency: "USD", Disk: true, MinDisk: 8}
	types, err := a.typesOf(ctx, region)
	if err != nil {
		return o, err
	}
	prices := a.priceList(ctx, region)
	for _, t := range types {
		if len(t.GPUs) > 0 || strings.Contains(t.Name, "metal") || strings.HasPrefix(t.Name, "mac") || len(prices) > 0 && prices[t.Name] == 0 {
			continue
		}
		s := Size{Name: t.Name, VCPUs: t.CPUs, MemoryMiB: t.MiB, Arch: "x86_64", Monthly: month(prices[t.Name])}
		if slices.Contains(t.Arch, "arm64") {
			s.Arch = "arm64"
		} else if !slices.Contains(t.Arch, "x86_64") {
			continue
		}
		o.Sizes = append(o.Sizes, s)
	}
	q := url.Values{}
	var names []string
	var owners []string
	for _, i := range awsImages {
		names = append(names, i.pattern)
		if !slices.Contains(owners, i.owner) {
			owners = append(owners, i.owner)
			q.Set("Owner."+strconv.Itoa(len(owners)), i.owner)
		}
	}
	filter(q, 1, "name", names...)
	filter(q, 2, "state", "available")
	is, err := awsAll(ctx, a, region, "DescribeImages", q, (*awsImageList).all)
	if err != nil {
		return o, err
	}
	for _, w := range awsImages {
		var best awsImage
		for _, i := range is {
			if ok, _ := path.Match(strings.ReplaceAll(w.pattern, "/", "|"), strings.ReplaceAll(i.Name, "/", "|")); ok && i.Owner == w.owner && i.Created > best.Created {
				best = i
			}
		}
		if best.ID != "" {
			o.Images = append(o.Images, Choice{ID: best.ID, Name: w.name, Arch: arch(w.arch)})
		}
	}
	own, err := awsAll(ctx, a, region, "DescribeImages", url.Values{"Owner.1": {"self"}}, (*awsImageList).all)
	if err != nil {
		return o, err
	}
	for _, i := range own {
		if i.State == "available" {
			o.Images = append(o.Images, Choice{ID: i.ID, Name: i.Name + " (own image)", Arch: arch(i.Arch)})
		}
	}
	type subnet struct {
		ID      string   `xml:"subnetId"`
		VPC     string   `xml:"vpcId"`
		CIDR    string   `xml:"cidrBlock"`
		Zone    string   `xml:"availabilityZone"`
		Default bool     `xml:"defaultForAz"`
		Tags    []awsTag `xml:"tagSet>item"`
	}
	type answer struct {
		Next  string   `xml:"nextToken"`
		Items []subnet `xml:"subnetSet>item"`
	}
	subs, err := awsAll(ctx, a, region, "DescribeSubnets", nil, func(x *answer) ([]subnet, string) { return x.Items, x.Next })
	if err != nil {
		return o, err
	}
	slices.SortFunc(subs, func(x, y subnet) int {
		if x.Default != y.Default {
			return map[bool]int{true: -1, false: 1}[x.Default]
		}
		return strings.Compare(x.Zone+x.ID, y.Zone+y.ID)
	})
	for _, s := range subs {
		name := tag(s.Tags, "Name")
		if s.Default {
			name = "Default"
		}
		if name == "" {
			name = s.ID
		}
		o.Networks = append(o.Networks, Choice{ID: s.ID, Name: fmt.Sprintf("%s · %s · %s", name, s.Zone, s.CIDR)})
	}
	if len(o.Networks) == 0 {
		o.Missing = "This region has no network: make its default VPC in the AWS console first."
	}
	return o, nil
}

func awsTags(q url.Values, i int, kind string, tags ...string) {
	p := fmt.Sprintf("TagSpecification.%d.", i)
	q.Set(p+"ResourceType", kind)
	for n := 0; n+1 < len(tags); n += 2 {
		q.Set(fmt.Sprintf("%sTag.%d.Key", p, n/2+1), tags[n])
		q.Set(fmt.Sprintf("%sTag.%d.Value", p, n/2+1), tags[n+1])
	}
}

func (a *aws) newGroup(ctx context.Context, region, vpc, name string) (string, error) {
	q := url.Values{"GroupName": {name}, "GroupDescription": {"Made by VirtoMir for one machine"}, "VpcId": {vpc}}
	awsTags(q, 1, "security-group", mark, "yes")
	var got struct {
		ID string `xml:"groupId"`
	}
	err := a.EC2(ctx, region, "CreateSecurityGroup", q, &got)
	return got.ID, err
}

func (a *aws) authorise(ctx context.Context, region, group string, r Rule) error {
	q := url.Values{"GroupId": {group}, "IpPermissions.1.IpProtocol": {r.Protocol}}
	from, to, _ := ports(r.Ports)
	if r.Protocol == "icmp" {
		if from, to = -1, -1; v6(r.Source) {
			q.Set("IpPermissions.1.IpProtocol", "icmpv6")
		}
	}
	q.Set("IpPermissions.1.FromPort", strconv.Itoa(from))
	q.Set("IpPermissions.1.ToPort", strconv.Itoa(to))
	if v6(r.Source) {
		q.Set("IpPermissions.1.Ipv6Ranges.1.CidrIpv6", r.Source)
	} else {
		q.Set("IpPermissions.1.IpRanges.1.CidrIp", r.Source)
	}
	return a.EC2(ctx, region, "AuthorizeSecurityGroupIngress", q, nil)
}

func (a *aws) Create(ctx context.Context, n New, report func(string)) (string, error) {
	var net struct {
		VPC string `xml:"subnetSet>item>vpcId"`
	}
	if err := a.EC2(ctx, n.Region, "DescribeSubnets", url.Values{"SubnetId.1": {n.Network}}, &net); err != nil {
		return "", err
	}
	var img awsImageList
	if err := a.EC2(ctx, n.Region, "DescribeImages", url.Values{"ImageId.1": {n.Image}}, &img); err != nil {
		return "", err
	}
	if len(img.Items) == 0 {
		return "", imports.Invalidf("Choose the image from the list.")
	}
	report("Making its firewall…")
	token := fmt.Sprintf("%s-%d", n.Name, time.Now().UnixNano())
	group, err := a.newGroup(ctx, n.Region, net.VPC, mark+"-new-"+token)
	if err != nil {
		return "", err
	}
	undo := func(err error) (string, error) {
		_ = a.EC2(context.WithoutCancel(ctx), n.Region, "DeleteSecurityGroup", url.Values{"GroupId": {group}}, nil)
		return "", err
	}
	if err := a.authorise(ctx, n.Region, group, Rule{Protocol: "tcp", Ports: "22", Source: "0.0.0.0/0"}); err != nil {
		return undo(err)
	}
	q := url.Values{"ImageId": {n.Image}, "InstanceType": {n.Size}, "MinCount": {"1"}, "MaxCount": {"1"}, "ClientToken": {token[max(0, len(token)-64):]},
		"NetworkInterface.1.DeviceIndex": {"0"}, "NetworkInterface.1.SubnetId": {n.Network}, "NetworkInterface.1.AssociatePublicIpAddress": {"true"}, "NetworkInterface.1.SecurityGroupId.1": {group},
		"BlockDeviceMapping.1.DeviceName": {img.Items[0].Root}, "BlockDeviceMapping.1.Ebs.VolumeType": {"gp3"}, "BlockDeviceMapping.1.Ebs.DeleteOnTermination": {"true"},
		"MetadataOptions.HttpTokens": {"required"}}
	if n.DiskGiB > 0 {
		q.Set("BlockDeviceMapping.1.Ebs.VolumeSize", strconv.FormatInt(n.DiskGiB, 10))
	}
	if n.SSHKey != "" {
		q.Set("UserData", base64.StdEncoding.EncodeToString([]byte("#cloud-config\nhostname: "+n.Name+"\nssh_authorized_keys:\n  - "+n.SSHKey+"\n")))
	}
	awsTags(q, 1, "instance", "Name", n.Name, mark, "yes")
	awsTags(q, 2, "volume", "Name", n.Name, mark, "yes")
	var got struct {
		ID string `xml:"instancesSet>item>instanceId"`
	}
	report("AWS makes the machine…")
	if err := a.EC2(ctx, n.Region, "RunInstances", q, &got); err != nil {
		return undo(err)
	}
	a.mu.Lock()
	if !slices.Contains(a.used, n.Region) {
		a.used = append(a.used, n.Region)
	}
	a.mu.Unlock()
	id := n.Region + "~" + got.ID
	err = wait(ctx, "The machine", 15*time.Minute, func() (bool, error) {
		_, i, err := a.instance(ctx, id)
		if _, ok := err.(*gone); ok { //nolint:errorlint // instance returns it bare; AWS needs a moment to know its new machine
			return false, nil
		}
		return i.State == "running", err
	})
	if err == nil && !n.Start {
		err = a.Power(ctx, id, "shutdown")
	}
	return id, err
}

func (a *aws) Resize(ctx context.Context, id, size string, report func(string)) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	if err := i.machine(region, nil, nil, nil).off(); err != nil {
		return err
	}
	report("AWS changes the size…")
	return a.EC2(ctx, region, "ModifyInstanceAttribute", url.Values{"InstanceId": {i.ID}, "InstanceType.Value": {size}}, nil)
}

func (a *aws) Snapshot(ctx context.Context, id, do, name string) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	if do == "take" {
		root := i.rootVolume()
		if root == "" {
			return imports.Invalidf("This machine has no EBS volume to boot from; it cannot have snapshots.")
		}
		q := url.Values{"VolumeId": {root}, "Description": {"Made by VirtoMir of " + i.name()}}
		awsTags(q, 1, "snapshot", "Name", name, mark, i.ID)
		return a.EC2(ctx, region, "CreateSnapshot", q, nil)
	}
	have, err := a.snapshots(ctx, region, i.ID)
	if err != nil {
		return err
	}
	s, err := snapshot(have, name)
	if err != nil {
		return err
	}
	if do == "delete" {
		return a.EC2(ctx, region, "DeleteSnapshot", url.Values{"SnapshotId": {s.ID}}, nil)
	}
	if i.State != "running" {
		return imports.Invalidf("AWS replaces the disk of a running machine only: start %s first; it restarts with the snapshot.", i.name())
	}
	var got struct {
		ID    string `xml:"replaceRootVolumeTask>replaceRootVolumeTaskId"`
		State string `xml:"replaceRootVolumeTask>taskState"`
	}
	if err := a.EC2(ctx, region, "CreateReplaceRootVolumeTask", url.Values{"InstanceId": {i.ID}, "SnapshotId": {s.ID}, "DeleteReplacedRootVolume": {"true"}}, &got); err != nil {
		return err
	}
	return wait(ctx, "The snapshot", time.Hour, func() (bool, error) {
		switch got.State {
		case "succeeded":
			return true, nil
		case "failed", "failed-detached", "failing":
			return false, imports.Sourcef("AWS could not put the snapshot back.")
		}
		var now struct {
			State string `xml:"replaceRootVolumeTaskSet>item>taskState"`
		}
		err := a.EC2(ctx, region, "DescribeReplaceRootVolumeTasks", url.Values{"ReplaceRootVolumeTaskId.1": {got.ID}}, &now)
		got.State = now.State
		return false, err
	})
}

func (a *aws) Allow(ctx context.Context, id string, r Rule) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	if g := i.ownGroup(); g != "" {
		return a.authorise(ctx, region, g, r)
	}
	if len(i.NICs) == 0 {
		return imports.Invalidf("The machine has no network interface.")
	}
	g, err := a.newGroup(ctx, region, i.VPC, mark+"-"+i.ID)
	if err != nil {
		return err
	}
	if err = a.authorise(ctx, region, g, r); err == nil {
		q := url.Values{"NetworkInterfaceId": {i.NICs[0].ID}, "SecurityGroupId.1": {g}}
		for n, x := range i.NICs[0].Groups {
			q.Set(fmt.Sprintf("SecurityGroupId.%d", n+2), x.ID)
		}
		err = a.EC2(ctx, region, "ModifyNetworkInterfaceAttribute", q, nil)
	}
	if err != nil {
		_ = a.EC2(ctx, region, "DeleteSecurityGroup", url.Values{"GroupId": {g}}, nil)
	}
	return err
}

func (a *aws) Revoke(ctx context.Context, id, rule string) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	f, err := a.firewall(ctx, region, i)
	if err != nil {
		return err
	}
	if _, err := find(f.Rules, rule); err != nil {
		return err
	}
	for _, g := range i.groups() { // the group is not in the rule
		if err = a.EC2(ctx, region, "RevokeSecurityGroupIngress", url.Values{"GroupId": {g}, "SecurityGroupRuleId.1": {rule}}, nil); err == nil {
			return nil
		}
	}
	return err
}

func (a *aws) Fix(ctx context.Context, id string, on bool) error {
	region, i, err := a.instance(ctx, id)
	if err != nil {
		return err
	}
	if on {
		q := url.Values{"Domain": {"vpc"}}
		awsTags(q, 1, "elastic-ip", "Name", i.name(), mark, i.ID)
		var got struct {
			ID string `xml:"allocationId"`
		}
		if err := a.EC2(ctx, region, "AllocateAddress", q, &got); err != nil {
			return err
		}
		err := a.EC2(ctx, region, "AssociateAddress", url.Values{"AllocationId": {got.ID}, "InstanceId": {i.ID}}, nil)
		if err != nil { // it would cost without being of use
			_ = a.EC2(ctx, region, "ReleaseAddress", url.Values{"AllocationId": {got.ID}}, nil)
		}
		return err
	}
	q := url.Values{}
	filter(q, 1, "instance-id", i.ID)
	var have struct {
		Items []struct {
			ID   string `xml:"allocationId"`
			With string `xml:"associationId"`
		} `xml:"addressesSet>item"`
	}
	if err := a.EC2(ctx, region, "DescribeAddresses", q, &have); err != nil {
		return err
	}
	for _, x := range have.Items {
		if err := a.EC2(ctx, region, "DisassociateAddress", url.Values{"AssociationId": {x.With}}, nil); err != nil {
			return err
		}
		if err := a.EC2(ctx, region, "ReleaseAddress", url.Values{"AllocationId": {x.ID}}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (a *aws) Grow(ctx context.Context, id, disk string, gib int64) error {
	region, _, err := split(id)
	if err != nil {
		return err
	}
	return a.EC2(ctx, region, "ModifyVolume", url.Values{"VolumeId": {disk}, "Size": {strconv.FormatInt(gib, 10)}}, nil)
}

func (a *aws) CopyFrom(_ context.Context, id string) (imports.Cloud, string, error) {
	region, name, err := split(id)
	c := a.c
	c.Region = region
	return c, name, err
}

func (a *aws) Link(id string) string {
	region, name, _ := split(id)
	return "https://" + region + ".console.aws.amazon.com/ec2/home?region=" + region + "#InstanceDetails:instanceId=" + name
}
