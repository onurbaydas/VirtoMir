package power

import (
	"bytes"
	"net"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func three() (Book, []State) {
	b := Book{Auto: true, Hosts: map[string]Host{"b": {MaySleep: true, Proven: true}, "c": {MaySleep: true, Proven: true}}}
	_ = CheckBook(&b)
	hs := []State{
		{ID: "a", Awake: true, MemUsedB: 40, MemTotalB: 100, CPUPct: 20},
		{ID: "b", Awake: true, MemUsedB: 5, MemTotalB: 100, IdleSince: t0.Add(-2 * time.Hour)},
		{ID: "c", Awake: true, MemUsedB: 5, MemTotalB: 100, IdleSince: t0.Add(-3 * time.Hour)},
	}
	return b, hs
}

func TestDecide(t *testing.T) {
	sleepC := Action{Sleep: true, Host: "c"}
	for name, c := range map[string]struct {
		change func(*Book, []State)
		want   Action
	}{
		"the longest idle host":       {func(*Book, []State) {}, sleepC},
		"switched off":                {func(b *Book, _ []State) { b.Auto = false }, Action{}},
		"just after a change":         {func(b *Book, _ []State) { b.Changed = t0.Add(-time.Minute) }, Action{}},
		"not long enough idle":        {func(b *Book, _ []State) { b.IdleMinutes = 600 }, Action{}},
		"busy, so the other one":      {func(_ *Book, h []State) { h[2].Blockers = []string{"x"} }, Action{Sleep: true, Host: "b"}},
		"never woken before":          {func(b *Book, _ []State) { b.Hosts["c"] = Host{MaySleep: true} }, Action{Sleep: true, Host: "b"}},
		"not allowed":                 {func(b *Book, _ []State) { b.Hosts = map[string]Host{} }, Action{}},
		"the others would be full":    {func(_ *Book, h []State) { h[0].MemUsedB, h[1].MemUsedB, h[2].MemUsedB = 95, 50, 50 }, Action{}},
		"a member is missing":         {func(_ *Book, h []State) { h[1].Awake = false }, Action{}},
		"one asleep, the next one":    {func(b *Book, h []State) { h[1].Awake = false; b.Hosts["b"] = Host{MaySleep: true, Asleep: true} }, sleepC},
		"nothing known of the memory": {func(_ *Book, h []State) { h[0].MemTotalB = 0 }, Action{}},
		"full, and one is asleep": {func(b *Book, h []State) {
			h[0].MemUsedB, h[1].MemUsedB, h[2].Awake = 95, 90, false
			b.Hosts["c"] = Host{MaySleep: true, Asleep: true}
		}, Action{Host: "c"}},
		"full, asked already": {func(b *Book, h []State) {
			h[0].MemUsedB, h[1].MemUsedB, h[2].Awake = 95, 90, false
			b.Hosts["c"] = Host{MaySleep: true, Asleep: true, WakeAsked: t0.Add(-time.Minute)}
		}, Action{}},
		"full, but it was switched off by hand for good": {func(b *Book, h []State) {
			h[0].MemUsedB, h[1].MemUsedB, h[2].Awake = 95, 90, false
			b.Hosts["c"] = Host{Asleep: true}
		}, Action{}},
	} {
		b, hs := three()
		c.change(&b, hs)
		if got := Decide(b, hs, t0); got.Host != c.want.Host || got.Sleep != c.want.Sleep {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	// The coordinator stays on even when it is the only idle one.
	b, hs := three()
	b.Hosts["a"] = Host{MaySleep: true, Proven: true}
	hs[0].IdleSince, hs[1].IdleSince, hs[2].IdleSince = t0.Add(-9*time.Hour), time.Time{}, time.Time{}
	if got := Decide(b, hs, t0); got.Host != "" {
		t.Errorf("the coordinator: %+v", got)
	}
}

func TestBack(t *testing.T) {
	off := Host{Asleep: true, Since: t0, Boot: "one", WakeAsked: t0.Add(time.Hour)}
	if h, ok := Back(off, "two", t0.Add(65*time.Minute)); !ok || h.Asleep || !h.Proven {
		t.Errorf("woken: %+v", h)
	}
	off.WakeAsked = time.Time{}
	if h, ok := Back(off, "two", t0.Add(time.Minute)); !ok || h.Proven {
		t.Errorf("somebody pressed the button: %+v", h)
	}
	if _, ok := Back(off, "one", t0.Add(time.Minute)); ok {
		t.Error("it is just going off")
	}
	if h, ok := Back(off, "one", t0.Add(time.Hour)); !ok || h.Asleep || h.Proven {
		t.Errorf("never went off: %+v", h)
	}
}

func TestServicesIn(t *testing.T) {
	got := ServicesIn("ceph-osd@3.service loaded active running x\nceph-osd@4.service loaded active running x\nsshd.service loaded active\nnfs-server.service loaded active exited\n\n")
	if !slices.Equal(got, []string{"Ceph disks", "an NFS server"}) {
		t.Errorf("%v", got)
	}
}

func TestPacketArrives(t *testing.T) {
	l, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := sendTo([]Card{{MAC: "52:54:00:12:34:56"}}, []net.IP{net.IPv4(127, 0, 0, 1)}, l.LocalAddr().(*net.UDPAddr).Port); err != nil {
		t.Fatal(err)
	}
	_ = l.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 200)
	n, err := l.Read(buf)
	if err != nil || n != 102 || !bytes.Equal(buf[:6], bytes.Repeat([]byte{0xff}, 6)) || !bytes.Equal(buf[96:102], []byte{0x52, 0x54, 0, 0x12, 0x34, 0x56}) {
		t.Errorf("%d %v %x", n, err, buf[:n])
	}
	if sendTo([]Card{{MAC: "nonsense"}}, nil, 9) == nil || sendTo(nil, nil, 9) == nil {
		t.Error("nothing was sent and nobody said so")
	}
	_, n24, _ := net.ParseCIDR("192.0.2.7/25")
	if b := Broadcast(n24); b.String() != "192.0.2.127" {
		t.Errorf("broadcast %s", b)
	}
}

// Machines are gathered only after the others could have carried them for long enough, never from
// the host that always stays on, and an empty host goes first.
func TestGather(t *testing.T) {
	now := time.Date(2027, 1, 1, 22, 0, 0, 0, time.UTC)
	ok := Host{MaySleep: true, Proven: true}
	book := func() Book {
		return Book{Auto: true, Gather: true, IdleMinutes: 60, Hosts: map[string]Host{"a": ok, "b": ok, "c": ok}}
	}
	busy := func(id string, used uint64) State {
		return State{ID: id, Awake: true, Blockers: []string{"x"}, Machines: 2, OnlyMachines: true, CPUPct: 10, MemUsedB: used, MemTotalB: 100}
	}
	hosts := func() []State { return []State{busy("a", 10), busy("b", 30), busy("c", 20)} }
	after := func(b Book, h []State) Action {
		calm := map[string]time.Time{}
		if x := Gather(b, h, calm, now); x.Host != "" {
			t.Errorf("at once: %+v", x)
		}
		return Gather(b, h, calm, now.Add(time.Hour))
	}
	if x := after(book(), hosts()); x.Host != "c" || !x.Empty || !x.Sleep {
		t.Errorf("the one with the least to move: %+v", x)
	}
	for name, change := range map[string]func(*Book, []State){
		"not allowed":                     func(b *Book, _ []State) { b.Gather = false },
		"off":                             func(b *Book, _ []State) { b.Auto = false },
		"not ticked":                      func(b *Book, _ []State) { b.Hosts["b"], b.Hosts["c"] = Host{Proven: true}, Host{MaySleep: true} },
		"no room":                         func(_ *Book, h []State) { h[0].MemUsedB = 90 },
		"busy CPUs":                       func(_ *Book, h []State) { h[0].CPUPct = 101 },
		"one does not say how full it is": func(_ *Book, h []State) { h[0].MemTotalB = 0 },
		"one is missing":                  func(_ *Book, h []State) { h[0].Awake = false },
		"an empty one":                    func(_ *Book, h []State) { h[1].Blockers = nil },
		"other things keep them on":       func(_ *Book, h []State) { h[1].OnlyMachines, h[2].OnlyMachines = false, false },
		"tried lately": func(b *Book, _ []State) {
			b.Hosts["b"], b.Hosts["c"] = Host{MaySleep: true, Proven: true, GatherTried: now}, Host{MaySleep: true, Proven: true, GatherTried: now}
		},
		"a host just changed": func(b *Book, _ []State) { b.Changed = now.Add(55 * time.Minute) },
	} {
		b, h := book(), hosts()
		change(&b, h)
		if x := after(b, h); x.Host != "" {
			t.Errorf("%s: %+v", name, x)
		}
	}
	// A busy moment in between starts the wait again.
	calm, full := map[string]time.Time{}, hosts()
	full[0].MemUsedB = 90
	Gather(book(), hosts(), calm, now)
	Gather(book(), full, calm, now.Add(30*time.Minute))
	Gather(book(), hosts(), calm, now.Add(31*time.Minute))
	if x := Gather(book(), hosts(), calm, now.Add(61*time.Minute)); x.Host != "" {
		t.Errorf("after a busy moment: %+v", x)
	}
}
