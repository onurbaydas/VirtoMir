package admin

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"slices"
	"strings"
	"sync"

	"github.com/onurbaydas/virtomir/internal/sealed"
)

// Entry is a server that is reached over SSH: one of its own, or a machine of this host whose
// guest agent runs no programs.
type Entry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"` // host or host:port
	User    string `json:"user"`
	// VM is the UUID of the machine of this host it is the way into.
	VM string `json:"vm,omitempty"`
	// Sudo is the user's password, where sudo asks for it.
	Sudo string `json:"sudo,omitempty"`
	// Via is the ID of the entry it is reached through.
	Via string `json:"via,omitempty"`
}

// Addr is the address with its port.
func (e Entry) Addr() string {
	if _, _, err := net.SplitHostPort(e.Address); err == nil {
		return e.Address
	}
	return net.JoinHostPort(strings.Trim(e.Address, "[]"), "22")
}

// Registry keeps the entries, encrypted: they can hold passwords.
type Registry struct {
	mu    sync.Mutex
	file  *sealed.File
	state registryState
}

type registryState struct {
	Servers []Entry `json:"servers"`
	// Watch are the IDs of the servers that are looked at for the alerts.
	Watch []string `json:"watch"`
}

// OpenRegistry reads the entries of path; empty: they live in memory. The registry can be used
// also with an error.
func OpenRegistry(path string) (*Registry, error) {
	r := &Registry{}
	if path == "" {
		return r, nil
	}
	var err error
	r.file, err = sealed.Open(path, &r.state)
	return r, err
}

// List returns all of them, by name.
func (r *Registry) List() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := slices.Clone(r.state.Servers)
	slices.SortFunc(l, func(a, b Entry) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return l
}

// Find returns the entry with an ID, or of a machine.
func (r *Registry) Find(match func(Entry) bool) (Entry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := slices.IndexFunc(r.state.Servers, match); i >= 0 {
		return r.state.Servers[i], true
	}
	return Entry{}, false
}

// Put adds an entry, or replaces the one with its ID; it returns it with its ID.
func (r *Registry) Put(e Entry) (Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := slices.Clone(r.state.Servers)
	if i := slices.IndexFunc(next, func(o Entry) bool { return o.ID == e.ID && e.ID != "" }); i >= 0 {
		next[i] = e
	} else {
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		e.ID = "ssh-" + hex.EncodeToString(b)
		next = append(next, e)
	}
	return e, r.save(registryState{next, r.state.Watch})
}

// Delete forgets an entry; the server itself is not touched.
func (r *Registry) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(r.state.Servers), func(e Entry) bool { return e.ID == id })
	if len(next) == len(r.state.Servers) {
		return notFoundf("there is no such server")
	}
	return r.save(registryState{next, slices.DeleteFunc(slices.Clone(r.state.Watch), func(w string) bool { return w == id })})
}

func (r *Registry) save(next registryState) error {
	if r.file != nil {
		if err := r.file.Save(next); err != nil {
			return err
		}
	}
	r.state = next
	return nil
}

// Watched lists the servers that are looked at for the alerts.
func (r *Registry) Watched() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.state.Watch)
}

// SetWatched starts or stops looking at one.
func (r *Registry) SetWatched(id string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(r.state.Watch), func(w string) bool { return w == id })
	if on {
		next = append(next, id)
	}
	return r.save(registryState{r.state.Servers, next})
}
