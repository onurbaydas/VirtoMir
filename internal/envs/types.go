// Package envs treats several machines with their networks and rules as one thing, an
// environment: it is copied as a whole at one point in time onto networks of its own where
// every address stays the same, it can live for a branch or for some hours, and a risky change
// can be tried on such a copy before it is made on the real machines.
package envs

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// Errors for the API.
var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid")
	ErrRefused  = errors.New("refused")
)

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

func refusedf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrRefused}, a...)...)
}

// Environment is a named set of machines.
type Environment struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Created     time.Time `json:"created"`
	CreatedBy   string    `json:"createdBy,omitempty"`
	// Members are chosen one by one; Project and Profile add whatever machine is in them at
	// the moment of a copy.
	Members []Member `json:"members"`
	Project string   `json:"project,omitempty"`
	Profile string   `json:"profile,omitempty"`
	Limits  Limits   `json:"limits"`
	// Operators may make copies too, within the limits; otherwise admins only.
	Operators bool  `json:"operators"`
	Hook      *Hook `json:"hook,omitempty"`
}

// Member is one machine of an environment.
type Member struct {
	Machine string `json:"machine"` // UUID
	Name    string `json:"name"`    // for display when the machine is gone
	// Group: groups start one after the other, the machines of one together. The next group
	// waits until the checks of this one pass, then DelaySec.
	Group    int     `json:"group"`
	DelaySec int     `json:"delaySec,omitempty"`
	Checks   []Check `json:"checks,omitempty"`
}

// Limits keep copies from eating the host.
type Limits struct {
	MaxCopies int `json:"maxCopies"` // at the same time, 0 = 3
	PerUser   int `json:"perUser"`   // 0 = no limit of its own
	MaxHours  int `json:"maxHours"`  // longest life of a copy, extensions included; 0 = 168
}

func (l Limits) copies() int { return orInt(l.MaxCopies, 3) }
func (l Limits) hours() int  { return orInt(l.MaxHours, 168) }

func orInt(a, b int) int {
	if a == 0 {
		return b
	}
	return a
}

// Hook makes a copy for every Git branch that is pushed.
type Hook struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"` // github, gitlab
	Repo     string `json:"repo"`     // owner/name; other repositories are refused
	Branches string `json:"branches"` // pattern as in "feature/*"; "" = all
	Hours    int    `json:"hours"`    // life after the last push
	Linked   bool   `json:"linked"`
	Internet bool   `json:"internet"`
	// Script runs in Machine after the start and after every further push, with
	// VIRTOMIR_BRANCH, VIRTOMIR_COMMIT and VIRTOMIR_REPO set.
	Machine  string           `json:"machine,omitempty"`
	Script   string           `json:"script,omitempty"`
	Forwards []ForwardRequest `json:"forwards,omitempty"`
}

// Check tells whether a machine does what it should.
type Check struct {
	Kind string `json:"kind"` // agent, port, http, service, script
	Port int    `json:"port,omitempty"`
	Path string `json:"path,omitempty"` // http
	// Status is what an http check expects; 0 accepts everything below 500.
	Status     int    `json:"status,omitempty"`
	Service    string `json:"service,omitempty"`
	Script     string `json:"script,omitempty"` // ends with 0 when all is well
	TimeoutSec int    `json:"timeoutSec,omitempty"`
}

// CheckResult is one check on one machine.
type CheckResult struct {
	Machine string `json:"machine"` // name of the source
	Check   string `json:"check"`   // in words: "port 443"
	OK      bool   `json:"ok"`
	Detail  string `json:"detail,omitempty"`
	Ms      int64  `json:"ms"`
}

// State of a copy.
type State string

const (
	Creating State = "creating"
	Ready    State = "ready"
	Unwell   State = "unwell" // it stands, but a check or the script failed
	Failed   State = "failed" // nothing is left of it
	Deleting State = "deleting"
	Stuck    State = "stuck" // could not be deleted completely; tried again
)

// Copy is a copy of an environment.
type Copy struct {
	ID          string    `json:"id"`
	Environment string    `json:"environment,omitempty"` // ID; "" for a trial of single machines
	EnvName     string    `json:"environmentName"`
	Name        string    `json:"name"`
	Purpose     string    `json:"purpose"` // copy, branch, trial
	Owner       string    `json:"owner"`
	State       State     `json:"state"`
	Message     string    `json:"message,omitempty"`
	Created     time.Time `json:"created"`
	// Point is the moment the disks are from.
	Point    *time.Time    `json:"point,omitempty"`
	Expires  *time.Time    `json:"expires,omitempty"`
	Linked   bool          `json:"linked"`
	Internet bool          `json:"internet"`
	Machines []CopyMachine `json:"machines"`
	Networks []Segment     `json:"networks"`
	Forwards []Forward     `json:"forwards"`
	Checks   []CheckResult `json:"checks"`
	Log      []LogLine     `json:"log"`
	Branch   string        `json:"branch,omitempty"`
	Commit   string        `json:"commit,omitempty"`
	Repo     string        `json:"repo,omitempty"`
}

// CopyMachine is one machine of a copy.
type CopyMachine struct {
	Source     string   `json:"source"`
	SourceName string   `json:"sourceName"`
	UUID       string   `json:"uuid,omitempty"`
	Name       string   `json:"name"`
	Group      int      `json:"group"`
	DelaySec   int      `json:"delaySec,omitempty"`
	Checks     []Check  `json:"checks,omitempty"`
	How        string   `json:"how,omitempty"`
	Frozen     bool     `json:"frozen,omitempty"`
	Notes      []string `json:"notes,omitempty"`
	NICs       []NIC    `json:"nics"`
}

// NIC is an adapter, with the address its source has.
type NIC struct {
	MAC     string `json:"mac"`
	Segment int    `json:"segment"` // index into Networks
	Address string `json:"address,omitempty"`
}

// Segment is the isolated network that stands in for one of the source's.
type Segment struct {
	Source  string `json:"source"`  // "network:default", "bridge:br0"
	Name    string `json:"name"`    // libvirt network
	Bridge  string `json:"bridge"`  // host interface
	Gateway string `json:"gateway"` // 192.168.122.1/24, answered inside the copy's namespace
	Start   string `json:"start,omitempty"`
	End     string `json:"end,omitempty"`
	Domain  string `json:"domain,omitempty"`
}

// ForwardRequest asks for a way in to a port of a machine.
type ForwardRequest struct {
	Machine  string `json:"machine"` // UUID of the source
	Port     int    `json:"port"`
	HostPort int    `json:"hostPort,omitempty"` // 0: a free one from 21000
	// Local answers on this host only (127.0.0.1).
	Local bool `json:"local,omitempty"`
}

// Forward is an open way in: TCP on the host to a machine of the copy.
type Forward struct {
	ForwardRequest
	Address string `json:"address"`
	Error   string `json:"error,omitempty"`
}

// LogLine is one step of what happened to a copy or a trial.
type LogLine struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	Bad  bool      `json:"bad,omitempty"`
}

var (
	idRE      = regexp.MustCompile(`^[0-9a-f]{8}$`)
	uuidRE    = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	copyName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	serviceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@_.:-]{0,127}$`)
	repoRE    = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+){1,8}$`)
	branchRE  = regexp.MustCompile(`^[A-Za-z0-9._/+#-]{1,200}$`)
	commitRE  = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	httpPath  = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/?-]{0,500}$`)
)

const maxScript = 64 << 10

// Validate checks an environment before it is kept.
func (e *Environment) Validate() error {
	e.Name = strings.TrimSpace(e.Name)
	switch {
	case e.Name == "" || len(e.Name) > 80:
		return invalidf("an environment needs a name of at most 80 characters")
	case len(e.Description) > 500:
		return invalidf("the description is at most 500 characters")
	case len(e.Members) == 0 && e.Project == "" && e.Profile == "":
		return invalidf("choose machines, a project or a profile")
	case len(e.Members) > 50:
		return invalidf("an environment has at most 50 machines")
	case e.Limits.MaxCopies < 0 || e.Limits.MaxCopies > 50 || e.Limits.PerUser < 0 || e.Limits.PerUser > 50:
		return invalidf("between 1 and 50 copies at the same time")
	case e.Limits.MaxHours < 0 || e.Limits.MaxHours > 24*365:
		return invalidf("a copy lives at most a year")
	}
	seen := map[string]bool{}
	for i := range e.Members {
		m := &e.Members[i]
		m.Machine = strings.ToLower(m.Machine)
		switch {
		case !uuidRE.MatchString(m.Machine):
			return invalidf("%q is not a machine", m.Machine)
		case seen[m.Machine]:
			return invalidf("%s is chosen twice", orStr(m.Name, m.Machine))
		case m.Group < 0 || m.Group > 99 || m.DelaySec < 0 || m.DelaySec > 3600:
			return invalidf("start groups go from 0 to 99, with a delay of at most an hour")
		}
		seen[m.Machine] = true
		if err := validChecks(m.Checks); err != nil {
			return fmt.Errorf("%s: %w", orStr(m.Name, m.Machine), err)
		}
	}
	if e.Hook != nil {
		return e.Hook.validate(e.Limits)
	}
	return nil
}

func (h *Hook) validate(l Limits) error {
	switch {
	case h.Provider != "github" && h.Provider != "gitlab":
		return invalidf("the webhook comes from github or gitlab")
	case !repoRE.MatchString(h.Repo):
		return invalidf("name the repository as owner/name")
	case h.Hours < 1 || h.Hours > l.hours():
		return invalidf("a branch's copy lives between 1 and %d hours", l.hours())
	case len(h.Script) > maxScript:
		return invalidf("the script is at most 64 KiB")
	case h.Script != "" && !uuidRE.MatchString(h.Machine):
		return invalidf("choose the machine the script runs in")
	}
	if h.Branches != "" {
		if _, err := path.Match(h.Branches, "x"); err != nil || len(h.Branches) > 200 {
			return invalidf("the branch pattern is not one: use feature/* or main")
		}
	}
	return validForwards(h.Forwards)
}

func validForwards(fs []ForwardRequest) error {
	if len(fs) > 20 {
		return invalidf("at most 20 ports")
	}
	for _, f := range fs {
		if !uuidRE.MatchString(f.Machine) || f.Port < 1 || f.Port > 65535 {
			return invalidf("a way in needs a machine and its port")
		}
		if f.HostPort != 0 && (f.HostPort < 1024 || f.HostPort > 65535) {
			return invalidf("a port of the host is between 1024 and 65535")
		}
	}
	return nil
}

func validChecks(cs []Check) error {
	if len(cs) > 20 {
		return invalidf("at most 20 checks")
	}
	for _, c := range cs {
		if c.TimeoutSec < 0 || c.TimeoutSec > 3600 {
			return invalidf("a check waits at most an hour")
		}
		switch c.Kind {
		case "agent":
		case "port", "http":
			if c.Port < 1 || c.Port > 65535 {
				return invalidf("a port is between 1 and 65535")
			}
			if c.Kind == "http" && c.Path != "" && !httpPath.MatchString(c.Path) {
				return invalidf("%q is not the path of a page", c.Path)
			}
			if c.Status != 0 && (c.Status < 100 || c.Status > 599) {
				return invalidf("an HTTP status is between 100 and 599")
			}
		case "service":
			if !serviceRE.MatchString(c.Service) {
				return invalidf("%q is not the name of a service", c.Service)
			}
		case "script":
			if strings.TrimSpace(c.Script) == "" || len(c.Script) > maxScript {
				return invalidf("the check's script is empty or longer than 64 KiB")
			}
		default:
			return invalidf("a check is agent, port, http, service or script")
		}
	}
	return nil
}

func orStr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// Resolve lists the members of an environment as they are now. Machines that are copies
// themselves are left out, so a project does not copy its own copies.
func (e Environment) Resolve(all []virt.Domain, copies func(uuid string) bool) ([]Member, error) {
	byID := map[string]virt.Domain{}
	for _, d := range all {
		byID[strings.ToLower(d.UUID)] = d
	}
	var out []Member
	for _, m := range e.Members {
		d, ok := byID[m.Machine]
		if !ok {
			return nil, refusedf("%s is gone; take it out of the environment", orStr(m.Name, m.Machine))
		}
		m.Name = d.Name
		out = append(out, m)
	}
	for _, d := range all {
		id := strings.ToLower(d.UUID)
		in := e.Project != "" && d.Project == e.Project || e.Profile != "" && slices.Contains(d.Profiles, e.Profile)
		if !in || copies(id) || slices.ContainsFunc(out, func(m Member) bool { return m.Machine == id }) {
			continue
		}
		out = append(out, Member{Machine: id, Name: d.Name})
	}
	if len(out) == 0 {
		return nil, refusedf("no machine is in this environment at the moment")
	}
	if len(out) > 50 {
		return nil, refusedf("%d machines are in this environment; at most 50 are copied together", len(out))
	}
	for _, m := range out {
		if byID[m.Machine].Kind == "container" {
			return nil, refusedf("%s is a container; environments copy virtual machines", m.Name)
		}
	}
	return out, nil
}
