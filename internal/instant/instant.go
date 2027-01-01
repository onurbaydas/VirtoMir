// Package instant puts backups to use without restoring them first. A machine starts straight
// from a backup and moves out of it in the background (this file); backups prove themselves in
// networks that lead nowhere, on a schedule, with a report (proof.go); and each new backup is
// compared with the machine's own past to notice an encryption by ransomware (sense.go).
//
// internal/virt does the work on the host (instant.go there); this package decides what happens
// when, and keeps it in one file, so a restart of VirtoMir finishes or undoes what was going on.
package instant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/dr"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Host is what the package needs of this host (implemented by *virt.Client).
type Host interface {
	ListBackups(dir virt.BackupDir, uuid string) ([]virt.Backup, error)
	BackupChain(ctx context.Context, dir virt.BackupDir, id string) (virt.Backup, [][]string, error)
	HoldBackup(dir virt.BackupDir, id, key, what string) error
	ReleaseBackup(dir virt.BackupDir, id, key string) error

	PlanInstant(ctx context.Context, dir virt.BackupDir, spec virt.InstantSpec) (virt.InstantMachine, error)
	StartInstant(ctx context.Context, m virt.InstantMachine, report func(string)) error
	InstantState(m virt.InstantMachine) (virt.InstantState, error)
	MoveInstant(ctx context.Context, m virt.InstantMachine, limitMiB uint64, report func(string)) error
	DiscardInstant(m virt.InstantMachine) error
	CloseBackup(m virt.InstantMachine, last bool) (untouched bool)

	InstantNetworks(dir virt.BackupDir, id string) ([]string, error)
	CreateIsolatedNetwork(name string) error
	DropIsolatedNetwork(name string) error
	Screenshot(uuid string) ([]byte, error)
	AgentAnswers(uuid string) bool
	GuestInfo(uuid string) (virt.GuestInfo, error)
	GuestExec(ctx context.Context, uuid string, argv []string) (virt.GuestExecResult, error)
}

var _ Host = (*virt.Client)(nil)

// Starter runs a job in the background (as in internal/schedule).
type Starter func(kind, title string, fn func(ctx context.Context, report func(string)) (string, error))

// Options is what the daemon gives.
type Options struct {
	Dir       string // where the state and the pictures are kept
	Host      Host
	BackupDir func() string
	Start     Starter
	Log       *slog.Logger
	// Recovery lists the recovery plans that can be proven too (nil: none).
	Recovery func() []dr.RecoveryPlan
	// OnProof hears how the proof of a machine's backup ended (nil error: proven).
	OnProof func(machineUUID, name string, err error)
	// OnSuspect hears of a backup that looks as if its machine had been encrypted.
	OnSuspect func(name, reason string)
}

// forProof marks the machines of a proof; the others stay and move out of the backup.
const forProof = "proof"

// States of a session.
const (
	Starting   = "starting"
	Running    = "running" // from the backup
	Moving     = "moving"
	Moved      = "moved" // stands alone; kept in the list for a while
	Discarding = "discarding"
)

// Session is one machine that was started from a backup.
type Session struct {
	ID       string              `json:"id"`
	Purpose  string              `json:"purpose,omitempty"`
	State    string              `json:"state"`
	Machine  virt.InstantMachine `json:"machine"`
	Network  string              `json:"network"`
	By       string              `json:"by"`
	Started  time.Time           `json:"started"`
	ReadySec float64             `json:"readySec,omitempty"` // until it ran
	Finished *time.Time          `json:"finished,omitempty"`
	Error    string              `json:"error,omitempty"` // why the last move stopped
	// Untouched: the backup's files are as they were before (said when it is finished).
	Untouched *bool `json:"untouched,omitempty"`
	// These belong to a backup that is open for what is in it (look.go).
	Ready     bool            `json:"ready,omitempty"`
	Windows   bool            `json:"windows,omitempty"`
	Found     []Found         `json:"found,omitempty"`
	Mailboxes []admin.Mailbox `json:"mailboxes,omitempty"`
	Until     *time.Time      `json:"until,omitempty"`
}

// Settings are for the whole host.
type Settings struct {
	// SenseOff turns the comparison of backups off (sense.go).
	SenseOff bool `json:"senseOff"`
	// MoveLimitMiB caps how fast a machine moves out of its backup, per second (0: no cap).
	MoveLimitMiB uint64 `json:"moveLimitMiB"`
}

type state struct {
	Settings Settings            `json:"settings"`
	Sessions []Session           `json:"sessions"`
	Networks []string            `json:"networks"` // isolated ones that exist now
	Plans    []Plan              `json:"plans"`
	Proofs   []Proof             `json:"proofs"` // newest first
	Senses   map[string]*History `json:"senses"` // by machine UUID
}

const keepFinished = 20

// Errors the API answers with 404 and 409.
var (
	ErrNotFound = errors.New("not found")
	ErrBusy     = errors.New("something else is happening with this right now; try again when it is done")
)

// InputError is a wrong request; the message is for the user.
type InputError struct{ Message string }

func (e *InputError) Error() string { return e.Message }

func inputf(format string, a ...any) error { return &InputError{fmt.Sprintf(format, a...)} }

// Service is safe for concurrent use.
type Service struct {
	o    Options
	path string

	mu    sync.Mutex
	st    state
	using map[string]int  // readers of the machines of look.go
	busy  map[string]bool // sessions and "proof" that a goroutine of this process works on
	bad   error           // the state file could not be read: nothing is started

	now   func() time.Time
	every time.Duration // between two looks at a machine that is coming up
	// measure compares a backup with the one before it (a variable for tests).
	measure func(ctx context.Context, prev, cur backupFiles) (Measure, error)
}

// Open loads the state. With an error the service still answers.
func Open(o Options) (*Service, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	s := &Service{o: o, path: filepath.Join(o.Dir, "instant.json"), busy: map[string]bool{}, now: time.Now, every: 3 * time.Second, measure: measureFiles}
	raw, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	case err == nil:
		if jerr := json.Unmarshal(raw, &s.st); jerr != nil {
			err = atomicfile.Quarantine(s.path, jerr)
			s.st = state{}
		}
	default:
		s.bad = err
	}
	if s.st.Senses == nil {
		s.st.Senses = map[string]*History{}
	}
	return s, err
}

func (s *Service) saveLocked() error {
	if s.bad != nil {
		return s.bad
	}
	raw, err := json.MarshalIndent(s.st, "", "  ")
	if err == nil {
		err = os.MkdirAll(s.o.Dir, 0o750)
	}
	if err == nil {
		err = atomicfile.Write(s.path, raw, 0o600)
	}
	if err != nil {
		s.o.Log.Error("save the machines started from backups", "err", err)
	}
	return err
}

// change edits the state and stores it.
func (s *Service) change(fn func(*state)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.st)
	return s.saveLocked()
}

// claim makes the caller the only one that works on key.
func (s *Service) claim(key string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[key] {
		return nil, ErrBusy
	}
	s.busy[key] = true
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.busy, key)
	}), nil
}

func (s *Service) dir() virt.BackupDir { return virt.BackupDir(s.o.BackupDir()) }

// Settings returns the settings.
func (s *Service) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Settings
}

// SetSettings changes them.
func (s *Service) SetSettings(st Settings) error {
	if st.MoveLimitMiB > 1<<20 {
		return inputf("The limit is at most 1048576 MiB per second.")
	}
	return s.change(func(x *state) { x.Settings = st })
}

// Sessions lists the machines, newest first. Those of a proof belong to the proof,
// those that are on for their databases are in Looks.
func (s *Service) Sessions() []Session { return s.sessions("") }

func (s *Service) sessions(purpose string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Session{}
	for _, x := range s.st.Sessions {
		if x.Purpose == purpose {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b Session) int { return b.Started.Compare(a.Started) })
	return out
}

func (s *Service) session(id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.st.Sessions, func(x Session) bool { return x.ID == id }); i >= 0 {
		return s.st.Sessions[i], nil
	}
	return Session{}, fmt.Errorf("%w: no machine from a backup with this ID", ErrNotFound)
}

func (s *Service) edit(id string, fn func(*Session)) error {
	return s.change(func(st *state) {
		if i := slices.IndexFunc(st.Sessions, func(x Session) bool { return x.ID == id }); i >= 0 {
			fn(&st.Sessions[i])
		}
	})
}

func (s *Service) forget(id string) {
	_ = s.change(func(st *state) {
		st.Sessions = slices.DeleteFunc(st.Sessions, func(x Session) bool { return x.ID == id })
	})
}

// Request asks for a machine from a backup.
type Request struct {
	Backup  string `json:"backup"`
	Name    string `json:"name"`
	Pool    string `json:"pool"`
	Network string `json:"network"` // off (default) or backup
	Force   bool   `json:"force"`
}

// Start starts a machine from a backup.
func (s *Service) Start(ctx context.Context, r Request, by string, report func(string)) (Session, error) {
	r.Network = cmp.Or(r.Network, virt.InstantOff)
	if r.Backup == "" {
		return Session{}, inputf("Pick a backup.")
	}
	if r.Network != virt.InstantOff && r.Network != virt.InstantBackup {
		return Session{}, inputf("The network is off or backup.")
	}
	return s.start(ctx, virt.InstantSpec{Backup: r.Backup, Name: r.Name, Pool: r.Pool, Network: r.Network, Force: r.Force}, "", by, report)
}

func (s *Service) start(ctx context.Context, spec virt.InstantSpec, purpose, by string, report func(string)) (Session, error) {
	began := s.now()
	m, err := s.o.Host.PlanInstant(ctx, s.dir(), spec)
	if err != nil {
		return Session{}, err
	}
	x := Session{ID: newID(), Purpose: purpose, State: Starting, Machine: m, Network: spec.Network, By: by, Started: began.UTC()}
	done, err := s.claim(x.ID)
	if err != nil {
		return x, err
	}
	defer done()
	// Written down before anything is made: after a crash the next start of VirtoMir undoes it.
	if err := s.change(func(st *state) { st.Sessions = append(st.Sessions, x) }); err != nil {
		s.mu.Lock()
		s.st.Sessions = slices.DeleteFunc(s.st.Sessions, func(y Session) bool { return y.ID == x.ID })
		s.mu.Unlock()
		return x, fmt.Errorf("write down what is started: %w", err)
	}
	err = s.o.Host.HoldBackup(virt.BackupDir(m.Dir), m.Backup, useKey(x.ID), "the machine "+m.Name+" runs from it")
	if err == nil {
		err = s.o.Host.StartInstant(ctx, m, report)
	}
	if err != nil {
		// Through the usual way out: what cannot be undone now stays listed and is tried again.
		_ = s.discard(x.ID)
		return x, err
	}
	x.State, x.ReadySec = Running, s.now().Sub(began).Seconds()
	return x, s.edit(x.ID, func(y *Session) { y.State, y.ReadySec = x.State, x.ReadySec })
}

func useKey(id string) string { return "run-" + id }

// release lets the backup go and says whether it is as it was.
func (s *Service) release(x Session) bool {
	s.mu.Lock()
	last := !slices.ContainsFunc(s.st.Sessions, func(y Session) bool {
		return y.ID != x.ID && y.State != Moved && y.Machine.Origin == x.Machine.Origin
	})
	s.mu.Unlock()
	same := s.o.Host.CloseBackup(x.Machine, last)
	if err := s.o.Host.ReleaseBackup(virt.BackupDir(x.Machine.Dir), x.Machine.Backup, useKey(x.ID)); err != nil {
		s.o.Log.Warn("the mark of a backup in use stays", "backup", x.Machine.Backup, "err", err)
	}
	return same
}

// Move copies the rest of the backup into the machine's own disks; it then stands alone.
func (s *Service) Move(ctx context.Context, id string, report func(string)) error {
	done, err := s.claim(id)
	if err != nil {
		return err
	}
	defer done()
	x, err := s.session(id)
	if err != nil {
		return err
	}
	if x.Purpose != "" || x.State != Running && x.State != Moving {
		return inputf("%s is not a machine to move out of a backup.", x.Machine.Name)
	}
	if err := s.edit(id, func(y *Session) { y.State, y.Error = Moving, "" }); err != nil {
		return err
	}
	if err := s.o.Host.MoveInstant(ctx, x.Machine, s.Settings().MoveLimitMiB, report); err != nil {
		if ctx.Err() == nil { // else VirtoMir is stopping: Run goes on with it
			_ = s.edit(id, func(y *Session) { y.State, y.Error = Running, err.Error() })
		}
		return err
	}
	s.finish(x)
	return nil
}

func (s *Service) finish(x Session) {
	same, now := s.release(x), s.now().UTC()
	_ = s.change(func(st *state) {
		n := 0
		for i := len(st.Sessions) - 1; i >= 0; i-- {
			y := &st.Sessions[i]
			if y.ID == x.ID {
				y.State, y.Finished, y.Untouched, y.Error = Moved, &now, &same, ""
			}
			if y.State == Moved {
				if n++; n > keepFinished {
					st.Sessions = slices.Delete(st.Sessions, i, i+1)
				}
			}
		}
	})
}

// Discard deletes the machine and what it wrote; the backup stays.
func (s *Service) Discard(id string) error {
	done, err := s.claim(id)
	if err != nil {
		return err
	}
	defer done()
	return s.discard(id)
}

func (s *Service) discard(id string) error {
	x, err := s.session(id)
	if err != nil {
		return err
	}
	if x.State == Moved {
		s.forget(id) // only the line in the list: the machine is an ordinary one now
		return nil
	}
	if err := s.edit(id, func(y *Session) { y.State = Discarding }); err != nil {
		return err
	}
	if err := s.o.Host.DiscardInstant(x.Machine); err != nil {
		_ = s.edit(id, func(y *Session) { y.Error = err.Error() })
		return err
	}
	if !s.release(x) {
		s.o.Log.Error("a backup is not as it was before a machine ran from it; verify it", "backup", x.Machine.Backup)
	}
	s.forget(id)
	return nil
}

// Run keeps things going until ctx ends: it finishes or undoes what a restart interrupted, runs
// the proofs that are due and looks at new backups.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.reconcile()
		s.startDue()
		if err := s.SenseNew(ctx); err != nil && ctx.Err() == nil {
			s.o.Log.Warn("compare backups", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) reconcile() {
	s.mu.Lock()
	list, proof := slices.Clone(s.st.Sessions), s.busy["proof"]
	s.mu.Unlock()
	for _, x := range list {
		if x.State == Moved || x.Purpose == forProof && proof {
			continue
		}
		done, err := s.claim(x.ID)
		if err != nil {
			continue // somebody is at it
		}
		resume := s.look(x.ID)
		done()
		if resume {
			s.o.Start("instant-move", "Move "+x.Machine.Name+" out of its backup", func(ctx context.Context, report func(string)) (string, error) {
				return x.Machine.UUID, s.Move(ctx, x.ID, report)
			})
		}
	}
	if done, err := s.claim("proof"); err == nil { // none runs: its networks are leftovers
		s.dropNetworks()
		done()
	}
}

// look puts one session in order; resume: its move has to go on.
func (s *Service) look(id string) (resume bool) {
	x, err := s.session(id)
	if err != nil || x.State == Moved {
		return false
	}
	if x.State == Starting || x.State == Discarding || x.Purpose == forProof || s.lookOver(x) {
		if err := s.discard(x.ID); err != nil {
			s.o.Log.Warn("a machine from a backup stays for now", "machine", x.Machine.Name, "err", err)
		}
		return false
	}
	st, err := s.o.Host.InstantState(x.Machine)
	switch {
	case err != nil:
		return false // libvirt does not answer: later
	case st.Gone: // deleted elsewhere
		s.release(x)
		s.forget(x.ID)
	case !st.Reads: // moved elsewhere, or the move ended while VirtoMir was away
		s.finish(x)
	case x.State == Moving:
		return true
	}
	return false
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
