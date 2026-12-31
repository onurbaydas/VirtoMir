package hypervisors

// Adding a host of another platform: finding out what it is, signing in once, and keeping as
// little as possible of what was typed.

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

func (m *Manager) remote(r Remote) Hypervisor {
	switch r.Kind {
	case Incus:
		return newRemoteIncus(r, m.cfg.ClientCert, m.cfg.ClientKey)
	case Proxmox:
		return newProxmox(r)
	case VMware:
		return newVMware(r)
	case HyperV:
		return newHyperV(r)
	case XCPng:
		return newXCPng(r)
	case OVirt:
		return newOVirt(r)
	case Nutanix:
		return newNutanix(r)
	case OpenStack:
		return newOpenStack(r)
	case KVM:
		return newKVM(r, newLibvirt(r.ID(), r.Kind, r.Address, m.sys, m.log))
	}
	return newLibvirt(r.ID(), r.Kind, r.Address, m.sys, m.log)
}

// keepSecret stores a password, or forgets it when it is empty.
func (m *Manager) keepSecret(id, password string) error {
	old, had := m.secrets[id]
	if password == old {
		return nil
	}
	if password == "" {
		delete(m.secrets, id)
	} else {
		m.secrets[id] = password
	}
	if m.sealed == nil { // kept in memory
		return nil
	}
	if err := m.sealed.Save(m.secrets); err != nil {
		if delete(m.secrets, id); had {
			m.secrets[id] = old
		}
		return err
	}
	return nil
}

// enroller gives a secret of its own in place of the password somebody typed.
type enroller interface {
	enroll(ctx context.Context) (user, secret string, err error)
}

// AddRemote adds a host after reaching it once. A certificate nobody vouches for comes back as
// an *imports.UntrustedCert, for a person to compare.
func (m *Manager) AddRemote(ctx context.Context, r Remote) (Info, error) {
	if !slices.Contains(remoteKinds, r.Kind) {
		return Info{}, invalidf("VirtoMir does not know the platform %q", r.Kind)
	}
	r.Name, r.Address, r.Username, r.Region = strings.TrimSpace(r.Name), strings.TrimSpace(r.Address), strings.TrimSpace(r.Username), strings.TrimSpace(r.Region)
	if !nameRE.MatchString(r.Name) {
		return Info{}, invalidf("the name takes small letters, digits and dashes")
	}
	if r.Kind == Incus {
		r.Username, r.Password, r.Region, r.SSH = "", "", "", ""
		return m.addIncus(ctx, r)
	}
	r.Token = ""
	if OverSSH(r.Kind) {
		r.Username, r.Password, r.Fingerprint, r.Region, r.SSH = "", "", "", "", ""
		if !remoteRE.MatchString(r.Address) {
			return Info{}, invalidf("the address must look like root@host-01.example.com")
		}
	}
	if r.SSH != "" && (r.Kind != Proxmox || !remoteRE.MatchString(r.SSH)) {
		r.SSH = ""
	}
	if _, err := m.Get(r.ID()); err == nil {
		return Info{}, refusedf("there is already a host called %s", r.Name)
	}
	m.mu.Lock()
	for _, o := range m.cfg.Remotes {
		if o.Kind == r.Kind && strings.EqualFold(o.Address, r.Address) && o.Region == r.Region && o.Username == r.Username {
			m.mu.Unlock()
			return Info{}, refusedf("this host is already here, as %s", o.Name)
		}
	}
	m.mu.Unlock()
	h := m.remote(r)
	defer func() {
		if c, ok := h.(interface{ close() }); ok {
			go c.close()
		}
	}()
	if err := try(ctx, h); err != nil {
		return Info{}, err
	}
	info := h.Info(ctx)
	if info.State != "running" {
		return Info{}, refusedf("%s", info.Message)
	}
	if e, ok := h.(enroller); ok {
		user, secret, err := e.enroll(ctx)
		if err != nil {
			return Info{}, err
		}
		r.Username, r.Password = user, secret
	}
	if err := m.keepRemote(r); err != nil {
		return Info{}, err
	}
	// Its machines show up now, not with the next look at all hosts.
	if kept, err := m.Get(r.ID()); err == nil {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		m.lookAt(c, r.ID(), kept)
	}
	return info, nil
}

// try reaches a platform once and keeps the kind of its error, which Info turns into text.
func try(ctx context.Context, h Hypervisor) (err error) {
	switch h := h.(type) {
	case *proxmox:
		_, err = h.sess.get(ctx)
	case *vmware:
		_, err = h.sess.get(ctx)
	case *xcpng:
		_, err = h.sess.get(ctx)
	case *ovirt:
		_, err = h.sess.get(ctx)
	case *nutanix:
		_, err = h.sess.get(ctx)
	case *openstack:
		_, err = h.sess.get(ctx)
	}
	return err
}

// Check reaches a host that is not added yet.
func (m *Manager) Check(ctx context.Context, r Remote) error {
	if !slices.Contains(remoteKinds, r.Kind) {
		return invalidf("VirtoMir does not know the platform %q", r.Kind)
	}
	h := m.remote(r)
	if c, ok := h.(interface{ close() }); ok {
		defer func() { go c.close() }()
	}
	return try(ctx, h)
}

// UpdateRemote takes a new password, user or certificate for a host; empty ones stay.
func (m *Manager) UpdateRemote(ctx context.Context, id, username, password, fingerprint string) (Info, error) {
	r, ok := m.Remote(id)
	if !ok {
		return Info{}, fmt.Errorf("%w: no such host", ErrNotFound)
	}
	if OverSSH(r.Kind) || r.Kind == Incus {
		return Info{}, invalidf("this host is reached with a key, not a password")
	}
	if imports.CloudName(r.Kind) != "" {
		return Info{}, invalidf("change a cloud account under Settings")
	}
	m.mu.Lock()
	r.Password = m.secrets[id]
	m.mu.Unlock()
	if username != "" {
		r.Username = username
	}
	if password != "" {
		r.Password = password
	}
	if fingerprint != "" {
		r.Fingerprint = fingerprint
	}
	h := m.remote(r)
	if c, ok := h.(interface{ close() }); ok {
		defer func() { go c.close() }()
	}
	if err := try(ctx, h); err != nil {
		return Info{}, err
	}
	if e, ok := h.(enroller); ok && password != "" {
		var err error
		if r.Username, r.Password, err = e.enroll(ctx); err != nil {
			return Info{}, err
		}
	}
	info := h.Info(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.cfg.Remotes, func(o Remote) bool { return o.ID() == id })
	if i < 0 {
		return Info{}, fmt.Errorf("%w: no such host", ErrNotFound)
	}
	if err := m.keepSecret(id, r.Password); err != nil {
		return Info{}, err
	}
	r.Password = ""
	m.cfg.Remotes[i] = r
	if err := m.save(); err != nil {
		return Info{}, err
	}
	if c, ok := m.all[id].(interface{ close() }); ok {
		go c.close()
	}
	delete(m.all, id)
	m.build()
	return info, nil
}

// RunSSH runs a command on another host with this host's key.
func RunSSH(ctx context.Context, address, command string, in io.Reader, out io.Writer) error {
	return sshPipe(ctx, address, command, in, out)
}

// Remote is what is kept about a host, without its password.
func (m *Manager) Remote(id string) (Remote, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.cfg.Remotes, func(r Remote) bool { return r.ID() == id })
	if i < 0 {
		if c, ok := m.all[id].(*cloud); ok {
			return Remote{Kind: c.c.Kind, Name: c.c.Name, Address: cloudInfo(c.c).Address}, true
		}
		return Remote{}, false
	}
	return m.cfg.Remotes[i], true
}

// ---- finding hosts ---------------------------------------------------------------------------

// Found is a host that answers like a platform.
type Found struct {
	Kind    string `json:"kind"` // of this package, or "virtomir"
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
	// Sure is false for an SSH server, which only might have KVM behind it.
	Sure bool `json:"sure"`
	// Added: it is here already.
	Added bool `json:"added,omitempty"`
}

// probe asks one port what is there; nothing that signs in is ever sent.
type probe struct {
	port string
	ask  func(ctx context.Context, c *http.Client, host string) (kind string)
}

func fetch(ctx context.Context, c *http.Client, method, url, body string) (int, http.Header, string) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, ""
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.Do(req)
	if err != nil {
		return 0, nil, ""
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res.StatusCode, res.Header, string(raw)
}

var probes = []probe{
	{"8006", func(ctx context.Context, c *http.Client, h string) string {
		code, head, _ := fetch(ctx, c, http.MethodGet, "https://"+h+"/api2/json/version", "")
		if code != 0 && strings.HasPrefix(head.Get("Server"), "pve-api-daemon") {
			return Proxmox
		}
		return ""
	}},
	{"443", func(ctx context.Context, c *http.Client, h string) string {
		if code, _, b := fetch(ctx, c, http.MethodGet, "https://"+h+"/sdk/vimServiceVersions.xml", ""); code == 200 && strings.Contains(b, "urn:vim25") {
			return VMware
		}
		if code, _, b := fetch(ctx, c, http.MethodPost, "https://"+h+"/jsonrpc", `{"jsonrpc":"2.0","id":1,"method":"session.get_all_records","params":["none"]}`); code == 200 && strings.Contains(b, "SESSION_INVALID") {
			return XCPng
		}
		if code, _, b := fetch(ctx, c, http.MethodGet, "https://"+h+"/ovirt-engine/services/health", ""); code == 200 && strings.Contains(b, "Welcome Page is up") {
			return OVirt
		}
		return ""
	}},
	{"9440", func(ctx context.Context, c *http.Client, h string) string {
		if code, _, b := fetch(ctx, c, http.MethodPost, "https://"+h+"/api/nutanix/v3/vms/list", `{"kind":"vm","length":1}`); code == 401 && (strings.Contains(b, "AUTHENTICATION_REQUIRED") || strings.Contains(b, "api_version")) {
			return Nutanix
		}
		return ""
	}},
	{"8443", func(ctx context.Context, c *http.Client, h string) string {
		if code, _, b := fetch(ctx, c, http.MethodGet, "https://"+h+"/1.0", ""); code == 200 && strings.Contains(b, `"api_extensions"`) && !strings.Contains(b, `"server":"lxd"`) {
			return Incus
		}
		return ""
	}},
	{"5000", func(ctx context.Context, c *http.Client, h string) string {
		for _, scheme := range []string{"https://", "http://"} {
			if _, _, b := fetch(ctx, c, http.MethodGet, scheme+h+"/v3", ""); strings.Contains(b, "media-types") && strings.Contains(b, "openstack") {
				return OpenStack
			}
		}
		return ""
	}},
	{"8420", func(ctx context.Context, c *http.Client, h string) string {
		code, _, b := fetch(ctx, c, http.MethodGet, "https://"+h+"/api/v1/version", "")
		var v map[string]any
		if code == 200 && json.Unmarshal([]byte(b), &v) == nil && v["version"] != nil {
			return "virtomir"
		}
		return ""
	}},
}

// Detect finds out what runs on a host. The surest answers come first.
func (m *Manager) Detect(ctx context.Context, host string) ([]Found, error) {
	host = strings.TrimSpace(host)
	if _, after, ok := strings.Cut(host, "@"); ok {
		host = after
	}
	at, err := imports.HTTPSHost(host, "")
	if err != nil {
		return nil, classed(err)
	}
	at = strings.TrimPrefix(at, "https://")
	port := ""
	if h, p, err := net.SplitHostPort(at); err == nil {
		at, port = h, p
	}
	at = strings.Trim(at, "[]")
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // only asks what is there; signing in checks the certificate
			DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext}}
	found := make([]Found, len(probes)+1)
	var wg sync.WaitGroup
	for i, p := range probes {
		wg.Go(func() {
			use := p.port
			if port != "" && port != "22" {
				use = port // somebody knows better
			}
			target := net.JoinHostPort(at, use)
			if kind := p.ask(ctx, client, target); kind != "" {
				f := Found{Kind: kind, Address: at, Sure: true}
				if use != p.port || kind == OpenStack {
					f.Address = target
				}
				found[i] = f
			}
		})
	}
	wg.Go(func() {
		p := "22"
		if port != "" {
			p = port
		}
		c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(at, p))
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 255)
		n, _ := c.Read(b)
		banner := string(b[:n])
		f := Found{Kind: KVM, Address: "root@" + at}
		switch {
		case !strings.HasPrefix(banner, "SSH-"):
			return
		case strings.Contains(banner, "OpenSSH_for_Windows"):
			f.Kind, f.Address, f.Sure = HyperV, "Administrator@"+at, true
		case strings.Contains(banner, "FreeBSD"):
			f.Kind = Bhyve
		}
		if p != "22" {
			f.Address += ":" + p
		}
		found[len(probes)] = f
	})
	wg.Wait()
	out := []Found{}
	for _, f := range found {
		if f.Kind != "" && !slices.ContainsFunc(out, func(x Found) bool { return x.Kind == f.Kind }) {
			f.Added = m.has(at)
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b Found) int { return boolInt(b.Sure) - boolInt(a.Sure) })
	return out, nil
}

func (m *Manager) has(host string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.cfg.Remotes, func(r Remote) bool {
		a := r.Address[strings.Index(r.Address, "@")+1:]
		if h, _, err := net.SplitHostPort(a); err == nil {
			a = h
		}
		return strings.EqualFold(strings.Trim(a, "[]"), host)
	})
}

// localHosts are the addresses of this host's own networks, those of virtual bridges left out.
func localHosts() []string {
	ifs, _ := net.Interfaces()
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 || slices.ContainsFunc([]string{"virbr", "docker", "br-", "veth", "vnet", "incusbr", "cni", "podman", "tap", "tun"}, func(p string) bool { return strings.HasPrefix(i.Name, p) }) {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
				continue
			}
			ip := n.IP.To4()
			// Of a network larger than a /24, the part this host is in.
			for last := 1; last < 255; last++ {
				c := net.IPv4(ip[0], ip[1], ip[2], byte(last))
				if !c.Equal(ip) && n.Contains(c) {
					out = append(out, c.String())
				}
			}
		}
	}
	return out
}

// Scan looks through this host's networks for platforms. It only runs when somebody asks.
func (m *Manager) Scan(ctx context.Context) ([]Found, error) {
	return m.scan(ctx, localHosts())
}

func (m *Manager) scan(ctx context.Context, hosts []string) ([]Found, error) {
	if len(hosts) == 0 {
		return []Found{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	ports := []string{"8006", "443", "9440", "8443", "5000", "8420", "22"}
	work := make(chan string)
	var mu sync.Mutex
	out := []Found{}
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			for h := range work {
				open := false
				for _, p := range ports {
					c, err := (&net.Dialer{Timeout: 400 * time.Millisecond}).DialContext(ctx, "tcp", net.JoinHostPort(h, p))
					if err == nil {
						c.Close()
						open = true
						break
					}
					var ne net.Error
					if errors.As(err, &ne) && ne.Timeout() && p == ports[1] {
						break // two ports without any answer: nobody is there
					}
				}
				if !open {
					continue
				}
				fs, err := m.Detect(ctx, h)
				if err != nil {
					continue
				}
				for i := range fs {
					if !fs[i].Sure { // every Linux has SSH
						continue
					}
					if names, err := net.DefaultResolver.LookupAddr(ctx, h); err == nil && len(names) > 0 {
						fs[i].Name = strings.TrimSuffix(names[0], ".")
					}
					mu.Lock()
					out = append(out, fs[i])
					mu.Unlock()
				}
			}
		})
	}
	for _, h := range hosts {
		select {
		case work <- h:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	slices.SortFunc(out, func(a, b Found) int { return strings.Compare(a.Address+a.Kind, b.Address+b.Kind) })
	return out, nil
}
