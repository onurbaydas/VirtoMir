package flows

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/sdn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Everything that can cut a machine off starts as a trial: the old state is written down
// first, and comes back unless somebody keeps the new one.

// WouldBlockError says that a segment would have blocked traffic that was seen; the list is
// shown before the segment is put in force.
type WouldBlockError struct{ Blocked []Blocked }

func (e *WouldBlockError) Error() string {
	return fmt.Sprintf("%d kinds of traffic seen in the last %d days would be blocked: look at them first", len(e.Blocked), watchDays)
}

func (m *Manager) begin(what string, u undo) error {
	return m.change(func(st *state) error {
		if st.Trial != nil {
			return fmt.Errorf("%w: another change waits to be kept or undone first: %s", ErrConflict, st.Trial.What)
		}
		st.Trial = &Trial{What: what, Until: m.now().Add(TrialSeconds * time.Second).UTC(), Undo: &u}
		return nil
	})
}

// failed takes a change back at once.
func (m *Manager) failed(ctx context.Context, err error) error {
	if e := m.undo(ctx); e != nil {
		return errors.Join(err, fmt.Errorf("and it could not be undone yet, which is tried again: %w", e))
	}
	return err
}

// undo puts back what the trial wrote down; the trial stays until that worked.
func (m *Manager) undo(ctx context.Context) error {
	t := m.state().Trial
	if t == nil {
		return fmt.Errorf("%w: there is no change to decide on: it was undone, or kept already", ErrNotFound)
	}
	u := t.Undo
	if u == nil {
		u = &undo{}
	}
	var errs error
	if u.Tag != nil || u.Segment != nil {
		errs = m.change(func(st *state) error {
			if u.Tag != nil {
				if i := slices.IndexFunc(st.Tags, func(t Tag) bool { return t.ID == u.Tag.ID }); i >= 0 {
					st.Tags[i] = *u.Tag
				}
			}
			if u.Segment != nil {
				putSegment(st, *u.Segment)
			}
			return nil
		})
		if errs == nil {
			errs = m.reconcile(ctx)
		}
		if errs == nil { // machines the segment let go of must really have their firewall back
			st := m.state()
			for id, w := range st.Before {
				for _, s := range w.Sets {
					if !slices.ContainsFunc(st.Segments, func(x Segment) bool { return x.Mode == Enforcing && SetID(x.Tag, m.Mark) == s }) {
						errs = errors.Join(errs, fmt.Errorf("the firewall of machine %s is not back yet", id))
					}
				}
			}
		}
	}
	for id, fw := range u.Firewalls {
		if _, err := m.World.SetFirewall(id, fw); err != nil && !errors.Is(err, virt.ErrNotFound) {
			errs = errors.Join(errs, err)
		}
	}
	if u.Group != "" {
		errs = errors.Join(errs, m.World.DropGroup(ctx, u.Group, u.Port))
	}
	return errors.Join(errs, m.change(func(st *state) error {
		if errs != nil && st.Trial != nil {
			c := *st.Trial
			c.Error = errs.Error()
			st.Trial = &c
			return nil
		}
		st.Trial = nil
		return nil
	}))
}

// EndTrial keeps the change that waits, or undoes it now.
func (m *Manager) EndTrial(ctx context.Context, keep bool) error {
	m.work.Lock()
	defer m.work.Unlock()
	if !keep {
		return m.undo(ctx)
	}
	return m.change(func(st *state) error {
		if st.Trial == nil {
			return fmt.Errorf("%w: there is no change to keep: it was undone already", ErrNotFound)
		}
		if st.Trial.Error != "" || m.now().After(st.Trial.Until) {
			return fmt.Errorf("%w: the time is over, the change is being undone", ErrConflict)
		}
		st.Trial = nil
		return nil
	})
}

func (m *Manager) endOverdue(ctx context.Context, now time.Time) {
	t := m.state().Trial
	if t == nil || now.Before(t.Until) || t.Error != "" && now.Unix()%10 != 0 {
		return
	}
	m.work.Lock()
	defer m.work.Unlock()
	if t := m.state().Trial; t == nil || now.Before(t.Until) {
		return
	}
	if err := m.undo(ctx); err != nil {
		m.Log.Warn("traffic: a change was not kept and could not be undone yet", "change", t.What, "err", err)
		return
	}
	m.Log.Info("traffic: a change was not kept, the old state is back", "change", t.What)
}

// SaveTag creates or changes a tag. When segments in force depend on it, that is a trial.
func (m *Manager) SaveTag(ctx context.Context, t Tag) error {
	if err := t.validate(); err != nil {
		return err
	}
	m.work.Lock()
	defer m.work.Unlock()
	st := m.state()
	old, exists := tagOf(st.Tags, t.ID)
	inForce := exists && slices.ContainsFunc(st.Segments, func(s Segment) bool { return s.Mode == Enforcing && uses(s, t.ID) })
	if inForce {
		if err := m.begin("tag "+t.Name, undo{Tag: &old}); err != nil {
			return err
		}
	}
	err := m.change(func(st *state) error {
		if i := slices.IndexFunc(st.Tags, func(x Tag) bool { return x.ID == t.ID }); i >= 0 {
			st.Tags[i] = t
			return nil
		}
		if len(st.Tags) >= 200 {
			return invalidf("there are 200 tags already")
		}
		st.Tags = append(st.Tags, t)
		return nil
	})
	if !inForce {
		return err
	}
	if err == nil {
		err = m.reconcile(ctx)
	}
	if err != nil {
		return m.failed(ctx, err)
	}
	return nil
}

func uses(s Segment, tag string) bool {
	return s.Tag == tag || slices.ContainsFunc(s.Allow, func(a Allow) bool { return a.From == "tag:"+tag })
}

// DeleteTag removes a tag no segment uses.
func (m *Manager) DeleteTag(id string) error {
	m.work.Lock()
	defer m.work.Unlock()
	return m.change(func(st *state) error {
		i := slices.IndexFunc(st.Tags, func(t Tag) bool { return t.ID == id })
		if i < 0 {
			return fmt.Errorf("%w: no tag %s", ErrNotFound, id)
		}
		for _, s := range st.Segments {
			if uses(s, id) {
				return fmt.Errorf("%w: the segment of tag %s uses this tag: change that first", ErrConflict, s.Tag)
			}
		}
		st.Tags = slices.Delete(st.Tags, i, i+1)
		return nil
	})
}

// SaveSegment creates or changes a segment. A new one only watches; a change of one in force
// is a trial, with what it would block shown first.
func (m *Manager) SaveSegment(ctx context.Context, s Segment, confirmed bool) error {
	m.work.Lock()
	defer m.work.Unlock()
	st := m.state()
	if err := s.validate(st.Tags); err != nil {
		return err
	}
	if _, _, err := Compile(s, st.Tags, m.known(), m.Mark); err != nil {
		return err
	}
	old, exists := segmentOf(st.Segments, s.Tag)
	s.Mode, s.Since, s.Updated = Watching, m.now().UTC(), m.now().UTC()
	if exists {
		s.Mode, s.Since = old.Mode, old.Since
	}
	if s.Mode == Enforcing {
		return m.enforce(ctx, old, s, confirmed)
	}
	return m.change(func(st *state) error { putSegment(st, s); return nil })
}

func putSegment(st *state, s Segment) {
	if i := slices.IndexFunc(st.Segments, func(x Segment) bool { return x.Tag == s.Tag }); i >= 0 {
		st.Segments[i] = s
	} else {
		st.Segments = append(st.Segments, s)
	}
}

// Enforce puts a watching segment in force, as a trial.
func (m *Manager) Enforce(ctx context.Context, tag string, confirmed bool) error {
	m.work.Lock()
	defer m.work.Unlock()
	s, ok := segmentOf(m.state().Segments, tag)
	if !ok {
		return fmt.Errorf("%w: no segment for tag %s", ErrNotFound, tag)
	}
	if s.Mode == Enforcing {
		return fmt.Errorf("%w: the segment is in force already", ErrConflict)
	}
	next := s
	next.Mode, next.Updated = Enforcing, m.now().UTC()
	return m.enforce(ctx, s, next, confirmed)
}

func (m *Manager) enforce(ctx context.Context, old, s Segment, confirmed bool) error {
	if _, err := m.look(ctx); err != nil {
		return err
	}
	bs, err := m.wouldBlock(s, m.state().Tags)
	if err != nil {
		return err
	}
	bs = slices.DeleteFunc(bs, func(b Blocked) bool { return b.Own })
	if len(bs) > 0 && !confirmed {
		return &WouldBlockError{bs}
	}
	if err := m.begin("segment "+s.Tag, undo{Segment: &old}); err != nil {
		return err
	}
	err = m.change(func(st *state) error { putSegment(st, s); return nil })
	if err == nil {
		err = m.reconcile(ctx)
	}
	if err == nil {
		m.mu.RLock()
		p := m.problems[s.Tag]
		m.mu.RUnlock()
		if p != "" {
			err = fmt.Errorf("%w: %s", ErrConflict, p)
		}
	}
	if err != nil {
		return m.failed(ctx, err)
	}
	return nil
}

// Watch takes a segment out of force; it goes on watching.
func (m *Manager) Watch(ctx context.Context, tag string) error {
	return m.loosen(ctx, tag, func(st *state, i int) { st.Segments[i].Mode = Watching })
}

// DeleteSegment removes a segment; its machines get the firewall back they had.
func (m *Manager) DeleteSegment(ctx context.Context, tag string) error {
	return m.loosen(ctx, tag, func(st *state, i int) { st.Segments = slices.Delete(st.Segments, i, i+1) })
}

func (m *Manager) loosen(ctx context.Context, tag string, fn func(st *state, i int)) error {
	m.work.Lock()
	defer m.work.Unlock()
	err := m.change(func(st *state) error {
		i := slices.IndexFunc(st.Segments, func(s Segment) bool { return s.Tag == tag })
		if i < 0 {
			return fmt.Errorf("%w: no segment for tag %s", ErrNotFound, tag)
		}
		if t := st.Trial; t != nil && t.Undo != nil && (t.Undo.Tag != nil || t.Undo.Segment != nil) {
			return fmt.Errorf("%w: keep or undo the change on trial first", ErrConflict)
		}
		fn(st, i)
		return nil
	})
	if err != nil {
		return err
	}
	return m.reconcile(ctx)
}

// Apply puts the accepted rules of a proposal in force, as a trial: in the machine's firewall,
// or for port in a new security group of its software-defined network.
func (m *Manager) Apply(ctx context.Context, uuid string, rules []virt.FirewallRule, port string) error {
	if len(rules) == 0 {
		return invalidf("choose at least one rule: with none, nothing could reach the machine")
	}
	m.work.Lock()
	defer m.work.Unlock()
	ms, err := m.look(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ms, func(x Machine) bool { return x.ID == uuid && x.Host == "" })
	if i < 0 {
		return fmt.Errorf("%w: no machine %s on this host", ErrNotFound, uuid)
	}
	if port != "" {
		if !slices.ContainsFunc(m.World.Ports(uuid), func(p sdn.Port) bool { return p.ID == port }) {
			return fmt.Errorf("%w: the machine has no port %s", ErrNotFound, port)
		}
		g, err := Group("Traffic of "+ms[i].Name, "", rules)
		if err != nil {
			return err
		}
		// The ID is chosen here, so the way back is written down before anything is made.
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		g.ID = hex.EncodeToString(b)
		if err := m.begin("security group of "+ms[i].Name, undo{Group: g.ID, Port: port}); err != nil {
			return err
		}
		if err := m.World.AddGroup(ctx, g, port); err != nil {
			return m.failed(ctx, err)
		}
		return nil
	}
	old, err := m.World.Firewall(uuid)
	if err != nil {
		return err
	}
	if len(old.Adapters) == 0 {
		return fmt.Errorf("%w: the machine has no adapter a firewall can apply to", ErrConflict)
	}
	fw, err := Firewall(old, rules)
	if err != nil {
		return err
	}
	if err := m.begin("firewall of "+ms[i].Name, undo{Firewalls: map[string]virt.Firewall{uuid: old}}); err != nil {
		return err
	}
	res, err := m.World.SetFirewall(uuid, fw)
	if err == nil && res.LiveError != "" {
		err = fmt.Errorf("%w: %s", ErrConflict, res.LiveError)
	}
	if err != nil {
		return m.failed(ctx, err)
	}
	return nil
}

func (m *Manager) ours(set string) bool {
	return strings.HasPrefix(set, "seg-") && strings.HasSuffix(set, "-"+m.Mark)
}

// reconcile makes the rule sets and the machines' firewalls what the segments say: for new
// machines, changed addresses, and machines that no longer have the tag. Called with work held.
func (m *Manager) reconcile(ctx context.Context) error {
	st := m.state()
	enforced := slices.DeleteFunc(slices.Clone(st.Segments), func(s Segment) bool { return s.Mode != Enforcing })
	if len(enforced) == 0 && len(st.Before) == 0 && !slices.ContainsFunc(m.World.Sets(), func(a netacl.ACL) bool { return m.ours(a.ID) }) {
		m.mu.Lock()
		m.problems, m.waiting = map[string]string{}, map[string][]string{}
		m.mu.Unlock()
		return nil
	}
	ms, err := m.look(ctx)
	if err != nil {
		return err // libvirt is away: everything stays as it is
	}
	have := m.sets()
	problems, waiting := map[string]string{}, map[string][]string{}
	problem := func(tag, text string) {
		if problems[tag] != "" {
			text = problems[tag] + "; " + text
		}
		problems[tag] = text
	}
	want, tagsFor := map[string][]string{}, map[string][]string{} // machine → sets, tags
	for _, s := range enforced {
		set, wait, err := Compile(s, st.Tags, ms, m.Mark)
		waiting[s.Tag] = wait
		rules, exists := have[set.ID]
		if err == nil && (!exists || !slices.Equal(rules, set.Rules)) {
			set.Updated = m.now().UTC()
			err = m.World.SaveSet(set)
			exists = exists || err == nil
		}
		if err != nil {
			problem(s.Tag, err.Error()) // the machines keep the set as it was
		}
		if !exists {
			continue
		}
		t, _ := tagOf(st.Tags, s.Tag)
		for _, x := range withTag(t, ms) {
			if x.Host == "" {
				want[x.ID], tagsFor[x.ID] = append(want[x.ID], set.ID), append(tagsFor[x.ID], s.Tag)
			}
		}
	}
	for _, x := range ms {
		before, held := st.Before[x.ID]
		if x.Host != "" || len(want[x.ID]) == 0 && !held {
			continue
		}
		if err := m.settle(x, want[x.ID], before, held); err != nil {
			if len(tagsFor[x.ID]) == 0 {
				m.Log.Warn("traffic: firewall not given back", "machine", x.Name, "err", err)
			}
			for _, t := range tagsFor[x.ID] {
				problem(t, x.Name+": "+err.Error())
			}
		}
	}
	// Machines that are gone took their firewall with them.
	if err := m.change(func(st *state) error {
		for id := range st.Before {
			if !slices.ContainsFunc(ms, func(x Machine) bool { return x.ID == id }) {
				delete(st.Before, id)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	m.mu.Lock()
	m.problems, m.waiting = problems, waiting
	m.mu.Unlock()
	st = m.state()
	for id := range have {
		used := slices.ContainsFunc(enforced, func(s Segment) bool { return SetID(s.Tag, m.Mark) == id })
		for _, w := range st.Before {
			used = used || slices.Contains(w.Sets, id)
		}
		if m.ours(id) && !used {
			if err := m.World.DropSet(ctx, id); err != nil {
				m.Log.Debug("traffic: a rule set no segment needs stays", "set", id, "err", err)
			}
		}
	}
	return nil
}

// settle gives a machine the sets it should follow, or its firewall back as it was.
func (m *Manager) settle(x Machine, sets []string, before was, held bool) error {
	fw, err := m.World.Firewall(x.ID)
	if err != nil {
		return err
	}
	next := fw
	next.ACLs = slices.DeleteFunc(slices.Clone(fw.ACLs), func(id string) bool { return m.ours(id) && !slices.Contains(sets, id) })
	if len(sets) == 0 {
		next.DefaultIn = before.DefaultIn
		if next.DefaultIn == "" {
			next.DefaultIn = "accept"
		}
		// Rules somebody added meanwhile stay in force.
		next.Enabled = fw.Enabled && (before.Enabled || len(next.Rules) > 0 || len(next.ACLs) > 0 || next.AntiSpoof || next.DefaultOut == "drop")
		if _, err := m.World.SetFirewall(x.ID, next); err != nil {
			return err
		}
		return m.change(func(st *state) error { delete(st.Before, x.ID); return nil })
	}
	if len(fw.Adapters) == 0 {
		return errors.New("it has no adapter a firewall can apply to, so the segment does not protect it")
	}
	if !held {
		before = was{Enabled: fw.Enabled, DefaultIn: fw.DefaultIn}
	}
	inForce := len(next.ACLs) == len(fw.ACLs)
	for _, id := range sets {
		inForce = inForce && isProtected(fw, id)
		next = protected(next, id)
	}
	if !held || !slices.Equal(before.Sets, sets) {
		before.Sets = sets
		if err := m.change(func(st *state) error { st.Before[x.ID] = before; return nil }); err != nil {
			return err
		}
	}
	if inForce {
		return nil
	}
	res, err := m.World.SetFirewall(x.ID, next)
	if err == nil && res.LiveError != "" {
		err = errors.New(res.LiveError)
	}
	return err
}
