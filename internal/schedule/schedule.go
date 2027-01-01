// Package schedule runs automatic snapshots and backups of machines and keeps only the
// newest few of each (retention). It only ever deletes what it created itself: snapshots
// named "auto-…" and backups marked automatic.
package schedule

import (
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
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

type Kind string

const (
	Snapshots Kind = "snapshot"
	Backups   Kind = "backup"
	// RestoreTests restore the newest backup, start it without a network and delete it again.
	RestoreTests Kind = "restore-test"
)

// Schedule is one recurring job for one machine.
type Schedule struct {
	ID      string `json:"id"`
	Kind    Kind   `json:"kind"`
	Domain  string `json:"domain"` // UUID
	Enabled bool   `json:"enabled"`
	// Every: "hours" (every Hours hours), "daily" (at At) or "weekly" (Weekday at At).
	Every       string `json:"every"`
	Hours       int    `json:"hours,omitempty"`
	At          string `json:"at,omitempty"`          // "HH:MM", local time
	Weekday     int    `json:"weekday,omitempty"`     // 0 = Sunday
	Keep        int    `json:"keep"`                  // how many automatic ones to keep
	KeepDaily   int    `json:"keepDaily,omitempty"`   // GFS: days to keep
	KeepWeekly  int    `json:"keepWeekly,omitempty"`  // GFS: weeks to keep
	KeepMonthly int    `json:"keepMonthly,omitempty"` // GFS: months to keep
	KeepYearly  int    `json:"keepYearly,omitempty"`  // GFS: years to keep
	// FullEvery (backups): 0 or 1 = every backup is full; n > 1 = incremental backups (only what
	// changed since the previous one) with a full one every n backups.
	FullEvery int `json:"fullEvery,omitempty"`

	LastRun    *time.Time `json:"lastRun,omitempty"`
	LastError  string     `json:"lastError,omitempty"`
	LastResult string     `json:"lastResult,omitempty"`
	NextRun    *time.Time `json:"nextRun,omitempty"` // computed, not stored
}

// Settings are global for the scheduler.
type Settings struct {
	// BackupDir is where backups go (an absolute path; NFS mounts work).
	BackupDir string `json:"backupDir"`
	// OldBackupDirs are the earlier backup locations, newest first: the backups made there
	// stay listed, pruned and restorable. Kept by the scheduler, not set by the API.
	OldBackupDirs []string `json:"oldBackupDirs,omitempty"`
}

// Runner does the actual work (implemented by an adapter over *virt.Client).
type Runner interface {
	Snapshot(uuid, name, description string) error
	ListAutoSnapshots(uuid string) ([]string, error) // names starting with AutoPrefix, oldest first
	DeleteSnapshot(uuid, name string) error
	// Backup backs up uuid into dir; fullEvery as in Schedule.FullEvery.
	Backup(ctx context.Context, dir, uuid string, fullEvery int, report func(string)) error
	// PruneBackups removes the automatic backups of uuid in dir that keep rejects; keep gets
	// their creation times and answers which to keep.
	PruneBackups(dir, uuid string, keep func([]time.Time) []bool) (int, error)
	// TestBackup restores the newest backup in dir, checks that it starts, and deletes it.
	TestBackup(ctx context.Context, dir, uuid string, report func(string)) (string, error)
	// MachineExists reports whether the machine uuid is still defined.
	MachineExists(uuid string) (bool, error)
}

// ErrMachineGone is the error of a schedule whose machine no longer exists.
var ErrMachineGone = errors.New("the machine no longer exists; delete this schedule")

// AutoPrefix marks snapshots made by schedules; retention only ever touches these.
const AutoPrefix = "auto-"

// Starter runs a job in the background (implemented by *jobs.Manager).
type Starter func(kind, title string, fn func(ctx context.Context, report func(string)) (string, error))

type Scheduler struct {
	path   string
	log    *slog.Logger
	runner Runner
	start  Starter
	now    func() time.Time

	mu        sync.Mutex
	settings  Settings
	schedules []Schedule
	running   map[string]bool

	lastOverdue time.Time // when the last overdue (missed) schedule was started

	// OnResult, if set, hears how every run ended (err nil = success), e.g. to raise and
	// resolve an alert. It is called without the scheduler's lock held.
	OnResult func(sc Schedule, err error)
}

// Open loads path. defaultBackupDir is used until an admin picks another location
// (virtomird passes <state-dir>/backups).
func Open(path, defaultBackupDir string, runner Runner, start Starter, log *slog.Logger) (*Scheduler, error) {
	s := &Scheduler{path: path, runner: runner, start: start, log: log, now: time.Now,
		settings: Settings{BackupDir: defaultBackupDir}, schedules: []Schedule{}, running: map[string]bool{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var file struct {
		Settings  Settings   `json:"settings"`
		Schedules []Schedule `json:"schedules"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		// Keep the unreadable file: the next save would otherwise replace it with an empty list.
		return s, atomicfile.Quarantine(path, err)
	}
	if file.Settings.BackupDir != "" {
		s.settings = file.Settings
	}
	if file.Schedules != nil {
		s.schedules = file.Schedules
	}
	return s, nil
}

func (s *Scheduler) saveLocked() error {
	if s.path == "" {
		return nil
	}
	file := struct {
		Settings  Settings   `json:"settings"`
		Schedules []Schedule `json:"schedules"`
	}{s.settings, s.schedules}
	for i := range file.Schedules {
		file.Schedules[i].NextRun = nil
	}
	b, _ := json.MarshalIndent(file, "", "  ")
	err := os.MkdirAll(filepath.Dir(s.path), 0o750)
	if err == nil {
		err = atomicfile.Write(s.path, b, 0o600)
	}
	if err != nil && s.log != nil {
		s.log.Warn("save schedules", "err", err)
	}
	return err
}

// Check tells what is wrong with a schedule before it is saved.
func (sc Schedule) Check() error { return sc.validate() }

func (sc Schedule) validate() error {
	if sc.Kind != Snapshots && sc.Kind != Backups && sc.Kind != RestoreTests {
		return errors.New("kind must be snapshot, backup or restore-test")
	}
	if sc.Domain == "" {
		return errors.New("pick a machine")
	}
	switch sc.Every {
	case "hours":
		if !slices.Contains([]int{1, 2, 3, 4, 6, 8, 12}, sc.Hours) {
			return errors.New("every 1, 2, 3, 4, 6, 8 or 12 hours")
		}
	case "daily", "weekly":
		if _, err := time.Parse("15:04", sc.At); err != nil {
			return errors.New("time must look like 03:30")
		}
		if sc.Every == "weekly" && (sc.Weekday < 0 || sc.Weekday > 6) {
			return errors.New("weekday must be 0 (Sunday) to 6")
		}
	default:
		return errors.New("every must be hours, daily or weekly")
	}
	if sc.Kind == RestoreTests {
		return nil
	}
	if sc.Keep < 1 || sc.Keep > 365 {
		return errors.New("keep between 1 and 365")
	}
	for _, n := range []int{sc.KeepDaily, sc.KeepWeekly, sc.KeepMonthly, sc.KeepYearly} {
		if n < 0 || n > 1000 {
			return errors.New("daily, weekly, monthly and yearly counts between 0 and 1000")
		}
	}
	if sc.FullEvery < 0 || sc.FullEvery > 100 {
		return errors.New("a full backup every 0 to 100 backups")
	}
	return nil
}

// Next is the first run time after t.
func (sc Schedule) Next(t time.Time) time.Time {
	switch sc.Every {
	case "hours":
		next := t.Truncate(time.Hour).Add(time.Hour) // on the hour: 00:00, 06:00, 12:00 …
		for next.Hour()%sc.Hours != 0 {
			next = next.Add(time.Hour)
		}
		return next
	default:
		at, _ := time.Parse("15:04", sc.At)
		next := time.Date(t.Year(), t.Month(), t.Day(), at.Hour(), at.Minute(), 0, 0, t.Location())
		if !next.After(t) {
			next = next.AddDate(0, 0, 1)
		}
		if sc.Every == "weekly" {
			for int(next.Weekday()) != sc.Weekday {
				next = next.AddDate(0, 0, 1)
			}
		}
		return next
	}
}

// List returns the schedules (all, or those of one machine) with their next run.
func (s *Scheduler) List(uuid string) []Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Schedule{}
	now := s.now()
	for _, sc := range s.schedules {
		if uuid != "" && sc.Domain != uuid {
			continue
		}
		if sc.Enabled {
			base := now
			if sc.LastRun != nil && sc.LastRun.After(base) {
				base = *sc.LastRun
			}
			n := sc.Next(base)
			sc.NextRun = &n
		}
		out = append(out, sc)
	}
	return out
}

func (s *Scheduler) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

// SetSettings changes the backup location. The folder is created if needed and must be
// writable; the previous location is remembered so its backups stay listed.
func (s *Scheduler) SetSettings(st Settings) error {
	if !filepath.IsAbs(st.BackupDir) || strings.Contains(st.BackupDir, "..") {
		return errors.New("the backup location must be an absolute path")
	}
	st.BackupDir = filepath.Clean(st.BackupDir)
	if err := checkWritable(st.BackupDir); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st.OldBackupDirs = rememberDir(s.settings.OldBackupDirs, s.settings.BackupDir, st.BackupDir)
	s.settings = st
	s.saveLocked()
	return nil
}

// rememberDir is old with prev in front (when the location changes from prev to next),
// without next and without duplicates.
func rememberDir(old []string, prev, next string) []string {
	out := []string{}
	for _, d := range append([]string{prev}, old...) {
		if d == "" {
			continue
		}
		d = filepath.Clean(d)
		if d != next && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// checkWritable creates dir if needed and proves a file can be written in it.
func checkWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("cannot create the backup location %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".virtomir-write-test-*")
	if err != nil {
		return fmt.Errorf("cannot write to the backup location %s: %w", dir, err)
	}
	name := f.Name()
	_, werr := f.WriteString("virtomir")
	cerr := f.Close()
	_ = os.Remove(name)
	if err := errors.Join(werr, cerr); err != nil {
		return fmt.Errorf("cannot write to the backup location %s: %w", dir, err)
	}
	return nil
}

// Put creates or replaces a schedule (by ID).
func (s *Scheduler) Put(sc Schedule) (Schedule, error) {
	if err := sc.validate(); err != nil {
		return sc, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sc.NextRun = nil
	if sc.ID == "" {
		sc.ID = newID()
		s.schedules = append(s.schedules, sc)
		s.saveLocked()
		return sc, nil
	}
	i := slices.IndexFunc(s.schedules, func(x Schedule) bool { return x.ID == sc.ID })
	if i < 0 {
		return sc, fmt.Errorf("no schedule %s", sc.ID)
	}
	sc.LastRun, sc.LastError, sc.LastResult = s.schedules[i].LastRun, s.schedules[i].LastError, s.schedules[i].LastResult
	s.schedules[i] = sc
	s.saveLocked()
	return sc, nil
}

func (s *Scheduler) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.schedules, func(x Schedule) bool { return x.ID == id })
	if i < 0 {
		return fmt.Errorf("no schedule %s", id)
	}
	s.schedules = slices.Delete(s.schedules, i, i+1)
	s.saveLocked()
	return nil
}

// DeleteForDomain removes every schedule of machine uuid (when the machine is deleted) and
// says how many there were.
func (s *Scheduler) DeleteForDomain(uuid string) int {
	if uuid == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.schedules)
	s.schedules = slices.DeleteFunc(s.schedules, func(x Schedule) bool { return x.Domain == uuid })
	if removed := n - len(s.schedules); removed > 0 {
		s.saveLocked()
		return removed
	}
	return 0
}

// Resting are the schedules of machine uuid, without those whose run is going on.
func (s *Scheduler) Resting(uuid string) []Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Schedule
	for _, sc := range s.schedules {
		if sc.Domain == uuid && !s.running[sc.ID] {
			out = append(out, sc)
		}
	}
	return out
}

// Adopt takes over schedules of a machine that came from another host, with what they
// remember. One that is here already stays as it is.
func (s *Scheduler) Adopt(list []Schedule) error {
	for _, sc := range list {
		if sc.ID == "" {
			return errors.New("a schedule without an ID")
		}
		if err := sc.validate(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	before := slices.Clone(s.schedules)
	for _, sc := range list {
		if slices.ContainsFunc(s.schedules, func(x Schedule) bool { return x.ID == sc.ID }) {
			continue
		}
		sc.NextRun = nil
		if sc.LastError == ErrMachineGone.Error() { // it was only looked for in the wrong place
			sc.LastError = ""
		}
		s.schedules = append(s.schedules, sc)
	}
	if err := s.saveLocked(); err != nil {
		s.schedules = before
		return err
	}
	return nil
}

const (
	overdueAfter = 2 * time.Minute // later than this past its slot, a run counts as missed
	overdueGap   = time.Minute     // minimum gap between two catch-up runs
)

// Run checks for due schedules every 30 seconds until ctx ends.
func (s *Scheduler) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tick starts every schedule that is due (missed runs while virtomird was down run once).
func (s *Scheduler) tick(ctx context.Context) {
	s.mu.Lock()
	now := s.now()
	var due []Schedule
	for i := range s.schedules {
		sc := &s.schedules[i]
		if !sc.Enabled || s.running[sc.ID] {
			continue
		}
		if sc.LastRun == nil {
			// Never ran: start from creation, i.e. wait for the first slot.
			t := now
			sc.LastRun = &t
			sc.LastResult = "waiting for the first run"
			continue
		}
		next := sc.Next(*sc.LastRun)
		if !next.After(now) {
			if now.Sub(next) > overdueAfter {
				// Missed while virtomird was down: catch up one at a time, so a host with
				// many overdue schedules does not get all their I/O at once. The rest
				// stay due and are picked up by later ticks.
				if now.Sub(s.lastOverdue) < overdueGap {
					continue
				}
				s.lastOverdue = now
			}
			s.running[sc.ID] = true
			due = append(due, *sc)
		}
	}
	dir := s.settings.BackupDir
	s.mu.Unlock()

	for _, sc := range due {
		s.launch(ctx, sc, dir)
	}
}

func (s *Scheduler) launch(_ context.Context, sc Schedule, dir string) {
	title := map[Kind]string{Snapshots: "Automatic snapshot", Backups: "Automatic backup", RestoreTests: "Restore test"}[sc.Kind]
	s.start(string(sc.Kind), title, func(ctx context.Context, report func(string)) (string, error) {
		finished := false
		defer func() {
			if !finished { // execute panicked: the schedule must not stay "running" for ever
				s.finish(sc.ID, "", errors.New("internal error (see the virtomird log)"))
			}
		}()
		result, err := s.execute(ctx, sc, dir, report)
		finished = true
		s.finish(sc.ID, result, err)
		return result, err
	})
}

// RunNow starts a schedule immediately (the "Run now" button).
func (s *Scheduler) RunNow(id string) error {
	s.mu.Lock()
	i := slices.IndexFunc(s.schedules, func(x Schedule) bool { return x.ID == id })
	if i < 0 {
		s.mu.Unlock()
		return fmt.Errorf("no schedule %s", id)
	}
	if s.running[id] {
		s.mu.Unlock()
		return errors.New("it is already running")
	}
	s.running[id] = true
	sc, dir := s.schedules[i], s.settings.BackupDir
	s.mu.Unlock()
	s.launch(context.Background(), sc, dir)
	return nil
}

func (s *Scheduler) execute(ctx context.Context, sc Schedule, dir string, report func(string)) (string, error) {
	// A machine deleted outside VirtoMir (virsh undefine): say so plainly instead of a
	// libvirt "not found" every time; the Backups page lists the failing schedule.
	if ok, err := s.runner.MachineExists(sc.Domain); err == nil && !ok {
		return "", ErrMachineGone
	}
	switch sc.Kind {
	case Snapshots:
		name := AutoPrefix + s.now().Format("20060102-150405") // seconds: "Run now" twice a minute must not collide
		report("Taking snapshot " + name + "…")
		if err := s.runner.Snapshot(sc.Domain, name, "Taken by a VirtoMir schedule"); err != nil {
			return "", err
		}
		names, err := s.runner.ListAutoSnapshots(sc.Domain)
		if err != nil {
			return s.retentionFailed(sc, fmt.Sprintf("took %s", name), err), nil
		}
		removed := 0
		for _, old := range s.expired(sc.Policy(), names) {
			if err := s.runner.DeleteSnapshot(sc.Domain, old); err != nil {
				return s.retentionFailed(sc, fmt.Sprintf("took %s, removed %d old", name, removed), fmt.Errorf("delete %s: %w", old, err)), nil
			}
			removed++
		}
		return fmt.Sprintf("took %s, removed %d old", name, removed), nil
	case Backups:
		if err := s.runner.Backup(ctx, dir, sc.Domain, sc.FullEvery, report); err != nil {
			return "", err
		}
		n, err := s.runner.PruneBackups(dir, sc.Domain, sc.Policy().Keep)
		if err != nil {
			return s.retentionFailed(sc, fmt.Sprintf("backed up, removed %d old", n), err), nil
		}
		return fmt.Sprintf("backed up, removed %d old", n), nil
	case RestoreTests:
		return s.runner.TestBackup(ctx, dir, sc.Domain, report)
	}
	return "", fmt.Errorf("unknown kind %s", sc.Kind)
}

// retentionFailed is the result of a run whose snapshot or backup was made but whose
// clean-up of old ones failed: the run succeeded, the result says what was not removed.
func (s *Scheduler) retentionFailed(sc Schedule, done string, err error) string {
	if s.log != nil {
		s.log.Warn("schedule retention failed", "schedule", sc.ID, "kind", sc.Kind, "domain", sc.Domain, "err", err)
	}
	return done + "; removing old ones failed: " + err.Error()
}

// expired is the automatic snapshots (oldest first) the policy no longer keeps. A name that
// does not carry its time is never removed.
func (s *Scheduler) expired(p Policy, names []string) []string {
	var times []time.Time
	var dated []string
	for _, n := range names {
		if t, err := time.ParseInLocation("20060102-150405", strings.TrimPrefix(n, AutoPrefix), time.Local); err == nil {
			times, dated = append(times, t), append(dated, n)
		}
	}
	var out []string
	for i, k := range p.Keep(times) {
		if !k {
			out = append(out, dated[i])
		}
	}
	return out
}

func (s *Scheduler) finish(id, result string, err error) {
	s.mu.Lock()
	delete(s.running, id)
	i := slices.IndexFunc(s.schedules, func(x Schedule) bool { return x.ID == id })
	if i < 0 {
		s.mu.Unlock()
		return
	}
	now := s.now()
	sc := &s.schedules[i]
	sc.LastRun, sc.LastResult, sc.LastError = &now, result, ""
	if err != nil {
		sc.LastError, sc.LastResult = err.Error(), ""
	}
	s.saveLocked()
	done, hook := *sc, s.OnResult
	s.mu.Unlock()
	if hook != nil {
		hook(done, err)
	}
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
