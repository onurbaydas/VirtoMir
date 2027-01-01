package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/resilience/power"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// fakePower gives a node a made-up network card and a power switch that only counts.
type fakePower struct {
	mu    sync.Mutex
	units string
	who   string
	offs  int
	sent  atomic.Int32
	boot  atomic.Value
}

func powerOf(n *testNode) *fakePower {
	f := &fakePower{}
	f.boot.Store("one")
	a := n.api.resilience.power
	a.poll = 10 * time.Millisecond
	a.cards = func() []power.Card { return []power.Card{{Name: "eno1", MAC: "52:54:00:00:00:01"}} }
	a.arm = func([]power.Card) error { return nil }
	a.send = func([]power.Card) error { f.sent.Add(1); return nil }
	a.boot = func() string { return f.boot.Load().(string) }
	a.run = func(_ context.Context, name string, args ...string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case name == "who":
			return f.who, nil
		case args[len(args)-1] == "poweroff":
			f.offs++
			return "", nil
		}
		return f.units, nil
	}
	return f
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never: " + what)
}

func TestHostGoesOffAndOn(t *testing.T) {
	a := newTestNode(t, "alpha", nil)
	b := newTestNode(t, "beta", []virt.Domain{{UUID: "v1", Name: "old", State: virt.StateShutoff}})
	joinNodes(t, a, b)
	pa, pb := powerOf(a), powerOf(b)
	idB := b.store.SelfID()
	admin := a.signIn(t, "onur")
	path := "/api/v1/resilience/power"

	for _, u := range []string{"op", "view"} {
		if resp, _ := a.signIn(t, u).req("POST", path+"/"+idB+"/sleep", ""); resp.StatusCode != 403 {
			t.Errorf("%s switched a host off: %d", u, resp.StatusCode)
		}
	}
	if resp, _ := admin.req("PUT", "/api/v1/cluster/peer/resilience/power", `{}`); resp.StatusCode < 400 {
		t.Errorf("a user wrote the copies: %d", resp.StatusCode)
	}
	if resp, out := admin.req("PUT", path, `{"auto":true,"idleMinutes":5}`); resp.StatusCode != 422 {
		t.Errorf("5 minutes: %d %s", resp.StatusCode, out)
	}
	if resp, out := admin.req("PUT", path, `{"auto":true,"idleMinutes":30,"maySleep":["`+idB+`"]}`); resp.StatusCode != 200 {
		t.Fatalf("settings: %d %s", resp.StatusCode, out)
	}
	if !b.api.resilience.power.book.Get().Hosts[idB].MaySleep {
		t.Error("the other member does not know the settings")
	}

	// Each of these keeps it on, and the answer says so.
	pb.units = "nfs-server.service loaded active exited x"
	if resp, out := admin.req("POST", path+"/"+idB+"/sleep", ""); resp.StatusCode != 409 || !strings.Contains(out, "NFS server") {
		t.Errorf("an NFS server: %d %s", resp.StatusCode, out)
	}
	pb.units, pb.who = "", "onur pts/0"
	if resp, out := admin.req("POST", path+"/"+idB+"/sleep", ""); resp.StatusCode != 409 || !strings.Contains(out, "signed in") {
		t.Errorf("somebody works there: %d %s", resp.StatusCode, out)
	}
	pb.who = ""
	if pb.offs != 0 {
		t.Fatal("switched off all the same")
	}

	if resp, out := admin.req("POST", path+"/"+idB+"/sleep", ""); resp.StatusCode != 202 {
		t.Fatalf("sleep: %d %s", resp.StatusCode, out)
	}
	until(t, "poweroff", func() bool { pb.mu.Lock(); defer pb.mu.Unlock(); return pb.offs == 1 })
	if h := a.api.resilience.power.book.Get().Hosts[idB]; !h.Asleep || h.By != "onur" || len(h.Cards) != 1 {
		t.Fatalf("the others do not know that it is off: %+v", h)
	}

	// It is off now, until a packet arrives.
	on := b.srv.Config.Handler
	var awake atomic.Bool
	b.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !awake.Load() {
			panic(http.ErrAbortHandler)
		}
		on.ServeHTTP(w, r)
	})
	_, out := admin.req("GET", path, "")
	var v powerView
	if json.Unmarshal([]byte(out), &v) != nil || len(v.Hosts) != 2 || !v.Hosts[1].Asleep || v.Hosts[0].Asleep || v.Hosts[1].Since.IsZero() {
		t.Errorf("view: %s", out)
	}
	resp, out := admin.req("POST", path+"/"+idB+"/wake", "")
	if resp.StatusCode != 202 {
		t.Fatalf("wake: %d %s", resp.StatusCode, out)
	}
	until(t, "a packet", func() bool { return pa.sent.Load() > 0 })
	pb.boot.Store("two")
	awake.Store(true)
	until(t, "the job ends", func() bool { return a.api.jobs.Running() == 0 })
	b.api.resilience.power.tick(t.Context(), time.Now())
	if h := a.api.resilience.power.book.Get().Hosts[idB]; h.Asleep || !h.Proven {
		t.Errorf("after it came back: %+v", h)
	}
	if resp, _ := admin.req("POST", path+"/"+idB+"/wake", ""); resp.StatusCode != 409 {
		t.Errorf("waking a host that is on: %d", resp.StatusCode)
	}
}

// A machine keeps its host on, and a host alone is never switched off.
func TestHostStaysOn(t *testing.T) {
	a := newTestNode(t, "alpha", []virt.Domain{{UUID: "v1", Name: "web", State: virt.StatePaused}})
	p := powerOf(a)
	admin := a.signIn(t, "onur")
	path := "/api/v1/resilience/power"
	if resp, out := admin.req("POST", path+"/"+a.store.SelfID()+"/sleep", ""); resp.StatusCode < 400 {
		t.Errorf("alone: %d %s", resp.StatusCode, out)
	}
	if resp, _ := admin.req("PUT", path, `{"auto":true}`); resp.StatusCode != 409 {
		t.Errorf("settings without a cluster: %d", resp.StatusCode)
	}
	b := newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	if resp, out := admin.req("POST", path+"/"+a.store.SelfID()+"/sleep", ""); resp.StatusCode != 409 || !strings.Contains(out, "a machine runs on it") {
		t.Errorf("with a machine: %d %s", resp.StatusCode, out)
	}
	// Without the daemon's own switch nothing can be switched off.
	if resp, out := admin.req("POST", path+"/"+b.store.SelfID()+"/sleep", ""); resp.StatusCode != 409 || !strings.Contains(out, "cannot switch") {
		t.Errorf("no switch: %d %s", resp.StatusCode, out)
	}
	if p.offs != 0 {
		t.Error("switched off")
	}
}
