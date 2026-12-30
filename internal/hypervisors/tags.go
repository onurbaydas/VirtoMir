package hypervisors

// What VirtoMir itself knows about the machines of other hypervisors: who made them and which
// project they belong to. The platforms never see it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Tag is what is noted about one machine.
type Tag struct {
	Project string `json:"project,omitempty"`
	Owner   string `json:"owner,omitempty"`
}

// Key names a machine of any hypervisor in permissions, schedules and tags. A UUID has no colon,
// so it is never mistaken for a machine of this host.
func Key(hypervisor, id string) string { return hypervisor + ":" + id }

// SplitKey is the other way round.
func SplitKey(key string) (hypervisor, id string, ok bool) {
	hypervisor, id, ok = strings.Cut(key, ":")
	return hypervisor, id, ok && hypervisor != "" && id != ""
}

// UUID is made from a key, always the same, where only a UUID will do.
func UUID(key string) string {
	h := sha256.Sum256([]byte("virtomir:" + strings.ToLower(key)))
	h[6], h[8] = h[6]&0x0f|0x80, h[8]&0x3f|0x80
	x := hex.EncodeToString(h[:16])
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// Tag is what is noted about the machine; keys are compared without case, as permissions do.
func (m *Manager) Tag(key string) Tag {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.Tags[strings.ToLower(key)]
}

// SetTag changes the note; edit gets the one there is.
func (m *Manager) SetTag(key string, edit func(*Tag)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key = strings.ToLower(key)
	old := m.cfg.Tags[key]
	t := old
	if edit(&t); t == old {
		return nil
	}
	if m.cfg.Tags == nil {
		m.cfg.Tags = map[string]Tag{}
	}
	if m.cfg.Tags[key] = t; t == (Tag{}) {
		delete(m.cfg.Tags, key)
	}
	if err := m.save(); err != nil {
		m.cfg.Tags[key] = old
		return err
	}
	return nil
}

// Forget drops the note about a machine that was deleted.
func (m *Manager) Forget(key string) {
	if err := m.SetTag(key, func(t *Tag) { *t = Tag{} }); err != nil {
		m.log.Warn("forget a machine", "machine", key, "err", err)
	}
}

// untag drops the notes about a host's machines; m.mu is held and the settings saved later.
func (m *Manager) untag(prefix string) {
	n := len(m.cfg.Tags)
	for k := range m.cfg.Tags {
		if strings.HasPrefix(k, strings.ToLower(prefix)) {
			delete(m.cfg.Tags, k)
		}
	}
	if len(m.cfg.Tags) != n {
		if err := m.save(); err != nil {
			m.log.Warn("forget the machines of a host", "err", err)
		}
	}
}

func (m *Manager) tagged(ms []Machine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range ms {
		t := m.cfg.Tags[strings.ToLower(Key(ms[i].Hypervisor, ms[i].ID))]
		ms[i].Project, ms[i].Owner = t.Project, t.Owner
	}
}

// Tagged are the machines the last look found, with their notes: what projects and quotas count.
func (m *Manager) Tagged() []Machine {
	var out []Machine
	for _, s := range m.Seen() {
		out = append(out, slices.Clone(s.Machines)...)
	}
	m.tagged(out)
	return out
}

// ---- backups and schedules -------------------------------------------------------------------

// of finds the hypervisor of a key.
func (m *Manager) of(key string) (Hypervisor, string, error) {
	hv, id, ok := SplitKey(key)
	if !ok {
		return nil, "", invalidf("no such machine")
	}
	h, err := m.Get(hv)
	return h, id, err
}

// turn waits until no other backup or scheduled snapshot of the machine runs: platforms refuse
// one during the other, and schedules like to start at the same minute.
func (m *Manager) turn(ctx context.Context, key string) (done func(), err error) {
	v, _ := m.turns.LoadOrStore(key, make(chan struct{}, 1))
	c := v.(chan struct{})
	select {
	case c <- struct{}{}:
		return func() { <-c }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Backup writes the machine into the backup folder dir.
func (m *Manager) Backup(ctx context.Context, log *slog.Logger, dir virt.BackupDir, key string, automatic bool, report func(string)) (virt.Backup, error) {
	h, id, err := m.of(key)
	if err != nil {
		return virt.Backup{}, err
	}
	s, ok := h.(Saver)
	if !ok {
		return virt.Backup{}, refusedf("machines of this platform cannot be backed up from here")
	}
	done, err := m.turn(ctx, key)
	if err != nil {
		return virt.Backup{}, err
	}
	defer done()
	d, err := h.Machine(ctx, id)
	if err != nil {
		return virt.Backup{}, err
	}
	hv, _, _ := SplitKey(key)
	b := virt.Backup{Domain: d.Name, DomainUUID: UUID(key), Automatic: automatic, Live: d.State == "running",
		Foreign: &virt.ForeignMachine{Hypervisor: hv, Host: m.nameOf(hv), Machine: id}}
	return virt.BackupForeign(ctx, log, dir, b, func(folder string) (string, error) { return s.Save(ctx, id, folder, report) }, report)
}

func (m *Manager) nameOf(id string) string {
	if r, ok := m.Remote(id); ok {
		return r.Name
	}
	return kindNames[id]
}

// Exists: a host that does not answer says nothing about its machines.
func (m *Manager) Exists(ctx context.Context, key string) (bool, error) {
	h, id, err := m.of(key)
	if err != nil {
		return false, nil // the host was removed
	}
	ms, err := h.Machines(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(ms, func(x Machine) bool { return x.ID == id }), nil
}

// AutoSnapshots are those the schedules made, oldest first.
func (m *Manager) AutoSnapshots(ctx context.Context, key string) ([]string, error) {
	h, id, err := m.of(key)
	if err != nil {
		return nil, err
	}
	d, err := h.Machine(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range d.Snapshots {
		if strings.HasPrefix(s.Name, schedule.AutoPrefix) {
			out = append(out, s.Name)
		}
	}
	slices.Sort(out) // their names are their times
	return out, nil
}

// SnapshotKey takes or deletes the snapshot name of the machine.
func (m *Manager) SnapshotKey(key, do, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	h, id, err := m.of(key)
	if err != nil {
		return err
	}
	done, err := m.turn(ctx, key)
	if err != nil {
		return err
	}
	defer done()
	return h.Snapshot(ctx, id, do, name)
}

// Revert takes the machine back to a snapshot and starts it again if it ran: most platforms
// leave it off after a snapshot of its disks alone.
func Revert(ctx context.Context, h Hypervisor, id, name string) error {
	before, err := h.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := h.Snapshot(ctx, id, "restore", name); err != nil || before.State != "running" {
		return err
	}
	after, err := h.Machine(ctx, id)
	if err != nil || after.State != "stopped" {
		return err
	}
	return h.Action(ctx, id, "start")
}

// NameOfKey is what people call the machine, "" for one of this host.
func (m *Manager) NameOfKey(key string) string {
	hv, id, ok := SplitKey(key)
	if m == nil || !ok {
		return ""
	}
	m.watch.mu.Lock()
	defer m.watch.mu.Unlock()
	for _, x := range m.watch.seen[hv].Machines {
		if x.ID == id {
			return x.Name
		}
	}
	return id
}
