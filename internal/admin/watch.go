package admin

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

// Seen is what a look at a watched server found.
type Seen struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	At       time.Time `json:"at"`
	Error    string    `json:"error,omitempty"`
	System   System    `json:"system"`
	Security int       `json:"securityUpdates"`
	Updates  int       `json:"updates"`
	// Certificates that configurations use, by path: days left.
	Certificates map[string]int `json:"certificates"`
	slowAt       time.Time
}

// Watcher looks at the watched servers again and again; the alerts and the list read what it
// found last.
type Watcher struct {
	mu   sync.Mutex
	seen map[string]Seen
	done bool // every watched server had its first look
}

const (
	watchEvery = 3 * time.Minute
	// slowEvery is for what costs a server more: updates and certificates.
	slowEvery = 6 * time.Hour
)

// Run looks until ctx ends. find gives a watched server's connection and name.
func (w *Watcher) Run(ctx context.Context, ids func() []string, find func(id string) (Host, string, error)) {
	for {
		list := ids()
		gate := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, id := range list {
			wg.Go(func() {
				gate <- struct{}{}
				defer func() { <-gate }()
				h, name, err := find(id)
				if h == nil && err == nil {
					w.drop(id) // it is off on purpose
					return
				}
				w.Look(ctx, id, name, h, err)
			})
		}
		wg.Wait()
		w.mu.Lock()
		for id := range w.seen {
			if !slices.Contains(list, id) {
				delete(w.seen, id)
			}
		}
		w.done = true
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(watchEvery):
		}
	}
}

func (w *Watcher) drop(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.seen, id)
}

// Look looks at one server now.
func (w *Watcher) Look(ctx context.Context, id, name string, h Host, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	w.mu.Lock()
	s := w.seen[id]
	w.mu.Unlock()
	s.ID, s.Name, s.Error = id, name, ""
	var y System
	if err == nil {
		y, err = Look(ctx, h)
	}
	if err != nil {
		s.Error = lastWords(err.Error())
	} else {
		s.System, s.At = y, time.Now().UTC()
		if time.Since(s.slowAt) > slowEvery {
			s.slowAt = time.Now()
			if u, err := Waiting(ctx, h, false); err == nil {
				s.Updates, s.Security = len(u.Packages), 0
				for _, p := range u.Packages {
					if p.Security {
						s.Security++
					}
				}
			}
			s.Certificates = map[string]int{}
			if cs, err := Certificates(ctx, h); err == nil {
				for _, c := range cs {
					if len(c.UsedBy) > 0 || c.Certbot != "" {
						s.Certificates[c.Path] = c.Days
					}
				}
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen == nil {
		w.seen = map[string]Seen{}
	}
	w.seen[id] = s
}

// Seen returns what the last look at each watched server found.
func (w *Watcher) Seen() []Seen {
	w.mu.Lock()
	defer w.mu.Unlock()
	l := make([]Seen, 0, len(w.seen))
	for _, s := range w.seen {
		l = append(l, s)
	}
	return l
}

// FullDisks are the file systems of s above pct.
func (s Seen) FullDisks(pct float64) map[string]float64 {
	m := map[string]float64{}
	for _, d := range s.System.Disks {
		if d.Type == "iso9660" || d.Type == "squashfs" || strings.HasPrefix(d.Path, "/snap/") || d.Total == 0 {
			continue
		}
		if p := float64(d.Used) / float64(d.Total) * 100; p > pct {
			m[d.Path] = p
		}
	}
	return m
}

// Looked says whether the first round is over: before, a missing server says nothing.
func (w *Watcher) Looked() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.done
}
