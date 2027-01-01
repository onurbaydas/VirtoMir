package attest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Verdicts.
const (
	Trusted     = "trusted"
	Changed     = "changed"     // genuine, but something else was started than what was accepted
	Other       = "other"       // another TPM answers than before
	Failed      = "failed"      // the answer is no proof, or the TPM is gone
	None        = "none"        // no TPM, and there never was one
	Unmeasured  = "unmeasured"  // a genuine TPM the firmware writes nothing into
	Unreachable = "unreachable" // did not answer: nothing is known
)

// ErrRefused: the host answered, but with no proof. One that could prove its start before has
// no reason to.
var ErrRefused = errors.New("the host does not prove its start")

// maxStates is how many accepted starts of a host are remembered.
const maxStates = 16

// Host that can be asked.
type Host interface {
	Identity(ctx context.Context) (Identity, error)
	Prove(ctx context.Context, c Challenge) (Evidence, error)
}

// Status of a host as this one sees it.
type Status struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	State string    `json:"state"`
	At    time.Time `json:"at"`              // of this check
	Good  time.Time `json:"good,omitzero"`   // when it last was trusted
	Why   string    `json:"why,omitempty"`   // for failed and unreachable
	Parts []string  `json:"parts,omitempty"` // what changed
	// New and Gone say so in words, where the firmware's log does.
	New  []Line `json:"new,omitempty"`
	Gone []Line `json:"gone,omitempty"`
	// Digest names the start that was seen; accepting one names it.
	Digest string `json:"digest,omitempty"`
	TPM    string `json:"tpm,omitempty"`
	Maker  string `json:"maker,omitempty"`
	// SecureBoot is on, off or unknown.
	SecureBoot string `json:"secureBoot,omitempty"`
}

// Bad: somebody should look at it.
func (s Status) Bad() bool { return s.State == Changed || s.State == Other || s.State == Failed }

// Accepted is a start that counts as good.
type Accepted struct {
	State State     `json:"state"`
	At    time.Time `json:"at"`
	By    string    `json:"by,omitempty"` // empty: the first one that was seen
}

type hostRef struct {
	TPM      string     `json:"tpm"`
	Accepted []Accepted `json:"accepted"`
	Good     time.Time  `json:"good,omitzero"`
}

type machineRef struct {
	Accepted []Proven  `json:"accepted"`
	At       time.Time `json:"at"`
}

// Keeper remembers what this host accepted. Every member of a cluster has its own: one that
// was broken into cannot change what the others remember.
type Keeper struct {
	file string

	mu       sync.Mutex
	hosts    map[string]hostRef
	machines map[string]machineRef
	seen     map[string]seen // the last genuine answer of each host
	last     map[string]Status
}

type seen struct {
	tpm   string
	state State
}

type keeperFile struct {
	Hosts    map[string]hostRef    `json:"hosts"`
	Machines map[string]machineRef `json:"machines"`
}

// Open reads what was remembered in file. A file that cannot be read is an error: starting
// over would accept whatever runs now.
func Open(file string) (*Keeper, error) {
	k := &Keeper{file: file, hosts: map[string]hostRef{}, machines: map[string]machineRef{}, seen: map[string]seen{}, last: map[string]Status{}}
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return k, nil
	}
	if err != nil {
		return nil, err
	}
	var f keeperFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	if f.Hosts != nil {
		k.hosts = f.Hosts
	}
	if f.Machines != nil {
		k.machines = f.Machines
	}
	return k, nil
}

// save is called with the lock held.
func (k *Keeper) save() error {
	raw, err := json.Marshal(keeperFile{k.hosts, k.machines})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(k.file), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(k.file), ".attest-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if c := f.Close(); err == nil {
		err = c
	}
	if err == nil {
		err = os.Rename(f.Name(), k.file)
	}
	return err
}

// Ask has a host prove its start.
func Ask(ctx context.Context, h Host) (Identity, State, error) {
	i, err := h.Identity(ctx)
	if err != nil {
		return i, State{}, err
	}
	c, secret, err := NewChallenge(i)
	if err != nil {
		return i, State{}, err
	}
	e, err := h.Prove(ctx, c)
	if err != nil {
		return i, State{}, err
	}
	s, err := Verify(i, c, secret, e)
	return i, s, err
}

// Check asks a host and judges the answer.
func (k *Keeper) Check(ctx context.Context, id, name string, h Host) Status {
	i, state, err := Ask(ctx, h)
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.judge(id, i, state, err)
	s.ID, s.Name, s.At = id, name, time.Now().UTC()
	s.Good = k.hosts[id].Good
	k.last[id] = s
	return s
}

func (k *Keeper) judge(id string, i Identity, state State, err error) Status {
	ref, known := k.hosts[id]
	delete(k.seen, id)
	switch {
	case errors.Is(err, ErrNoTPM) && !known:
		return Status{State: None, Why: err.Error()}
	case errors.Is(err, ErrNoTPM):
		return Status{State: Failed, Why: "Its TPM no longer answers: " + err.Error(), TPM: ref.TPM}
	case errors.Is(err, ErrFalse), errors.Is(err, ErrRefused) && known:
		return Status{State: Failed, Why: err.Error(), TPM: ref.TPM}
	case err != nil:
		return Status{State: Unreachable, Why: err.Error(), TPM: ref.TPM}
	}
	s := Status{TPM: i.Fingerprint(), Maker: clean(i.Maker()), Digest: state.Digest(), SecureBoot: "unknown"}
	for _, l := range state.Lines {
		if on, ok := strings.CutPrefix(l.Text, "Secure Boot: "); ok && l.Part == Keys {
			s.SecureBoot = on
		}
	}
	k.seen[id] = seen{s.TPM, state}
	if !known {
		if !state.Measured() {
			s.State = Unmeasured
			return s
		}
		k.hosts[id] = hostRef{TPM: s.TPM, Accepted: []Accepted{{State: state, At: time.Now().UTC()}}, Good: time.Now().UTC()}
		s.State = Trusted
		if err := k.save(); err != nil {
			s.Why = "This could not be written down: " + err.Error()
		}
		return s
	}
	if ref.TPM != s.TPM {
		s.State = Other
		return s
	}
	if slices.ContainsFunc(ref.Accepted, func(a Accepted) bool { return a.State.Digest() == s.Digest }) {
		s.State = Trusted
		old := ref.Good
		ref.Good = time.Now().UTC()
		k.hosts[id] = ref
		if ref.Good.Sub(old) > time.Hour { // not worth a write every time
			_ = k.save()
		}
		return s
	}
	s.State = Changed
	from := ref.Accepted[len(ref.Accepted)-1].State
	s.Parts = state.Changed(from)
	s.New, s.Gone = missing(state.Lines, from.Lines), missing(from.Lines, state.Lines)
	return s
}

// missing lists what is in a and not in b.
func missing(a, b []Line) []Line {
	var out []Line
	for _, l := range a {
		if !slices.Contains(b, l) {
			out = append(out, l)
		}
	}
	return out
}

// ErrStale: the host runs something else by now than what was accepted.
var ErrStale = errors.New("the host was started again meanwhile; look at what changed once more")

// Accept makes the start that Check saw last a good one. digest and tpm are what the admin
// was shown.
func (k *Keeper) Accept(id, tpm, digest, by string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.seen[id]
	if !ok || s.tpm != tpm || s.state.Digest() != digest {
		return ErrStale
	}
	ref := k.hosts[id]
	if ref.TPM != tpm { // another computer: what the old one started says nothing about it
		ref = hostRef{TPM: tpm}
	}
	ref.Accepted = slices.DeleteFunc(slices.Clone(ref.Accepted), func(a Accepted) bool { return a.State.Digest() == digest })
	ref.Accepted = append(ref.Accepted, Accepted{State: s.state, At: time.Now().UTC(), By: by})
	if n := len(ref.Accepted) - maxStates; n > 0 {
		ref.Accepted = ref.Accepted[n:]
	}
	ref.Good = time.Now().UTC()
	old, had := k.hosts[id]
	k.hosts[id] = ref
	if err := k.save(); err != nil {
		if delete(k.hosts, id); had {
			k.hosts[id] = old
		}
		return err
	}
	l := k.last[id]
	l.State, l.Good, l.Parts, l.New, l.Gone, l.Why = Trusted, ref.Good, nil, nil, nil, ""
	k.last[id] = l
	return nil
}

// Statuses of the hosts with these IDs, as last checked; others are forgotten.
func (k *Keeper) Statuses(ids []string) []Status {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := []Status{}
	for _, id := range ids {
		if s, ok := k.last[id]; ok {
			out = append(out, s)
		}
	}
	return out
}

// Forget everything about hosts that are not members any more.
func (k *Keeper) Forget(members []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	gone := false
	for id := range k.hosts {
		if !slices.Contains(members, id) {
			delete(k.hosts, id)
			gone = true
		}
	}
	for id := range k.last {
		if !slices.Contains(members, id) {
			delete(k.last, id)
			delete(k.seen, id)
		}
	}
	if gone {
		_ = k.save()
	}
}

// MachineStatus is the verdict on a confidential machine.
type MachineStatus struct {
	State  string    `json:"state"` // trusted, changed or failed
	At     time.Time `json:"at"`
	Why    string    `json:"why,omitempty"`
	Parts  []string  `json:"parts,omitempty"`
	Digest string    `json:"digest,omitempty"`
	Proven *Proven   `json:"proven,omitempty"`
	First  bool      `json:"first,omitempty"` // nothing to compare it with yet
}

// Machine judges what Verify proved about the machine with this UUID.
func (k *Keeper) Machine(id string, p Proven, err error) (MachineStatus, error) {
	s := MachineStatus{At: time.Now().UTC()}
	if errors.Is(err, ErrFalse) {
		s.State, s.Why = Failed, err.Error()
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.Proven, s.Digest = &p, p.Digest()
	k.mu.Lock()
	defer k.mu.Unlock()
	ref, known := k.machines[id]
	switch {
	case !known:
		s.State, s.First = Trusted, true
		k.machines[id] = machineRef{Accepted: []Proven{p}, At: s.At}
		return s, k.save()
	case slices.ContainsFunc(ref.Accepted, func(a Proven) bool { return a.Digest() == s.Digest }):
		s.State = Trusted
	default:
		s.State, s.Parts = Changed, p.Changed(ref.Accepted[len(ref.Accepted)-1])
	}
	return s, nil
}

// AcceptMachine makes what was just proven the good one.
func (k *Keeper) AcceptMachine(id string, p Proven) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	ref := k.machines[id]
	ref.Accepted = append(slices.DeleteFunc(slices.Clone(ref.Accepted), func(a Proven) bool { return a.Digest() == p.Digest() }), p)
	if n := len(ref.Accepted) - maxStates; n > 0 {
		ref.Accepted = ref.Accepted[n:]
	}
	ref.At = time.Now().UTC()
	k.machines[id] = ref
	return k.save()
}

// ForgetMachine drops what is known about a machine that was deleted.
func (k *Keeper) ForgetMachine(id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.machines[id]; ok {
		delete(k.machines, id)
		_ = k.save()
	}
}
