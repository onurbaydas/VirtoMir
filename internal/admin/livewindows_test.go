//go:build linux

package admin

import (
	"bytes"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// liveWindows is a machine of this host's libvirt that runs Windows with the guest agent and
// may be changed: services are restarted, a program is ended, updates are installed.
//
//	VIRTOMIR_LIVE_WINDOWS=<uuid> go test -run TestLiveWindows ./internal/admin
func liveWindows(t *testing.T) Windows {
	id := os.Getenv("VIRTOMIR_LIVE_WINDOWS")
	if id == "" {
		t.Skip("VIRTOMIR_LIVE_WINDOWS names no machine to change")
	}
	socket := os.Getenv("VIRTOMIR_LIVE_LIBVIRT")
	if socket == "" {
		socket = "/run/libvirt/virtqemud-sock"
	}
	c := virt.NewClient(socket, slog.Default())
	t.Cleanup(func() { c.Close() })
	return Windows{Host: Guest{Agent: c, UUID: id}}
}

func TestLiveWindows(t *testing.T) {
	h, c, ctx := liveWindows(t), checks{t}, t.Context()
	took := func(what string, from time.Time) {
		t.Logf("%s took %v", what, time.Since(from).Round(time.Millisecond))
	}

	at := time.Now()
	y, err := Look(ctx, h)
	c.ok("look", err)
	took("look", at)
	t.Logf("%+v", y)
	if !strings.Contains(y.OS, "Windows") || y.CPUs == 0 || y.MemTotal == 0 || len(y.Disks) == 0 || len(y.Addresses) == 0 || y.Boot.IsZero() || time.Since(y.Now).Abs() > time.Hour {
		t.Errorf("look misses something")
	}

	at = time.Now()
	us, err := Units(ctx, h, "service")
	c.ok("services", err)
	took("services", at)
	spare := "Spooler"
	if !slices.ContainsFunc(us, func(u Unit) bool { return u.Name == spare }) {
		spare = "W32Time" // Windows Server without a desktop prints nothing
	}
	i := slices.IndexFunc(us, func(u Unit) bool { return u.Name == spare })
	if len(us) < 50 || i < 0 {
		t.Fatalf("%d services, %s at %d", len(us), spare, i)
	}
	state := func() Unit {
		d, err := UnitOf(ctx, h, spare)
		c.ok(spare, err)
		return d.Unit
	}
	d, err := UnitOf(ctx, h, strings.ToLower(spare))
	c.ok("one service", err)
	t.Logf("%+v", d)
	c.ok("disable", UnitAction(ctx, h, spare, "stop"))
	c.ok("disable", UnitAction(ctx, h, spare, "mask"))
	c.no("start what is disabled", UnitAction(ctx, h, spare, "start"), "disabled")
	c.ok("enable", UnitAction(ctx, h, spare, "enable"))
	for _, x := range []struct{ do, active, startup string }{{"stop", "inactive", "enabled"}, {"start", "active", "enabled"}, {"restart", "active", "enabled"},
		{"disable", "active", "disabled"}, {"mask", "active", "masked"}, {"unmask", "active", "disabled"}, {"enable", "active", "enabled"}} {
		c.ok(x.do, UnitAction(ctx, h, spare, x.do))
		if u := state(); u.Active != x.active || u.Startup != x.startup {
			t.Errorf("after %s: %s, %s", x.do, u.Active, u.Startup)
		}
	}
	c.no("its own way in", UnitAction(ctx, h, "qemu-ga", "stop"), "reaches this server")
	c.no("no such service", UnitAction(ctx, h, "no such thing", "start"), "no such thing")
	_, err = UnitOf(ctx, h, "no such thing")
	c.no("no such service", err, "no service")

	r, err := h.Do(ctx, Cmd{Argv: []string{"powershell.exe", "-NoProfile", "-Command", "(Start-Process ping.exe -ArgumentList '-n 600 127.0.0.1' -WindowStyle Hidden -PassThru).Id"}})
	c.ok("a program", err)
	t.Logf("a program: %s %s", r.Out, r.Err)
	at = time.Now()
	ps, err := Processes(ctx, h)
	c.ok("processes", err)
	took("processes", at)
	k := slices.IndexFunc(ps, func(p Process) bool {
		return strings.Contains(p.Command, "600 127.0.0.1") && !strings.Contains(p.Command, "powershell")
	})
	if len(ps) < 20 || k < 0 {
		t.Errorf("%d processes, ping at %d", len(ps), k)
	} else {
		t.Logf("%+v", ps[k])
		c.ok("end it", Signal(ctx, h, ps[k].PID, "TERM"))
		ps, err = Processes(ctx, h)
		c.ok("processes", err)
		if slices.ContainsFunc(ps, func(p Process) bool { return strings.Contains(p.Command, "600 127.0.0.1") }) {
			t.Error("the program still runs")
		}
	}
	c.no("the kernel", Signal(ctx, h, 4, "KILL"), "")

	at = time.Now()
	l, err := Journal(ctx, h, LogQuery{Priority: -1, Lines: 50})
	c.ok("log", err)
	took("log", at)
	if len(l.Entries) != 50 || l.Entries[0].Time.After(l.Entries[49].Time) {
		t.Errorf("%d entries", len(l.Entries))
	}
	if n := len(l.Entries); n > 0 {
		t.Logf("%+v", l.Entries[n-1])
	}
	if slices.ContainsFunc(l.Entries, func(e LogEntry) bool { return e.Source == "qemu-ga" }) {
		t.Error("the agent's own notes are in the log")
	}
	own, err := Journal(ctx, h, LogQuery{Priority: -1, Lines: 5, Text: "qemu-ga"})
	c.ok("search", err)
	if len(own.Entries) == 0 {
		t.Error("the agent's notes are not found when asked for")
	}
	bad, err := Journal(ctx, h, LogQuery{Priority: 3, Lines: 20})
	c.ok("errors", err)
	if slices.ContainsFunc(bad.Entries, func(e LogEntry) bool { return e.Priority > 3 }) {
		t.Errorf("errors: %+v", bad.Entries)
	}
	later, err := Journal(ctx, h, LogQuery{Priority: -1, Lines: 50, After: l.Cursor})
	c.ok("later", err)
	if slices.ContainsFunc(later.Entries, func(e LogEntry) bool { return !e.Time.After(l.Entries[len(l.Entries)-1].Time) }) {
		t.Error("an entry came twice")
	}
	x, err := TrialOf(ctx, h)
	if !c.ok("trial", err) || x.Pending {
		t.Errorf("trial: %+v", x)
	}
	_, err = Folder(ctx, h, "/")
	c.no("files", err, "only for Linux")
}

func TestLiveWindowsUpdates(t *testing.T) {
	h, c, ctx := liveWindows(t), checks{t}, t.Context()
	at := time.Now()
	u, err := Waiting(ctx, h, true)
	if !c.ok("updates", err) {
		return
	}
	t.Logf("%d updates in %v, restart %v", len(u.Packages), time.Since(at).Round(time.Second), u.Reboot)
	small := -1
	for i, p := range u.Packages {
		t.Logf("%+v", p)
		if strings.HasPrefix(p.Name, "KB") && !strings.Contains(p.Name, " ") && (small < 0 || strings.Contains(p.Summary, "Defender")) {
			small = i
		}
	}
	if small < 0 {
		t.Skip("nothing to install")
	}
	var log bytes.Buffer
	at = time.Now()
	c.ok("install", PackageJob(ctx, h, "upgrade", []string{u.Packages[small].Name}, &log))
	t.Logf("%s in %v: %s", u.Packages[small].Name, time.Since(at).Round(time.Second), log.String())
	c.no("a program", PackageJob(ctx, h, "install", []string{"vim"}, &log), "not programs")
}

func TestLiveWindowsRestart(t *testing.T) {
	h, c, ctx := liveWindows(t), checks{t}, t.Context()
	was, err := Look(ctx, h)
	c.ok("look", err)
	c.ok("restart", Power(ctx, h, "reboot"))
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(3 * time.Second) {
		if is, err := Look(ctx, h); err == nil && is.Boot.After(was.Boot) {
			t.Logf("back after %v", is.Boot.Sub(was.Now).Round(time.Second))
			return
		}
	}
	t.Error("it did not come back")
}
