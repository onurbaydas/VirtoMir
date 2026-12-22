package overlay

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// Encrypted overlays (#33): the members of a cluster share one WireGuard device, vmwg0, and
// their VXLAN frames go through it. Every host makes its own key; the members learn each
// other's public keys over their pinned HTTPS. A tunnel whose peer has no key yet leaves that
// peer out: it never falls back to sending in the clear.

const (
	// SecureDevice is the WireGuard device of the cluster.
	SecureDevice = "vmwg0"
	// SecurePort is the UDP port the hosts' firewalls must let through.
	SecurePort = 51890
	// EncryptedPort is the VXLAN port inside WireGuard. It is not the usual one, so that
	// frames arriving outside the tunnel can be told apart and dropped.
	EncryptedPort = 4790
	// SecureMTU of WireGuard on a 1500-byte underlay (IPv6 safe).
	SecureMTU = 1420
	// EncryptedMTU is what is left for the machines after VXLAN over IPv6 (70 bytes).
	EncryptedMTU = 1350
	secureTable  = "virtomir_overlay"
)

// Secure is this host's end of the encrypted overlays.
type Secure struct {
	key wgtypes.Key
	run Runner
	// configure sets the device up (tests replace it).
	configure func(dev string, cfg wgtypes.Config) error

	mu    sync.Mutex
	peers map[netip.Addr]wgtypes.Key // by the members' real address
	ready bool
}

// OpenSecure loads the host's key from path, or makes one.
func OpenSecure(path string, r Runner) (*Secure, error) {
	s := &Secure{run: r, peers: map[netip.Addr]wgtypes.Key{}, configure: configure}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if s.key, err = wgtypes.GeneratePrivateKey(); err != nil {
			return nil, err
		}
		return s, atomicfile.Write(path, []byte(s.key.String()+"\n"), 0o600)
	}
	if err != nil {
		return nil, err
	}
	if s.key, err = wgtypes.ParseKey(strings.TrimSpace(string(raw))); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func configure(dev string, cfg wgtypes.Config) error {
	c, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer c.Close()
	return c.ConfigureDevice(dev, cfg)
}

// PublicKey is what the other members need of this host.
func (s *Secure) PublicKey() string { return s.key.PublicKey().String() }

// InnerAddress is a host's address inside the tunnel, derived from its public key.
func InnerAddress(pub wgtypes.Key) netip.Addr {
	sum := sha256.Sum256(append([]byte("virtomir overlay\n"), pub[:]...))
	var a [16]byte
	copy(a[:], sum[:])
	a[0], a[1], a[2], a[3], a[4], a[5] = 0xfd, 0x76, 0x6d, 0x77, 0x67, 0x30
	return netip.AddrFrom16(a)
}

// SetPeers replaces the members' public keys, by their real address. It reports whether
// anything changed.
func (s *Secure) SetPeers(keys map[netip.Addr]string) (bool, error) {
	next := map[netip.Addr]wgtypes.Key{}
	for a, k := range keys {
		pub, err := wgtypes.ParseKey(k)
		if err != nil {
			return false, fmt.Errorf("key of %s: %w", a, err)
		}
		next[a.Unmap()] = pub
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if maps.Equal(s.peers, next) {
		return false, nil
	}
	s.peers, s.ready = next, false
	return true, nil
}

// Inner translates peers into their addresses inside the tunnel; missing are those whose
// key is not known yet.
func (s *Secure) Inner(peers []netip.Addr) (in, missing []netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range peers {
		if k, ok := s.peers[p.Unmap()]; ok {
			in = append(in, InnerAddress(k))
		} else {
			missing = append(missing, p)
		}
	}
	return in, missing
}

// Check tells whether this host can encrypt: its kernel has WireGuard and nftables work.
func (s *Secure) Check(ctx context.Context) error { return s.Ensure(ctx) }

// Ensure brings the device, its peers and the filter up.
func (s *Secure) Ensure(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.run.Run(ctx, "ip", "link", "show", "dev", SecureDevice)
	if err == nil && s.ready {
		return nil
	}
	if err != nil {
		if _, err := s.run.Run(ctx, "ip", "link", "add", SecureDevice, "mtu", strconv.Itoa(SecureMTU), "type", "wireguard"); err != nil {
			return fmt.Errorf("this host's kernel has no WireGuard: %w", err)
		}
		_ = os.WriteFile("/proc/sys/net/ipv6/conf/"+SecureDevice+"/disable_ipv6", []byte("0"), 0o644)
	}
	port, keep := SecurePort, 25*time.Second
	cfg := wgtypes.Config{PrivateKey: &s.key, ListenPort: &port, ReplacePeers: true}
	for a, k := range s.peers {
		cfg.Peers = append(cfg.Peers, wgtypes.PeerConfig{PublicKey: k, ReplaceAllowedIPs: true, PersistentKeepaliveInterval: &keep,
			Endpoint:   net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, SecurePort)),
			AllowedIPs: []net.IPNet{{IP: InnerAddress(k).AsSlice(), Mask: net.CIDRMask(128, 128)}}})
	}
	if err := s.configure(SecureDevice, cfg); err != nil {
		return fmt.Errorf("set WireGuard up: %w", err)
	}
	own := InnerAddress(s.key.PublicKey()).String() + "/48" // the /48 routes to the other members
	if _, err := s.run.Run(ctx, "ip", "-6", "addr", "replace", own, "dev", SecureDevice, "nodad"); err != nil {
		return fmt.Errorf("address of %s: %w", SecureDevice, err)
	}
	if _, err := s.run.Run(ctx, "ip", "link", "set", SecureDevice, "up"); err != nil {
		return err
	}
	// VXLAN does not look at the device a frame came in on: without this rule anyone could
	// put frames on an encrypted network from outside.
	for _, args := range [][]string{
		{"add", "table", "inet", secureTable},
		{"add", "chain", "inet", secureTable, "in", "{", "type", "filter", "hook", "input", "priority", "raw", ";", "}"},
		{"flush", "chain", "inet", secureTable, "in"},
		{"add", "rule", "inet", secureTable, "in", "udp", "dport", strconv.Itoa(EncryptedPort), "iifname", "!=", SecureDevice, "drop"},
	} {
		if _, err := s.run.Run(ctx, "nft", args...); err != nil {
			return fmt.Errorf("keep outside frames out of encrypted networks: %w", err)
		}
	}
	s.ready = true
	return nil
}

// Local is this host's address inside the tunnel.
func (s *Secure) Local() netip.Addr { return InnerAddress(s.key.PublicKey()) }
