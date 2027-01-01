package connect

// Servers in a tailnet: Tailscale's, or one of your own with Headscale. Tailscale's program does
// the work; who may talk to whom is decided in the tailnet, not here. A key that lets a server
// in is used once and kept nowhere; without one, somebody signs in with a link.

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// Tailnet is a server's place in a tailnet.
type Tailnet struct {
	Server string `json:"server"`
	// Control is the address of your own Headscale; empty: Tailscale's.
	Control string `json:"control,omitempty"`
	// Routes are networks of this server that the others may reach through it.
	Routes []netip.Prefix `json:"routes"`
	// Exit: others may send all their traffic through it.
	Exit bool `json:"exit,omitempty"`
	// Accept: it uses the networks that others offer.
	Accept  bool      `json:"accept,omitempty"`
	Changed time.Time `json:"changed,omitzero"`
}

// NewTailnet is one to save.
type NewTailnet struct {
	Server  string   `json:"server"`
	Control string   `json:"control"`
	Key     string   `json:"key,omitempty"`
	Routes  []string `json:"routes"`
	Exit    bool     `json:"exit"`
	Accept  bool     `json:"accept"`
}

var tailKeyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{9,255}$`)

// Check says what is wrong with it without asking a server.
func (x NewTailnet) Check() error { _, err := x.tailnet(); return err }

func (x NewTailnet) tailnet() (Tailnet, error) {
	t := Tailnet{Server: x.Server, Control: strings.TrimRight(strings.TrimSpace(x.Control), "/"), Exit: x.Exit, Accept: x.Accept}
	if err := checkServer(t.Server); err != nil {
		return t, err
	}
	if t.Control != "" {
		u, err := url.Parse(t.Control)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(t.Control, " '\"\\`$") || checkHost(u.Hostname()) != nil {
			return t, admin.Invalidf("the address of your Headscale looks like https://headscale.example.com")
		}
	}
	if x.Key != "" && !tailKeyRE.MatchString(x.Key) {
		return t, admin.Invalidf("that is not an auth key")
	}
	var err error
	if t.Routes, err = networks(x.Routes); err != nil {
		return t, err
	}
	for _, p := range t.Routes {
		if p.Bits() < 8 || p.Addr().IsLoopback() || p.Addr().IsMulticast() || p.Addr().IsLinkLocalUnicast() || p.Overlaps(shared) {
			return t, admin.Invalidf("%s is not a network to offer to others", p)
		}
	}
	return t, nil
}

const tailSysctl = "/etc/sysctl.d/90-virtomir-tailscale.conf"

// tailScript joins, or changes a server that is in already: $1 control server, $2 routes, $3 exit
// node, $4 accept; the input is the key or an empty line.
const tailScript = `command -v tailscale >/dev/null 2>&1 || { echo "Tailscale is not installed on this server." >&2; exit 1; }
IFS= read -r key; umask 022
if [ -n "$2" ] || [ "$3" = true ]; then
  printf 'net.ipv4.ip_forward = 1\nnet.ipv6.conf.all.forwarding = 1\n' >` + tailSysctl + `
  for f in net/ipv4/ip_forward net/ipv6/conf/all/forwarding; do [ ! -e "/proc/sys/$f" ] || grep -q 1 "/proc/sys/$f" || echo 1 2>/dev/null >"/proc/sys/$f" || { echo "This server does not let packets be passed on." >&2; exit 1; }; done
else rm -f ` + tailSysctl + `; fi
# With a tailnet of your own nothing goes to Tailscale, logs neither.
e=/etc/default/tailscaled
if [ -n "$1" ] && [ -f "$e" ] && ! grep -q '^TS_NO_LOGS_NO_SUPPORT=' "$e"; then echo TS_NO_LOGS_NO_SUPPORT=true >>"$e"; systemctl stop tailscaled >/dev/null 2>&1; fi
systemctl enable tailscaled >/dev/null 2>&1; systemctl start tailscaled 2>/dev/null || systemctl start tailscale || { echo "Tailscale's service does not start." >&2; exit 1; }
i=0; until s=$(tailscale status --json 2>/dev/null) && [ -n "$s" ]; do i=$((i+1)); [ $i -lt 15 ] || { echo "Tailscale's service does not answer." >&2; journalctl -u tailscaled -n 200 -o cat --no-pager 2>/dev/null | grep -i ' error' | tail -1 >&2; exit 1; }; sleep 1; done
if fwd; then firewall-cmd -q --permanent --zone=trusted --add-interface=tailscale0; firewall-cmd -q --zone=trusted --add-interface=tailscale0
elif ufwon; then ufw allow in on tailscale0 >/dev/null; ufw route allow in on tailscale0 >/dev/null; ufw route allow out on tailscale0 >/dev/null; fi
if printf '%s' "$s" | grep -q '"BackendState": *"Running"'; then
  tailscale set --advertise-routes="$2" --advertise-exit-node="$3" --accept-routes="$4"; exit
fi
set -- --reset --accept-dns=false --advertise-routes="$2" --advertise-exit-node="$3" --accept-routes="$4" ${1:+--login-server="$1"}
if [ -n "$key" ]; then
  k=$(mktemp) && chmod 600 "$k" && printf '%s' "$key" >"$k" || exit 1
  tailscale up "$@" --auth-key="file:$k" --timeout=40s; r=$?; rm -f "$k"; exit $r
fi
# It waits for somebody to open the link; the page shows it.
tailscale up "$@" --timeout=8s >/dev/null 2>&1; tailscale status --json 2>/dev/null | grep -Eq '"AuthURL": *"http|"BackendState": *"Running"' || { echo "The tailnet's server does not answer." >&2; exit 1; }`

func (t Tailnet) args() []string {
	return []string{t.Control, strings.Join(texts(t.Routes), ","), strconv.FormatBool(t.Exit), strconv.FormatBool(t.Accept)}
}

// trial: a server that was in goes back to what it offered and used; one that was not is out again.
func (t Tailnet) trial(what string, old Tailnet) admin.Risky {
	a := old.args()
	return admin.Risky{What: what, Firewall: true, Paths: []string{tailSysctl, "/etc/default/tailscaled"},
		Before: `tailscale status --json 2>/dev/null | grep -q '"BackendState": *"Running"' && echo tail=1; true`,
		Restore: `tail=; . "$d/state"; if [ -n "$tail" ]; then tailscale up --timeout=20s; tailscale set --advertise-routes='` + a[1] + `' --advertise-exit-node=` + a[2] + ` --accept-routes=` + a[3] + `
else tailscale down; systemctl disable --now tailscaled; fi`}
}

func (m *Manager) tailnet(server string) (Tailnet, error) {
	st := m.State()
	i := slices.IndexFunc(st.Tailnets, func(t Tailnet) bool { return t.Server == server })
	if i < 0 {
		return Tailnet{}, admin.NotFoundf("this server is in no tailnet that VirtoMir knows")
	}
	return st.Tailnets[i], nil
}

// SaveTailnet lets a server into a tailnet, or changes what it offers and uses there.
func (m *Manager) SaveTailnet(ctx context.Context, x NewTailnet, w io.Writer) error {
	t, err := x.tailnet()
	if err != nil {
		return err
	}
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	h, err := m.host(t.Server)
	if err != nil {
		return err
	}
	old, err := m.tailnet(t.Server)
	known := err == nil
	if err := ensure(ctx, h, "tailscale", func() error {
		say(w, "Installing Tailscale on %s…", m.o.Servers.Name(t.Server))
		return admin.Install(ctx, h, "tailscale", w)
	}); err != nil {
		return err
	}
	now, err := lookTailnet(ctx, h)
	if err != nil {
		return err
	}
	if now.State == "Running" {
		if now.control != t.Control {
			return admin.Refusedf("this server is in the tailnet of %s already: take it out first", cmp.Or(now.control, "Tailscale"))
		}
		if !known { // somebody else let it in: what it has now is what it goes back to
			old = Tailnet{Server: t.Server, Control: now.control, Routes: now.offered, Exit: now.exit, Accept: now.accept}
		}
	}
	say(w, "Joining the tailnet with %s…", m.o.Servers.Name(t.Server))
	if _, err := m.safely(ctx, w, []change{{server: t.Server, risky: t.trial("Tailnet", old), in: []byte(x.Key + "\n"), apply: tailScript, args: t.args()}}); err != nil {
		return err
	}
	t.Changed = m.now().UTC()
	if err := m.update(func(s *State) {
		s.Tailnets = append(slices.DeleteFunc(s.Tailnets, func(o Tailnet) bool { return o.Server == t.Server }), t)
	}); err != nil {
		return err
	}
	if now, err = lookTailnet(ctx, h); err == nil && now.State == "Running" {
		say(w, "%s is in the tailnet.", m.o.Servers.Name(t.Server))
	} else {
		say(w, "Now open the link on the page and sign in: then the server is in.")
	}
	return nil
}

// LeaveTailnet takes a server out. It is cut off on trial first, and signed out when VirtoMir still reaches it.
func (m *Manager) LeaveTailnet(ctx context.Context, server string, force bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	t, err := m.tailnet(server)
	if err != nil {
		return err
	}
	_, err = m.safely(ctx, w, []change{{server: server, risky: t.trial("Leave the tailnet", t), args: nil, apply: `command -v tailscale >/dev/null 2>&1 || exit 0
tailscale down 2>/dev/null; rm -f ` + tailSysctl + `
if fwd; then firewall-cmd -q --permanent --zone=trusted --remove-interface=tailscale0; firewall-cmd -q --zone=trusted --remove-interface=tailscale0
elif ufwon; then ufw delete allow in on tailscale0 >/dev/null; ufw route delete allow in on tailscale0 >/dev/null; ufw route delete allow out on tailscale0 >/dev/null; fi; true`}})
	if err == nil {
		var h admin.Host
		if h, err = m.host(server); err == nil {
			_, err = admin.Script(ctx, h, nil, `command -v tailscale >/dev/null 2>&1 || exit 0; timeout 30 tailscale logout >/dev/null 2>&1; systemctl disable --now tailscaled >/dev/null 2>&1; true`)
		}
	}
	if err != nil {
		if !force {
			return err
		}
		say(w, "%s keeps its side: %v", m.o.Servers.Name(server), err)
	}
	return m.update(func(s *State) {
		s.Tailnets = slices.DeleteFunc(s.Tailnets, func(o Tailnet) bool { return o.Server == server })
	})
}

// ---- How it does -----------------------------------------------------------------------------

// TailnetState is what Tailscale says on a server.
type TailnetState struct {
	// State is Tailscale's word: Running, NeedsLogin, NeedsMachineAuth, Stopped …
	State string `json:"state"`
	// SignIn is the link that lets the server in.
	SignIn    string   `json:"signIn,omitempty"`
	Name      string   `json:"name,omitempty"` // the tailnet's
	Host      string   `json:"host,omitempty"` // the server's name in it
	Addresses []string `json:"addresses"`
	// Waiting are networks it offers that nobody has approved in the tailnet.
	Waiting []string   `json:"waiting"`
	Peers   []TailPeer `json:"peers"`
	Health  []string   `json:"health"`

	control      string
	offered      []netip.Prefix
	exit, accept bool
}

// TailPeer is another device of the tailnet.
type TailPeer struct {
	Name      string   `json:"name"`
	OS        string   `json:"os,omitempty"`
	Addresses []string `json:"addresses"`
	Online    bool     `json:"online"`
	Seen      string   `json:"seen,omitempty"`
	// Direct: packets go straight there, not through a relay.
	Direct        bool     `json:"direct,omitempty"`
	Networks      []string `json:"networks"`
	ReceivedBytes int64    `json:"receivedBytes"`
	SentBytes     int64    `json:"sentBytes"`
}

// TailnetUp asks a server how it does.
func (m *Manager) TailnetUp(ctx context.Context, server string) (TailnetState, error) {
	if _, err := m.tailnet(server); err != nil {
		return TailnetState{}, err
	}
	h, err := m.host(server)
	if err != nil {
		return TailnetState{}, err
	}
	return lookTailnet(ctx, h)
}

func lookTailnet(ctx context.Context, h admin.Host) (TailnetState, error) {
	out, err := admin.Script(ctx, h, nil, `echo @@status; tailscale status --json 2>/dev/null; echo; echo @@prefs; tailscale debug prefs 2>/dev/null; true`)
	if err != nil {
		return TailnetState{}, err
	}
	return readTailnet(admin.Sections(out)), nil
}

type tailNode struct {
	HostName, DNSName, OS, CurAddr string
	TailscaleIPs, AllowedIPs       []string
	PrimaryRoutes                  []string
	Online, Active                 bool
	LastSeen                       time.Time
	RxBytes, TxBytes               int64
}

func (n tailNode) name() string {
	if short, _, _ := strings.Cut(n.DNSName, "."); short != "" {
		return short
	}
	return n.HostName
}

func readTailnet(s map[string]string) TailnetState {
	var j struct {
		BackendState, AuthURL string
		Self                  *tailNode
		CurrentTailnet        *struct{ Name string }
		Health                []string
		Peer                  map[string]tailNode
	}
	var prefs struct {
		ControlURL      string
		RouteAll        bool
		AdvertiseRoutes []string
	}
	st := TailnetState{State: "Stopped", Addresses: []string{}, Waiting: []string{}, Peers: []TailPeer{}, Health: []string{}}
	if json.Unmarshal([]byte(s["status"]), &j) != nil {
		return st
	}
	_ = json.Unmarshal([]byte(s["prefs"]), &prefs) // an old version prints none
	if c := strings.TrimRight(prefs.ControlURL, "/"); c != "https://controlplane.tailscale.com" && c != "https://login.tailscale.com" {
		st.control = c
	}
	st.accept = prefs.RouteAll
	st.State, st.Health = j.BackendState, append(st.Health, j.Health...)
	if u, err := url.Parse(j.AuthURL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && st.State != "Running" {
		st.SignIn = j.AuthURL
	}
	if j.CurrentTailnet != nil {
		st.Name = j.CurrentTailnet.Name
	}
	got := []string{}
	if j.Self != nil && st.State == "Running" {
		st.Host, st.Addresses, got = j.Self.name(), append(st.Addresses, j.Self.TailscaleIPs...), append(j.Self.AllowedIPs, j.Self.PrimaryRoutes...)
	}
	for _, r := range prefs.AdvertiseRoutes {
		p, err := netip.ParsePrefix(r)
		if err != nil {
			continue
		}
		if p.Bits() == 0 {
			st.exit = true
		} else {
			st.offered = append(st.offered, p)
		}
		if st.State == "Running" && !slices.Contains(got, r) {
			st.Waiting = append(st.Waiting, r)
		}
	}
	for _, n := range j.Peer {
		p := TailPeer{Name: n.name(), OS: n.OS, Addresses: append([]string{}, n.TailscaleIPs...), Online: n.Online, Direct: n.CurAddr != "", Networks: append([]string{}, n.PrimaryRoutes...), ReceivedBytes: n.RxBytes, SentBytes: n.TxBytes}
		if !n.Online && n.LastSeen.Year() > 2000 {
			p.Seen = n.LastSeen.UTC().Format(time.RFC3339)
		}
		st.Peers = append(st.Peers, p)
	}
	slices.SortFunc(st.Peers, func(a, b TailPeer) int { return strings.Compare(a.Name, b.Name) })
	return st
}
