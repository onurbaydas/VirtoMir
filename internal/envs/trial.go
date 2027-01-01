package envs

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// TrialState is where a trial stands.
type TrialState string

const (
	TrialRunning  TrialState = "running"  // on the copy
	TrialPassed   TrialState = "passed"   // on the copy; the real machine is untouched
	TrialFailed   TrialState = "failed"   // on the copy, or on the real machine when Real is set
	TrialApplying TrialState = "applying" // on the real machine
	TrialApplied  TrialState = "applied"
	TrialReverted TrialState = "reverted"
)

// Change is what is tried.
type Change struct {
	Kind      string `json:"kind"` // size, script, packages, os-upgrade
	VCPUs     int    `json:"vcpus,omitempty"`
	MemoryMiB uint64 `json:"memoryMiB,omitempty"`
	Script    string `json:"script,omitempty"`
	// Release is where an os-upgrade goes: a codename for Debian (trixie), a number for
	// Fedora; Ubuntu goes to its next release.
	Release string `json:"release,omitempty"`
	Restart bool   `json:"restart"` // after a script or packages
}

// Trial is a change tried on a copy of a machine, and later made on the real one.
type Trial struct {
	ID          string     `json:"id"`
	Machine     string     `json:"machine"`
	MachineName string     `json:"machineName"`
	Environment string     `json:"environment,omitempty"` // its other machines are copied along
	Change      Change     `json:"change"`
	Checks      []Check    `json:"checks"`
	Hours       int        `json:"hours"`
	Linked      bool       `json:"linked"`
	Owner       string     `json:"owner"`
	Created     time.Time  `json:"created"`
	State       TrialState `json:"state"`
	Message     string     `json:"message,omitempty"`
	Copy        string     `json:"copy,omitempty"`
	Tried       *Outcome   `json:"tried,omitempty"`
	Real        *Outcome   `json:"real,omitempty"`
}

func (t Trial) busy() bool { return t.State == TrialRunning || t.State == TrialApplying }

// Outcome is what a change did.
type Outcome struct {
	Finished time.Time     `json:"finished"`
	By       string        `json:"by,omitempty"`
	Snapshot string        `json:"snapshot,omitempty"` // of the real machine, from before
	Output   string        `json:"output,omitempty"`
	Before   []CheckResult `json:"before"`
	After    []CheckResult `json:"after"`
	Diff     []Difference  `json:"diff"`
	More     int           `json:"more,omitempty"` // differences left out of the list
	Compared bool          `json:"compared"`       // the inside of the system could be compared
	Problems []string      `json:"problems"`
}

var releaseRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.]{0,30}$`)

func (c Change) validate() error {
	switch c.Kind {
	case "size":
		if c.VCPUs < 1 || c.VCPUs > 512 || c.MemoryMiB < 128 || c.MemoryMiB > 16<<20 {
			return invalidf("give the new number of CPUs and the new memory")
		}
	case "script":
		if strings.TrimSpace(c.Script) == "" || len(c.Script) > maxScript {
			return invalidf("the script is empty or longer than 64 KiB")
		}
	case "packages":
	case "os-upgrade":
		if c.Release != "" && !releaseRE.MatchString(c.Release) {
			return invalidf("a release is a codename or a number")
		}
	default:
		return invalidf("a change is size, script, packages or os-upgrade")
	}
	return nil
}

const packagesScript = `set -e
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a LC_ALL=C
if command -v apt-get >/dev/null; then apt-get update; apt-get -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold dist-upgrade
elif command -v dnf >/dev/null; then dnf -y --refresh upgrade
elif command -v zypper >/dev/null; then zypper --non-interactive refresh; zypper --non-interactive update
elif command -v apk >/dev/null; then apk update; apk upgrade
elif command -v pacman >/dev/null; then pacman -Syu --noconfirm
else echo 'no package manager was found' >&2; exit 1; fi
`

// upgradeScript goes to a new release of the distribution. RELEASE is set before it.
const upgradeScript = `set -e
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a LC_ALL=C
. /etc/os-release
O='-y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold'
case "$ID" in
ubuntu) apt-get update; apt-get $O dist-upgrade; do-release-upgrade -f DistUpgradeViewNonInteractive;;
debian)
 [ -n "$RELEASE" ] && [ -n "$VERSION_CODENAME" ] || { echo 'name the new release, such as trixie' >&2; exit 1; }
 apt-get update; apt-get $O dist-upgrade
 for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources; do
  [ -f "$f" ] && sed -i "s/\b$VERSION_CODENAME\b/$RELEASE/g" "$f"; done
 apt-get update; apt-get $O upgrade --without-new-pkgs; apt-get $O full-upgrade
 . /etc/os-release; [ "$VERSION_CODENAME" = "$RELEASE" ];;
*) echo "upgrading $ID to another release is not supported here; use a script of your own" >&2; exit 1;;
esac
`

func (c Change) script() (text string, limit time.Duration) {
	switch c.Kind {
	case "script":
		return c.Script, time.Hour
	case "packages":
		return packagesScript, 2 * time.Hour
	}
	return "RELEASE='" + c.Release + "'\n" + upgradeScript, 4 * time.Hour
}

// StartTrial checks a trial and returns the work that makes the copy and tries the change.
func (e *Engine) StartTrial(ctx context.Context, t Trial) (Trial, Work, error) {
	t.Machine = strings.ToLower(t.Machine)
	if err := t.Change.validate(); err != nil {
		return t, nil, err
	}
	if err := validChecks(t.Checks); err != nil {
		return t, nil, err
	}
	if !uuidRE.MatchString(t.Machine) {
		return t, nil, invalidf("choose a machine")
	}
	if t.Hours < 1 || t.Hours > 168 {
		return t, nil, invalidf("the copy is kept between 1 and 168 hours")
	}
	all, err := e.Host.Domains()
	if err != nil {
		return t, nil, err
	}
	i := slices.IndexFunc(all, func(d virt.Domain) bool { return strings.EqualFold(d.UUID, t.Machine) })
	if i < 0 {
		return t, nil, ErrNotFound
	}
	if all[i].Kind == "container" || all[i].Template {
		return t, nil, refusedf("changes are tried on virtual machines, not on containers or templates")
	}
	members := []Member{{Machine: t.Machine, Name: all[i].Name}}
	if t.Environment != "" {
		env, err := e.Store.Environment(t.Environment)
		if err != nil {
			return t, nil, err
		}
		if members, err = env.Resolve(all, e.Store.IsCopy); err != nil {
			return t, nil, err
		}
		if !slices.ContainsFunc(members, func(m Member) bool { return m.Machine == t.Machine }) {
			return t, nil, invalidf("%s is not in that environment", all[i].Name)
		}
	}
	t.ID, t.Created, t.State, t.MachineName = newID(), e.now().UTC(), TrialRunning, all[i].Name
	t.Tried, t.Real, t.Message = nil, nil, ""
	c, build, err := e.Create(ctx, Request{Name: "trial-" + t.ID, Hours: t.Hours, Linked: t.Linked, Owner: t.Owner, Admin: true, Purpose: "trial",
		Internet: t.Change.Kind == "packages" || t.Change.Kind == "os-upgrade", members: members, title: "Trial of " + all[i].Name})
	if err != nil {
		return t, nil, err
	}
	t.Copy = c.ID
	if err := e.Store.addTrial(t); err != nil {
		e.Store.removeCopy(c.ID) // nothing was made yet
		return t, nil, err
	}
	return t, func(ctx context.Context, report func(string)) error {
		out, err := e.try(ctx, t, build, report)
		e.finish(t.ID, TrialPassed, out, err, false)
		return err
	}, nil
}

func (e *Engine) finish(id string, good TrialState, out *Outcome, err error, real bool) {
	_, _ = e.Store.updateTrial(id, func(t *Trial) error {
		t.State, t.Message = good, ""
		if err != nil {
			t.State, t.Message = TrialFailed, err.Error()
		} else if out != nil && len(out.Problems) > 0 {
			t.State, t.Message = TrialFailed, out.Problems[0]
		}
		if out != nil {
			out.Finished = e.now().UTC()
			if real {
				t.Real = out
			} else {
				t.Tried = out
			}
		}
		return nil
	})
}

func (e *Engine) try(ctx context.Context, t Trial, build Work, report func(string)) (*Outcome, error) {
	if err := build(ctx, report); err != nil {
		return nil, fmt.Errorf("the copy could not be made: %w", err)
	}
	c, err := e.Store.Copy(t.Copy)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(c.Machines, func(m CopyMachine) bool { return m.Source == t.Machine })
	m := c.Machines[i]
	return e.change(ctx, t, m.UUID, e.placeOf(c, m), proxyEnv(c, m), true, report)
}

// change makes the change on one machine and looks at it before and after.
func (e *Engine) change(ctx context.Context, t Trial, uuid string, p place, env string, isCopy bool, report func(string)) (*Outcome, error) {
	out := &Outcome{Before: []CheckResult{}, After: []CheckResult{}, Diff: []Difference{}, Problems: []string{}}
	inside := t.Change.Kind != "size"
	report("Looking at the machine before the change…")
	agent := Check{Kind: "agent"}
	if !inside {
		agent.TimeoutSec = 90 // only the comparison needs it
	}
	alive := agent.run(ctx, t.MachineName, p)
	if inside && !alive.OK {
		return out, refusedf("the guest agent of %s does not answer, so nothing can be run inside: %s", t.MachineName, alive.Detail)
	}
	for _, ch := range t.Checks {
		out.Before = append(out.Before, ch.run(ctx, t.MachineName, p))
	}
	facts := func() (Facts, bool) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		o, err := p.exec(ctx, []string{"/bin/sh", "-s"}, factsScript)
		return parseFacts(o.Stdout), err == nil && o.Code == 0
	}
	var before Facts
	if alive.OK {
		before, out.Compared = facts()
	}

	restart := t.Change.Restart || t.Change.Kind == "os-upgrade"
	if inside {
		report("Making the change…")
		text, limit := t.Change.script()
		cctx, cancel := context.WithTimeout(ctx, limit)
		o, err := p.exec(cctx, []string{"/bin/sh", "-s"}, env+text)
		cancel()
		out.Output = tail(o.Stdout+"\n"+o.Stderr, 32<<10)
		if err != nil {
			return out, fmt.Errorf("make the change: %w", err)
		}
		if o.Code != 0 {
			return out, fmt.Errorf("the change ended with %d", o.Code)
		}
	}
	if restart || !inside {
		report("Restarting the machine…")
		if err := e.stop(ctx, uuid, isCopy); err != nil {
			return out, err
		}
		if !inside {
			if err := e.Host.SetSize(uuid, t.Change.VCPUs, t.Change.MemoryMiB); err != nil {
				_ = e.Host.Action(uuid, virt.ActionStart) // as it was
				return out, err
			}
		}
		if err := e.Host.Action(uuid, virt.ActionStart); err != nil {
			return out, fmt.Errorf("the machine does not start after the change: %w", err)
		}
		if alive.OK {
			r := (Check{Kind: "agent", TimeoutSec: 600}).run(ctx, t.MachineName, p)
			if !r.OK {
				out.Problems = append(out.Problems, "The system does not come up after the change: "+r.Detail)
			}
		}
	}
	report("Checking…")
	for i, ch := range t.Checks {
		r := ch.run(ctx, t.MachineName, p)
		out.After = append(out.After, r)
		if !r.OK {
			s := r.Check + ": " + r.Detail
			if !out.Before[i].OK {
				s += " (it failed before the change too)"
			}
			out.Problems = append(out.Problems, s)
		}
	}
	if out.Compared {
		after, ok := facts()
		if out.Compared = ok; ok {
			out.Diff = compare(before, after)
			for _, d := range out.Diff {
				if d.Kind == "failed" && d.Bad {
					out.Problems = append(out.Problems, d.Name+" fails after the change")
				}
			}
			if n := len(out.Diff) - 500; n > 0 {
				out.Diff, out.More = out.Diff[:500], n
			}
		}
	}
	return out, ctx.Err()
}

// stop shuts a machine down. Only a copy is switched off when it does not listen.
func (e *Engine) stop(ctx context.Context, uuid string, force bool) error {
	off := func() bool {
		all, err := e.Host.Domains()
		return err == nil && slices.ContainsFunc(all, func(d virt.Domain) bool {
			return strings.EqualFold(d.UUID, uuid) && (d.State == virt.StateShutoff || d.State == virt.StateCrashed)
		})
	}
	if off() {
		return nil
	}
	if err := e.Host.Action(uuid, virt.ActionShutdown); err != nil && !force {
		return err
	}
	for range 150 {
		if off() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(e.pause):
		}
	}
	if !force {
		return refusedf("the machine did not shut down within five minutes; it still runs")
	}
	return e.Host.Action(uuid, virt.ActionForceOff)
}

// ApplyTrial makes a tried change on the real machine, with a snapshot from before. autoRevert
// goes back to it when a check fails.
func (e *Engine) ApplyTrial(id, user string, autoRevert bool) (Trial, Work, error) {
	t, err := e.Store.updateTrial(id, func(t *Trial) error {
		if t.State != TrialPassed {
			return refusedf("only a change that passed on the copy is made on the real machine")
		}
		if t.Tried == nil || e.now().Sub(t.Tried.Finished) > 7*24*time.Hour {
			return refusedf("the trial is older than a week; try it again on a new copy")
		}
		t.State, t.Message = TrialApplying, ""
		return nil
	})
	if err != nil {
		return t, nil, err
	}
	return t, func(ctx context.Context, report func(string)) error {
		out, err := e.apply(ctx, t, report)
		out.By = user
		bad := err != nil || len(out.Problems) > 0
		e.finish(id, TrialApplied, out, err, true)
		if bad && autoRevert && out.Snapshot != "" {
			report("Going back to the snapshot…")
			if rerr := e.Host.Revert(t.Machine, out.Snapshot); rerr != nil {
				err = fmt.Errorf("the change failed and going back failed too: %w", rerr)
				e.finish(id, TrialFailed, out, err, true)
				return err
			}
			_, _ = e.Store.updateTrial(id, func(t *Trial) error {
				t.State = TrialReverted
				return nil
			})
		}
		if err == nil && bad {
			err = fmt.Errorf("the change is made, but: %s", out.Problems[0])
		}
		return err
	}, nil
}

func (e *Engine) apply(ctx context.Context, t Trial, report func(string)) (*Outcome, error) {
	report("Taking a snapshot of " + t.MachineName + "…")
	snap, err := e.Host.Snapshot(t.Machine, "before-trial-"+t.ID, "Before a change that was tried on a copy")
	if err != nil {
		return &Outcome{Before: []CheckResult{}, After: []CheckResult{}, Diff: []Difference{}, Problems: []string{}}, fmt.Errorf("no snapshot, so nothing was changed: %w", err)
	}
	// Kept at once: it is the way back should the daemon stop now.
	_, _ = e.Store.updateTrial(t.ID, func(t *Trial) error { t.Real = &Outcome{Snapshot: snap}; return nil })
	d := &net.Dialer{Timeout: 10 * time.Second}
	p := place{
		exec: func(ctx context.Context, argv []string, in string) (Output, error) {
			return e.Host.Exec(ctx, t.Machine, argv, in)
		},
		dial:    d.DialContext,
		address: func() string { return e.realAddress(ctx, t.Machine) },
		pause:   e.pause,
	}
	out, err := e.change(ctx, t, t.Machine, p, "", false, report)
	out.Snapshot = snap
	return out, err
}

func (e *Engine) realAddress(ctx context.Context, uuid string) string {
	ms, _ := e.Host.Addresses(ctx)
	for _, m := range ms {
		if !strings.EqualFold(m.UUID, uuid) {
			continue
		}
		for _, n := range m.NICs {
			for _, a := range n.Addresses {
				if a.Is4() {
					return a.String()
				}
			}
		}
	}
	return ""
}

// RevertTrial takes the real machine back to the snapshot from before the change.
func (e *Engine) RevertTrial(id string) (Trial, error) {
	t, err := e.Store.Trial(id)
	if err != nil {
		return t, err
	}
	if t.busy() || t.Real == nil || t.Real.Snapshot == "" || t.State == TrialReverted {
		return t, refusedf("there is nothing to go back to")
	}
	if err := e.Host.Revert(t.Machine, t.Real.Snapshot); err != nil {
		return t, err
	}
	return e.Store.updateTrial(id, func(t *Trial) error { t.State, t.Message = TrialReverted, ""; return nil })
}

// DeleteTrial forgets a finished trial; its copy goes by itself or with Delete.
func (e *Engine) DeleteTrial(id string) error {
	t, err := e.Store.Trial(id)
	if err != nil {
		return err
	}
	if t.busy() {
		return refusedf("the trial still runs")
	}
	e.Store.removeTrial(id)
	return nil
}
