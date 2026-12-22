package netfwd

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// host plays nft: the table and libvirt's chain are what was loaded last.
type host struct {
	table   string
	guest   []string // the rules of libvirt's chain, first to last
	loads   int
	refuses bool
}

func (h *host) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	c := name + " " + strings.Join(args, " ")
	switch {
	case strings.HasPrefix(c, "nft list table inet "):
		if h.table == "" {
			return nil, errors.New("no such table")
		}
	case strings.HasPrefix(c, "nft -f "):
		if h.refuses {
			return nil, errors.New("syntax error")
		}
		b, err := os.ReadFile(args[1])
		h.loads++
		if h.table = string(b); !strings.Contains(h.table, "dnat") {
			h.table = ""
		}
		return nil, err
	case strings.HasPrefix(c, "nft -a list chain ip libvirt_network guest_input"):
		out := "table ip libvirt_network { # handle 1\n chain guest_input { # handle 2\n"
		for _, r := range h.guest {
			out += "  " + r + "\n"
		}
		return []byte(out + " }\n}\n"), nil
	case strings.HasPrefix(c, "nft delete rule"):
		for i, r := range h.guest {
			if strings.HasSuffix(r, "handle "+args[len(args)-1]) {
				h.guest = append(h.guest[:i], h.guest[i+1:]...)
				break
			}
		}
	case strings.HasPrefix(c, "nft insert rule"):
		h.guest = append([]string{`ct status dnat accept comment "` + mark + `" # handle 99`}, h.guest...)
	default:
		return nil, errors.New("not here")
	}
	return nil, nil
}

func TestRefresh(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "f.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &host{guest: []string{"oif virbr0 reject # handle 5"}}
	address := "192.168.122.10"
	var away error
	m := &Manager{Store: store, Runner: h, Log: slog.New(slog.DiscardHandler), Look: func(context.Context) ([]Net, []NIC, error) {
		return []Net{{Name: "default", Bridge: "virbr0", Mode: "nat", Active: true, Subnets: []netip.Prefix{netip.MustParsePrefix("192.168.122.0/24")}}},
			[]NIC{{Machine: "m", Network: "default", Addresses: []netip.Addr{netip.MustParseAddr(address)}}}, away
	}}
	refresh := func(loads int, what string) {
		t.Helper()
		if err := m.Refresh(t.Context()); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if h.loads != loads {
			t.Errorf("%s: loaded %d times, want %d", what, h.loads, loads)
		}
	}
	refresh(0, "without forwards nothing is touched")
	if len(m.Views()) != 0 || len(h.guest) != 1 {
		t.Error(m.Views(), h.guest)
	}
	f := Forward{ID: "a", Network: "default", Protocol: "tcp", HostPort: "8080", Machine: "m", Port: 80}
	if err := store.Create(f); err != nil {
		t.Fatal(err)
	}
	refresh(1, "a forward")
	if v := m.Views(); len(v) != 1 || v[0].To != address || v[0].Problem != "" || !strings.Contains(h.table, address) || !strings.Contains(h.guest[0], mark) {
		t.Errorf("%+v %v\n%s", v, h.guest, h.table)
	}
	refresh(1, "nothing changed")
	address = "192.168.122.77"
	refresh(2, "another lease")
	if !strings.Contains(h.table, address) {
		t.Error(h.table)
	}
	h.table = ""
	refresh(3, "somebody flushed the rules")
	h.guest = append([]string{"oif virbr1 reject # handle 7"}, h.guest...)
	refresh(3, "libvirt put its rule in front")
	if len(h.guest) != 3 || !strings.Contains(h.guest[0], mark) {
		t.Errorf("%v", h.guest)
	}
	away = errors.New("libvirt is restarting")
	if m.Refresh(t.Context()) == nil || h.table == "" {
		t.Error("the rules went while libvirt was away")
	}
	away, address, h.refuses = nil, "192.168.122.78", true
	if m.Refresh(t.Context()) == nil || m.Views()[0].Problem == "" {
		t.Error("a refused rule set is not shown")
	}
	h.refuses = false
	m.Drop(t.Context(), func(f Forward) bool { return f.Machine == "m" })
	if h.table != "" || len(m.Views()) != 0 {
		t.Errorf("left behind: %s", h.table)
	}
}
