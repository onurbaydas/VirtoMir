// Package sharedstore keeps one list of cluster-wide settings (profiles, permissions,
// network ACLs) in a JSON file of -state-dir. Every member has the same list: a change is
// a new version, and members take over a newer one from each other (syncver).
package sharedstore

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/syncver"
)

// Errors for the API.
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("exists")
)

// Invalidf says what is wrong with an item.
func Invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Item is something a store keeps.
type Item interface {
	Key() string   // its ID
	Label() string // its name, which lists are sorted by
}

// Shared is the versioned list members exchange (newest version wins).
type Shared[T Item] struct {
	Version int `json:"version"`
	Items   []T `json:"items"`
}

// Store is one list.
type Store[T Item] struct {
	what, path string
	mu         sync.RWMutex
	version    int
	items      map[string]T
}

// Open loads path ("" keeps the list in memory only); what names an item in messages, for
// example "profile". A missing file is an empty list.
func Open[T Item](what, path string) (*Store[T], error) {
	s := &Store[T]{what: what, path: path, items: map[string]T{}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var d Shared[T]
	if err := json.Unmarshal(raw, &d); err != nil {
		return s, atomicfile.Quarantine(path, err)
	}
	s.set(d)
	return s, nil
}

func (s *Store[T]) set(d Shared[T]) {
	s.version, s.items = d.Version, make(map[string]T, len(d.Items))
	for _, it := range d.Items {
		s.items[it.Key()] = it
	}
}

func (s *Store[T]) shared() Shared[T] {
	d := Shared[T]{Version: s.version, Items: make([]T, 0, len(s.items))}
	for _, it := range s.items {
		d.Items = append(d.Items, it)
	}
	slices.SortFunc(d.Items, func(a, b T) int {
		return cmp.Or(strings.Compare(a.Label(), b.Label()), strings.Compare(a.Key(), b.Key()))
	})
	return d
}

func (s *Store[T]) save(d Shared[T]) error {
	if s.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, raw, 0o600)
}

// change applies fn and saves the new version; a failed save changes nothing.
func (s *Store[T]) change(fn func(items map[string]T) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.shared()
	if err := fn(s.items); err != nil {
		return err
	}
	s.version++
	if err := s.save(s.shared()); err != nil {
		s.set(before)
		return err
	}
	return nil
}

// List returns the items by name.
func (s *Store[T]) List() []T {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shared().Items
}

// Get returns one item.
func (s *Store[T]) Get(id string) (T, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.items[id]
	return it, ok
}

// Create adds an item whose ID is still free.
func (s *Store[T]) Create(it T) error {
	return s.change(func(items map[string]T) error {
		if _, ok := items[it.Key()]; ok {
			return fmt.Errorf("%w: a %s %s exists already", ErrExists, s.what, it.Key())
		}
		items[it.Key()] = it
		return nil
	})
}

// Update replaces an item that exists.
func (s *Store[T]) Update(it T) error {
	return s.change(func(items map[string]T) error {
		if _, ok := items[it.Key()]; !ok {
			return fmt.Errorf("%w: no %s %s", ErrNotFound, s.what, it.Key())
		}
		items[it.Key()] = it
		return nil
	})
}

// Delete removes an item.
func (s *Store[T]) Delete(id string) error {
	return s.change(func(items map[string]T) error {
		if _, ok := items[id]; !ok {
			return fmt.Errorf("%w: no %s %s", ErrNotFound, s.what, id)
		}
		delete(items, id)
		return nil
	})
}

// Shared returns the list with its version.
func (s *Store[T]) Shared() Shared[T] {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.shared()
}

// Adopt takes another member's list if it is newer.
func (s *Store[T]) Adopt(sh Shared[T]) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !syncver.Take(s.what+"s", sh.Version, s.version, sh, s.shared()) {
		return false, nil
	}
	if err := s.save(sh); err != nil {
		return false, err
	}
	s.set(sh)
	return true, nil
}
