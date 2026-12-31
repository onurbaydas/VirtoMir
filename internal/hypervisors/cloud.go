package hypervisors

// Cloud accounts as platforms (ADR-0089): every account of internal/imports shows its machines
// here, driven by internal/clouds.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

// Firewaller lets a machine's cloud let something in.
type Firewaller interface {
	Allow(ctx context.Context, id string, r clouds.Rule) error
	Revoke(ctx context.Context, id, rule string) error
}

// Addresser gives a machine a public address that stays, and takes it back.
type Addresser interface {
	FixAddress(ctx context.Context, id string, on bool) error
}

// Regioner has other options in every region (Options.Groups).
type Regioner interface {
	RegionOptions(ctx context.Context, region string) (Options, error)
}

// Slow says that its changes may take longer than somebody waits for a page.
type Slow interface{ slow() }

// IsSlow asks for Slow.
func IsSlow(h Hypervisor) bool { _, ok := h.(Slow); return ok }

type cloud struct {
	id   string
	c    imports.Cloud
	p    clouds.Provider
	mu   sync.Mutex
	last []Machine
	at   time.Time
	busy chan struct{} // one look at a time
}

// cloudFresh is how old a list of machines may be: clouds count requests.
const cloudFresh = 50 * time.Second

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// CloudID is how the API calls an account.
func CloudID(c imports.Cloud) string {
	s := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(c.Name), "-"), "-")
	if s == "" {
		s = fmt.Sprintf("%x", c.Name)
	}
	return c.Kind + "@" + strings.Trim(s[:min(42, len(s))], "-")
}

func newCloud(c imports.Cloud) (*cloud, error) {
	p, err := clouds.Open(c)
	if err != nil {
		return nil, err
	}
	return &cloud{id: CloudID(c), c: c, p: p, busy: make(chan struct{}, 1)}, nil
}

func (c *cloud) close() { c.p.Close() }
func (*cloud) slow()    {}

func cloudErr(err error) error {
	if errors.Is(err, clouds.ErrGone) {
		return errors.Join(ErrNotFound, err)
	}
	return classed(err)
}

func (c *cloud) Info(ctx context.Context) Info {
	in := cloudInfo(c.c)
	c.mu.Lock()
	fresh := time.Since(c.at) < 2*watchEvery
	c.mu.Unlock()
	if !fresh {
		if err := c.p.Check(ctx); err != nil {
			in.Message = err.Error()
			return in
		}
	}
	in.State = "running"
	return in
}

func cloudInfo(c imports.Cloud) Info {
	in := Info{ID: CloudID(c), Kind: c.Kind, Name: c.Name, Address: c.Region, State: "stopped", Product: imports.CloudName(c.Kind), Cloud: true}
	if in.Address == "" {
		in.Address = in.Product
	}
	return in
}

func (c *cloud) row(m clouds.Machine) Machine {
	return Machine{Hypervisor: c.id, ID: m.ID, Name: m.Name, Type: "vm", State: m.State, VCPUs: m.VCPUs, MemoryMiB: m.MemoryMiB, Image: m.Image, Addresses: m.Addresses, Created: m.Created, Node: m.Region,
		Size: m.Size, Monthly: m.Monthly, Currency: m.Currency}
}

func (c *cloud) Machines(ctx context.Context) ([]Machine, error) {
	select {
	case c.busy <- struct{}{}:
		defer func() { <-c.busy }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	out, fresh := slices.Clone(c.last), time.Since(c.at) < cloudFresh
	c.mu.Unlock()
	if fresh {
		return out, nil
	}
	ms, err := c.p.Machines(ctx)
	if err != nil {
		return nil, cloudErr(err)
	}
	out = make([]Machine, 0, len(ms))
	for _, m := range ms {
		out = append(out, c.row(m))
	}
	c.mu.Lock()
	c.last, c.at = slices.Clone(out), time.Now()
	c.mu.Unlock()
	return out, nil
}

// changed makes the next list a new one.
func (c *cloud) changed() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

func (c *cloud) Machine(ctx context.Context, id string) (Detail, error) {
	m, err := c.p.Machine(ctx, id)
	if err != nil {
		return Detail{}, cloudErr(err)
	}
	d := Detail{Machine: c.row(m.Machine), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: true, Firewall: m.Firewall, FixedAddress: m.Fixed, Can: can(c)}
	for _, x := range m.Disks {
		name := x.Name
		if name == "" {
			name = x.ID
		}
		d.Disks = append(d.Disks, Disk{Name: name, Source: x.ID, SizeBytes: uint64(max(0, x.GiB)) << 30})
	}
	for _, n := range m.NICs {
		d.NICs = append(d.NICs, NIC(n))
	}
	for _, s := range m.Snapshots {
		d.Snapshots = append(d.Snapshots, Snapshot{Name: s.Name, Created: s.Created})
	}
	if raw, err := json.MarshalIndent(m.Raw, "", "  "); err == nil {
		d.Definition = string(raw)
	}
	d.Actions = actionsFor(d.State, false)
	if d.State == "unknown" || d.State == "failed" {
		d.Actions = []string{"start", "poweroff"}
	}
	if _, ok := c.p.(clouds.Fixer); ok {
		d.Can = append(d.Can, CanAddress)
	}
	if _, ok := c.p.(clouds.Copier); !ok || !c.c.Copies() {
		d.Can = without(d.Can, CanImport)
	}
	return d, nil
}

func (c *cloud) Options(ctx context.Context) (Options, error) { return c.RegionOptions(ctx, "") }

func (c *cloud) RegionOptions(ctx context.Context, region string) (Options, error) {
	out := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}, SSHKey: true, SSHKeyNeeded: true, Regional: true}
	rs, err := c.p.Regions(ctx)
	if err != nil {
		return out, cloudErr(err)
	}
	for _, r := range rs {
		out.Groups = append(out.Groups, Choice{Value: r.ID, Label: r.Name})
	}
	if len(rs) == 0 {
		out.Missing = "the account has no region"
		return out, nil
	}
	if region == "" {
		region = rs[0].ID
	}
	if !slices.ContainsFunc(rs, func(r clouds.Choice) bool { return r.ID == region }) {
		return out, invalidf("choose the region from the list")
	}
	o, err := c.p.Offer(ctx, region)
	if err != nil {
		return out, cloudErr(err)
	}
	out.Region, out.Currency, out.ChooseDisk, out.MinDiskGiB, out.Missing = region, o.Currency, o.Disk, o.MinDisk, o.Missing
	for _, i := range o.Images {
		out.Images = append(out.Images, Choice{Value: i.ID, Label: i.Name, Arch: i.Arch})
	}
	for _, n := range o.Networks {
		out.Networks = append(out.Networks, Choice{Value: n.ID, Label: n.Name})
	}
	for _, s := range clouds.Sorted(o.Sizes) {
		out.Sizes = append(out.Sizes, Size{Name: s.Name, VCPUs: s.VCPUs, MemoryMiB: s.MemoryMiB, DiskGiB: s.DiskGiB, Arch: s.Arch, Monthly: s.Monthly})
	}
	return out, nil
}

func (c *cloud) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	report("Asking the cloud what it has…")
	o, err := c.RegionOptions(ctx, s.Group)
	if err != nil {
		return "", err
	}
	if s.Group == "" {
		s.Group = o.Region
	}
	i := slices.IndexFunc(o.Sizes, func(x Size) bool { return x.Name == s.Size })
	if i < 0 {
		return "", invalidf("choose the size from the list")
	}
	size := o.Sizes[i]
	s.VCPUs, s.MemoryMiB = max(1, size.VCPUs), max(64, size.MemoryMiB)
	if err := s.check(o, 0, 0); err != nil {
		return "", err
	}
	if s.SSHKey == "" {
		return "", invalidf("give an SSH key: without one nobody could sign in")
	}
	if a := o.Images[slices.IndexFunc(o.Images, func(x Choice) bool { return x.Value == s.Image })].Arch; a != "" && size.Arch != "" && a != size.Arch {
		return "", invalidf("the image is for other processors (%s) than the size (%s)", a, size.Arch)
	}
	disk := s.DiskGiB
	if !o.ChooseDisk {
		disk = 0
	} else if disk == 0 {
		disk = max(20, o.MinDiskGiB)
	} else if disk < o.MinDiskGiB {
		return "", invalidf("the disk needs at least %d GiB", o.MinDiskGiB)
	}
	defer c.changed()
	id, err := c.p.Create(ctx, clouds.New{Name: s.Name, Region: s.Group, Size: s.Size, Image: s.Image, Network: s.Network, DiskGiB: disk, SSHKey: s.SSHKey, Start: s.Start}, report)
	return id, cloudErr(err)
}

func (c *cloud) Action(ctx context.Context, id, action string) error {
	if !slices.Contains([]string{"start", "shutdown", "reboot", "poweroff"}, action) {
		return invalidf("the cloud cannot do that with a machine")
	}
	defer c.changed()
	return cloudErr(c.p.Power(ctx, id, action))
}

func (c *cloud) Delete(ctx context.Context, id string) error {
	m, err := c.p.Machine(ctx, id)
	if err != nil {
		return cloudErr(err)
	}
	if m.State != "stopped" && m.State != "failed" {
		return refusedf("%s is not switched off; stop it first", m.Name)
	}
	defer c.changed()
	return cloudErr(c.p.Delete(ctx, id))
}

func (*cloud) Console(context.Context, string) (engines.Terminal, error) {
	return nil, refusedf("open the screen in the cloud's own console, or the shell over SSH under Servers")
}

func (c *cloud) Snapshot(ctx context.Context, id, do, name string) error {
	if do == "take" {
		if err := snapName(name); err != nil {
			return err
		}
	}
	defer c.changed()
	return cloudErr(c.p.Snapshot(ctx, id, do, name))
}

func (c *cloud) Change(ctx context.Context, id string, ch Change) error {
	m, err := c.p.Machine(ctx, id)
	if err != nil {
		return cloudErr(err)
	}
	if ch.VCPUs != 0 || ch.MemoryMiB != 0 {
		return invalidf("a cloud has sizes: choose one")
	}
	if ch.AddDiskGiB != 0 || ch.NIC != "" {
		return refusedf("add disks and change networks in the cloud's own console")
	}
	d := Detail{}
	for _, x := range m.Disks {
		d.Disks = append(d.Disks, Disk{Name: x.Name, SizeBytes: uint64(max(0, x.GiB)) << 30})
	}
	if err := ch.check(d); err != nil {
		return err
	}
	defer c.changed()
	if ch.GrowDisk != "" {
		g, ok := c.p.(clouds.Grower)
		if !ok {
			return refusedf("this cloud cannot make a disk larger")
		}
		i := slices.IndexFunc(m.Disks, func(x clouds.Disk) bool { return x.Name == ch.GrowDisk })
		if err := g.Grow(ctx, id, m.Disks[i].ID, ch.GrowToGiB); err != nil {
			return cloudErr(err)
		}
	}
	if ch.Size == "" || ch.Size == m.Size {
		return nil
	}
	return cloudErr(c.p.Resize(ctx, id, ch.Size, func(string) {}))
}

func (c *cloud) Allow(ctx context.Context, id string, r clouds.Rule) error {
	if err := r.Check(); err != nil {
		return classed(err)
	}
	return cloudErr(c.p.Allow(ctx, id, r))
}

func (c *cloud) Revoke(ctx context.Context, id, rule string) error {
	return cloudErr(c.p.Revoke(ctx, id, rule))
}

func (c *cloud) FixAddress(ctx context.Context, id string, on bool) error {
	f, ok := c.p.(clouds.Fixer)
	if !ok {
		return refusedf("addresses of this cloud always stay")
	}
	defer c.changed()
	return cloudErr(f.Fix(ctx, id, on))
}

func (c *cloud) ConsoleLink(_ context.Context, id string) (string, error) { return c.p.Link(id), nil }

// ImportFrom is there for can(); machines are copied with ImportMachine.
func (c *cloud) ImportFrom() (imports.Connection, error) {
	return imports.Connection{Kind: c.c.Kind, Cloud: &c.c}, nil
}

// MachineSource has another name for a machine, or another account, when it is copied from.
type MachineSource interface {
	ImportMachine(ctx context.Context, id string) (imports.Connection, string, error)
}

func (c *cloud) ImportMachine(ctx context.Context, id string) (imports.Connection, string, error) {
	p, ok := c.p.(clouds.Copier)
	if !ok || !c.c.Copies() {
		return imports.Connection{}, "", refusedf("machines of this cloud cannot be copied here")
	}
	a, name, err := p.CopyFrom(ctx, id)
	return imports.Connection{Kind: a.Kind, Cloud: &a}, name, cloudErr(err)
}

// ---- the accounts ------------------------------------------------------------------------------

// SetClouds shows the machines of these accounts from now on. Call CloudsChanged after a change
// to them.
func (m *Manager) SetClouds(a *imports.Accounts) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts = a
	m.build()
}

// CloudsChanged takes a new or changed account in, or lets a deleted one go.
func (m *Manager) CloudsChanged(name, kind string) {
	id := CloudID(imports.Cloud{Name: name, Kind: kind})
	m.mu.Lock()
	if c, ok := m.all[id].(*cloud); ok {
		c.close()
		delete(m.all, id)
	}
	m.build()
	h, kept := m.all[id]
	m.mu.Unlock()
	if !kept {
		m.watch.forget(id)
		return
	}
	go func() { // its machines show up now, not with the next look
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		m.lookAt(ctx, id, h)
	}()
}

// ForgetCloud removes what was noted about the machines of an account that is deleted.
func (m *Manager) ForgetCloud(c imports.Cloud) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.untag(CloudID(c) + ":")
}

// cloudAccounts of this host, with their secrets.
func (m *Manager) cloudAccounts() (out []imports.Cloud) {
	if m.accounts == nil {
		return nil
	}
	for _, c := range m.accounts.List() {
		if full, ok := m.accounts.Get(c.Name); ok {
			out = append(out, full)
		}
	}
	return out
}

// CloudTaken says whether another account would have the same ID as c.
func (m *Manager) CloudTaken(c imports.Cloud) bool {
	return slices.ContainsFunc(m.cloudAccounts(), func(o imports.Cloud) bool { return o.Name != c.Name && CloudID(o) == CloudID(c) })
}
