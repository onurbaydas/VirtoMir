package instant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Single things out of a backup (files, mail, databases): the backup runs as a machine without
// a network for as long as somebody takes something from it, then it is thrown away. The
// backup itself is only read.

// forLook marks these machines.
const forLook = "look"

const (
	// LookTime is how long such a machine stays after the last thing done with it.
	LookTime = time.Hour
	lookBoot = 10 * time.Minute
)

// Found is a database server inside a backup.
type Found struct {
	Engine    string          `json:"engine"`
	Version   string          `json:"version"`
	Databases []FoundDatabase `json:"databases"`
	Error     string          `json:"error,omitempty"` // it is installed but does not answer
}

// FoundDatabase is one that a dump can be taken of.
type FoundDatabase struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"sizeBytes"`
	Tables    int    `json:"tables"`
}

// Inside is what was found in a backup. Its files can be looked through in any case.
type Inside struct {
	Databases []Found
	Mailboxes []admin.Mailbox
	Windows   bool // only files there
}

// Finder looks around in a machine that has come up.
type Finder func(ctx context.Context, uuid string, report func(string)) (Inside, error)

// Looks are the machines that are on for what is in them, newest first.
func (s *Service) Looks() []Session { return s.sessions(forLook) }

// Look starts a backup, finds what is in it and answers with the session's ID. A machine that
// is on for the same backup already is used again.
func (s *Service) Look(ctx context.Context, backup, by string, find Finder, report func(string)) (string, error) {
	if backup == "" {
		return "", inputf("Pick a backup.")
	}
	done, err := s.claim("look-" + backup)
	if err != nil {
		return "", err
	}
	defer done()
	for _, x := range s.Looks() {
		if x.Machine.Backup == backup && x.State == Running && x.Ready {
			s.use(x.ID, 0)
			return x.ID, nil
		}
	}
	all, err := s.o.Host.ListBackups(s.dir(), "")
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(all, func(b virt.Backup) bool { return b.ID == backup })
	if i < 0 {
		return "", fmt.Errorf("%w: no backup %s", ErrNotFound, backup)
	}
	report("starting from the backup…")
	id := newID()
	name := "look-" + id + "-" + all[i].Domain
	x, err := s.start(ctx, virt.InstantSpec{Backup: backup, Name: name[:min(len(name), 64)], Network: virt.InstantOff, Throwaway: true}, forLook, by, report)
	if err != nil {
		return "", err
	}
	s.use(x.ID, 1) // it is not thrown away while its system comes up
	defer s.use(x.ID, -1)
	in, err := s.findIn(ctx, x, find, report)
	if err == nil {
		err = s.edit(x.ID, func(y *Session) {
			y.Found, y.Mailboxes, y.Windows, y.Ready = in.Databases, in.Mailboxes, in.Windows, true
		})
	}
	if err != nil {
		if derr := s.Discard(x.ID); derr != nil {
			s.o.Log.Warn("a machine from a backup stays for now", "machine", x.Machine.Name, "err", derr)
		}
		return "", err
	}
	return x.ID, nil
}

func (s *Service) findIn(ctx context.Context, x Session, find Finder, report func(string)) (Inside, error) {
	began := s.now()
	for {
		if err := sleep(ctx, s.every); err != nil {
			return Inside{}, err
		}
		ran := s.now().Sub(began).Round(time.Second)
		st, err := s.o.Host.InstantState(x.Machine)
		switch {
		case err != nil:
			return Inside{}, err
		case !st.Running:
			return Inside{}, fmt.Errorf("the system in the backup stopped by itself after %s", ran)
		case st.Agent:
			return find(ctx, x.Machine.UUID, report)
		case !st.Channel && ran >= quietTime, ran >= lookBoot:
			return Inside{}, errors.New("the system in the backup has no guest agent that answers, and nobody can look inside without one. “Start now…” runs the backup with a console instead")
		}
		report(fmt.Sprintf("waiting for its system (%s)…", ran))
	}
}

// use counts the readers of a machine (0: only looks at it) and gives it time again.
func (s *Service) use(id string, n int) {
	s.mu.Lock()
	if s.using == nil {
		s.using = map[string]int{}
	}
	if s.using[id] += n; s.using[id] <= 0 {
		delete(s.using, id)
	}
	s.mu.Unlock()
	until := s.now().Add(LookTime).UTC()
	_ = s.edit(id, func(y *Session) { y.Until = &until })
}

// Open gives the machine of a look to somebody who reads from it, until done is called.
func (s *Service) OpenLook(id string) (x Session, done func(), err error) {
	if x, err = s.session(id); err != nil {
		return x, nil, err
	}
	if x.Purpose != forLook || x.State != Running || !x.Ready {
		return x, nil, fmt.Errorf("%w: this backup is not open any more", ErrNotFound)
	}
	s.use(id, 1)
	return x, func() { s.use(id, -1) }, nil
}

// lookOver: nobody has read from it for LookTime. One without a time was interrupted.
func (s *Service) lookOver(x Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return x.Purpose == forLook && s.using[x.ID] == 0 && (x.Until == nil || !x.Ready || s.now().After(*x.Until))
}
