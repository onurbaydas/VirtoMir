package envs

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// Backend is what environments need from this host's libvirt.
type Backend interface {
	Domains() ([]virt.Domain, error)
	Networks() ([]virt.VNetwork, error)
	Addresses(ctx context.Context) ([]virt.MachineAddresses, error)
	NICs(uuid string) ([]virt.GroupNIC, error)
	CopyGroup(ctx context.Context, spec virt.GroupSpec, report func(string)) ([]virt.GroupCopy, time.Time, error)
	CreateSegment(name, bridge string) error
	DeleteNetwork(name string) error
	Action(uuid string, a virt.Action) error
	// Delete removes a machine with its disks and firewall.
	Delete(uuid string) error
	Exec(ctx context.Context, uuid string, argv []string, in string) (Output, error)
	Snapshot(uuid, name, description string) (string, error)
	Revert(uuid, snapshot string) error
	SetSize(uuid string, vcpus int, memoryMiB uint64) error
	// FreeMemoryMiB is what new machines can still use.
	FreeMemoryMiB() (uint64, error)
}

// Engine makes, keeps and deletes copies.
type Engine struct {
	Store  *Store
	Host   Backend
	Spaces Spaces
	Log    *slog.Logger
	// OnReady hears of a copy that stands (for the live view).
	OnReady func()

	now    func() time.Time
	lan    func(bridge string) (prefix netip.Prefix, gateway netip.Addr)
	pause  time.Duration // between two looks at a machine
	fwd    forwards
	mu     sync.Mutex
	up     map[string]bool      // namespaces that stand
	again  map[string]time.Time // when a copy that could not be deleted is tried again
	cancel map[string]context.CancelFunc
}

// New puts an engine together.
func New(st *Store, host Backend, spaces Spaces, log *slog.Logger) *Engine {
	return &Engine{Store: st, Host: host, Spaces: spaces, Log: log, now: time.Now, lan: hostLAN,
		pause: 2 * time.Second, fwd: forwards{spaces: spaces}, up: map[string]bool{}, again: map[string]time.Time{}, cancel: map[string]context.CancelFunc{}}
}

// Request asks for a copy.
type Request struct {
	Environment string           `json:"environment"`
	Name        string           `json:"name"`
	Hours       int              `json:"hours"` // 0: until somebody deletes it (admins only)
	Linked      bool             `json:"linked"`
	Internet    bool             `json:"internet"`
	Forwards    []ForwardRequest `json:"forwards"`

	Owner   string `json:"-"`
	Admin   bool   `json:"-"`
	Purpose string `json:"-"`
	Branch  string `json:"-"`
	Commit  string `json:"-"`
	Repo    string `json:"-"`
	// members instead of an environment's (a trial of one machine)
	members []Member
	title   string
}

// Work is the long part of an operation, run as a job.
type Work func(ctx context.Context, report func(string)) error

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string, n int) string {
	s = strings.Trim(notSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > n {
		s = strings.TrimRight(s[:n], "-")
	}
	return orStr(s, "copy")
}

// Create checks a request, reserves the copy and returns the work that makes it.
func (e *Engine) Create(ctx context.Context, r Request) (Copy, Work, error) {
	limits, title := Limits{MaxHours: 24 * 365, MaxCopies: 50}, r.title
	members := r.members
	all, err := e.Host.Domains()
	if err != nil {
		return Copy{}, nil, err
	}
	if r.Environment != "" {
		env, err := e.Store.Environment(r.Environment)
		if err != nil {
			return Copy{}, nil, err
		}
		if !r.Admin && !env.Operators {
			return Copy{}, nil, refusedf("only admins copy this environment")
		}
		limits, title = env.Limits, env.Name
		if members, err = env.Resolve(all, e.Store.IsCopy); err != nil {
			return Copy{}, nil, err
		}
	}
	switch {
	case len(members) == 0:
		return Copy{}, nil, invalidf("choose an environment")
	case r.Hours < 0 || r.Hours > limits.hours():
		return Copy{}, nil, invalidf("a copy of this environment lives at most %d hours", limits.hours())
	case r.Hours == 0 && !r.Admin:
		return Copy{}, nil, invalidf("say for how many hours the copy is needed")
	}
	if err := validForwards(r.Forwards); err != nil {
		return Copy{}, nil, err
	}
	taken := map[string]bool{}
	memory := uint64(0)
	names := map[string]string{}
	for _, d := range all {
		id := strings.ToLower(d.UUID)
		taken[d.Name], names[id] = true, d.Name
		if slices.ContainsFunc(members, func(m Member) bool { return m.Machine == id }) {
			memory += d.MaxMemoryKiB >> 10
		}
	}
	free, err := e.Host.FreeMemoryMiB()
	if err != nil {
		return Copy{}, nil, err
	}
	if memory+512 > free {
		return Copy{}, nil, refusedf("the copy needs %d MiB of memory and this host has %d MiB free", memory, free)
	}
	c := Copy{ID: newID(), Environment: r.Environment, EnvName: title, Name: r.Name, Purpose: orStr(r.Purpose, "copy"),
		Owner: r.Owner, State: Creating, Created: e.now().UTC(), Linked: r.Linked, Internet: r.Internet,
		Branch: r.Branch, Commit: r.Commit, Repo: r.Repo, Machines: []CopyMachine{}, Networks: []Segment{}, Forwards: []Forward{}, Checks: []CheckResult{}, Log: []LogLine{}}
	if c.Name == "" {
		c.Name = slug(title, 20) + "-" + c.ID[:4]
	}
	if !copyName.MatchString(c.Name) {
		return Copy{}, nil, invalidf("the name is made of lower-case letters, digits and dashes, at most 31")
	}
	if r.Hours > 0 {
		t := c.Created.Add(time.Duration(r.Hours) * time.Hour)
		c.Expires = &t
	}
	if err := e.plan(ctx, &c, members, names, taken); err != nil {
		return Copy{}, nil, err
	}
	for _, f := range r.Forwards {
		f.Machine = strings.ToLower(f.Machine)
		if !slices.ContainsFunc(c.Machines, func(m CopyMachine) bool { return m.Source == f.Machine }) {
			return Copy{}, nil, invalidf("a way in leads to a machine that is not in the environment")
		}
		c.Forwards = append(c.Forwards, Forward{ForwardRequest: f})
	}
	err = e.Store.reserve(c, func(cs []Copy) error {
		here, mine := 0, 0
		for _, o := range cs {
			if o.State == Failed {
				continue
			}
			if o.Name == c.Name {
				return refusedf("a copy named %s exists already", c.Name)
			}
			if c.Environment != "" && o.Environment == c.Environment {
				here++
				if o.Owner == c.Owner {
					mine++
				}
			}
		}
		if c.Environment != "" && here >= limits.copies() {
			return refusedf("this environment has %d copies already, which is its limit", here)
		}
		if limits.PerUser > 0 && mine >= limits.PerUser {
			return refusedf("you have %d copies of this environment already, which is the limit for one person", mine)
		}
		return nil
	})
	if err != nil {
		return Copy{}, nil, err
	}
	return c, func(ctx context.Context, report func(string)) error { return e.build(ctx, c.ID, report) }, nil
}

// plan fills in the machines and networks of a copy.
func (e *Engine) plan(ctx context.Context, c *Copy, members []Member, names map[string]string, taken map[string]bool) error {
	nets, err := e.Host.Networks()
	if err != nil {
		return err
	}
	seen, err := e.Host.Addresses(ctx)
	if err != nil {
		return err
	}
	known := map[string][]netip.Addr{} // MAC → addresses
	for _, m := range seen {
		for _, n := range m.NICs {
			known[n.MAC] = append(known[n.MAC], n.Addresses...)
		}
	}
	for _, n := range nets {
		for _, h := range n.DHCPHosts {
			if a, err := netip.ParseAddr(h.IP); err == nil {
				mac := strings.ToLower(h.MAC)
				known[mac] = append([]netip.Addr{a}, known[mac]...)
			}
		}
	}
	for _, m := range members {
		cm := CopyMachine{Source: m.Machine, SourceName: names[m.Machine], Group: m.Group, DelaySec: m.DelaySec, Checks: m.Checks, NICs: []NIC{}}
		cm.Name = c.Name + "-" + cm.SourceName
		if len(cm.Name) > 60 {
			cm.Name = strings.TrimRight(cm.Name[:55], "-._+") + "-" + m.Machine[:4]
		}
		if taken[cm.Name] {
			return refusedf("a machine named %s exists already; choose another name for the copy", cm.Name)
		}
		taken[cm.Name] = true
		nics, err := e.Host.NICs(m.Machine)
		if err != nil {
			return err
		}
		for _, n := range nics {
			i := slices.IndexFunc(c.Networks, func(s Segment) bool { return s.Source == n.Key })
			if i < 0 {
				i = len(c.Networks)
				c.Networks = append(c.Networks, Segment{Source: n.Key})
			}
			cm.NICs = append(cm.NICs, NIC{MAC: n.MAC, Segment: i})
		}
		c.Machines = append(c.Machines, cm)
	}
	if len(c.Networks) > 10 {
		return refusedf("the machines are on %d networks; at most 10 are copied", len(c.Networks))
	}
	for i := range c.Networks {
		s := &c.Networks[i]
		s.Bridge, s.Name = bridgeName(c.ID, i), fmt.Sprintf("env-%s-%d", c.ID, i)
		var here []netip.Addr
		for _, m := range c.Machines {
			for _, n := range m.NICs {
				if n.Segment == i {
					here = append(here, known[n.MAC]...)
				}
			}
		}
		if !e.address(s, nets, here) {
			c.Log = addLine(c.Log, fmt.Sprintf("Nobody knows the addresses on %s; the copy uses %s there.", s.Source, s.Gateway), false)
		}
		gw := netip.MustParsePrefix(s.Gateway)
		for j := range c.Machines {
			for k := range c.Machines[j].NICs {
				n := &c.Machines[j].NICs[k]
				if n.Segment != i {
					continue
				}
				for _, a := range known[n.MAC] {
					if a.Is4() && gw.Contains(a) && a != gw.Addr() {
						n.Address = a.String()
						break
					}
				}
			}
		}
	}
	return nil
}

// address finds out what a source network looks like: from libvirt, from the host's own
// address on the bridge, or from the addresses of the machines. known is false when none
// of them says anything.
func (e *Engine) address(s *Segment, nets []virt.VNetwork, seen []netip.Addr) (known bool) {
	bridge := ""
	kind, name, _ := strings.Cut(s.Source, ":")
	if kind == "bridge" || kind == "direct" {
		bridge = name
	}
	if i := slices.IndexFunc(nets, func(n virt.VNetwork) bool { return kind == "network" && n.Name == name }); i >= 0 {
		n := nets[i]
		if p, err := netip.ParsePrefix(n.Subnet); err == nil && p.Addr().Is4() {
			s.Gateway, s.Start, s.End, s.Domain = p.String(), n.DHCPStart, n.DHCPEnd, n.Domain
			if p.Addr() == p.Masked().Addr() { // a network without the gateway's own address
				s.Gateway = netip.PrefixFrom(p.Addr().Next(), p.Bits()).String()
			}
			return true
		}
		bridge = n.Bridge
	}
	if bridge != "" {
		if p, gw := e.lan(bridge); p.IsValid() {
			if !gw.IsValid() || !p.Contains(gw) {
				gw = p.Masked().Addr().Next()
			}
			s.Gateway = netip.PrefixFrom(gw, p.Bits()).String()
			return true
		}
	}
	for _, a := range seen {
		if !a.Is4() {
			continue
		}
		p := netip.PrefixFrom(a, 24).Masked()
		gw := p.Addr().Next()
		if slices.Contains(seen, gw) {
			b := gw.As4()
			b[3] = 254
			gw = netip.AddrFrom4(b)
		}
		s.Gateway = netip.PrefixFrom(gw, 24).String()
		return true
	}
	s.Gateway, s.Start, s.End = "192.168.251.1/24", "192.168.251.100", "192.168.251.200"
	return false
}

// hostLAN is the host's IPv4 network on a bridge or card, and the gateway it uses there.
func hostLAN(name string) (netip.Prefix, netip.Addr) {
	var gw netip.Addr
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return netip.Prefix{}, gw
	}
	if raw, err := os.ReadFile("/proc/net/route"); err == nil {
		gw = defaultGateway(string(raw), name)
	}
	as, _ := ifc.Addrs()
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
			return p, gw
		}
	}
	return netip.Prefix{}, gw
}

// defaultGateway reads /proc/net/route, where addresses are little-endian hex.
func defaultGateway(route, dev string) netip.Addr {
	sc := bufio.NewScanner(strings.NewReader(route))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || f[0] != dev || f[1] != "00000000" {
			continue
		}
		if b, err := hex.DecodeString(f[2]); err == nil && len(b) == 4 {
			var a [4]byte
			binary.LittleEndian.PutUint32(a[:], binary.BigEndian.Uint32(b))
			return netip.AddrFrom4(a)
		}
	}
	return netip.Addr{}
}

func (e *Engine) say(id, text string, bad bool) {
	_, _ = e.Store.updateCopy(id, func(c *Copy) { c.Log = addLine(c.Log, text, bad) })
}

// build makes a reserved copy. Whatever fails before the machines run is cleaned up.
func (e *Engine) build(ctx context.Context, id string, report func(string)) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.mu.Lock()
	e.cancel[id] = cancel
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.cancel, id)
		e.mu.Unlock()
	}()
	c, err := e.Store.Copy(id)
	if err != nil {
		return err
	}
	step := func(s string) { report(s); e.say(id, s, false) }
	defer func() {
		if err == nil {
			return
		}
		report("Cleaning up…")
		e.say(id, err.Error(), true)
		now, _ := e.Store.Copy(id)
		terr := e.tearDown(context.WithoutCancel(ctx), now)
		_, _ = e.Store.updateCopy(id, func(c *Copy) {
			c.State, c.Message = Failed, err.Error()
			if terr != nil {
				c.State, c.Message = Stuck, err.Error()+" Cleaning up failed too: "+terr.Error()
				return
			}
			c.Log = addLine(c.Log, "Everything made for this copy was removed again.", false)
			for i := range c.Machines {
				c.Machines[i].UUID = ""
			}
		})
	}()

	step("Making the isolated networks…")
	for _, s := range c.Networks {
		if err := e.Host.CreateSegment(s.Name, s.Bridge); err != nil {
			return fmt.Errorf("network for %s: %w", s.Source, err)
		}
	}
	if err := e.raise(ctx, c); err != nil {
		return err
	}
	step("Copying the machines…")
	spec := virt.GroupSpec{Linked: c.Linked, Networks: map[string]string{}, Owner: c.Owner}
	for _, s := range c.Networks {
		spec.Networks[s.Source] = s.Name
	}
	for _, m := range c.Machines {
		spec.Members = append(spec.Members, virt.GroupMember{UUID: m.Source, Name: m.Name})
	}
	copies, at, err := e.Host.CopyGroup(ctx, spec, report)
	if err != nil {
		return err
	}
	c, err = e.Store.updateCopy(id, func(c *Copy) {
		c.Point = &at
		for _, g := range copies {
			for i := range c.Machines {
				if m := &c.Machines[i]; m.Name == g.Name {
					m.UUID, m.How, m.Frozen, m.Notes = strings.ToLower(g.UUID), g.How, g.Frozen, g.Notes
				}
			}
		}
	})
	if err != nil {
		return err
	}

	results, err := e.start(ctx, c, step)
	if err != nil {
		return err
	}
	e.openForwards(c)
	state, msg, line := Ready, "", "The copy stands."
	for _, r := range results {
		if !r.OK {
			state, msg, line = Unwell, fmt.Sprintf("%s: %s: %s", r.Machine, r.Check, r.Detail), "The copy stands, but not every check passed."
			break
		}
	}
	_, err = e.Store.updateCopy(id, func(c *Copy) {
		c.State, c.Message, c.Checks = state, msg, results
		c.Log = addLine(c.Log, line, state == Unwell)
	})
	if e.OnReady != nil {
		e.OnReady()
	}
	return err
}

// raise brings a copy's namespace up.
func (e *Engine) raise(ctx context.Context, c Copy) error {
	sp := Space{ID: c.ID, Segments: c.Networks, Internet: c.Internet, Hosts: make([][]Host, len(c.Networks))}
	for _, m := range c.Machines {
		for _, n := range m.NICs {
			if n.Address != "" && n.Segment < len(sp.Hosts) {
				sp.Hosts[n.Segment] = append(sp.Hosts[n.Segment], Host{MAC: n.MAC, Address: n.Address, Name: m.SourceName})
			}
		}
	}
	if err := e.Spaces.Up(ctx, sp); err != nil {
		return fmt.Errorf("network of the copy: %w", err)
	}
	e.mu.Lock()
	e.up[c.ID] = true
	e.mu.Unlock()
	return nil
}

// start boots the groups one after the other. A machine that does not start is an error; a
// check that fails is a result, and later groups start all the same.
func (e *Engine) start(ctx context.Context, c Copy, step func(string)) ([]CheckResult, error) {
	groups := map[int][]CopyMachine{}
	var order []int
	for _, m := range c.Machines {
		if _, ok := groups[m.Group]; !ok {
			order = append(order, m.Group)
		}
		groups[m.Group] = append(groups[m.Group], m)
	}
	slices.Sort(order)
	results := []CheckResult{}
	for n, g := range order {
		step(fmt.Sprintf("Starting group %d of %d…", n+1, len(order)))
		delay := 0
		for _, m := range groups[g] {
			if err := e.Host.Action(m.UUID, virt.ActionStart); err != nil {
				return nil, fmt.Errorf("start %s: %w", m.Name, err)
			}
			delay = max(delay, m.DelaySec)
		}
		results = append(results, e.check(ctx, c, groups[g], nil)...)
		if n+1 < len(order) && delay > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(delay) * time.Second):
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return results, nil
}

// check runs the machines' checks at the same time, each machine's own one after the other.
// more are added to the machine they are for (by source).
func (e *Engine) check(ctx context.Context, c Copy, ms []CopyMachine, more map[string][]Check) []CheckResult {
	out := make([][]CheckResult, len(ms))
	var wg sync.WaitGroup
	for i, m := range ms {
		wg.Go(func() {
			for _, ch := range append(slices.Clone(m.Checks), more[m.Source]...) {
				out[i] = append(out[i], ch.run(ctx, m.SourceName, e.placeOf(c, m)))
			}
		})
	}
	wg.Wait()
	res := []CheckResult{}
	for _, r := range out {
		res = append(res, r...)
	}
	return res
}

func (e *Engine) placeOf(c Copy, m CopyMachine) place {
	return place{
		exec: func(ctx context.Context, argv []string, in string) (Output, error) {
			return e.Host.Exec(ctx, m.UUID, argv, in)
		},
		dial:    func(ctx context.Context, _, addr string) (net.Conn, error) { return e.Spaces.Dial(ctx, c.ID, addr) },
		address: func() string { return e.addressOf(c.ID, m) },
		pause:   e.pause,
	}
}

func (e *Engine) addressOf(id string, m CopyMachine) string {
	leases := e.Spaces.Leases(id)
	for _, n := range m.NICs {
		if a := leases[n.MAC]; a != "" {
			return a
		}
	}
	for _, n := range m.NICs {
		if n.Address != "" {
			return n.Address
		}
	}
	return ""
}

func (e *Engine) openForwards(c Copy) {
	e.fwd.drop(c.ID, 0)
	out := make([]Forward, 0, len(c.Forwards))
	for _, f := range c.Forwards {
		out = append(out, e.openForward(c, f))
	}
	_, _ = e.Store.updateCopy(c.ID, func(c *Copy) { c.Forwards = out })
}

func (e *Engine) openForward(c Copy, f Forward) Forward {
	f.Error = ""
	i := slices.IndexFunc(c.Machines, func(m CopyMachine) bool { return m.Source == f.Machine })
	if i < 0 {
		f.Error = "the machine is not in this copy"
		return f
	}
	f.Address = e.addressOf(c.ID, c.Machines[i])
	g, err := e.fwd.add(c.ID, f)
	if err != nil {
		f.Error = strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ")
		return f
	}
	return g
}

func standing(c Copy) error {
	if c.State != Ready && c.State != Unwell {
		return refusedf("the copy is %s", c.State)
	}
	return nil
}

// AddForward opens a way in to a copy that stands.
func (e *Engine) AddForward(id string, r ForwardRequest) (Copy, error) {
	r.Machine = strings.ToLower(r.Machine)
	if err := validForwards([]ForwardRequest{r}); err != nil {
		return Copy{}, err
	}
	c, err := e.Store.Copy(id)
	if err == nil {
		err = standing(c)
	}
	if err != nil {
		return Copy{}, err
	}
	if len(c.Forwards) >= 20 {
		return Copy{}, refusedf("a copy has at most 20 ways in")
	}
	f := e.openForward(c, Forward{ForwardRequest: r})
	if f.Error != "" {
		return Copy{}, refusedf("%s", f.Error)
	}
	return e.Store.updateCopy(id, func(c *Copy) { c.Forwards = append(c.Forwards, f) })
}

// RemoveForward closes one.
func (e *Engine) RemoveForward(id string, hostPort int) (Copy, error) {
	if hostPort < 1 {
		return Copy{}, invalidf("which port?")
	}
	e.fwd.drop(id, hostPort)
	return e.Store.updateCopy(id, func(c *Copy) {
		c.Forwards = slices.DeleteFunc(c.Forwards, func(f Forward) bool { return f.HostPort == hostPort })
	})
}

// Extend gives a copy more hours, up to the longest life its environment allows.
func (e *Engine) Extend(id string, hours int) (Copy, error) {
	c, err := e.Store.Copy(id)
	if err == nil {
		err = standing(c)
	}
	if err != nil {
		return Copy{}, err
	}
	limits := Limits{MaxHours: 24 * 365}
	if env, err := e.Store.Environment(c.Environment); err == nil {
		limits = env.Limits
	}
	if hours < 1 || hours > 24*365 {
		return Copy{}, invalidf("by how many hours?")
	}
	if c.Expires == nil {
		return Copy{}, refusedf("this copy does not expire")
	}
	last := c.Created.Add(time.Duration(limits.hours()) * time.Hour)
	to := c.Expires.Add(time.Duration(hours) * time.Hour)
	if to.After(last) {
		return Copy{}, refusedf("copies of this environment live at most %d hours: until %s", limits.hours(), last.Format("2006-01-02 15:04 MST"))
	}
	return e.Store.updateCopy(id, func(c *Copy) {
		c.Expires = &to
		c.Log = addLine(c.Log, fmt.Sprintf("Extended by %d hours.", hours), false)
	})
}

// Delete takes a copy away: the work stops its machines and removes everything of it.
func (e *Engine) Delete(id string) (Copy, Work, error) {
	c, err := e.Store.claim(id, Deleting, func(c Copy) error {
		switch c.State {
		case Creating:
			return refusedf("the copy is being made; stop that first")
		case Deleting:
			return refusedf("the copy is being deleted")
		}
		for _, t := range e.Store.st.Trials { // claim holds the lock
			if t.Copy == id && t.State == TrialRunning {
				return refusedf("a trial runs on this copy")
			}
		}
		return nil
	})
	if err != nil {
		return Copy{}, nil, err
	}
	return c, func(ctx context.Context, report func(string)) error {
		report("Deleting " + c.Name + "…")
		if err := e.tearDown(ctx, c); err != nil {
			_, _ = e.Store.updateCopy(id, func(c *Copy) {
				c.State, c.Message = Stuck, err.Error()
				c.Log = addLine(c.Log, err.Error(), true)
			})
			return err
		}
		e.Store.removeCopy(id)
		return nil
	}, nil
}

// Cancel stops a copy that is being made; its work cleans up.
func (e *Engine) Cancel(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	f, ok := e.cancel[id]
	if !ok {
		return refusedf("the copy is not being made")
	}
	f()
	return nil
}

// tearDown removes machines, networks and namespace of a copy. A machine goes only when all
// its adapters are on the copy's own networks: nothing else can be one of ours.
func (e *Engine) tearDown(ctx context.Context, c Copy) error {
	if !idRE.MatchString(c.ID) {
		return refusedf("%q is not a copy", c.ID)
	}
	e.fwd.drop(c.ID, 0)
	own := map[string]bool{}
	for _, s := range c.Networks {
		own["network:"+s.Name] = true
	}
	all, err := e.Host.Domains()
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range all {
		id := strings.ToLower(d.UUID)
		i := slices.IndexFunc(c.Machines, func(m CopyMachine) bool { return m.UUID == id || m.Name == d.Name })
		if i < 0 || slices.ContainsFunc(c.Machines, func(m CopyMachine) bool { return m.Source == id }) {
			continue
		}
		ours := c.Machines[i].UUID == id
		nics, err := e.Host.NICs(id)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.Name, err))
			continue
		}
		if slices.ContainsFunc(nics, func(n virt.GroupNIC) bool { return !own[n.Key] }) || len(nics) == 0 && !ours {
			if ours {
				errs = append(errs, fmt.Errorf("%s was connected to a network outside the copy, so it is left alone; delete it yourself or connect it back", d.Name))
			}
			continue
		}
		if d.State != virt.StateShutoff && d.State != virt.StateCrashed {
			if err := e.Host.Action(id, virt.ActionForceOff); err != nil {
				errs = append(errs, fmt.Errorf("stop %s: %w", d.Name, err))
				continue
			}
		}
		if err := e.Host.Delete(id); err != nil && !errors.Is(err, virt.ErrNotFound) {
			errs = append(errs, fmt.Errorf("delete %s: %w", d.Name, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := e.Spaces.Down(ctx, c.ID, len(c.Networks)); err != nil {
		errs = append(errs, err)
	}
	e.mu.Lock()
	delete(e.up, c.ID)
	e.mu.Unlock()
	for _, s := range c.Networks {
		if err := e.Host.DeleteNetwork(s.Name); err != nil && !errors.Is(err, virt.ErrNotFound) {
			errs = append(errs, fmt.Errorf("network %s: %w", s.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Run keeps copies alive after a restart of the daemon and deletes those whose time is over.
// run starts a piece of work as a job.
func (e *Engine) Run(ctx context.Context, run func(title string, w Work)) {
	e.recover()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		e.tick(ctx, run)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// recover deals with what the last run of the daemon left unfinished.
func (e *Engine) recover() {
	for _, t := range e.Store.Trials() {
		if !t.busy() {
			continue
		}
		_, _ = e.Store.updateTrial(t.ID, func(t *Trial) error {
			t.Message = "VirtoMir restarted during the trial."
			if t.State == TrialApplying {
				t.Message = "VirtoMir restarted while the change was made on the real machine. Look at it; the snapshot from before is still there."
			}
			t.State = TrialFailed
			return nil
		})
	}
	for _, c := range e.Store.Copies() {
		if c.State == Creating || c.State == Deleting {
			_, _ = e.Store.updateCopy(c.ID, func(c *Copy) {
				c.State, c.Message = Stuck, "VirtoMir restarted in the middle of it."
			})
		}
	}
}

func (e *Engine) tick(ctx context.Context, run func(string, Work)) {
	now := e.now()
	for _, c := range e.Store.Copies() {
		switch c.State {
		case Stuck:
			if now.Before(e.again[c.ID]) { // only tick uses it
				continue
			}
			e.again[c.ID] = now.Add(10 * time.Minute)
			if _, w, err := e.Delete(c.ID); err == nil {
				run("Clean up "+c.Name, w)
			}
		case Ready, Unwell:
			if c.Expires != nil && now.After(*c.Expires) {
				if _, w, err := e.Delete(c.ID); err == nil {
					run("Delete "+c.Name+", its time is over", w)
				}
				continue
			}
			e.mu.Lock()
			up := e.up[c.ID]
			e.mu.Unlock()
			if up {
				continue
			}
			if err := e.raise(ctx, c); err != nil { // libvirt may still be starting its networks
				if e.Log != nil {
					e.Log.Warn("network of an environment's copy", "copy", c.Name, "err", err)
				}
				continue
			}
			e.openForwards(c)
		}
	}
}
