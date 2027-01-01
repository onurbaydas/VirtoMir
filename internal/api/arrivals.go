package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// A live migration that copies disks makes them here before the machine arrives. When it is
// cut off, because this host or the other one restarted, they stay behind, and the machine can
// never come again: VirtoMir does not write over a file it finds. So this host notes what it
// made for whom, and removes that, and only that, once it is clear that nobody arrived.

// arrival is a machine on its way here.
type arrival struct {
	Name  string        `json:"name"`
	At    time.Time     `json:"at"`
	Files []arrivalFile `json:"files"`
}

// arrivalFile is a disk that did not exist before. ID tells the file made then from another one
// that somebody put there since; 0: not known, and then it stays.
type arrivalFile struct {
	Path string `json:"path"`
	ID   uint64 `json:"id"`
}

type arrivals struct {
	path string // "" keeps them in memory only
	log  *slog.Logger

	mu        sync.Mutex
	list      []arrival
	preparing map[string]bool // their disks are being made right now
}

func openArrivals(stateDir string, log *slog.Logger) *arrivals {
	a := &arrivals{log: log, preparing: map[string]bool{}}
	if stateDir == "" {
		return a
	}
	a.path = filepath.Join(stateDir, "arrivals.json")
	if b, err := os.ReadFile(a.path); err == nil {
		if err := json.Unmarshal(b, &a.list); err != nil {
			a.list = nil
			log.Warn("machines on their way here", "err", atomicfile.Quarantine(a.path, err))
		}
	}
	return a
}

func (a *arrivals) saveLocked() error {
	if a.path == "" {
		return nil
	}
	b, err := json.Marshal(a.list)
	if err != nil {
		return err
	}
	return atomicfile.Write(a.path, b, 0o600)
}

// expect notes the disks a machine brings, of which only those that are not here yet are its own.
func (a *arrivals) expect(name string, paths []string) {
	files := []arrivalFile{}
	for _, p := range paths {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			files = append(files, arrivalFile{Path: p})
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.preparing[name] = true
	a.list = slices.DeleteFunc(a.list, func(x arrival) bool { return x.Name == name })
	if len(files) > 0 {
		a.list = append(a.list, arrival{Name: name, At: time.Now().UTC(), Files: files})
	}
}

// prepared notes which files were made.
func (a *arrivals) prepared(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.preparing, name)
	i := slices.IndexFunc(a.list, func(x arrival) bool { return x.Name == name })
	if i < 0 {
		return
	}
	for j := range a.list[i].Files {
		a.list[i].Files[j].ID = fileID(a.list[i].Files[j].Path)
	}
	if err := a.saveLocked(); err != nil {
		a.log.Warn("disks of a machine on its way here are not noted", "domain", name, "err", err)
	}
}

// arrived forgets the disks of a machine: from here on they are its own, whatever happens to it.
func (a *arrivals) arrived(name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.list)
	a.list = slices.DeleteFunc(a.list, func(x arrival) bool { return x.Name == name })
	if len(a.list) == n {
		return nil
	}
	return a.saveLocked()
}

// sweep removes what machines that never arrived left behind. remove refuses a disk in use.
func (a *arrivals) sweep(domains func() ([]virt.Domain, error), remove func(path string) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.list) == 0 {
		return
	}
	here, err := domains()
	if err != nil {
		return // libvirt does not answer: it is not clear who is here
	}
	n := len(a.list)
	a.list = slices.DeleteFunc(a.list, func(x arrival) bool {
		if a.preparing[x.Name] || slices.ContainsFunc(here, func(d virt.Domain) bool { return d.Name == x.Name }) {
			return false
		}
		for _, f := range x.Files {
			if f.ID == 0 || fileID(f.Path) != f.ID {
				continue // gone, or another file
			}
			if err := remove(f.Path); err != nil {
				a.log.Warn("disk of a machine that never arrived stays", "domain", x.Name, "disk", f.Path, "err", err)
			} else {
				a.log.Info("removed the disk of a machine that never arrived", "domain", x.Name, "disk", f.Path)
			}
		}
		return true
	})
	if len(a.list) != n {
		if err := a.saveLocked(); err != nil {
			a.log.Warn("machines on their way here", "err", err)
		}
	}
}

// sweepArrivals removes the disks of machines whose move here was cut off.
func (s *Server) sweepArrivals() {
	if m, ok := s.backend.(Migrator); ok && s.arrivals != nil {
		s.arrivals.sweep(s.backend.ListDomains, m.RemoveImage)
	}
}

// RunArrivals does so after a restart of this host, and when the other one is gone.
func (s *Server) RunArrivals(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
			s.sweepArrivals()
		}
	}
}

// ownDisks are the paths of the disks that are copied here; only plain, clean paths.
func ownDisks(xml string, targets []string) []string {
	return slices.DeleteFunc(virt.DiskFiles(xml, targets), func(p string) bool {
		return !strings.HasPrefix(p, "/") || filepath.Clean(p) != p
	})
}
