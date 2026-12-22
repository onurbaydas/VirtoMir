package overlay

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// wgHost records commands; the device is there once it was added.
type wgHost struct {
	calls  []string
	exists bool
	fail   string // a command starting so fails
}

func (h *wgHost) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, line)
	switch {
	case h.fail != "" && strings.HasPrefix(line, h.fail):
		return nil, errors.New("refused")
	case strings.HasPrefix(line, "ip link show") && !h.exists:
		return nil, errors.New("does not exist")
	case strings.HasPrefix(line, "ip link add"):
		h.exists = true
	}
	return nil, nil
}

func secureHost(t *testing.T) (*Secure, *wgHost, *[]wgtypes.Config) {
	t.Helper()
	h, cfgs := &wgHost{}, &[]wgtypes.Config{}
	s, err := OpenSecure(filepath.Join(t.TempDir(), "overlay.key"), h)
	if err != nil {
		t.Fatal(err)
	}
	s.configure = func(dev string, c wgtypes.Config) error {
		if dev != SecureDevice {
			t.Errorf("configured %s", dev)
		}
		*cfgs = append(*cfgs, c)
		return nil
	}
	return s, h, cfgs
}

func TestSecureKeyStays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "overlay.key")
	a, err := OpenSecure(path, &wgHost{})
	if err != nil {
		t.Fatal(err)
	}
	if i, _ := os.Stat(path); i.Mode().Perm() != 0o600 {
		t.Errorf("the private key is %v", i.Mode())
	}
	b, err := OpenSecure(path, &wgHost{})
	if err != nil || a.PublicKey() != b.PublicKey() || a.Local() != b.Local() || !netip.MustParsePrefix("fd76:6d77:6730::/48").Contains(a.Local()) {
		t.Errorf("%v %s %s", err, a.Local(), b.Local())
	}
	if err := os.WriteFile(path, []byte("rubbish"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSecure(path, &wgHost{}); err == nil {
		t.Error("a broken key was replaced silently")
	}
}

func TestSecurePeers(t *testing.T) {
	s, h, cfgs := secureHost(t)
	other, _, _ := secureHost(t)
	known, unknown := netip.MustParseAddr("192.168.77.11"), netip.MustParseAddr("192.168.77.12")
	keys := map[netip.Addr]string{known: other.PublicKey()}
	if changed, err := s.SetPeers(keys); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, _ := s.SetPeers(keys); changed {
		t.Error("the same keys count as a change")
	}
	if _, err := s.SetPeers(map[netip.Addr]string{known: "no key"}); err == nil {
		t.Error("a bad key was taken")
	}
	// A member without a key is left out; it never gets frames in the clear.
	in, missing := s.Inner([]netip.Addr{known, unknown})
	if !slices.Equal(in, []netip.Addr{other.Local()}) || !slices.Equal(missing, []netip.Addr{unknown}) {
		t.Errorf("in %v missing %v", in, missing)
	}
	if err := s.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := (*cfgs)[0]
	if len(c.Peers) != 1 || c.Peers[0].Endpoint.String() != "192.168.77.11:51890" || c.Peers[0].AllowedIPs[0].String() != other.Local().String()+"/128" || !c.ReplacePeers {
		t.Errorf("%+v", c)
	}
	if !slices.Contains(h.calls, "nft add rule inet virtomir_overlay in udp dport 4790 iifname != vmwg0 drop") {
		t.Errorf("outside frames are let in: %v", h.calls)
	}
	n := len(h.calls)
	if err := s.Ensure(t.Context()); err != nil || len(h.calls) != n+1 || len(*cfgs) != 1 {
		t.Errorf("the second time does more than look: %v %v", err, h.calls[n:])
	}
	h.exists = false // somebody deleted the device
	if err := s.Ensure(t.Context()); err != nil || len(*cfgs) != 2 {
		t.Errorf("a deleted device was not made again: %v", err)
	}
}

func TestSecureFailures(t *testing.T) {
	for fail, want := range map[string]string{"ip link add": "no WireGuard", "nft": "outside frames"} {
		s, h, _ := secureHost(t)
		h.fail = fail
		if err := s.Ensure(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", fail, err)
		}
		if s.ready {
			t.Errorf("%s: ready without it", fail)
		}
	}
}

// The filter's commands are ones nft takes (nothing is applied: -c).
func TestSecureFilterSyntax(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil || os.Geteuid() != 0 {
		t.Skip("needs nft and root")
	}
	s, h, _ := secureHost(t)
	if err := s.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	var script []string
	for _, c := range h.calls {
		if l, ok := strings.CutPrefix(c, "nft "); ok {
			script = append(script, l)
		}
	}
	cmd := exec.Command("nft", "-c", "-f", "-")
	cmd.Stdin = strings.NewReader(strings.Join(script, "\n") + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		if strings.Contains(string(out), "Operation not") {
			t.Skip(string(out))
		}
		t.Errorf("%s\n%s", out, strings.Join(script, "\n"))
	}
}

// An encrypted tunnel uses the port the filter guards, and addresses inside WireGuard.
func TestReconcileEncrypted(t *testing.T) {
	h := newHost()
	local := netip.MustParseAddr("fd76:6d77:6730::1")
	if err := New(h, nil).Reconcile(t.Context(), []Tunnel{{VNI: 9, Bridge: "vxbr9", Local: local, Peers: addrs("fd76:6d77:6730::2")}}); err != nil {
		t.Fatal(err)
	}
	l := h.links["vmvx9"]
	if l == nil || l.LinkInfo.Data.Port != EncryptedPort || !strings.Contains(strings.Join(h.changes, "\n"), local.String()) {
		t.Errorf("%+v %v", l, h.changes)
	}
}
