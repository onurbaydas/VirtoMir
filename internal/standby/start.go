package standby

// Starting a copy in the cloud, and what the next copy is compared with.

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/imports"
)

var notHost = regexp.MustCompile(`[^a-z0-9]+`)

// cloudName is a name every cloud takes.
func cloudName(name, end string) string {
	s := strings.Trim(notHost.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if s == "" || s[0] < 'a' {
		s = "vm-" + s
	}
	return strings.TrimRight(s[:min(len(s), 40)], "-") + "-" + end
}

func archOf(a string) string {
	switch a {
	case "aarch64", "arm64":
		return "arm64"
	}
	return "x86_64"
}

// Pick is the cheapest size that is large enough; sizes without a price come last.
func Pick(sizes []clouds.Size, vcpus int, memoryMiB uint64, arch string) (clouds.Size, bool) {
	best, found := clouds.Size{}, false
	dear := func(x clouds.Size) float64 {
		if x.Monthly <= 0 {
			return 1e12 + float64(x.VCPUs)*1e6 + float64(x.MemoryMiB)
		}
		return x.Monthly
	}
	for _, x := range sizes {
		if x.VCPUs < vcpus || uint64(max(0, x.MemoryMiB)) < memoryMiB || x.Arch != "" && archOf(x.Arch) != archOf(arch) {
			continue
		}
		if !found || dear(x) < dear(best) {
			best, found = x, true
		}
	}
	return best, found
}

// Start makes a machine in the cloud from a copy (image "": the newest).
func (s *Service) Start(ctx context.Context, uuid, image string, report func(string)) (Spare, error) {
	p, err := s.Plan(uuid)
	if err != nil {
		return Spare{}, err
	}
	if p.Started != nil {
		return Spare{}, busyf("%s runs in the cloud already", p.Name)
	}
	if len(p.Copies) == 0 {
		return Spare{}, busyf("there is no copy of %s in the cloud yet", p.Name)
	}
	from := p.Copies[len(p.Copies)-1]
	if image != "" {
		i := slices.IndexFunc(p.Copies, func(c Copy) bool { return c.Image == image })
		if i < 0 {
			return Spare{}, missingf("this copy is not there any more")
		}
		from = p.Copies[i]
	}
	free, err := s.hold(p.Machine, "start")
	if err != nil {
		return Spare{}, err
	}
	defer free()
	c, err := s.account(p.Account)
	if err != nil {
		return Spare{}, err
	}
	api, err := s.api.open(c)
	if err != nil {
		return Spare{}, err
	}
	defer api.Close()
	defer s.host.Changed(p.Account)

	report("Asking the cloud what it has…")
	n := clouds.New{Name: cloudName(p.Name, fmt.Sprintf("standby-%06x", rand.Uint32()&0xffffff)), Image: from.Image, Size: p.Size, Start: true}
	offer, err := s.offer(ctx, api, c, &n)
	if err != nil {
		return Spare{}, err
	}
	size, ok := Pick(offer.Sizes, p.VCPUs, p.MemoryMiB, p.Arch)
	if p.Size != "" {
		i := slices.IndexFunc(offer.Sizes, func(x clouds.Size) bool { return x.Name == p.Size })
		if ok = i >= 0; ok {
			size = offer.Sizes[i]
		}
	}
	if !ok {
		return Spare{}, busyf("the cloud has no size with %d CPUs and %d MiB of memory there; name one in the plan", p.VCPUs, p.MemoryMiB)
	}
	n.Size = size.Name
	m := Spare{Name: n.Name, Made: s.now().UTC(), Monthly: size.Monthly, Currency: offer.Currency}
	if err := s.plan(p.Machine, func(x *Plan) error { x.Started = &m; return nil }); err != nil {
		return m, err
	}
	m.ID, err = api.Create(ctx, n, report)
	if m.ID == "" { // nothing was made
		_ = s.plan(p.Machine, func(x *Plan) error { x.Started = nil; return nil })
		return m, err
	}
	if serr := s.plan(p.Machine, func(x *Plan) error { x.Started = &m; return nil }); serr != nil || err != nil {
		return m, errors.Join(err, serr)
	}
	for _, port := range strings.Split(p.Ports, ",") {
		if port != "" && port != "22" {
			report("Opening port " + port + "…")
			err = errors.Join(err, api.Allow(ctx, m.ID, clouds.Rule{Protocol: "tcp", Ports: port, Source: "0.0.0.0/0"}))
		}
	}
	m.Address = s.address(ctx, api, m.ID)
	return m, errors.Join(err, s.plan(p.Machine, func(x *Plan) error { x.Started = &m; return nil }))
}

// offer fills in the region and network that were not chosen, and tells what there is.
func (s *Service) offer(ctx context.Context, api clouds.Provider, c imports.Cloud, n *clouds.New) (clouds.Offer, error) {
	if n.Region == "" {
		rs, err := api.Regions(ctx)
		if err != nil {
			return clouds.Offer{}, err
		}
		if len(rs) == 0 {
			return clouds.Offer{}, busyf("the account has no region")
		}
		n.Region = rs[0].ID
		// Copies lie in the account's own region.
		if i := slices.IndexFunc(rs, func(r clouds.Choice) bool { return r.ID == c.Region }); i >= 0 {
			n.Region = c.Region
		}
	}
	o, err := api.Offer(ctx, n.Region)
	if err != nil {
		return o, err
	}
	if o.Missing != "" {
		return o, busyf("%s", o.Missing)
	}
	if n.Network == "" && len(o.Networks) > 0 {
		n.Network = o.Networks[0].ID
	}
	return o, nil
}

// address waits a little for the machine's public address.
func (s *Service) address(ctx context.Context, api clouds.Provider, id string) string {
	for range 24 {
		if d, err := api.Machine(ctx, id); err == nil && len(d.Addresses) > 0 {
			return d.Addresses[0]
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(s.poll):
		}
	}
	return ""
}

// End deletes the machine that was started from a copy. What was written on it there is gone.
func (s *Service) End(ctx context.Context, uuid string, report func(string)) error {
	p, err := s.Plan(uuid)
	if err != nil {
		return err
	}
	if p.Started == nil {
		return missingf("no machine was started from the copies of %s", p.Name)
	}
	free, err := s.hold(p.Machine, "delete")
	if err != nil {
		return err
	}
	defer free()
	if err := s.erase(ctx, p.Account, *p.Started, report); err != nil {
		return err
	}
	return s.plan(p.Machine, func(x *Plan) error {
		// The next copy waits its time: somebody may want to see first which side is right.
		x.Started, x.Tried = nil, s.now().UTC()
		return nil
	})
}

// erase deletes a machine in the cloud that was made here. One that is not there is fine.
func (s *Service) erase(ctx context.Context, account string, m Spare, report func(string)) error {
	c, err := s.account(account)
	if err != nil {
		return err
	}
	api, err := s.api.open(c)
	if err != nil {
		return err
	}
	defer api.Close()
	defer s.host.Changed(account)
	if m.ID == "" { // VirtoMir stopped while it was being made: look for its name
		ms, err := api.Machines(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(ms, func(x clouds.Machine) bool { return x.Name == m.Name })
		if i < 0 {
			return nil
		}
		m.ID = ms[i].ID
	}
	d, err := api.Machine(ctx, m.ID)
	if errors.Is(err, clouds.ErrGone) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.State != "stopped" && d.State != "failed" {
		report("Switching " + m.Name + " off…")
		if err := api.Power(ctx, m.ID, "poweroff"); err != nil {
			return err
		}
		for i := 0; d.State != "stopped" && d.State != "failed"; i++ {
			if i > 60 {
				return fmt.Errorf("%s does not switch off", m.Name)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.poll):
			}
			if d, err = api.Machine(ctx, m.ID); err != nil {
				return err
			}
		}
	}
	report("Deleting " + m.Name + "…")
	if err := api.Delete(ctx, m.ID); err != nil && !errors.Is(err, clouds.ErrGone) {
		return err
	}
	return nil
}

func (s *Service) knownFile(uuid string) string {
	if s.dir == "" || filepath.Base(uuid) != uuid {
		return ""
	}
	return filepath.Join(s.dir, "standby", uuid+".blocks")
}

// known is what the last copy held; only right when that copy is still there.
func (s *Service) known(p Plan) map[string]*imports.Known {
	file := s.knownFile(p.Machine)
	if file == "" || len(p.Copies) == 0 {
		return nil
	}
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var k map[string]*imports.Known
	if err := gob.NewDecoder(f).Decode(&k); err != nil {
		return nil
	}
	last := p.Copies[len(p.Copies)-1]
	for disk, x := range k {
		if x == nil || !slices.Contains(last.Parts, x.Snapshot) {
			delete(k, disk)
		}
	}
	return k
}

func (s *Service) remember(uuid string, k map[string]*imports.Known) {
	file := s.knownFile(uuid)
	if file == "" {
		return
	}
	_ = os.Remove(file)
	if len(k) == 0 {
		return
	}
	write := func() error {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(file+".new", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		err = errors.Join(gob.NewEncoder(f).Encode(k), f.Close())
		if err != nil {
			return err
		}
		return os.Rename(file+".new", file)
	}
	if err := write(); err != nil { // the next copy sends everything
		s.log.Warn("keep what the cloud has", "err", err)
	}
}
