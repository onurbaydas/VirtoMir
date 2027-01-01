// Package apps watches the applications inside machines and reacts in steps when one stops
// answering: first its service is started again, then the machine, then the machine is moved
// to another host. Every step has its limit, so a broken application never keeps a machine
// restarting, and nothing happens while somebody works on the machine.
package apps

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

// Kinds of checks.
const (
	TCP       = "tcp"       // a port accepts connections
	HTTP      = "http"      // an address answers with a status below 400 (or the one expected)
	Service   = "service"   // a service of the guest is active, asked through the guest agent
	Heartbeat = "heartbeat" // the application touches a file in the guest at least every so often
)

// Check is one thing that has to work.
type Check struct {
	Kind string `json:"kind"`
	Port int    `json:"port,omitempty"`
	TLS  bool   `json:"tls,omitempty"`
	Path string `json:"path,omitempty"`
	// Status is the HTTP status expected (0: anything below 400).
	Status int `json:"status,omitempty"`
	// Name is the service, or the heartbeat file below /run/virtomir/heartbeat.
	Name string `json:"name,omitempty"`
	// MaxAgeSec is how old a heartbeat may be.
	MaxAgeSec int `json:"maxAgeSec,omitempty"`
}

// Watch is a machine's application checks and what may be done about a failure.
type Watch struct {
	UUID    string  `json:"uuid"`
	Enabled bool    `json:"enabled"`
	Checks  []Check `json:"checks"`
	// EverySec between two looks; Failures in a row count as down.
	EverySec int `json:"everySec"`
	Failures int `json:"failures"`
	// BootSec is how long a machine gets after a start before anything counts.
	BootSec int `json:"bootSec"`
	// The steps, in this order. Service is what the first one restarts ("" skips it).
	Service        string `json:"service"`
	RestartMachine bool   `json:"restartMachine"`
	Move           bool   `json:"move"`
	// DependsOn are machines this one needs: while one of them is down, nothing is done here.
	DependsOn []string `json:"dependsOn"`
	// Done are the restarts and moves of the last day. They travel with the machine, so a
	// move does not start the counting anew.
	Done []Deed `json:"done,omitempty"`
}

// Deed is a step that was taken.
type Deed struct {
	At   time.Time `json:"at"`
	Step Step      `json:"step"`
}

// Step is one reaction.
type Step string

const (
	None           Step = ""
	RestartService Step = "service"
	RestartMachine Step = "machine"
	Move           Step = "move"
	GiveUp         Step = "give-up" // every step was tried or its limit is reached: tell a person
)

// limits: how often a step may be taken in 24 hours.
var limits = map[Step]int{RestartService: 6, RestartMachine: 3, Move: 1}

var (
	unitRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9@._:-]{0,127}$`)
	fileRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	pathRE = regexp.MustCompile(`^/[A-Za-z0-9/._~%?&=+,;:@-]{0,255}$`)
	uuidRE = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

func between(v *int, def, low, high int, what string) error {
	if *v == 0 {
		*v = def
	}
	if *v < low || *v > high {
		return shared.Invalidf("%s has to be between %d and %d", what, low, high)
	}
	return nil
}

// Validate fills in defaults and refuses what cannot be checked.
func (w *Watch) Validate() error {
	w.UUID = strings.ToLower(w.UUID)
	if !uuidRE.MatchString(w.UUID) {
		return shared.Invalidf("unknown machine")
	}
	if w.Enabled && len(w.Checks) == 0 {
		return shared.Invalidf("add at least one check")
	}
	if len(w.Checks) > 10 {
		return shared.Invalidf("at most 10 checks for one machine")
	}
	if w.Checks == nil {
		w.Checks = []Check{}
	}
	if w.DependsOn == nil {
		w.DependsOn = []string{}
	}
	for i := range w.Checks {
		if err := w.Checks[i].validate(); err != nil {
			return err
		}
	}
	if w.Service != "" && !unitRE.MatchString(w.Service) {
		return shared.Invalidf("%q is not the name of a service", w.Service)
	}
	for i, d := range w.DependsOn {
		w.DependsOn[i] = strings.ToLower(d)
		if !uuidRE.MatchString(w.DependsOn[i]) || w.DependsOn[i] == w.UUID {
			return shared.Invalidf("a machine cannot depend on itself or on one that does not exist")
		}
	}
	return cmp.Or(between(&w.EverySec, 30, 10, 3600, "the time between two checks (seconds)"),
		between(&w.Failures, 3, 2, 20, "the number of failures"),
		between(&w.BootSec, 180, 30, 3600, "the time to start (seconds)"))
}

func (c *Check) validate() error {
	switch c.Kind {
	case TCP, HTTP:
		if c.Port == 0 && c.Kind == HTTP {
			c.Port = 80
			if c.TLS {
				c.Port = 443
			}
		}
		if c.Port < 1 || c.Port > 65535 {
			return shared.Invalidf("a port is between 1 and 65535")
		}
		if c.Kind == HTTP {
			c.Path = cmp.Or(c.Path, "/")
			if !pathRE.MatchString(c.Path) {
				return shared.Invalidf("the path begins with / and has no spaces")
			}
			if c.Status != 0 && (c.Status < 100 || c.Status > 599) {
				return shared.Invalidf("an HTTP status is between 100 and 599")
			}
		}
	case Service:
		if !unitRE.MatchString(c.Name) {
			return shared.Invalidf("%q is not the name of a service", c.Name)
		}
	case Heartbeat:
		if !fileRE.MatchString(c.Name) {
			return shared.Invalidf("a heartbeat's name has only letters, digits, dots, dashes and underscores")
		}
		return between(&c.MaxAgeSec, 120, 10, 86400, "the age of a heartbeat (seconds)")
	default:
		return shared.Invalidf("unknown kind of check %q", c.Kind)
	}
	return nil
}

func (c Check) String() string {
	switch c.Kind {
	case TCP:
		return fmt.Sprintf("port %d", c.Port)
	case HTTP:
		scheme := "http"
		if c.TLS {
			scheme = "https"
		}
		return fmt.Sprintf("%s port %d %s", scheme, c.Port, c.Path)
	case Service:
		return "service " + c.Name
	}
	return "heartbeat " + c.Name
}

// Book is every watch, by machine.
type Book struct {
	Watches map[string]Watch `json:"watches"`
}

// CheckBook validates all of it, and that no machines wait for each other in a circle.
func CheckBook(b *Book) error {
	if b.Watches == nil {
		b.Watches = map[string]Watch{}
	}
	for id, w := range b.Watches {
		if err := w.Validate(); err != nil {
			return err
		}
		if w.UUID != id {
			return shared.Invalidf("unknown machine")
		}
		b.Watches[id] = w
	}
	state := map[string]int{}
	var circle func(string) bool
	circle = func(id string) bool {
		if state[id] == 1 {
			return true
		}
		if state[id] == 2 {
			return false
		}
		state[id] = 1
		if slices.ContainsFunc(b.Watches[id].DependsOn, circle) {
			return true
		}
		state[id] = 2
		return false
	}
	for id := range b.Watches {
		if circle(id) {
			return shared.Invalidf("these machines would wait for each other in a circle")
		}
	}
	return nil
}

// Result of one check. Unknown is not a failure: the guest agent did not answer, or nobody
// knows an address of the machine.
type Result struct {
	Check   string `json:"check"`
	OK      bool   `json:"ok"`
	Unknown bool   `json:"unknown"`
	Note    string `json:"note,omitempty"`
}

// State is what is known about one watched machine.
type State struct {
	// Health: "", "ok", "failing" (not often enough yet), "down", "unknown", "quiet".
	Health  string    `json:"health"`
	Note    string    `json:"note,omitempty"`
	At      time.Time `json:"at"`
	Fails   int       `json:"fails"`
	Results []Result  `json:"results"`
	// Until is when the result of the last step, or a start, counts.
	Until time.Time `json:"until,omitzero"`
	// Tried are the steps of this outage.
	Tried []Step `json:"tried"`
	// GaveUp: a person was told; the next success starts over.
	GaveUp bool `json:"gaveUp"`
}

// Next judges one look and says which step to take now. quiet names why nothing may happen
// (a backup runs, the machine is off, a machine it depends on is down).
func (s *State) Next(w Watch, results []Result, quiet string, now time.Time) Step {
	s.At, s.Results = now, results
	if quiet != "" {
		s.Health, s.Note, s.Fails = "quiet", quiet, 0
		s.Until = now.Add(time.Duration(w.BootSec) * time.Second) // what comes back needs time
		return None
	}
	bad, unknown := "", ""
	for _, r := range results {
		switch {
		case r.OK:
		case r.Unknown:
			unknown = r.Check + ": " + r.Note
		case bad == "":
			bad = r.Check + ": " + r.Note
		}
	}
	switch {
	case bad == "" && unknown == "":
		*s = State{Health: "ok", At: now, Results: results}
		return None
	case bad == "":
		s.Health, s.Note = "unknown", unknown
		return None
	}
	s.Note = bad
	if now.Before(s.Until) {
		s.Health = "failing"
		return None
	}
	if s.Fails++; s.Fails < w.Failures {
		s.Health = "failing"
		return None
	}
	s.Health = "down"
	if s.GaveUp {
		return None
	}
	for _, step := range []Step{RestartService, RestartMachine, Move} {
		allowed := step == RestartService && w.Service != "" || step == RestartMachine && w.RestartMachine || step == Move && w.Move
		if !allowed || slices.Contains(s.Tried, step) || w.count(step, now) >= limits[step] {
			continue
		}
		wait := time.Duration(w.BootSec) * time.Second
		if step == RestartService {
			wait = 30 * time.Second
		}
		s.Tried, s.Fails, s.Until = append(s.Tried, step), 0, now.Add(wait)
		return step
	}
	s.GaveUp = true
	return GiveUp
}

func (w Watch) count(step Step, now time.Time) int {
	n := 0
	for _, d := range w.Done {
		if d.Step == step && now.Sub(d.At) < 24*time.Hour {
			n++
		}
	}
	return n
}

// Did records a step and forgets those older than a day.
func (w *Watch) Did(step Step, now time.Time) {
	w.Done = slices.DeleteFunc(w.Done, func(d Deed) bool { return now.Sub(d.At) >= 24*time.Hour })
	w.Done = append(w.Done, Deed{At: now.UTC(), Step: step})
}
