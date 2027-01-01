package apps

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

const (
	m1 = "11111111-1111-1111-1111-111111111111"
	m2 = "22222222-2222-2222-2222-222222222222"
)

func watch(t *testing.T) Watch {
	t.Helper()
	w := Watch{UUID: m1, Enabled: true, Checks: []Check{{Kind: TCP, Port: 5432}}, Service: "postgresql", RestartMachine: true, Move: true}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestStepsInOrderAndThenAPerson(t *testing.T) {
	w := watch(t)
	bad := []Result{{Check: "port 5432", Note: "refused"}}
	now := time.Now()
	var s State
	var got []Step
	for range 200 {
		now = now.Add(time.Duration(w.EverySec) * time.Second)
		if step := s.Next(w, bad, "", now); step != None {
			got = append(got, step)
			if step != GiveUp {
				w.Did(step, now)
			}
		}
	}
	if want := []Step{RestartService, RestartMachine, Move, GiveUp}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Working again, and down again: the limits of the day still count.
	if s.Next(w, []Result{{OK: true}}, "", now); s.Health != "ok" || s.GaveUp || len(s.Tried) != 0 {
		t.Fatalf("after a success: %+v", s)
	}
	got = nil
	for range 200 {
		now = now.Add(time.Duration(w.EverySec) * time.Second)
		if step := s.Next(w, bad, "", now); step != None && step != GiveUp {
			got = append(got, step)
			w.Did(step, now)
		}
	}
	if !slices.Equal(got, []Step{RestartService, RestartMachine}) {
		t.Fatalf("second outage: %v (only one move a day)", got)
	}
}

func TestFlappingEndsAtTheLimit(t *testing.T) {
	w := watch(t)
	now, n := time.Now(), 0
	var s State
	for range 100 { // fails until something is done, works for one look, fails again: 10 hours
		for range 12 {
			now = now.Add(30 * time.Second)
			if step := s.Next(w, []Result{{Note: "x"}}, "", now); step != None && step != GiveUp {
				w.Did(step, now)
				n++
				break
			}
		}
		now = now.Add(30 * time.Second)
		s.Next(w, []Result{{OK: true}}, "", now)
	}
	if limit := limits[RestartService] + limits[RestartMachine] + limits[Move]; n != limit {
		t.Fatalf("%d steps in a day, want %d", n, limit)
	}
}

func TestQuietAndUnknownDoNothing(t *testing.T) {
	w := watch(t)
	now := time.Now()
	var s State
	for i := range 50 {
		now = now.Add(time.Minute)
		quiet, res := "a job is running: Backup", []Result{{Note: "x"}}
		if i%2 == 0 {
			quiet, res = "", []Result{{Unknown: true, Note: "no agent"}}
		}
		if step := s.Next(w, res, quiet, now); step != None {
			t.Fatalf("step %q", step)
		}
	}
	// Right after the backup the machine gets its time to come back.
	s.Next(w, nil, "a backup", now)
	for range 5 {
		now = now.Add(30 * time.Second)
		if step := s.Next(w, []Result{{Note: "x"}}, "", now); step != None {
			t.Fatal("acted within the time to start")
		}
	}
}

func TestRefuses(t *testing.T) {
	for _, c := range []Check{{Kind: "exec"}, {Kind: TCP}, {Kind: TCP, Port: 70000}, {Kind: Service, Name: "a; reboot"}, {Kind: Service, Name: "-H"},
		{Kind: Heartbeat, Name: "../../etc/shadow"}, {Kind: HTTP, Path: "x"}, {Kind: HTTP, Path: "/a b"}, {Kind: HTTP, Status: 42}} {
		w := Watch{UUID: m1, Enabled: true, Checks: []Check{c}}
		if err := w.Validate(); !errors.Is(err, shared.ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	a, b := watch(t), watch(t)
	b.UUID, a.DependsOn, b.DependsOn = m2, []string{m2}, []string{m1}
	if err := CheckBook(&Book{Watches: map[string]Watch{m1: a, m2: b}}); err == nil {
		t.Error("a circle of dependencies was accepted")
	}
	b.DependsOn = nil
	if err := CheckBook(&Book{Watches: map[string]Watch{m1: a, m2: b}}); err != nil {
		t.Error(err)
	}
}

func TestProbes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ok" {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := closed.Addr().(*net.TCPAddr).Port
	closed.Close()
	guest := func(code int, out string, err error) Guest {
		return func(context.Context, []string) (int, string, error) { return code, out, err }
	}
	here := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	for _, c := range []struct {
		name  string
		check Check
		addrs []netip.Addr
		guest Guest
		want  string
	}{
		{"tcp", Check{Kind: TCP, Port: port}, here, nil, "ok"},
		{"tcp closed", Check{Kind: TCP, Port: gone}, here, nil, "bad"},
		{"tcp no address", Check{Kind: TCP, Port: port}, nil, nil, "unknown"},
		{"http", Check{Kind: HTTP, Port: port, Path: "/ok"}, here, nil, "ok"},
		{"http 503", Check{Kind: HTTP, Port: port, Path: "/"}, here, nil, "bad"},
		{"http 503 wanted", Check{Kind: HTTP, Port: port, Path: "/", Status: 503}, here, nil, "ok"},
		{"service", Check{Kind: Service, Name: "x"}, nil, guest(0, "", nil), "ok"},
		{"service off", Check{Kind: Service, Name: "x"}, nil, guest(3, "", nil), "bad"},
		{"no agent", Check{Kind: Service, Name: "x"}, nil, guest(0, "", errors.New("no")), "unknown"},
		{"beat", Check{Kind: Heartbeat, Name: "x", MaxAgeSec: 60}, nil, guest(0, "12\n", nil), "ok"},
		{"beat old", Check{Kind: Heartbeat, Name: "x", MaxAgeSec: 60}, nil, guest(0, "61\n", nil), "bad"},
		{"beat missing", Check{Kind: Heartbeat, Name: "x", MaxAgeSec: 60}, nil, guest(0, "missing\n", nil), "bad"},
	} {
		r := Probe(t.Context(), c.check, c.addrs, c.guest)
		got := "bad"
		if r.OK {
			got = "ok"
		} else if r.Unknown {
			got = "unknown"
		}
		if got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, r.Note, c.want)
		}
	}
	if err := Restart(t.Context(), guest(0, "", nil), "$(reboot)"); err == nil {
		t.Error("a bad service name reached the guest")
	}
}
