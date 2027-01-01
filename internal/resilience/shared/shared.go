// Package shared keeps one JSON document that every cluster member has the same copy of: a
// change is a new version, and members take over a newer one from each other (syncver). The
// parts of internal/resilience keep their settings in such documents.
package shared

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/syncver"
)

// ErrInvalid marks what a person entered wrongly (HTTP 422).
var ErrInvalid = errors.New("invalid")

type invalid struct{ msg string }

func (e invalid) Error() string        { return e.msg }
func (e invalid) Is(target error) bool { return target == ErrInvalid }

// Invalidf says what is wrong with a setting.
func Invalidf(format string, a ...any) error { return invalid{fmt.Sprintf(format, a...)} }

// Envelope is a document as members exchange it.
type Envelope struct {
	Version int             `json:"version"`
	Value   json.RawMessage `json:"value"`
}

// Doc is one document of type T. Get and Change work on copies, so nobody changes it by
// accident through a map or slice they were handed.
type Doc[T any] struct {
	name, path string
	check      func(*T) error
	mu         sync.Mutex
	version    int
	value      T
	changed    func(Envelope)
}

// Open loads path ("" keeps the document in memory only). check fills defaults in and
// refuses bad values; it runs on what is loaded, changed and taken over.
func Open[T any](name, path string, check func(*T) error) (*Doc[T], error) {
	d := &Doc[T]{name: name, path: path, check: check}
	fresh := func() error {
		var zero T
		d.version, d.value = 0, zero
		return d.check(&d.value)
	}
	if path == "" {
		return d, fresh()
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return d, fresh()
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	var env Envelope
	if err = json.Unmarshal(raw, &env); err == nil {
		if err = json.Unmarshal(env.Value, &d.value); err == nil {
			err = d.check(&d.value)
		}
	}
	if err != nil { // the file is kept aside; the defaults are used until it is set up again
		if ferr := fresh(); ferr != nil {
			return nil, ferr
		}
		return d, atomicfile.Quarantine(path, err)
	}
	d.version = env.Version
	return d, nil
}

// OnChange sets who hears of a change made here (to pass it on to the members).
func (d *Doc[T]) OnChange(fn func(Envelope)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.changed = fn
}

func copyOf[T any](v T) T {
	var out T
	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		return v // cannot happen: every document came from JSON
	}
	return out
}

// Get is a copy of the document.
func (d *Doc[T]) Get() T {
	d.mu.Lock()
	defer d.mu.Unlock()
	return copyOf(d.value)
}

// Change lets fn edit a copy, checks it and stores it as a new version. When fn or the
// check fails, nothing changes.
func (d *Doc[T]) Change(fn func(*T) error) (T, error) {
	d.mu.Lock()
	next := copyOf(d.value)
	err := fn(&next)
	if err == nil {
		err = d.check(&next)
	}
	if err == nil {
		err = d.saveLocked(d.version+1, next)
	}
	if err != nil {
		cur := copyOf(d.value)
		d.mu.Unlock()
		return cur, err
	}
	env, tell := d.envelopeLocked(), d.changed
	out := copyOf(d.value)
	d.mu.Unlock()
	if tell != nil {
		tell(env)
	}
	return out, nil
}

func (d *Doc[T]) saveLocked(version int, v T) error {
	if d.path != "" {
		val, err := json.Marshal(v)
		if err != nil {
			return err
		}
		raw, err := json.MarshalIndent(Envelope{Version: version, Value: val}, "", "  ")
		if err != nil {
			return err
		}
		if err := atomicfile.Write(d.path, raw, 0o600); err != nil {
			return err
		}
	}
	d.version, d.value = version, v
	return nil
}

func (d *Doc[T]) envelopeLocked() Envelope {
	raw, _ := json.Marshal(d.value)
	return Envelope{Version: d.version, Value: raw}
}

// Envelope is the document for another member.
func (d *Doc[T]) Envelope() Envelope {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.envelopeLocked()
}

// Adopt takes another member's copy when it is newer (ok tells whether it was).
func (d *Doc[T]) Adopt(env Envelope) (ok bool, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ours := d.envelopeLocked()
	if env.Version == 0 || !syncver.Take(d.name, env.Version, ours.Version, env.Value, ours.Value) {
		return false, nil
	}
	var v T
	if err := json.Unmarshal(env.Value, &v); err != nil {
		return false, fmt.Errorf("%s of a member: %w", d.name, err)
	}
	if err := d.check(&v); err != nil {
		return false, fmt.Errorf("%s of a member: %w", d.name, err)
	}
	if err := d.saveLocked(env.Version, v); err != nil {
		return false, err
	}
	return true, nil
}
