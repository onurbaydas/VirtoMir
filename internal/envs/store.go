package envs

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/sealed"
)

const (
	keepFailed = 20 // copies that came to nothing, and finished trials
	maxLog     = 200
)

type state struct {
	Environments []Environment `json:"environments"`
	Copies       []Copy        `json:"copies"`
	Trials       []Trial       `json:"trials"`
	// Deliveries are the webhook calls already acted on.
	Deliveries []string `json:"deliveries,omitempty"`
}

// Store keeps environments, copies and trials in envs.json and the webhook secrets in
// envs-secrets, both in the state folder.
type Store struct {
	path    string
	log     *slog.Logger
	mu      sync.Mutex
	st      state
	secrets map[string]string // environment ID → webhook secret
	sealed  *sealed.File
}

// OpenStore reads the state folder ("" keeps everything in memory). An unreadable file is set
// aside with an error; the store works then, empty.
func OpenStore(dir string, log *slog.Logger) (*Store, error) {
	s := &Store{log: log, secrets: map[string]string{}}
	if dir == "" {
		return s, nil
	}
	s.path = filepath.Join(dir, "envs.json")
	var errs []error
	raw, err := os.ReadFile(s.path)
	if err == nil {
		if jerr := json.Unmarshal(raw, &s.st); jerr != nil {
			s.st = state{}
			errs = append(errs, atomicfile.Quarantine(s.path, jerr))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	s.sealed, err = sealed.Open(filepath.Join(dir, "envs-secrets"), &s.secrets)
	if s.secrets == nil {
		s.secrets = map[string]string{}
	}
	return s, errors.Join(append(errs, err)...)
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s.st, "", " ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, raw, 0o600)
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func clone[T any](v T) T {
	var out T
	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		return v
	}
	return out
}

// Environments lists them by name.
func (s *Store) Environments() []Environment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Environment{}, clone(s.st.Environments)...)
}

func (s *Store) Environment(id string) (Environment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.st.Environments {
		if e.ID == id {
			return clone(e), nil
		}
	}
	return Environment{}, ErrNotFound
}

// SaveEnvironment adds (no ID) or replaces an environment.
func (s *Store) SaveEnvironment(e Environment, user string) (Environment, error) {
	if err := e.Validate(); err != nil {
		return e, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.st.Environments, func(o Environment) bool { return o.Name == e.Name && o.ID != e.ID }) {
		return e, refusedf("an environment named %s exists already", e.Name)
	}
	old := s.st.Environments
	list := slices.Clone(old)
	if e.ID == "" {
		e.ID, e.Created, e.CreatedBy = newID(), time.Now().UTC(), user
		list = append(list, e)
	} else {
		i := slices.IndexFunc(list, func(o Environment) bool { return o.ID == e.ID })
		if i < 0 {
			return e, ErrNotFound
		}
		e.Created, e.CreatedBy = list[i].Created, list[i].CreatedBy
		list[i] = e
	}
	s.st.Environments = list
	if err := s.saveLocked(); err != nil {
		s.st.Environments = old
		return e, err
	}
	return clone(e), nil
}

// DeleteEnvironment forgets an environment, never its machines. Copies have to go first.
func (s *Store) DeleteEnvironment(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.st.Environments, func(e Environment) bool { return e.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	if slices.ContainsFunc(s.st.Copies, func(c Copy) bool { return c.Environment == id && c.State != Failed }) {
		return refusedf("this environment still has copies; delete them first")
	}
	old := s.st.Environments
	s.st.Environments = slices.Delete(slices.Clone(old), i, i+1)
	if err := s.saveLocked(); err != nil {
		s.st.Environments = old
		return err
	}
	if _, ok := s.secrets[id]; ok {
		delete(s.secrets, id)
		return s.saveSecretsLocked()
	}
	return nil
}

func (s *Store) saveSecretsLocked() error {
	if s.sealed == nil {
		return nil
	}
	return s.sealed.Save(s.secrets)
}

// NewSecret makes a new webhook secret; it is shown once.
func (s *Store) NewSecret(id string) (string, error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.st.Environments, func(e Environment) bool { return e.ID == id }) {
		return "", ErrNotFound
	}
	s.secrets[id] = hex.EncodeToString(b)
	return s.secrets[id], s.saveSecretsLocked()
}

// Secret is an environment's webhook secret, "" when it has none.
func (s *Store) Secret(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secrets[id]
}

// FirstDelivery records a webhook call and reports whether it is new.
func (s *Store) FirstDelivery(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.st.Deliveries, id) {
		return false
	}
	s.st.Deliveries = append(s.st.Deliveries, id)
	if n := len(s.st.Deliveries) - 500; n > 0 {
		s.st.Deliveries = slices.Clone(s.st.Deliveries[n:])
	}
	s.logSave()
	return true
}

func (s *Store) logSave() {
	if err := s.saveLocked(); err != nil && s.log != nil {
		s.log.Error("save environments", "err", err)
	}
}

// Copies lists the copies, newest first.
func (s *Store) Copies() []Copy {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Copy{}, clone(s.st.Copies)...)
	slices.Reverse(out)
	return out
}

func (s *Store) Copy(id string) (Copy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.st.Copies {
		if c.ID == id {
			return clone(c), nil
		}
	}
	return Copy{}, ErrNotFound
}

// reserve adds a copy unless check, called with the present ones, objects.
func (s *Store) reserve(c Copy, check func([]Copy) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := check(s.st.Copies); err != nil {
		return err
	}
	old := s.st.Copies
	list := append(slices.Clone(old), c)
	failed := 0
	for _, o := range list {
		if o.State == Failed {
			failed++
		}
	}
	list = slices.DeleteFunc(list, func(o Copy) bool {
		if o.State != Failed || failed <= keepFailed {
			return false
		}
		failed--
		return true
	})
	s.st.Copies = list
	if err := s.saveLocked(); err != nil {
		s.st.Copies = old
		return err
	}
	return nil
}

// updateCopy changes a copy in place and returns it as it is then.
func (s *Store) updateCopy(id string, f func(*Copy)) (Copy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Copies {
		if s.st.Copies[i].ID == id {
			f(&s.st.Copies[i])
			s.logSave()
			return clone(s.st.Copies[i]), nil
		}
	}
	return Copy{}, ErrNotFound
}

// claim moves a copy to state to if ok says so; it is how two operations on one copy are
// kept apart.
func (s *Store) claim(id string, to State, ok func(Copy) error) (Copy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Copies {
		c := &s.st.Copies[i]
		if c.ID != id {
			continue
		}
		if err := ok(*c); err != nil {
			return Copy{}, err
		}
		c.State = to
		return clone(*c), s.saveLocked()
	}
	return Copy{}, ErrNotFound
}

func (s *Store) removeCopy(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Copies = slices.DeleteFunc(s.st.Copies, func(c Copy) bool { return c.ID == id })
	s.logSave()
}

func addLine(log []LogLine, text string, bad bool) []LogLine {
	log = append(log, LogLine{At: time.Now().UTC(), Text: text, Bad: bad})
	if n := len(log) - maxLog; n > 0 {
		log = slices.Clone(log[n:])
	}
	return log
}

// IsCopy reports whether a machine belongs to a copy.
func (s *Store) IsCopy(uuid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.st.Copies, func(c Copy) bool {
		return slices.ContainsFunc(c.Machines, func(m CopyMachine) bool { return m.UUID != "" && m.UUID == uuid })
	})
}

// Trials lists the trials, newest first.
func (s *Store) Trials() []Trial {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Trial{}, clone(s.st.Trials)...)
	slices.Reverse(out)
	return out
}

func (s *Store) Trial(id string) (Trial, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.st.Trials {
		if t.ID == id {
			return clone(t), nil
		}
	}
	return Trial{}, ErrNotFound
}

func (s *Store) addTrial(t Trial) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.st.Trials) >= 50 {
		i := slices.IndexFunc(s.st.Trials, func(t Trial) bool { return !t.busy() })
		if i < 0 {
			return refusedf("too many trials run at the same time")
		}
		s.st.Trials = slices.Delete(s.st.Trials, i, i+1)
	}
	s.st.Trials = append(s.st.Trials, t)
	return s.saveLocked()
}

func (s *Store) updateTrial(id string, f func(*Trial) error) (Trial, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Trials {
		if s.st.Trials[i].ID == id {
			if err := f(&s.st.Trials[i]); err != nil {
				return Trial{}, err
			}
			s.logSave()
			return clone(s.st.Trials[i]), nil
		}
	}
	return Trial{}, ErrNotFound
}

func (s *Store) removeTrial(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Trials = slices.DeleteFunc(s.st.Trials, func(t Trial) bool { return t.ID == id })
	s.logSave()
}
