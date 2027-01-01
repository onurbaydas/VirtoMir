// Package diskkeys keeps the keys of encrypted machine disks: the passphrase of each disk's
// LUKS header, in a sealed file of this host, in Vault or OpenBao (transit or KV), or on a KMIP
// key server. A key can be locked (the machine does not start until it is unlocked), changed,
// destroyed (which makes the disk unreadable for ever) and written into a recovery file. Every
// member of a cluster has the same list, so that a machine starts wherever it is moved to.
package diskkeys

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/sealed"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

func invalidf(format string, a ...any) error { return sharedstore.Invalidf(format, a...) }

func notFound(id string) error {
	return fmt.Errorf("%w: this host does not know the disk key %s", sharedstore.ErrNotFound, id)
}

// AwayError: the key service did not answer; the key may well be there.
type AwayError struct {
	Service string
	Err     error
}

func (e *AwayError) Error() string {
	return fmt.Sprintf("the key service %s does not answer: %v", e.Service, e.Err)
}
func (e *AwayError) Unwrap() error { return e.Err }

// Untouched is what Rekey's do returns when it certainly did not write to the disk.
type Untouched struct{ Err error }

func (e *Untouched) Error() string { return e.Err.Error() }
func (e *Untouched) Unwrap() error { return e.Err }

// Refusal: the key exists but is not given out, or the service said no.
type Refusal struct{ Message string }

func (e *Refusal) Error() string { return e.Message }

// States of a key.
const (
	Active    = "active"
	Locked    = "locked"    // kept, but not given out until somebody unlocks it
	Destroyed = "destroyed" // gone; the entry says what it was for
)

// Uses of a key.
const (
	UseDisk  = "disk"  // QEMU opens the disk with it
	UseGuest = "guest" // given to a confidential machine after it proved what it is
)

// Material is one passphrase: itself, or what its service finds it with.
type Material struct {
	Service string `json:"service"`
	Ref     string `json:"ref,omitempty"`
	Secret  []byte `json:"secret,omitempty"`
}

// Key is the key of one disk. Its ID is the UUID of the libvirt secret the disk names.
type Key struct {
	ID          string    `json:"id"`
	Use         string    `json:"use"`
	Machine     string    `json:"machine"` // UUID
	MachineName string    `json:"machineName"`
	Target      string    `json:"target"`
	State       string    `json:"state"`
	Created     time.Time `json:"created"`
	Changed     time.Time `json:"changed"` // when the passphrase was made
	// Exported is when it was last written into a recovery file; the zero time: never, or not
	// since it changed.
	Exported time.Time `json:"exported,omitzero"`
	Version  int       `json:"version"`

	Now Material `json:"now"`
	// Next is the passphrase of a change that has not finished; Old are earlier ones, which
	// backups made before a change still need.
	Next *Material  `json:"next,omitempty"`
	Old  []Material `json:"old,omitempty"`
}

// Info is a key without what opens it.
type Info struct {
	ID          string    `json:"id"`
	Use         string    `json:"use"`
	Machine     string    `json:"machine"`
	MachineName string    `json:"machineName"`
	Target      string    `json:"target"`
	State       string    `json:"state"`
	Service     string    `json:"service"`
	ServiceName string    `json:"serviceName"`
	Created     time.Time `json:"created"`
	Changed     time.Time `json:"changed"`
	Exported    time.Time `json:"exported,omitzero"`
	Unfinished  bool      `json:"unfinished"` // a change of the key was interrupted
	OldVersions int       `json:"oldVersions"`
}

type file struct {
	Services map[string]Service `json:"services"`
	Keys     map[string]Key     `json:"keys"`
}

// Store has the keys and the services.
type Store struct {
	mu   sync.Mutex
	d    file
	f    *sealed.File
	busy map[string]bool // keys being changed
	now  func() time.Time
}

// Open reads the sealed file at path.
func Open(path string) (*Store, error) {
	s := &Store{busy: map[string]bool{}, now: func() time.Time { return time.Now().UTC() }}
	f, err := sealed.Open(path, &s.d)
	s.f = f
	if s.d.Services == nil {
		s.d.Services = map[string]Service{}
	}
	if s.d.Keys == nil {
		s.d.Keys = map[string]Key{}
	}
	return s, err
}

// change saves what fn did, or undoes it.
func (s *Store) change(fn func(d *file) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := file{Services: maps.Clone(s.d.Services), Keys: maps.Clone(s.d.Keys)}
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.f.Save(next); err != nil {
		return err
	}
	s.d = next
	return nil
}

func builtin() Service { return Service{ID: BuiltinID, Name: "This host", Kind: Builtin} }

func (s *Store) service(id string) (Service, error) {
	if id == BuiltinID {
		return builtin(), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sv, ok := s.d.Services[id]; ok && !sv.Deleted {
		return sv, nil
	}
	return Service{}, fmt.Errorf("%w: no key service %s", sharedstore.ErrNotFound, id)
}

// Services lists them without their secrets, the built-in one first.
func (s *Store) Services() []Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Service{}
	for _, sv := range s.d.Services {
		if !sv.Deleted {
			out = append(out, sv.Public())
		}
	}
	slices.SortFunc(out, func(a, b Service) int { return strings.Compare(a.Name, b.Name) })
	return append([]Service{builtin()}, out...)
}

// SaveService adds a service (no ID) or changes one, after it answered. Secrets left empty
// stay as they are, unless the address changes: they are only ever sent where they were meant for.
func (s *Store) SaveService(ctx context.Context, sv Service) (Service, error) {
	if sv.ID == BuiltinID {
		return sv, invalidf("the built-in store has no settings")
	}
	sv.Deleted = false
	if sv.ID != "" {
		old, err := s.service(sv.ID)
		if err != nil {
			return sv, err
		}
		if old.Kind != sv.Kind {
			return sv, invalidf("the kind of a key service cannot change; add another one")
		}
		if sv.Token == "" && sv.SecretID == "" && sv.ClientKey == "" && strings.TrimRight(sv.Address, "/") == old.Address {
			sv.Token, sv.SecretID, sv.ClientKey = old.Token, old.SecretID, old.ClientKey
			if sv.RoleID != "" && sv.RoleID != old.RoleID {
				return sv, invalidf("enter the secret ID of the new role")
			}
		}
		sv.Version = old.Version
	} else {
		sv.ID, sv.Version = newID(), 0
	}
	if err := sv.check(); err != nil {
		return sv, err
	}
	k, err := sv.keeper()
	if err != nil {
		return sv, err
	}
	if _, err := k.test(ctx); err != nil {
		return sv, err
	}
	sv.Version++
	return sv.Public(), s.change(func(d *file) error { d.Services[sv.ID] = sv; return nil })
}

// DeleteService forgets a service no key is kept in.
func (s *Store) DeleteService(id string) error {
	return s.change(func(d *file) error {
		sv, ok := d.Services[id]
		if !ok || sv.Deleted {
			return fmt.Errorf("%w: no key service %s", sharedstore.ErrNotFound, id)
		}
		for _, k := range d.Keys {
			if k.uses(id) {
				return &Refusal{fmt.Sprintf("the key of %s %s is kept there: move it to another service first", k.MachineName, k.Target)}
			}
		}
		d.Services[id] = Service{ID: id, Deleted: true, Version: sv.Version + 1}
		return nil
	})
}

func (k Key) uses(service string) bool {
	return k.State != Destroyed && (k.Now.Service == service || k.Next != nil && k.Next.Service == service ||
		slices.ContainsFunc(k.Old, func(m Material) bool { return m.Service == service }))
}

// Test asks a service whether it is there and lets us in.
func (s *Store) Test(ctx context.Context, id string) (string, error) {
	sv, err := s.service(id)
	if err != nil {
		return "", err
	}
	k, err := sv.keeper()
	if err != nil {
		return "", err
	}
	return k.test(ctx)
}

// Renew keeps the tokens of Vault services alive.
func (s *Store) Renew(ctx context.Context) error {
	s.mu.Lock()
	all := maps.Clone(s.d.Services)
	s.mu.Unlock()
	var errs []error
	for _, sv := range all {
		if sv.Deleted || sv.Kind != Transit && sv.Kind != KV {
			continue
		}
		k, err := sv.keeper()
		if err == nil {
			switch v := k.(type) {
			case transitKeeper:
				err = v.renew(ctx)
			case kvKeeper:
				err = v.renew(ctx)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// List is every key, by machine.
func (s *Store) List() []Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Info{}
	for _, k := range s.d.Keys {
		out = append(out, s.infoLocked(k))
	}
	slices.SortFunc(out, func(a, b Info) int {
		return cmp.Or(strings.Compare(a.MachineName, b.MachineName), strings.Compare(a.Target, b.Target), a.Created.Compare(b.Created))
	})
	return out
}

func (s *Store) infoLocked(k Key) Info {
	i := Info{ID: k.ID, Use: k.Use, Machine: k.Machine, MachineName: k.MachineName, Target: k.Target, State: k.State, Service: k.Now.Service,
		Created: k.Created, Changed: k.Changed, Exported: k.Exported, Unfinished: k.Next != nil, OldVersions: len(k.Old)}
	if i.Service == BuiltinID {
		i.ServiceName = builtin().Name
	} else {
		i.ServiceName = s.d.Services[i.Service].Name
	}
	return i
}

// Info is one key.
func (s *Store) Info(id string) (Info, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.d.Keys[strings.ToLower(id)]
	return s.infoLocked(k), ok
}

func (s *Store) key(id string) (Key, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.d.Keys[strings.ToLower(id)]
	if !ok {
		return Key{}, notFound(id)
	}
	return k, nil
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// newPassphrase has 256 random bits, as text that can be typed into cryptsetup.
func newPassphrase() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return []byte(base64.RawURLEncoding.EncodeToString(b))
}

func (s *Store) put(ctx context.Context, service, id string, secret []byte) (Material, error) {
	sv, err := s.service(service)
	if err != nil {
		return Material{}, err
	}
	k, err := sv.keeper()
	if err != nil {
		return Material{}, err
	}
	m, err := k.put(ctx, id, secret)
	if err != nil {
		return Material{}, err
	}
	// What cannot be read back must never encrypt anything.
	if b, err := k.get(ctx, m); err != nil || string(b) != string(secret) {
		_ = k.drop(ctx, m)
		return Material{}, errors.Join(&Refusal{sv.Name + " took the key but does not give it back"}, err)
	}
	return m, nil
}

func (s *Store) read(ctx context.Context, m Material) ([]byte, error) {
	sv, err := s.service(m.Service)
	if err != nil {
		return nil, err
	}
	k, err := sv.keeper()
	if err != nil {
		return nil, err
	}
	return k.get(ctx, m)
}

func (s *Store) drop(ctx context.Context, m Material) error {
	sv, err := s.service(m.Service)
	if err != nil {
		return err
	}
	k, err := sv.keeper()
	if err != nil {
		return err
	}
	return k.drop(ctx, m)
}

// New makes a key for a disk and keeps it in service.
func (s *Store) New(ctx context.Context, service, use, machine, machineName, target string) (Info, error) {
	id := newID()
	m, err := s.put(ctx, cmp.Or(service, BuiltinID), id, newPassphrase())
	if err != nil {
		return Info{}, err
	}
	now := s.now()
	k := Key{ID: id, Use: cmp.Or(use, UseDisk), Machine: strings.ToLower(machine), MachineName: machineName, Target: target, State: Active, Created: now, Changed: now, Version: 1, Now: m}
	if err := s.change(func(d *file) error { d.Keys[id] = k; return nil }); err != nil {
		_ = s.drop(ctx, m)
		return Info{}, err
	}
	i, _ := s.Info(id)
	return i, nil
}

// DiskKey is what opens a disk now. It says plainly why it does not when it does not.
func (s *Store) DiskKey(ctx context.Context, id string) ([]byte, error) {
	k, err := s.key(id)
	if err != nil {
		return nil, err
	}
	if k.Use == UseGuest {
		return nil, &Refusal{"this key is only given to the machine itself, after it proved what it runs"}
	}
	if err := k.usable(); err != nil {
		return nil, err
	}
	return s.read(ctx, k.Now)
}

// GuestKey is a key for a confidential machine; the caller has checked its report.
func (s *Store) GuestKey(ctx context.Context, id string) ([]byte, error) {
	k, err := s.key(id)
	if err != nil {
		return nil, err
	}
	if k.Use != UseGuest {
		return nil, &Refusal{"this key opens a disk on the host; it is not given to machines"}
	}
	if err := k.usable(); err != nil {
		return nil, err
	}
	return s.read(ctx, k.Now)
}

func (k Key) usable() error {
	switch {
	case k.State == Locked:
		return &Refusal{"the key is locked; an administrator has to unlock it first"}
	case k.State == Destroyed:
		return &Refusal{"the key was destroyed: nobody can read this disk any more"}
	case k.Next != nil:
		return &Refusal{"a change of this key was interrupted; run it again (Change key) before the disk is used"}
	}
	return nil
}

// DiskKeys are all passphrases of a key, the newest first: a backup may be older than the
// last change.
func (s *Store) DiskKeys(ctx context.Context, id string) ([][]byte, error) {
	k, err := s.key(id)
	if err != nil {
		return nil, err
	}
	if k.State != Active || k.Use != UseDisk {
		return nil, cmp.Or(k.usable(), error(&Refusal{"this key is only given to the machine itself"}))
	}
	list := append([]Material{k.Now}, k.Old...)
	if k.Next != nil {
		list = append(list, *k.Next)
	}
	var out [][]byte
	var errs []error
	for _, m := range list {
		if b, err := s.read(ctx, m); err == nil {
			out = append(out, b)
		} else {
			errs = append(errs, err)
		}
	}
	if len(out) == 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func (s *Store) update(id string, fn func(k *Key) error) error {
	return s.change(func(d *file) error {
		k, ok := d.Keys[strings.ToLower(id)]
		if !ok {
			return notFound(id)
		}
		k.Old = slices.Clone(k.Old)
		if err := fn(&k); err != nil {
			return err
		}
		k.Version++
		d.Keys[k.ID] = k
		return nil
	})
}

// Lock keeps a key from being given out, or gives it out again.
func (s *Store) Lock(id string, on bool) error {
	return s.update(id, func(k *Key) error {
		if k.State == Destroyed {
			return &Refusal{"the key was destroyed"}
		}
		k.State = Active
		if on {
			k.State = Locked
		}
		return nil
	})
}

// Destroy makes the key disappear, here and at its service: the disk and its backups can never
// be read again. A service that is away keeps the key from being destroyed, not half destroyed.
func (s *Store) Destroy(ctx context.Context, id string) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	if k.State == Destroyed {
		return nil
	}
	all := append([]Material{k.Now}, k.Old...)
	if k.Next != nil {
		all = append(all, *k.Next)
	}
	for _, m := range all {
		if err := s.drop(ctx, m); err != nil {
			return err
		}
	}
	return s.update(id, func(k *Key) error {
		k.State, k.Now, k.Next, k.Old = Destroyed, Material{Service: k.Now.Service}, nil, nil
		return nil
	})
}

// Rekey changes the passphrase. do adds next to the disk and takes old away; it must be able
// to run again after it was interrupted, in whatever state it left the disk. The new passphrase
// is safe in its service before do sees it, and the old one stays for older backups.
func (s *Store) Rekey(ctx context.Context, id, service string, do func(old, next []byte) error) error {
	id = strings.ToLower(id)
	s.mu.Lock()
	k, ok := s.d.Keys[id]
	switch {
	case !ok:
		s.mu.Unlock()
		return notFound(id)
	case s.busy[id]:
		s.mu.Unlock()
		return &Refusal{"this key is being changed right now"}
	case k.State != Active:
		s.mu.Unlock()
		return &Refusal{"the key is " + k.State}
	case k.Use != UseDisk:
		s.mu.Unlock()
		return &Refusal{"the disk of this key is opened inside the machine; change it there"}
	}
	s.busy[id] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.busy, id); s.mu.Unlock() }()

	old, err := s.read(ctx, k.Now)
	if err != nil {
		return err
	}
	fresh := k.Next == nil
	if fresh {
		m, err := s.put(ctx, cmp.Or(service, k.Now.Service), id, newPassphrase())
		if err != nil {
			return err
		}
		if err := s.update(id, func(k *Key) error { k.Next = &m; return nil }); err != nil {
			_ = s.drop(ctx, m)
			return err
		}
		k.Next = &m
	}
	next, err := s.read(ctx, *k.Next)
	if err != nil {
		return err
	}
	if err := do(old, next); err != nil {
		var un *Untouched
		if fresh && errors.As(err, &un) { // the disk still has only the old one: nothing is left half done
			if uerr := s.update(id, func(k *Key) error { k.Next = nil; return nil }); uerr != nil {
				return errors.Join(err, uerr)
			}
			_ = s.drop(ctx, *k.Next)
		}
		return err
	}
	return s.update(id, func(k *Key) error {
		if k.Next == nil {
			return nil
		}
		k.Old = append([]Material{k.Now}, k.Old...)
		k.Now, k.Next, k.Changed, k.Exported = *k.Next, nil, s.now(), time.Time{}
		return nil
	})
}

// Move keeps a key's passphrase, unchanged, in another service.
func (s *Store) Move(ctx context.Context, id, service string) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	if err := k.usable(); err != nil {
		return err
	}
	if k.Now.Service == service {
		return nil
	}
	moved := []Material{}
	for _, m := range append([]Material{k.Now}, k.Old...) {
		b, err := s.read(ctx, m)
		if err == nil {
			m, err = s.put(ctx, service, k.ID, b)
		}
		if err != nil {
			for _, x := range moved {
				_ = s.drop(ctx, x)
			}
			return err
		}
		moved = append(moved, m)
	}
	err = s.update(id, func(c *Key) error {
		if c.Version != k.Version {
			return &Refusal{"the key changed meanwhile; try again"}
		}
		c.Now, c.Old = moved[0], moved[1:]
		return nil
	})
	if err != nil {
		return err
	}
	for _, m := range append([]Material{k.Now}, k.Old...) {
		_ = s.drop(ctx, m) // the same passphrase; a copy that stays there is no loss
	}
	return nil
}

// DropOld forgets the earlier passphrases of a key: backups made before the change cannot be
// restored any more.
func (s *Store) DropOld(ctx context.Context, id string) error {
	k, err := s.key(id)
	if err != nil {
		return err
	}
	for _, m := range k.Old {
		if err := s.drop(ctx, m); err != nil {
			return err
		}
	}
	return s.update(id, func(k *Key) error { k.Old = nil; return nil })
}

// Rewrap makes a new version of a transit service's key and wraps every disk key with it.
// The disks do not notice. It answers how many keys were wrapped anew.
func (s *Store) Rewrap(ctx context.Context, service string) (int, error) {
	sv, err := s.service(service)
	if err != nil {
		return 0, err
	}
	kp, err := sv.keeper()
	if err != nil {
		return 0, err
	}
	t, ok := kp.(transitKeeper)
	if !ok {
		return 0, invalidf("only a transit key service has a wrapping key to change")
	}
	if err := t.rotate(ctx); err != nil {
		return 0, err
	}
	s.mu.Lock()
	keys := slices.Collect(maps.Values(s.d.Keys))
	s.mu.Unlock()
	n := 0
	for _, k := range keys {
		if !k.uses(service) {
			continue
		}
		refs := map[string]string{}
		all := append([]Material{k.Now}, k.Old...)
		if k.Next != nil {
			all = append(all, *k.Next)
		}
		for _, m := range all {
			if m.Service != service {
				continue
			}
			w, err := t.rewrap(ctx, m)
			if err != nil {
				return n, err
			}
			refs[m.Ref] = w.Ref
		}
		swap := func(m *Material) {
			if r, ok := refs[m.Ref]; ok && m.Service == service {
				m.Ref = r
			}
		}
		if err := s.update(k.ID, func(k *Key) error {
			swap(&k.Now)
			for i := range k.Old {
				swap(&k.Old[i])
			}
			if k.Next != nil {
				next := *k.Next
				swap(&next)
				k.Next = &next
			}
			return nil
		}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Rename keeps the names in the list current.
func (s *Store) Rename(id, machine, name, target string) error {
	k, err := s.key(id)
	if err != nil || k.Machine == strings.ToLower(machine) && k.MachineName == name && k.Target == target {
		return err
	}
	return s.update(id, func(k *Key) error {
		k.Machine, k.MachineName, k.Target = strings.ToLower(machine), name, target
		return nil
	})
}

// Bundle is what members of a cluster give each other: everything, over their own
// authenticated and encrypted channel.
type Bundle struct {
	Services []Service `json:"services"`
	Keys     []Key     `json:"keys"`
}

// Bundle has all keys and services.
func (s *Store) Bundle() Bundle {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := Bundle{Services: slices.Collect(maps.Values(s.d.Services)), Keys: slices.Collect(maps.Values(s.d.Keys))}
	slices.SortFunc(b.Services, func(x, y Service) int { return strings.Compare(x.ID, y.ID) })
	slices.SortFunc(b.Keys, func(x, y Key) int { return strings.Compare(x.ID, y.ID) })
	return b
}

// Digest tells two members whether they have the same list, without the list.
func (s *Store) Digest() string {
	raw, _ := json.Marshal(s.Bundle())
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

var idRE = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// Merge takes over what is newer in another member's list.
func (s *Store) Merge(b Bundle) (int, error) {
	for _, k := range b.Keys {
		if !idRE.MatchString(k.ID) || !slices.Contains([]string{Active, Locked, Destroyed}, k.State) {
			return 0, invalidf("the list of disk keys has an entry that is none")
		}
	}
	for _, sv := range b.Services {
		if !idRE.MatchString(sv.ID) {
			return 0, invalidf("the list of key services has an entry that is none")
		}
		if !sv.Deleted {
			if err := sv.check(); err != nil {
				return 0, err
			}
		}
	}
	s.mu.Lock()
	n := 0
	for _, sv := range b.Services {
		if newerService(sv, s.d.Services[sv.ID]) {
			n++
		}
	}
	for _, k := range b.Keys {
		if newer(k, s.d.Keys[k.ID]) {
			n++
		}
	}
	s.mu.Unlock()
	if n == 0 {
		return 0, nil
	}
	return n, s.change(func(d *file) error {
		for _, sv := range b.Services {
			if newerService(sv, d.Services[sv.ID]) {
				d.Services[sv.ID] = sv
			}
		}
		for _, k := range b.Keys {
			if newer(k, d.Keys[k.ID]) {
				d.Keys[k.ID] = k
			}
		}
		return nil
	})
}

// newer decides which of two entries is kept. Every member decides the same way, also when two
// changed one at the same moment: destroyed goes before locked, locked before active.
func newer(theirs, ours Key) bool {
	rank := map[string]int{Active: 1, Locked: 2, Destroyed: 3}
	return cmp.Or(cmp.Compare(theirs.Version, ours.Version), cmp.Compare(rank[theirs.State], rank[ours.State]), compareJSON(theirs, ours)) > 0
}

func newerService(theirs, ours Service) bool {
	return cmp.Or(cmp.Compare(theirs.Version, ours.Version), compareJSON(theirs, ours)) > 0
}

func compareJSON(a, b any) int {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Compare(x, y)
}
