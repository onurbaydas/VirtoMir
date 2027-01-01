package envs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A copy's networks have no address of the host: libvirt makes bare bridges for them. What the
// machines expect there, a gateway with DHCP and DNS at the same address as in the original,
// stands in a network namespace of its own, reached from the bridges by a veth pair. So a copy
// of 192.168.122.0/24 lives next to the original on one host. The namespace routes nowhere;
// the way in is a TCP relay of the daemon that dials inside it, the way out (only when asked
// for) an HTTP proxy that reaches public addresses only.

// Host is a machine the namespace gives its usual address to.
type Host struct {
	MAC, Address, Name string
}

// Space is what a copy's namespace has to serve.
type Space struct {
	ID       string // of the copy
	Segments []Segment
	Hosts    [][]Host // per segment
	Internet bool
}

// Spaces makes and reaches namespaces.
type Spaces interface {
	Up(ctx context.Context, sp Space) error
	Down(ctx context.Context, id string, segments int) error
	Dial(ctx context.Context, id, addr string) (net.Conn, error)
	// Leases are the addresses given out: MAC → address.
	Leases(id string) map[string]string
}

// ProxyPort is where the way out answers, at the gateway's address.
const ProxyPort = 3128

func nsName(id string) string            { return "vme-" + id }
func vethName(id string, i int) string   { return fmt.Sprintf("vme%sn%d", id, i) }
func bridgeName(id string, i int) string { return fmt.Sprintf("vmb%sn%d", id, i) }

// Runner runs the host's programs.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) error
	// Start runs a program until stop is called.
	Start(name string, args ...string) (stop func(), err error)
}

// Exec is the real Runner.
type Exec struct{}

func (Exec) Run(ctx context.Context, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (Exec) Start(name string, args ...string) (func(), error) {
	cmd := exec.Command(name, args...)
	var out limited
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done: // a wrong configuration ends it at once
		return nil, fmt.Errorf("%s ended: %s", name, strings.TrimSpace(out.String()))
	case <-time.After(300 * time.Millisecond):
	}
	return func() {
		_ = cmd.Process.Kill()
		<-done
	}, nil
}

// limited keeps the first 4 KiB written to it.
type limited struct {
	mu sync.Mutex
	b  []byte
}

func (l *limited) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := 4096 - len(l.b); n > 0 {
		l.b = append(l.b, p[:min(n, len(p))]...)
	}
	return len(p), nil
}

func (l *limited) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

// Netns is the real Spaces, on Linux.
type Netns struct {
	Dir string // for the configuration and leases of dnsmasq
	Run Runner
	Log *slog.Logger

	mu   sync.Mutex
	stop map[string][]func()
}

// commands build the namespace, in order.
func commands(sp Space) [][]string {
	ns := nsName(sp.ID)
	out := [][]string{
		{"netns", "add", ns},
		{"-n", ns, "link", "set", "lo", "up"},
	}
	for i, seg := range sp.Segments {
		in := fmt.Sprintf("eth%d", i)
		out = append(out,
			[]string{"link", "add", vethName(sp.ID, i), "type", "veth", "peer", "name", in, "netns", ns},
			[]string{"link", "set", vethName(sp.ID, i), "master", seg.Bridge, "up"},
			[]string{"-n", ns, "addr", "add", seg.Gateway, "dev", in},
			[]string{"-n", ns, "link", "set", in, "up"},
		)
	}
	return out
}

var (
	hostRE   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	domainRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,200}[A-Za-z0-9])?$`)
	macRE    = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)
)

// dnsmasqConf serves the addresses the machines had. Everything in it is checked: names come
// from machines, addresses from what the host saw.
func dnsmasqConf(sp Space, leases string) (string, error) {
	var b strings.Builder
	b.WriteString("keep-in-foreground\nlog-facility=-\nquiet-dhcp\nbind-interfaces\nexcept-interface=lo\nno-hosts\nno-resolv\nno-ping\ndhcp-authoritative\npid-file=\n")
	fmt.Fprintf(&b, "dhcp-leasefile=%s\n", leases)
	names := map[string]bool{}
	for i, seg := range sp.Segments {
		gw, err := netip.ParsePrefix(seg.Gateway)
		if err != nil || !gw.Addr().Is4() {
			return "", invalidf("%q is not a gateway", seg.Gateway)
		}
		in := fmt.Sprintf("eth%d", i)
		mask := net.IP(net.CIDRMask(gw.Bits(), 32)).String()
		fmt.Fprintf(&b, "interface=%s\n", in)
		start, err1 := netip.ParseAddr(seg.Start)
		end, err2 := netip.ParseAddr(seg.End)
		if err1 == nil && err2 == nil && gw.Contains(start) && gw.Contains(end) {
			fmt.Fprintf(&b, "dhcp-range=set:%s,%s,%s,%s,12h\n", in, start, end, mask)
		} else {
			fmt.Fprintf(&b, "dhcp-range=set:%s,%s,static,%s,12h\n", in, gw.Masked().Addr(), mask)
		}
		fmt.Fprintf(&b, "dhcp-option=tag:%s,option:router,%s\ndhcp-option=tag:%s,option:dns-server,%s\n", in, gw.Addr(), in, gw.Addr())
		if domainRE.MatchString(seg.Domain) {
			fmt.Fprintf(&b, "domain=%s,%s\n", seg.Domain, gw.Masked())
		}
		if i >= len(sp.Hosts) {
			continue
		}
		for _, h := range sp.Hosts[i] {
			a, err := netip.ParseAddr(h.Address)
			if !macRE.MatchString(h.MAC) || err != nil || !gw.Contains(a) || a == gw.Addr() {
				continue
			}
			fmt.Fprintf(&b, "dhcp-host=%s,%s", h.MAC, a)
			if hostRE.MatchString(h.Name) && !names[h.Name] {
				names[h.Name] = true
				fmt.Fprintf(&b, ",%s\nhost-record=%s,%s", h.Name, h.Name, a)
			}
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

// Up builds the namespace of a copy, replacing a leftover one.
func (n *Netns) Up(ctx context.Context, sp Space) (err error) {
	if !idRE.MatchString(sp.ID) || len(sp.Segments) > 10 {
		return invalidf("a copy has at most 10 networks")
	}
	for _, s := range sp.Segments {
		if !bridgeRE.MatchString(s.Bridge) {
			return invalidf("%q is not a bridge of a copy", s.Bridge)
		}
		if _, err := netip.ParsePrefix(s.Gateway); err != nil {
			return invalidf("%q is not a gateway", s.Gateway)
		}
	}
	_ = n.Down(ctx, sp.ID, len(sp.Segments))
	defer func() {
		if err != nil {
			_ = n.Down(context.WithoutCancel(ctx), sp.ID, len(sp.Segments))
		}
	}()
	for _, args := range commands(sp) {
		if err := n.Run.Run(ctx, "ip", args...); err != nil {
			return err
		}
	}
	// A new namespace may inherit forwarding from the host; this one must not route.
	if err := n.Run.Run(ctx, "ip", "netns", "exec", nsName(sp.ID), "sysctl", "-qw", "net.ipv4.ip_forward=0", "net.ipv6.conf.all.forwarding=0"); err != nil {
		return err
	}
	if err := os.MkdirAll(n.Dir, 0o755); err != nil {
		return err
	}
	conf, err := dnsmasqConf(sp, n.leaseFile(sp.ID))
	if err != nil {
		return err
	}
	file := filepath.Join(n.Dir, sp.ID+".conf")
	if err := os.WriteFile(file, []byte(conf), 0o644); err != nil {
		return err
	}
	if len(sp.Segments) == 0 {
		return nil
	}
	stop, err := n.Run.Start("ip", "netns", "exec", nsName(sp.ID), "dnsmasq", "--conf-file="+file)
	if err != nil {
		return fmt.Errorf("DHCP and DNS of the copy: %w", err)
	}
	n.keep(sp.ID, stop)
	if sp.Internet {
		stop, err := n.wayOut(sp)
		if err != nil {
			return fmt.Errorf("the way out of the copy: %w", err)
		}
		n.keep(sp.ID, stop)
	}
	return nil
}

var bridgeRE = regexp.MustCompile(`^vmb[0-9a-f]{8}n[0-9]$`)

func (n *Netns) leaseFile(id string) string { return filepath.Join(n.Dir, id+".leases") }

func (n *Netns) keep(id string, stop func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stop == nil {
		n.stop = map[string][]func(){}
	}
	n.stop[id] = append(n.stop[id], stop)
}

// Down removes the namespace; what is not there is fine.
func (n *Netns) Down(ctx context.Context, id string, segments int) error {
	if !idRE.MatchString(id) {
		return invalidf("%q is not a copy", id)
	}
	n.mu.Lock()
	stops := n.stop[id]
	delete(n.stop, id)
	n.mu.Unlock()
	for _, f := range stops {
		f()
	}
	endLeftover("/proc", filepath.Join(n.Dir, id+".conf"))
	for i := range segments { // the peer goes with it
		_ = n.Run.Run(ctx, "ip", "link", "del", vethName(id, i))
	}
	err := n.Run.Run(ctx, "ip", "netns", "del", nsName(id))
	_ = os.Remove(filepath.Join(n.Dir, id+".conf"))
	_ = os.Remove(n.leaseFile(id))
	if err != nil && strings.Contains(err.Error(), "No such file") {
		return nil
	}
	return err
}

// endLeftover ends the dnsmasq of a daemon that was killed: nobody else knows it any more, and
// it would keep the namespace alive. Its configuration file tells it from every other one.
func endLeftover(proc, conf string) {
	files, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "cmdline"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		args := strings.Split(string(raw), "\x00")
		if filepath.Base(args[0]) != "dnsmasq" || !slices.Contains(args, "--conf-file="+conf) {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(f))); err == nil && pid > 1 {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
	}
}

// Close stops what serves the namespaces; the daemon ends.
func (n *Netns) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, fs := range n.stop {
		for _, f := range fs {
			f()
		}
		delete(n.stop, id)
	}
}

func (n *Netns) Leases(id string) map[string]string {
	raw, err := os.ReadFile(n.leaseFile(id))
	if err != nil || !idRE.MatchString(id) {
		return nil
	}
	return parseLeases(string(raw))
}

// parseLeases reads dnsmasq's "expiry mac address name client-id" lines.
func parseLeases(s string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(s) {
		f := strings.Fields(line)
		if len(f) < 4 || !macRE.MatchString(f[1]) {
			continue
		}
		if a, err := netip.ParseAddr(f[2]); err == nil {
			out[f[1]] = a.String()
		}
	}
	return out
}

func (n *Netns) Dial(ctx context.Context, id, addr string) (net.Conn, error) {
	if !idRE.MatchString(id) {
		return nil, invalidf("%q is not a copy", id)
	}
	if _, err := netip.ParseAddrPort(addr); err != nil { // a name would be looked up outside
		return nil, invalidf("%q is not an address with a port", addr)
	}
	var c net.Conn
	err := inNetns(nsName(id), func() (err error) {
		c, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", addr)
		return err
	})
	return c, err
}

// wayOut serves the HTTP proxy at every gateway of the namespace.
func (n *Netns) wayOut(sp Space) (func(), error) {
	srv := &http.Server{Handler: newProxy(publicDial), ReadHeaderTimeout: 20 * time.Second}
	var ls []net.Listener
	err := inNetns(nsName(sp.ID), func() error {
		for _, seg := range sp.Segments {
			gw, err := netip.ParsePrefix(seg.Gateway)
			if err != nil {
				return err
			}
			l, err := net.Listen("tcp", netip.AddrPortFrom(gw.Addr(), ProxyPort).String())
			if err != nil {
				return err
			}
			ls = append(ls, l)
		}
		return nil
	})
	if err != nil {
		for _, l := range ls {
			_ = l.Close()
		}
		return nil, err
	}
	for _, l := range ls {
		go func() { _ = srv.Serve(l) }()
	}
	return func() { _ = srv.Close() }, nil
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// proxy is a small HTTP proxy: CONNECT to port 443 and plain requests to port 80, which is
// what package managers need.
type proxy struct {
	dial dialFunc
	rt   *http.Transport
}

func newProxy(dial dialFunc) *proxy {
	return &proxy{dial: dial, rt: &http.Transport{DialContext: dial, DisableCompression: true, ResponseHeaderTimeout: time.Minute, IdleConnTimeout: time.Minute, MaxIdleConns: 20}}
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		if _, port, err := net.SplitHostPort(r.Host); err != nil || port != "443" {
			http.Error(w, "only port 443 is let through", http.StatusForbidden)
			return
		}
		up, err := p.dial(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		h, ok := w.(http.Hijacker)
		if !ok {
			_ = up.Close()
			http.Error(w, "not possible here", http.StatusInternalServerError)
			return
		}
		c, buf, err := h.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		if k := buf.Reader.Buffered(); k > 0 {
			_, _ = io.CopyN(up, buf.Reader, int64(k))
		}
		relay(c, up)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.Port() != "" && r.URL.Port() != "80" {
		http.Error(w, "only http on port 80 and https are let through", http.StatusForbidden)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range []string{"Connection", "Proxy-Connection", "Proxy-Authorization", "Keep-Alive", "Te", "Trailer", "Upgrade"} {
		out.Header.Del(h)
	}
	res, err := p.rt.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for k, vs := range res.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// publicDial reaches public addresses only: not this host, its networks or the originals the
// copy stands for.
func publicDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 20 * time.Second, Control: func(_, a string, _ rawConn) error {
		ap, err := netip.ParseAddrPort(a)
		if err != nil {
			return err
		}
		if !public(ap.Addr().Unmap()) || ownAddress(ap.Addr().Unmap()) {
			return errors.New("the copy may reach public addresses only")
		}
		return nil
	}}
	return d.DialContext(ctx, network, addr)
}

var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

func public(a netip.Addr) bool {
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func ownAddress(a netip.Addr) bool {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, x := range as {
		if p, err := netip.ParsePrefix(x.String()); err == nil && p.Addr().Unmap() == a {
			return true
		}
	}
	return false
}

// relay copies both ways until both sides are done, or either is idle for an hour.
func relay(a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	var wg sync.WaitGroup
	one := func(dst, src net.Conn) {
		defer wg.Done()
		buf := make([]byte, 32<<10)
		for {
			_ = src.SetReadDeadline(time.Now().Add(time.Hour))
			n, err := src.Read(buf)
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					_ = src.Close()
					return
				}
			}
			if err != nil {
				if h, ok := dst.(interface{ CloseWrite() error }); ok && errors.Is(err, io.EOF) {
					_ = h.CloseWrite()
				} else {
					_ = dst.Close()
				}
				return
			}
		}
	}
	wg.Add(2)
	go one(a, b)
	go one(b, a)
	wg.Wait()
}

// forwards are the open ways in.
type forwards struct {
	spaces Spaces
	mu     sync.Mutex
	open   map[string][]net.Listener // copy ID
}

// first is where free ports are looked for.
const firstPort, lastPort = 21000, 21999

// add opens a way in and returns it with its port on the host.
func (f *forwards) add(id string, fw Forward) (Forward, error) {
	target, err := netip.ParseAddr(fw.Address)
	if err != nil {
		return fw, refusedf("the machine has no known address yet")
	}
	host := ""
	if fw.Local {
		host = "127.0.0.1"
	}
	var l net.Listener
	if fw.HostPort != 0 {
		if l, err = net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(fw.HostPort))); err != nil {
			return fw, refusedf("port %d of this host is taken", fw.HostPort)
		}
	} else {
		for p := firstPort; p <= lastPort && l == nil; p++ {
			if l, err = net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(p))); err == nil {
				fw.HostPort = p
			} else {
				l = nil
			}
		}
		if l == nil {
			return fw, refusedf("no port between %d and %d is free on this host", firstPort, lastPort)
		}
	}
	f.mu.Lock()
	if f.open == nil {
		f.open = map[string][]net.Listener{}
	}
	f.open[id] = append(f.open[id], l)
	f.mu.Unlock()
	to := netip.AddrPortFrom(target, uint16(fw.Port)).String()
	slots := make(chan struct{}, 256)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
			default:
				_ = c.Close()
				continue
			}
			go func() {
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				up, err := f.spaces.Dial(ctx, id, to)
				if err != nil {
					_ = c.Close()
					return
				}
				relay(c, up)
			}()
		}
	}()
	return fw, nil
}

// drop closes a copy's ways in; port 0 means all of them.
func (f *forwards) drop(id string, port int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var left []net.Listener
	for _, l := range f.open[id] {
		if a, ok := l.Addr().(*net.TCPAddr); port != 0 && ok && a.Port != port {
			left = append(left, l)
			continue
		}
		_ = l.Close()
	}
	if len(left) == 0 {
		delete(f.open, id)
		return
	}
	f.open[id] = left
}
