package connect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// Tunnel brings a server behind NAT within reach: it calls another one over SSH by itself, and
// keeps a port open there that leads back to its own SSH. Its key may do nothing but that.
type Tunnel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Relay is the server that is called, at Address and SSHPort.
	Relay   string `json:"relay"`
	Address string `json:"address"`
	SSHPort int    `json:"sshPort"`
	// Port of the relay's 127.0.0.1 that leads to the server's SSH.
	Port      int       `json:"port"`
	PublicKey string    `json:"publicKey"`
	Created   time.Time `json:"created"`
}

// NewTunnel is one to make.
type NewTunnel struct {
	Name    string `json:"name"`
	Relay   string `json:"relay"`
	Address string `json:"address"`
}

const tunnelUser = "virtomir-tunnel"

var hostKeyRE = regexp.MustCompile(`^(ssh-ed25519|ecdsa-sha2-nistp(256|384|521)|ssh-rsa) [A-Za-z0-9+/]+=*$`)

// Authorized is the tunnel's line among the relay's keys: one port may be opened there, for
// the relay itself only, and nothing be called or run through it.
func (t Tunnel) Authorized() string {
	return `restrict,port-forwarding,permitlisten="127.0.0.1:` + strconv.Itoa(t.Port) + `",permitopen="127.0.0.1:1",command="/bin/false" ` + t.PublicKey + " virtomir-tunnel-" + t.ID
}

// Unit keeps the tunnel open on the server behind NAT.
func (t Tunnel) Unit() string {
	return `# VirtoMir: brings this server within reach of ` + label(t.Address) + `
[Unit]
Description=VirtoMir tunnel to ` + t.Address + `
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=0

[Service]
ExecStart=/usr/bin/ssh -N -T -F /dev/null -i /etc/virtomir-tunnel/` + t.ID + `.key -p ` + strconv.Itoa(t.SSHPort) + ` -o BatchMode=yes -o IdentitiesOnly=yes -o ExitOnForwardFailure=yes -o ServerAliveInterval=20 -o ServerAliveCountMax=3 -o ConnectTimeout=15 -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/etc/virtomir-tunnel/` + t.ID + `.known -R 127.0.0.1:` + strconv.Itoa(t.Port) + `:127.0.0.1:22 ` + tunnelUser + `@` + t.Address + `
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
`
}

// known are the relay's identities as ssh looks them up.
func (t Tunnel) known(keys []string) string {
	at := t.Address
	if t.SSHPort != 22 {
		at = "[" + at + "]:" + strconv.Itoa(t.SSHPort)
	}
	b := &strings.Builder{}
	for _, k := range keys {
		b.WriteString(at + " " + k + "\n")
	}
	return b.String()
}

// Installer is what somebody runs once, as root, on the server behind NAT. mine is this host's
// public key: with it VirtoMir signs in through the tunnel.
func (t Tunnel) Installer(private string, relayKeys []string, mine string) string {
	id := t.ID
	return `#!/bin/sh
# VirtoMir: brings this server within reach through ` + t.Address + `. Run it once, as root.
# It holds a key that can only open port ` + strconv.Itoa(t.Port) + ` there: delete this file afterwards.
set -e
[ "$(id -u)" = 0 ] || { echo "Run this as root."; exit 1; }
[ -d /run/systemd/system ] || { echo "This needs systemd."; exit 1; }
[ -x /usr/bin/ssh ] || { echo "Install the SSH client first."; exit 1; }
umask 077
mkdir -p /etc/virtomir-tunnel /root/.ssh
cat >/etc/virtomir-tunnel/` + id + `.key <<'VIRTOMIR_END'
` + private + `VIRTOMIR_END
cat >/etc/virtomir-tunnel/` + id + `.known <<'VIRTOMIR_END'
` + t.known(relayKeys) + `VIRTOMIR_END
touch /root/.ssh/authorized_keys
grep -qxF '` + mine + `' /root/.ssh/authorized_keys || echo '` + mine + `' >>/root/.ssh/authorized_keys
umask 022
cat >/etc/systemd/system/virtomir-tunnel-` + id + `.service <<'VIRTOMIR_END'
` + t.Unit() + `VIRTOMIR_END
systemctl daemon-reload
systemctl enable virtomir-tunnel-` + id + `.service
systemctl restart virtomir-tunnel-` + id + `.service
sleep 5
systemctl is-active --quiet virtomir-tunnel-` + id + `.service && echo "Done: go back to VirtoMir." || { journalctl -u virtomir-tunnel-` + id + `.service -n 5 --no-pager; exit 1; }
# To undo it: systemctl disable --now virtomir-tunnel-` + id + `; rm -r /etc/virtomir-tunnel /etc/systemd/system/virtomir-tunnel-` + id + `.service
`
}

// relayScript prints what is needed of the relay, or refuses one whose SSH would say no.
const relayScript = `d=$(command -v sshd || echo /usr/sbin/sshd); [ -x "$d" ] || { echo "This server runs no SSH server." >&2; exit 1; }
c=$("$d" -T 2>/dev/null) || c=
get() { printf '%s\n' "$c" | sed -n "s/^$1 //p" | head -1; }
case $(get allowtcpforwarding) in no | local) echo "The SSH server there does not allow forwarding: turn it on under Operating systems, Security." >&2; exit 1 ;; esac
[ "$(get pubkeyauthentication)" != no ] || { echo "The SSH server there takes no keys." >&2; exit 1; }
if printf '%s\n' "$c" | grep -qiE '^(allowusers|allowgroups) ' && ! printf '%s\n' "$c" | grep -qi '^allowusers.* ` + tunnelUser + `'; then echo "The SSH server there lets only some users in: add ` + tunnelUser + ` to them." >&2; exit 1; fi
echo @@port; get port; echo @@keys; cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub /etc/ssh/ssh_host_ecdsa_key.pub /etc/ssh/ssh_host_rsa_key.pub 2>/dev/null; true`

// openScript adds the line of $1 (its ID) for a user who can do nothing else.
const openScript = `u=` + tunnelUser + `; h=/var/lib/$u
s=/usr/sbin/nologin; [ -x $s ] || s=/sbin/nologin; [ -x $s ] || s=/bin/false
if ! id "$u" >/dev/null 2>&1; then if command -v useradd >/dev/null; then useradd -r -M -d "$h" -s $s "$u"; else addgroup -S "$u" 2>/dev/null; adduser -S -D -H -h "$h" -s $s -G "$u" "$u"; fi || exit 1; fi
usermod -p '*' "$u" 2>/dev/null || sed -i "s/^$u:!*:/$u:*:/" /etc/shadow # no password; but not locked, which sshd would refuse
umask 022; mkdir -p "$h/.ssh"; f=$h/.ssh/authorized_keys; touch "$f"; n=$(mktemp) || exit 1; grep -v " virtomir-tunnel-$1\$" "$f" >"$n"; cat >>"$n"; cat "$n" >"$f"; rm -f "$n"
chown -R root:root "$h"; chmod 755 "$h" "$h/.ssh"; chmod 644 "$f"; ! command -v restorecon >/dev/null || restorecon -R "$h"; ! command -v semanage >/dev/null || { semanage fcontext -a -t ssh_home_t "$h/.ssh(/.*)?" 2>/dev/null; restorecon -R "$h"; }; true`

const shutTunnelScript = `f=/var/lib/` + tunnelUser + `/.ssh/authorized_keys; [ ! -e "$f" ] || { n=$(mktemp) && grep -v " virtomir-tunnel-$1\$" "$f" >"$n"; cat "$n" >"$f"; rm -f "$n"; }
p=$(ss -Htlnp "sport = :$2" 2>/dev/null | sed -n 's/.*pid=\([0-9]*\).*/\1/p' | head -1); if [ -n "$p" ] && ps -o user= -p "$p" 2>/dev/null | grep -q '^virtomi\|^` + tunnelUser + `'; then kill "$p"; fi; true`

func (x NewTunnel) check() error {
	if err := checkName(x.Name); err != nil {
		return err
	}
	if err := checkServer(x.Relay); err != nil {
		return err
	}
	return checkHost(x.Address)
}

// CreateTunnel lets a server call the relay and returns the script for it, which is kept nowhere.
func (m *Manager) CreateTunnel(ctx context.Context, x NewTunnel, mine string) (Tunnel, string, error) {
	t := Tunnel{ID: newID(), Name: strings.TrimSpace(x.Name), Relay: x.Relay, Address: strings.TrimSpace(x.Address), SSHPort: 22, Created: m.now().UTC()}
	x.Name, x.Address = t.Name, t.Address
	if err := x.check(); err != nil {
		return t, "", err
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(mine))
	if err != nil {
		return t, "", fmt.Errorf("this host's SSH key: %w", err)
	}
	mine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " virtomir"
	end, err := m.begin()
	if err != nil {
		return t, "", err
	}
	defer end()
	h, err := m.host(t.Relay)
	if err != nil {
		return t, "", err
	}
	out, err := admin.Script(ctx, h, nil, relayScript)
	if err != nil {
		return t, "", err
	}
	s := admin.Sections(out)
	if p, err := strconv.Atoi(strings.TrimSpace(s["port"])); err == nil && checkPort(p) == nil {
		t.SSHPort = p
	}
	keys := []string{}
	for l := range strings.Lines(s["keys"]) {
		if l = strings.TrimSpace(l); hostKeyRE.MatchString(l) {
			keys = append(keys, l)
		}
	}
	if len(keys) == 0 {
		return t, "", admin.Refusedf("the relay's SSH identity could not be read")
	}
	f, err := m.Look(ctx, t.Relay)
	if err != nil {
		return t, "", err
	}
	mineTaken := []int{}
	for _, o := range m.State().Tunnels {
		if o.Relay == t.Relay {
			mineTaken = append(mineTaken, o.Port)
		}
	}
	if t.Port = freePort(22100, f.TCPPorts, mineTaken); t.Port == 0 {
		return t, "", admin.Refusedf("the relay has no free port")
	}
	pub, private, err := tunnelKey()
	if err != nil {
		return t, "", err
	}
	t.PublicKey = pub
	if _, err := admin.Script(ctx, h, []byte(t.Authorized()+"\n"), openScript, t.ID); err != nil {
		return t, "", err
	}
	if err := m.update(func(s *State) { s.Tunnels = append(s.Tunnels, t) }); err != nil {
		return t, "", err
	}
	return t, t.Installer(private, keys, mine), nil
}

func tunnelKey() (public, private string, err error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	b, err := ssh.MarshalPrivateKey(key, "virtomir-tunnel")
	if err != nil {
		return "", "", err
	}
	p, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(p))), string(pem.EncodeToMemory(b)), nil
}

func (m *Manager) tunnel(id string) (Tunnel, error) {
	st := m.State()
	i := slices.IndexFunc(st.Tunnels, func(t Tunnel) bool { return t.ID == id })
	if i < 0 {
		return Tunnel{}, admin.NotFoundf("there is no such tunnel")
	}
	return st.Tunnels[i], nil
}

// TunnelUp tells whether the server behind it has called.
func (m *Manager) TunnelUp(ctx context.Context, id string) (bool, error) {
	t, err := m.tunnel(id)
	if err != nil {
		return false, err
	}
	f, err := m.Look(ctx, t.Relay)
	return slices.Contains(f.TCPPorts, t.Port), err
}

// DeleteTunnel shuts it at the relay; the server behind it keeps calling in vain until its
// unit is removed there.
func (m *Manager) DeleteTunnel(ctx context.Context, id string) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	t, err := m.tunnel(id)
	if err != nil {
		return err
	}
	h, err := m.host(t.Relay)
	if err != nil {
		return err
	}
	if _, err := admin.Script(ctx, h, nil, shutTunnelScript, t.ID, strconv.Itoa(t.Port)); err != nil {
		return err
	}
	return m.update(func(s *State) {
		s.Tunnels = slices.DeleteFunc(s.Tunnels, func(o Tunnel) bool { return o.ID == id })
	})
}
