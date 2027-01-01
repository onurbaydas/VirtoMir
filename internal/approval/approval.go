// Package approval holds powerful requests until a second person has looked at them. A held
// request is kept exactly as it came (method, path, body); what is approved is what runs, at
// most once, and only while nobody has waited too long. Nobody approves their own. For the
// night nobody else is there, a way in with a reason exists that everybody hears about.
package approval

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/sealed"
)

// Policy is what needs a second person.
type Policy struct {
	Enabled bool     `json:"enabled"`
	Kinds   []string `json:"kinds"`
	// Hours a request waits before it lapses.
	Hours int `json:"hours"`
	// Approvers empty: every administrator. Otherwise only these, who have to be administrators too.
	Approvers []string `json:"approvers"`
}

// States of a request.
const (
	Waiting   = "waiting"
	Running   = "running"
	Done      = "done"
	Failed    = "failed"
	Refused   = "refused"
	Withdrawn = "withdrawn"
	Expired   = "expired"
	// Unknown: VirtoMir stopped while it ran. It is never run again.
	Unknown = "unknown"
)

// Request is a held request.
type Request struct {
	ID    string   `json:"id"`
	Kinds []string `json:"kinds"`
	User  string   `json:"user"`
	Token string   `json:"token,omitempty"` // the API token it came with
	// TokenID tells tokens of one name apart.
	TokenID string `json:"tokenId,omitempty"`
	// Remote is where it came from.
	Remote string `json:"remote,omitempty"`
	Method string `json:"method"`
	URI    string `json:"uri"` // path and query, escaped as it came
	// What it is about, in words (the machine's name).
	Object string `json:"object,omitempty"`

	Header map[string]string `json:"header,omitempty"`
	Body   []byte            `json:"body,omitempty"`
	Nonce  []byte            `json:"nonce,omitempty"`
	// Fingerprint of all that runs. It is keyed, so nobody can try passwords against it.
	Fingerprint string `json:"fingerprint"`

	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	Note    string    `json:"note,omitempty"` // why, by who asked
	State   string    `json:"state"`

	By      string    `json:"by,omitempty"` // who decided
	Decided time.Time `json:"decided,omitzero"`
	Answer  string    `json:"answer,omitempty"`
	Status  int       `json:"status,omitempty"` // HTTP status of the run
	Error   string    `json:"error,omitempty"`
	Job     string    `json:"job,omitempty"`

	// Glass: run by who asked, without a second person. Seen is who else has taken note since.
	Glass  bool      `json:"glass,omitempty"`
	Seen   string    `json:"seen,omitempty"`
	SeenAt time.Time `json:"seenAt,omitzero"`
}

// Errors for the API.
var (
	ErrNotFound = errors.New("no such request")
	ErrInvalid  = errors.New("invalid")
	ErrRefused  = errors.New("refused")
)

func refusef(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrRefused}, a...)...)
}
func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Limits.
const (
	MaxBody       = 256 << 10
	maxWaiting    = 200
	maxPerUser    = 20
	keepDecided   = 500
	keepFor       = 180 * 24 * time.Hour
	MinReason     = 10
	defaultHours  = 24
	maxHours      = 7 * 24
	maxTextLength = 500
)

type state struct {
	Policy   Policy    `json:"policy"`
	Requests []Request `json:"requests"` // oldest first
}

// Store keeps the policy and the requests, encrypted: bodies can hold passwords.
type Store struct {
	mu   sync.Mutex
	file *sealed.File // nil: in memory
	st   state
	now  func() time.Time
}

// Open loads path ("" keeps everything in memory). With an error the store can still be used,
// but the policy is off: the caller has to say so loudly.
func Open(path string) (*Store, error) {
	s := &Store{now: time.Now, st: state{Policy: Policy{Kinds: []string{}, Hours: defaultHours, Approvers: []string{}}}}
	if path == "" {
		return s, nil
	}
	f, err := sealed.Open(path, &s.st)
	s.file = f
	changed := false
	for i := range s.st.Requests {
		if r := &s.st.Requests[i]; r.State == Running {
			r.State, r.Error, changed = Unknown, "VirtoMir stopped while this ran: look whether it was done", true
			r.wipe()
		}
	}
	if changed && err == nil {
		err = f.Save(s.st)
	}
	return s, err
}

// wipe forgets the body: nothing runs any more.
func (r *Request) wipe() { r.Body, r.Nonce, r.Header = nil, nil, nil }

// change applies fn; when it cannot be written down, nothing has changed.
func (s *Store) change(fn func(*state) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.st
	next.Requests = slices.Clone(s.st.Requests)
	expire(&next, s.now())
	if err := fn(&next); err != nil {
		return err
	}
	next.Requests = trim(next.Requests, s.now())
	if s.file != nil {
		if err := s.file.Save(next); err != nil {
			return fmt.Errorf("keep the approvals: %w", err)
		}
	}
	s.st = next
	return nil
}

func expire(st *state, now time.Time) {
	for i := range st.Requests {
		if r := &st.Requests[i]; r.State == Waiting && !now.Before(r.Expires) {
			r.State, r.Decided = Expired, r.Expires
			r.wipe()
		}
	}
}

func trim(all []Request, now time.Time) []Request {
	over := 0
	for _, r := range all {
		if r.closed() {
			over++
		}
	}
	over -= keepDecided
	return slices.DeleteFunc(all, func(r Request) bool {
		if !r.closed() {
			return false
		}
		over--
		return over >= 0 || now.Sub(r.Created) > keepFor
	})
}

// closed: nothing is left to do with it. An unseen break-glass is not.
func (r Request) closed() bool {
	return r.State != Waiting && r.State != Running && (!r.Glass || r.Seen != "")
}

// Sweep lapses what has waited too long.
func (s *Store) Sweep() error {
	s.mu.Lock()
	due := slices.ContainsFunc(s.st.Requests, func(r Request) bool { return r.State == Waiting && !s.now().Before(r.Expires) })
	s.mu.Unlock()
	if !due {
		return nil
	}
	return s.change(func(*state) error { return nil })
}

// Policy in force.
func (s *Store) Policy() Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.st.Policy
	p.Kinds, p.Approvers = slices.Clone(p.Kinds), slices.Clone(p.Approvers)
	return p
}

// SetPolicy checks and saves p. admins are who could approve now: without two different
// people nothing could ever be approved.
func (s *Store) SetPolicy(p Policy, admins []string) (Policy, error) {
	if p.Hours == 0 {
		p.Hours = defaultHours
	}
	if p.Hours < 1 || p.Hours > maxHours {
		return p, invalidf("a request waits between 1 hour and 7 days")
	}
	kinds := []string{}
	for _, k := range Kinds {
		if !k.Always && slices.Contains(p.Kinds, k.ID) {
			kinds = append(kinds, k.ID)
		}
	}
	for _, id := range p.Kinds {
		if _, ok := kindByID(id); !ok {
			return p, invalidf("there is no kind %q", id)
		}
	}
	p.Kinds = kinds
	names := []string{}
	for _, a := range p.Approvers {
		if a = strings.TrimSpace(a); a != "" && !slices.Contains(names, a) {
			names = append(names, a)
		}
	}
	p.Approvers = names
	if p.Enabled {
		if len(p.Kinds) == 0 {
			return p, invalidf("choose at least one kind of action")
		}
		for _, a := range p.Approvers {
			if !slices.Contains(admins, a) {
				return p, invalidf("%s is no administrator here and could not approve", a)
			}
		}
		if len(p.Approvers) > 0 {
			if People(p.Approvers) < 2 {
				return p, invalidf("name at least two people: nobody approves their own requests")
			}
		} else if People(admins) < 2 {
			return p, invalidf("there is only one administrator: nobody could approve. Add a second one first")
		}
	}
	return p, s.change(func(st *state) error { st.Policy = p; return nil })
}

// Person is who is behind an account: ayse, Ayse@ldap and ayse@sso count as one, so that
// nobody approves with their other sign-in.
func Person(account string) string {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(account)), "@")
	return name
}

// People counts the different people behind accounts.
func People(accounts []string) int {
	seen := map[string]bool{}
	for _, a := range accounts {
		seen[Person(a)] = true
	}
	return len(seen)
}

// Needs are the kinds of kinds that the policy holds.
func (s *Store) Needs(kinds []string) []string {
	p := s.Policy()
	if !p.Enabled {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(kinds), func(id string) bool {
		k, _ := kindByID(id)
		return !k.Always && !slices.Contains(p.Kinds, id)
	})
}

// sum covers all that runs. Each part has its length before it, so none can lean into the next.
func (r Request) sum() string {
	m := hmac.New(sha256.New, r.Nonce)
	part := func(b []byte) { fmt.Fprintf(m, "%d:", len(b)); m.Write(b) }
	part([]byte(r.User))
	part([]byte(r.TokenID))
	part([]byte(r.Method))
	part([]byte(r.URI))
	keys := make([]string, 0, len(r.Header))
	for k := range r.Header {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		part([]byte(k))
		part([]byte(r.Header[k]))
	}
	part(r.Body)
	return hex.EncodeToString(m.Sum(nil))
}

func (r Request) sameAs(o Request) bool {
	return r.User == o.User && r.TokenID == o.TokenID && r.Method == o.Method && r.URI == o.URI && string(r.Body) == string(o.Body)
}

// Hold keeps a request. One that waits already is not kept twice; fresh tells them apart.
func (s *Store) Hold(r Request) (out Request, fresh bool, err error) {
	if len(r.Body) > MaxBody {
		return r, false, invalidf("a request that needs approval holds at most %d KiB", MaxBody>>10)
	}
	if _, err := url.ParseRequestURI(r.URI); err != nil {
		return r, false, invalidf("the path cannot be read")
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	r.ID = hex.EncodeToString(b)
	r.Nonce = make([]byte, 32)
	_, _ = rand.Read(r.Nonce)
	r.Body = slices.Clone(r.Body)
	err = s.change(func(st *state) error {
		mine, all := 0, 0
		for _, o := range st.Requests {
			if o.State != Waiting {
				continue
			}
			if o.sameAs(r) {
				out = o
				return nil
			}
			all++
			if o.User == r.User {
				mine++
			}
		}
		if mine >= maxPerUser || all >= maxWaiting {
			return refusef("too many requests wait for approval already")
		}
		r.State, r.Created = Waiting, s.now().UTC()
		r.Expires = r.Created.Add(time.Duration(max(1, st.Policy.Hours)) * time.Hour)
		r.Fingerprint = r.sum()
		st.Requests = append(st.Requests, r)
		out, fresh = r, true
		return nil
	})
	return out, fresh, err
}

func (s *Store) edit(id string, fn func(st *state, r *Request) error) (out Request, err error) {
	err = s.change(func(st *state) error {
		i := slices.IndexFunc(st.Requests, func(r Request) bool { return r.ID == id })
		if i < 0 {
			return ErrNotFound
		}
		if err := fn(st, &st.Requests[i]); err != nil {
			return err
		}
		out = st.Requests[i]
		return nil
	})
	return out, err
}

func (r Request) waits() error {
	switch r.State {
	case Waiting:
		return nil
	case Expired:
		return refusef("this request has lapsed; it has to be made again")
	}
	return refusef("this request was decided already (%s)", r.State)
}

// Approver tells why account may not decide on a request of user; nil: it may.
func (p Policy) Approver(account, user string) error {
	if Person(account) == Person(user) {
		return refusef("nobody approves their own request")
	}
	if len(p.Approvers) > 0 && !slices.Contains(p.Approvers, account) {
		return refusef("only %s may approve", strings.Join(p.Approvers, ", "))
	}
	return nil
}

// Claim takes a request for its only run: from here on nobody else gets it. fingerprint is
// what the approver has seen. The caller runs it and tells Finish.
func (s *Store) Claim(id, fingerprint, by, answer string) (Request, error) {
	return s.edit(id, func(st *state, r *Request) error {
		if err := r.waits(); err != nil {
			return err
		}
		if err := st.Policy.Approver(by, r.User); err != nil {
			return err
		}
		return s.take(r, fingerprint, by, answer)
	})
}

// Break takes one's own request without a second person.
func (s *Store) Break(id, fingerprint, by, reason string) (Request, error) {
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) < MinReason {
		return Request{}, invalidf("say in a sentence why this cannot wait")
	}
	return s.edit(id, func(_ *state, r *Request) error {
		if err := r.waits(); err != nil {
			return err
		}
		if r.User != by || r.TokenID != "" {
			return refusef("only who made the request can run it without a second person")
		}
		r.Glass = true
		return s.take(r, fingerprint, by, reason)
	})
}

func (s *Store) take(r *Request, fingerprint, by, answer string) error {
	if !hmac.Equal([]byte(fingerprint), []byte(r.Fingerprint)) || r.sum() != r.Fingerprint {
		return refusef("this is not the request you were shown; open it again")
	}
	r.State, r.By, r.Answer, r.Decided = Running, by, cut(answer), s.now().UTC()
	return nil
}

// Finish notes how the run went.
func (s *Store) Finish(id string, status int, problem, job string) (Request, error) {
	return s.edit(id, func(_ *state, r *Request) error {
		if r.State != Running {
			return refusef("this request does not run")
		}
		r.State, r.Status, r.Error, r.Job = Done, status, cut(problem), job
		if status >= 400 || status == 0 {
			r.State = Failed
		}
		r.wipe()
		return nil
	})
}

// Refuse says no with a reason; who made the request withdraws it.
func (s *Store) Refuse(id, by, reason string) (Request, error) {
	return s.edit(id, func(st *state, r *Request) error {
		if err := r.waits(); err != nil {
			return err
		}
		if r.User == by {
			r.State = Withdrawn
		} else {
			if err := st.Policy.Approver(by, r.User); err != nil {
				return err
			}
			if strings.TrimSpace(reason) == "" {
				return invalidf("say why")
			}
			r.State = Refused
		}
		r.By, r.Answer, r.Decided = by, cut(reason), s.now().UTC()
		r.wipe()
		return nil
	})
}

// Explain adds why the request is made.
func (s *Store) Explain(id, by, note string) (Request, error) {
	return s.edit(id, func(_ *state, r *Request) error {
		if r.User != by {
			return ErrNotFound
		}
		if err := r.waits(); err != nil {
			return err
		}
		r.Note = cut(note)
		return nil
	})
}

// Acknowledge notes that somebody else has seen what was done without a second person.
func (s *Store) Acknowledge(id, by string) (Request, error) {
	return s.edit(id, func(_ *state, r *Request) error {
		switch {
		case !r.Glass || r.Seen != "":
			return refusef("there is nothing to take note of")
		case Person(by) == Person(r.User):
			return refusef("somebody else has to take note of it")
		}
		r.Seen, r.SeenAt = by, s.now().UTC()
		return nil
	})
}

// Get one request.
func (s *Store) Get(id string) (Request, bool) {
	for _, r := range s.List() {
		if r.ID == id {
			return r, true
		}
	}
	return Request{}, false
}

// List is every request, newest first.
func (s *Store) List() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := state{Requests: slices.Clone(s.st.Requests)}
	expire(&st, s.now())
	slices.Reverse(st.Requests)
	return st.Requests
}

func cut(s string) string {
	if r := []rune(strings.TrimSpace(s)); len(r) > maxTextLength {
		return string(r[:maxTextLength]) + "…"
	}
	return strings.TrimSpace(s)
}
