// Package workflows runs steps an administrator put in order: by hand, at a time, when an alert
// opens, or when another system asks (docs/workflows.md). Every step is a request to VirtoMir's
// own API or a check; nothing runs on the host itself.
package workflows

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Invalid is an entry that cannot be right, Refused something that is not possible now.
type (
	Invalid struct{ msg string }
	Refused struct{ msg string }
)

func (e *Invalid) Error() string { return e.msg }
func (e *Refused) Error() string { return e.msg }

func invalidf(f string, a ...any) error { return &Invalid{fmt.Sprintf(f, a...)} }
func refusedf(f string, a ...any) error { return &Refused{fmt.Sprintf(f, a...)} }

// ErrNotFound is a workflow or run that is not there.
var ErrNotFound = errors.New("no such workflow")

// Kinds of steps.
const (
	Power    = "power"    // Action: start, shutdown, reboot, force-off
	Snapshot = "snapshot" // keeps the newest Keep of this workflow
	Backup   = "backup"
	Command  = "command" // Script in the machine, as root, through its guest agent
	Until    = "until"   // waits until Check is true: agent, off, port
	Wait     = "wait"    // Seconds
	Call     = "call"    // POST to URL
	Tell     = "tell"    // Text goes to the alert channels
	Ask      = "ask"     // waits until somebody presses go on
)

// Trigger is the machine an alert was about, in place of a machine's UUID.
const Trigger = "trigger"

// Step is one thing to do.
type Step struct {
	Kind     string   `json:"kind"`
	Machines []string `json:"machines,omitempty"` // UUIDs, or Trigger; one after the other
	Action   string   `json:"action,omitempty"`
	Keep     int      `json:"keep,omitempty"`
	Script   string   `json:"script,omitempty"`
	Check    string   `json:"check,omitempty"`
	Port     int      `json:"port,omitempty"`
	URL      string   `json:"url,omitempty"`
	Text     string   `json:"text,omitempty"`
	// Seconds a wait takes, or after which a step has failed.
	Seconds int `json:"seconds,omitempty"`
	// GoOn: the next step runs even when this one fails.
	GoOn bool `json:"goOn,omitempty"`
}

// When says what starts a workflow besides a person.
type When struct {
	Kind string `json:"kind"` // manual, time, alert, call
	// time: as schedules of backups.
	Every   string `json:"every,omitempty"`
	Hours   int    `json:"hours,omitempty"`
	At      string `json:"at,omitempty"`
	Weekday int    `json:"weekday,omitempty"`
	// alert: these kinds; of these machines, or of any.
	Alerts   []string `json:"alerts,omitempty"`
	Machines []string `json:"machines,omitempty"`
}

// Workflow is steps in order, and what to do when one fails.
type Workflow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"` // it may start by itself
	When      When   `json:"when"`
	Steps     []Step `json:"steps"`
	OnFailure []Step `json:"onFailure"`
}

const (
	maxSteps    = 50
	maxScript   = 64 << 10
	maxSeconds  = 24 * 3600
	maxWorkflow = 200
)

var (
	uuidRE   = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	kindRE   = regexp.MustCompile(`^[a-z0-9]+\.[a-z]+$`)
	defaults = map[string]int{Power: 180, Snapshot: 600, Backup: 6 * 3600, Command: 600, Until: 300, Wait: 30, Call: 30, Ask: 24 * 3600}
)

func (w When) schedule() schedule.Schedule {
	return schedule.Schedule{Kind: schedule.RestoreTests, Domain: "-", Every: w.Every, Hours: w.Hours, At: w.At, Weekday: w.Weekday}
}

func (w *Workflow) check() error {
	w.Name = strings.TrimSpace(w.Name)
	if w.Name == "" || len(w.Name) > 100 || strings.ContainsAny(w.Name, "\r\n") {
		return invalidf("give it a name of at most 100 characters")
	}
	switch w.When.Kind {
	case "manual", "call":
	case "time":
		if err := w.When.schedule().Check(); err != nil {
			return invalidf("time: %v", err)
		}
	case "alert":
		if len(w.When.Alerts) == 0 {
			return invalidf("choose the alerts that start it")
		}
		for _, k := range w.When.Alerts {
			if !kindRE.MatchString(k) {
				return invalidf("%q is no alert", k)
			}
		}
		for _, m := range w.When.Machines {
			if !uuidRE.MatchString(m) {
				return invalidf("%q is no machine", m)
			}
		}
	default:
		return invalidf("it starts by hand, at a time, by an alert or by a call")
	}
	if len(w.Steps) == 0 {
		return invalidf("add a step")
	}
	if len(w.Steps)+len(w.OnFailure) > maxSteps {
		return invalidf("at most %d steps", maxSteps)
	}
	if w.OnFailure == nil {
		w.OnFailure = []Step{}
	}
	for _, part := range []struct {
		name  string
		steps []Step
	}{{"step", w.Steps}, {"step on failure", w.OnFailure}} {
		for i := range part.steps {
			if err := part.steps[i].check(w.When.Kind); err != nil {
				return invalidf("%s %d: %v", part.name, i+1, err)
			}
		}
	}
	return nil
}

func (s *Step) check(when string) error {
	limit, known := defaults[s.Kind]
	if !known && s.Kind != Tell {
		return fmt.Errorf("%q is not known", s.Kind)
	}
	if s.Seconds == 0 {
		s.Seconds = limit
	}
	if s.Seconds < 0 || s.Seconds > maxSeconds {
		return errors.New("at most one day")
	}
	if slices.Contains([]string{Power, Snapshot, Backup, Command, Until}, s.Kind) {
		if len(s.Machines) == 0 {
			return errors.New("choose a machine")
		}
		for _, m := range s.Machines {
			if m == Trigger && when != "alert" {
				return errors.New("only an alert brings a machine with it")
			}
			if m != Trigger && !uuidRE.MatchString(m) {
				return fmt.Errorf("%q is no machine", m)
			}
		}
	} else {
		s.Machines = nil
	}
	switch s.Kind {
	case Power:
		if !slices.Contains([]string{"start", "shutdown", "reboot", "force-off"}, s.Action) {
			return errors.New("start, shutdown, reboot or force-off")
		}
	case Snapshot:
		if s.Keep == 0 {
			s.Keep = 3
		}
		if s.Keep < 1 || s.Keep > 50 {
			return errors.New("keep between 1 and 50 snapshots")
		}
	case Command:
		if strings.TrimSpace(s.Script) == "" {
			return errors.New("write the command")
		}
		if len(s.Script) > maxScript || strings.ContainsRune(s.Script, 0) {
			return errors.New("the script is too long")
		}
	case Until:
		if s.Check != "agent" && s.Check != "off" && s.Check != "port" {
			return errors.New("wait for the system, for the end of a shutdown, or for a port")
		}
		if s.Check == "port" && (s.Port < 1 || s.Port > 65535) {
			return errors.New("ports are 1 to 65535")
		}
	case Call:
		if webaddr.Full(s.URL) != nil {
			return errors.New("the address must look like https://example.com/hook")
		}
	case Tell, Ask:
		if strings.TrimSpace(s.Text) == "" || len(s.Text) > 2000 {
			return errors.New("write what to say, at most 2000 characters")
		}
	}
	return nil
}

// State of a run or step.
type State string

const (
	Running State = "running"
	Waiting State = "waiting" // for a person
	Done    State = "done"
	Failed  State = "failed"
	Stopped State = "stopped" // by a person, or because VirtoMir ended
	Skipped State = "skipped"
)

// Run is one time a workflow ran.
type Run struct {
	ID       string     `json:"id"`
	Workflow string     `json:"workflow"`
	By       string     `json:"by"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	State    State      `json:"state"`
	Steps    []Result   `json:"steps"`
}

// Result is one step of a run.
type Result struct {
	Step      Step       `json:"step"`
	OnFailure bool       `json:"onFailure,omitempty"`
	State     State      `json:"state,omitempty"` // empty: not its turn yet
	Started   *time.Time `json:"started,omitempty"`
	Finished  *time.Time `json:"finished,omitempty"`
	Output    string     `json:"output,omitempty"`
}
