package admin

import (
	"context"
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- WireGuard -------------------------------------------------------------------------------

// Tunnel is a WireGuard interface with who may use it.
type Tunnel struct {
	Name      string       `json:"name"`
	Address   string       `json:"address"`
	Port      int          `json:"port"`
	PublicKey string       `json:"publicKey"`
	Active    bool         `json:"active"`
	Peers     []TunnelPeer `json:"peers"`
}

// TunnelPeer is a device at the other end.
type TunnelPeer struct {
	Name      string    `json:"name"`
	PublicKey string    `json:"publicKey"`
	Allowed   []string  `json:"allowed"`
	Endpoint  string    `json:"endpoint,omitempty"`
	Seen      time.Time `json:"seen,omitzero"`
	Received  int64     `json:"receivedBytes"`
	Sent      int64     `json:"sentBytes"`
}

// Tunnels lists them.
func Tunnels(ctx context.Context, h Host) ([]Tunnel, error) {
	out, err := sh(ctx, h, `command -v wg >/dev/null 2>&1 || { echo "WireGuard is not installed on this server." >&2; exit 44; }
for f in /etc/wireguard/*.conf; do [ -f "$f" ] || continue; n=$(basename "$f" .conf); echo "@@conf $n"; sed 's/^[ \t]*PrivateKey.*//;s/^[ \t]*PresharedKey.*//' "$f"; echo "@@pub $n"; sed -n 's/^[ \t]*PrivateKey *= *//p' "$f" | head -1 | wg pubkey 2>/dev/null; echo "@@dump $n"; wg show "$n" dump 2>/dev/null | cut -f1,3-; done; true`)
	if err != nil {
		return nil, err
	}
	s := sections(out)
	l := []Tunnel{}
	for k, conf := range s {
		n, ok := strings.CutPrefix(k, "conf ")
		if !ok {
			continue
		}
		t := Tunnel{Name: n, PublicKey: strings.TrimSpace(s["pub "+n]), Peers: []TunnelPeer{}}
		name := ""
		for _, x := range lines(conf) {
			x = strings.TrimSpace(x)
			if c, ok := strings.CutPrefix(x, "# "); ok {
				name = c
				continue
			}
			if x == "[Peer]" {
				t.Peers = append(t.Peers, TunnelPeer{Name: name, Allowed: []string{}})
				name = ""
				continue
			}
			key, v, _ := strings.Cut(x, "=")
			v = strings.TrimSpace(v)
			switch key = strings.TrimSpace(key); {
			case key == "Address":
				t.Address = v
			case key == "ListenPort":
				t.Port, _ = strconv.Atoi(v)
			case key == "PublicKey" && len(t.Peers) > 0:
				t.Peers[len(t.Peers)-1].PublicKey = v
			case key == "AllowedIPs" && len(t.Peers) > 0:
				t.Peers[len(t.Peers)-1].Allowed = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
			}
		}
		dump := lines(s["dump "+n])
		t.Active = len(dump) > 0
		for _, d := range dump[min(1, len(dump)):] { // public key, endpoint, allowed, handshake, rx, tx, keepalive
			f := append(strings.Split(d, "\t"), "", "", "", "", "", "")
			if i := slices.IndexFunc(t.Peers, func(p TunnelPeer) bool { return p.PublicKey == f[0] }); i >= 0 {
				p := &t.Peers[i]
				if f[1] != "(none)" {
					p.Endpoint = f[1]
				}
				if at, _ := strconv.ParseInt(f[3], 10, 64); at > 0 {
					p.Seen = time.Unix(at, 0).UTC()
				}
				p.Received, _ = strconv.ParseInt(f[4], 10, 64)
				p.Sent, _ = strconv.ParseInt(f[5], 10, 64)
			}
		}
		l = append(l, t)
	}
	slices.SortFunc(l, func(a, b Tunnel) int { return strings.Compare(a.Name, b.Name) })
	return l, nil
}

// NewTunnel makes this server the middle of a VPN.
type NewTunnel struct {
	Name    string `json:"name"`
	Address string `json:"address"` // 10.8.0.1/24
	Port    int    `json:"port"`
	// Internet: devices reach other networks through this server.
	Internet bool `json:"internet"`
}

// CreateTunnel makes its keys on the server; the private one never leaves it.
func CreateTunnel(ctx context.Context, h Host, n NewTunnel) error {
	p, err := netip.ParsePrefix(n.Address)
	if err != nil || p.Bits() == p.Addr().BitLen() || !nicRE.MatchString(n.Name) || n.Port < 1 || n.Port > 65535 {
		return invalidf("a tunnel has a name like wg0, an address like 10.8.0.1/24 and a port")
	}
	_, err = sh(ctx, h, `command -v wg-quick >/dev/null || { echo "WireGuard is not installed on this server." >&2; exit 1; }
f=/etc/wireguard/$1.conf; [ ! -e "$f" ] && [ ! -e "/sys/class/net/$1" ] || { echo "$1 is already there." >&2; exit 1; }
umask 077; mkdir -p /etc/wireguard; k=$(wg genkey) || exit 1
{ printf '[Interface]\nAddress = %s\nListenPort = %s\nPrivateKey = %s\n' "$2" "$3" "$k"
if [ "$4" = yes ]; then o=$(ip route show default | sed -n 's/.* dev \([^ ]*\).*/\1/p' | head -1); echo net.ipv4.ip_forward=1 >/etc/sysctl.d/90-virtomir-wireguard.conf; sysctl -q -p /etc/sysctl.d/90-virtomir-wireguard.conf
if ! { iptables -t nat -A POSTROUTING -s "$5" -o "$o" -j MASQUERADE && iptables -t nat -D POSTROUTING -s "$5" -o "$o" -j MASQUERADE; } >/dev/null 2>&1; then # RHEL 10 has only nftables left
  ! command -v nft >/dev/null || printf 'PostUp = nft add table ip virtomir-%%i; nft add chain ip virtomir-%%i nat "{ type nat hook postrouting priority 100; }"; nft add rule ip virtomir-%%i nat ip saddr %s oifname "%s" masquerade\nPostDown = nft delete table ip virtomir-%%i\n' "$5" "$o"
else printf 'PostUp = iptables -t nat -A POSTROUTING -s %s -o %s -j MASQUERADE; iptables -I FORWARD -i %%i -j ACCEPT; iptables -I FORWARD -o %%i -j ACCEPT\nPostDown = iptables -t nat -D POSTROUTING -s %s -o %s -j MASQUERADE; iptables -D FORWARD -i %%i -j ACCEPT; iptables -D FORWARD -o %%i -j ACCEPT\n' "$5" "$o" "$5" "$o"; fi; fi; } >"$f"
systemctl enable --now "wg-quick@$1" 2>&1 || { ! command -v journalctl >/dev/null || journalctl -u "wg-quick@$1" -n 5 --no-pager -o cat >&2; systemctl disable "wg-quick@$1" >/dev/null 2>&1; rm -f "$f"; exit 1; }`, n.Name, n.Address, strconv.Itoa(n.Port), map[bool]string{true: "yes"}[n.Internet], p.Masked().String())
	return err
}

// NewPeer is a device to let in.
type NewPeer struct {
	Name string `json:"name"`
	// Endpoint is how the device reaches this server.
	Endpoint string   `json:"endpoint"`
	Routes   []string `json:"routes"` // what goes through the tunnel; empty: only the tunnel's network
	DNS      string   `json:"dns"`
}

// AddPeer makes the device's keys and answers with its configuration, which is kept nowhere.
func AddPeer(ctx context.Context, h Host, tunnel string, n NewPeer) (string, error) {
	if !nicRE.MatchString(tunnel) || !shareRE.MatchString(n.Name) {
		return "", invalidf("give the device a name")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]{1,255}$`).MatchString(n.Endpoint) {
		return "", invalidf("say by which address the device reaches this server")
	}
	for _, r := range n.Routes {
		if _, err := netip.ParsePrefix(r); err != nil {
			return "", invalidf("%q is not a network", r)
		}
	}
	if _, err := netip.ParseAddr(n.DNS); err != nil && n.DNS != "" {
		return "", invalidf("%q is not the address of a DNS server", n.DNS)
	}
	ts, err := Tunnels(ctx, h)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(ts, func(t Tunnel) bool { return t.Name == tunnel })
	if i < 0 {
		return "", notFoundf("there is no tunnel %s", tunnel)
	}
	t := ts[i]
	first, _, _ := strings.Cut(t.Address, ",")
	p, err := netip.ParsePrefix(strings.TrimSpace(first))
	if err != nil {
		return "", refusedf("the address of %s is not one VirtoMir can continue: %s", tunnel, t.Address)
	}
	used := map[netip.Addr]bool{p.Addr(): true, p.Masked().Addr(): true}
	for _, o := range t.Peers {
		for _, a := range o.Allowed {
			if q, err := netip.ParsePrefix(a); err == nil {
				used[q.Addr()] = true
			}
		}
		if o.Name == n.Name {
			return "", refusedf("there is a device %s already", n.Name)
		}
	}
	ip := p.Masked().Addr()
	for used[ip] {
		ip = ip.Next()
	}
	if !p.Contains(ip) || !p.Contains(ip.Next()) && ip.Is4() {
		return "", refusedf("the network %s is full", p.Masked())
	}
	routes := n.Routes
	if len(routes) == 0 {
		routes = []string{p.Masked().String()}
	}
	host := n.Endpoint
	if _, _, ok := strings.Cut(host, "]:"); !ok && strings.Count(host, ":") != 1 {
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		host += ":" + strconv.Itoa(t.Port)
	}
	out, err := sh(ctx, h, `umask 077; k=$(wg genkey) && ps=$(wg genpsk) || exit 1; f=/etc/wireguard/$1.conf
printf '\n# %s\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s\n' "$2" "$(echo "$k" | wg pubkey)" "$ps" "$3" >>"$f"
if [ -e "/sys/class/net/$1" ]; then t=$(mktemp); wg-quick strip "$1" >"$t" && wg syncconf "$1" "$t"; r=$?; rm -f "$t"; [ $r = 0 ] || exit 1; fi
printf '[Interface]\nPrivateKey = %s\nAddress = %s\n' "$k" "$3"; [ -z "$6" ] || echo "DNS = $6"; printf '\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = %s\nAllowedIPs = %s\nPersistentKeepalive = 25\n' "$(sed -n 's/^[ \t]*PrivateKey *= *//p' "$f" | head -1 | wg pubkey)" "$ps" "$4" "$5"`,
		tunnel, n.Name, netip.PrefixFrom(ip, ip.BitLen()).String(), host, strings.Join(routes, ", "), n.DNS)
	return string(out), err
}

// RemovePeer shuts a device out.
func RemovePeer(ctx context.Context, h Host, tunnel, key string) error {
	if !nicRE.MatchString(tunnel) || !regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`).MatchString(key) {
		return invalidf("that is not a device of a tunnel")
	}
	_, err := sh(ctx, h, `f=/etc/wireguard/$1.conf; grep -qF "$2" "$f" || { echo "There is no such device." >&2; exit 44; }; umask 077; t=$(mktemp)
awk -v k="$2" 'function flush(){if(b!=""&&!index(b,k))printf "%s",b; b=""} /^# /{flush(); b=$0 "\n"; c=1; next} /^\[/{if(!c)flush(); b=b $0 "\n"; c=0; next} {b=b $0 "\n"} END{flush()}' "$f" >"$t" && cat "$t" >"$f"; rm -f "$t"
[ ! -e "/sys/class/net/$1" ] || wg set "$1" peer "$2" remove`, tunnel, key)
	return err
}

// ---- BIND ------------------------------------------------------------------------------------

// Zone is a zone this DNS server answers for.
type Zone struct {
	Name string `json:"name"`
	Type string `json:"type"`
	File string `json:"file"`
}

// DNSZones lists them.
func DNSZones(ctx context.Context, h Host) ([]Zone, error) {
	out, err := sh(ctx, h, `command -v named-checkconf >/dev/null 2>&1 || { echo "BIND is not installed on this server." >&2; exit 44; }
d=$(named-checkconf -p 2>/dev/null | sed -n 's/^[ \t]*directory "\(.*\)";/\1/p' | head -1); echo "$d"; named-checkconf -p | awk '/^zone /{gsub(/"/,"",$2);n=$2} /^[ \t]*type /{gsub(/;/,"",$2);t=$2} /^[ \t]*file /{gsub(/[";]/,"",$2);f=$2} /^};/{if(n!="")print n, t, f; n="";t="";f=""}'`)
	if err != nil {
		return nil, err
	}
	dir, rest, _ := strings.Cut(string(out), "\n")
	l := []Zone{}
	for _, x := range lines(rest) {
		f := append(strings.Fields(x), "", "")
		if f[1] == "hint" || strings.HasSuffix(f[0], ".in-addr.arpa") && slices.Contains([]string{"0.in-addr.arpa", "127.in-addr.arpa", "255.in-addr.arpa", "1.0.0.127.in-addr.arpa"}, f[0]) || strings.HasPrefix(f[0], "localhost") || f[0] == "." || strings.HasSuffix(f[0], "ip6.arpa") && strings.HasPrefix(f[0], "1.0.0.0.0") {
			continue
		}
		z := Zone{f[0], f[1], f[2]}
		if z.File != "" && !strings.HasPrefix(z.File, "/") {
			z.File = strings.TrimRight(dir, "/") + "/" + z.File
		}
		l = append(l, z)
	}
	return l, nil
}

// NewZone is one to answer for.
type NewZone struct {
	Name    string `json:"name"`
	Server  string `json:"server"`  // ns1.example.com
	Address string `json:"address"` // of the domain itself and of the server
	Email   string `json:"email"`
}

// CreateZone writes a zone with its first records and tells BIND about it.
func CreateZone(ctx context.Context, h Host, z NewZone) error {
	ip, err := netip.ParseAddr(z.Address)
	if err != nil || !domainRE.MatchString(z.Name) || !domainRE.MatchString(z.Server) || z.Name == "_" || strings.HasPrefix(z.Name, "*") {
		return invalidf("a zone has a domain, the name of its DNS server and an address")
	}
	mail := strings.ReplaceAll(z.Email, "@", ".")
	if mail == "" {
		mail = "hostmaster." + z.Name
	}
	if !domainRE.MatchString(strings.ToLower(mail)) {
		return invalidf("%q is not an e-mail address", z.Email)
	}
	kind := map[bool]string{true: "A", false: "AAAA"}[ip.Is4()]
	text := "$TTL 3600\n@\tIN SOA\t" + z.Server + ". " + mail + ". (\n\t" + time.Now().UTC().Format("20060102") + "01 ; serial\n\t3600 900 1209600 300 )\n\tIN NS\t" + z.Server + ".\n@\tIN " + kind + "\t" + z.Address + "\n"
	if n, ok := strings.CutSuffix(z.Server, "."+z.Name); ok {
		text += n + "\tIN " + kind + "\t" + z.Address + "\n"
	}
	_, err = run(ctx, h, []byte(text), `if [ -d /etc/bind ]; then c=/etc/bind/named.conf.local; d=/var/lib/bind; [ -d $d ] || { c=/etc/bind/named.conf; d=/var/bind/pri; }; elif [ -f /etc/named.conf ]; then c=/etc/named.conf; d=/var/named; [ -d $d ] || d=/var/lib/named; else echo "BIND is not installed on this server." >&2; exit 1; fi
! named-checkconf -p | grep -q "^zone \"$1\"" || { echo "This server answers for $1 already." >&2; exit 1; }
f=$d/db.$1; [ ! -e "$f" ] || { echo "$f is already there." >&2; exit 1; }; cat >"$f"; chmod 644 "$f"; why=$(named-checkzone "$1" "$f" 2>&1) || { rm -f "$f"; echo "$why" >&2; exit 1; }
b=$(mktemp); cat "$c" >"$b"; printf '\nzone "%s" IN {\n\ttype master;\n\tfile "%s";\n};\n' "$1" "$f" >>"$c"
why=$(named-checkconf 2>&1) || { cat "$b" >"$c"; rm -f "$b" "$f"; echo "$why" >&2; exit 1; }; rm -f "$b"; command -v restorecon >/dev/null && restorecon "$f"; rndc reconfig >&2 || systemctl restart named`, z.Name)
	return err
}

// DeleteZone stops answering for a zone. Its records stay on the server, in a file aside.
func DeleteZone(ctx context.Context, h Host, name string) error {
	zs, err := DNSZones(ctx, h)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(zs, func(z Zone) bool { return z.Name == name })
	if i < 0 {
		return notFoundf("this server does not answer for %s", name)
	}
	_, err = sh(ctx, h, `for c in /etc/bind/named.conf.local /etc/named.conf /etc/bind/named.conf; do [ -f "$c" ] || continue
n=$(mktemp); awk -v z="$1" '!on && $1=="zone" { x=$2; gsub(/"/,"",x); if (x==z) { on=1; deep=0; open=0 } }
on { l=$0; o=gsub(/[{]/,"{",l); e=gsub(/[}]/,"}",l); deep+=o-e; if (o) open=1; if (open && deep<=0) on=0; next } { print }' "$c" >"$n" || { rm -f "$n"; echo "$c could not be read: nothing was changed." >&2; exit 1; }
if cmp -s "$c" "$n"; then rm -f "$n"; continue; fi
b=$(mktemp); cat "$c" >"$b"; cat "$n" >"$c"; rm -f "$n"
why=$(named-checkconf 2>&1) || { cat "$b" >"$c"; rm -f "$b"; echo "$why" >&2; exit 1; }
rm -f "$b"; [ -z "$2" ] || [ ! -f "$2" ] || mv "$2" "$2.deleted-$(date +%Y%m%d%H%M%S)"; rndc reconfig >&2 || systemctl restart named; exit; done
echo "The zone $1 is set in a file that VirtoMir does not know; remove it there." >&2; exit 1`, name, zs[i].File)
	return err
}

// SaveZone replaces the text of a zone, raises its serial when that was forgotten, and loads it.
func SaveZone(ctx context.Context, h Host, name, text, hash string) error {
	zs, err := DNSZones(ctx, h)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(zs, func(z Zone) bool { return z.Name == name })
	if i < 0 || zs[i].File == "" {
		return notFoundf("this server does not answer for %s", name)
	}
	old, err := ReadText(ctx, h, zs[i].File)
	if err != nil {
		return err
	}
	if n, ok := soaSerial(text); ok {
		if was, ok := soaSerial(old.Content); ok && n <= was && text != old.Content {
			next := was + 1
			if day, _ := strconv.ParseUint(time.Now().UTC().Format("20060102")+"01", 10, 64); day > next {
				next = day
			}
			loc := soaRE.FindStringSubmatchIndex(text)
			text = text[:loc[2]] + strconv.FormatUint(next, 10) + text[loc[3]:]
		}
	}
	if _, err := run(ctx, h, []byte(text), `t=$(mktemp); cat >"$t"; why=$(named-checkzone "$1" "$t" 2>&1); r=$?; rm -f "$t"; [ $r = 0 ] || { echo "Not saved. BIND says:" >&2; echo "$why" | sed "s|$t|zone|" >&2; exit 1; }`, name); err != nil {
		return err
	}
	if err := SaveText(ctx, h, zs[i].File, text, hash); err != nil {
		return err
	}
	_, err = sh(ctx, h, `rndc reload "$1" >&2 || systemctl restart named`, name)
	return err
}

var soaRE = regexp.MustCompile(`(?is)\bSOA\s+\S+\s+\S+\s*\(?(?:\s*;[^\n]*\n)*\s*(\d+)`)

func soaSerial(text string) (uint64, bool) {
	m := soaRE.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseUint(m[1], 10, 32)
	return n, err == nil
}

// ---- Mail ------------------------------------------------------------------------------------

// Mail is how Postfix is set up, and what waits.
type Mail struct {
	Settings map[string]string `json:"settings"`
	Queue    []Letter          `json:"queue"`
	Aliases  string            `json:"aliases"`
}

// Letter waits to be delivered.
type Letter struct {
	ID     string   `json:"id"`
	From   string   `json:"from"`
	To     []string `json:"to"`
	Size   int64    `json:"sizeBytes"`
	Reason string   `json:"reason,omitempty"`
	Queue  string   `json:"queue"`
	At     int64    `json:"at"`
}

// mailSettings are the ones people change; the rest is in main.cf.
var mailSettings = []string{"myhostname", "mydomain", "myorigin", "mydestination", "mynetworks", "relayhost", "inet_interfaces", "home_mailbox", "message_size_limit", "smtpd_tls_cert_file", "smtpd_tls_key_file", "smtp_tls_security_level", "virtual_alias_domains"}

// MailOf reads it.
func MailOf(ctx context.Context, h Host) (Mail, error) {
	out, err := sh(ctx, h, `command -v postconf >/dev/null 2>&1 || { echo "Postfix is not installed on this server." >&2; exit 44; }
echo @@conf; postconf $1 2>/dev/null; echo @@queue; postqueue -j 2>/dev/null | head -500; echo @@aliases; cat /etc/aliases 2>/dev/null; true`, strings.Join(mailSettings, " "))
	if err != nil {
		return Mail{}, err
	}
	s := sections(out)
	m := Mail{Settings: map[string]string{}, Queue: []Letter{}, Aliases: s["aliases"]}
	for _, l := range lines(s["conf"]) {
		k, v, _ := strings.Cut(l, "=")
		m.Settings[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	for _, l := range lines(s["queue"]) {
		if q, ok := parseLetter(l); ok {
			m.Queue = append(m.Queue, q)
		}
	}
	return m, nil
}

// SetMail changes settings of Postfix.
func SetMail(ctx context.Context, h Host, set map[string]string) error {
	args := []string{}
	for k, v := range set {
		if !slices.Contains(mailSettings, k) || strings.ContainsAny(v, "\r\n") {
			return invalidf("%q is changed in /etc/postfix/main.cf", k)
		}
		args = append(args, k+"="+v)
	}
	if len(args) == 0 {
		return invalidf("nothing changes")
	}
	_, err := sh(ctx, h, `f=/etc/postfix/main.cf; v=`+versionsDir+`$f; umask 077; mkdir -p "$v"; old=$v/$(date +%Y%m%dT%H%M%S); cp -p $f "$old"; umask 022
postconf -e "$@" && why=$(postfix check 2>&1) || { cat "$old" >$f; echo "Not saved. Postfix says: $why" >&2; exit 1; }; systemctl reload-or-restart postfix`, args...)
	return err
}

// MailQueue delivers what waits now, or deletes a letter ("ALL": all of them).
func MailQueue(ctx context.Context, h Host, action, id string) error {
	if id != "" && id != "ALL" && !regexp.MustCompile(`^[A-Za-z0-9]{5,30}$`).MatchString(id) {
		return invalidf("%q is not a letter", id)
	}
	switch action {
	case "flush":
		_, err := sh(ctx, h, `postqueue -f`)
		return err
	case "delete":
		if id == "" {
			return invalidf("choose the letter")
		}
		_, err := sh(ctx, h, `postsuper -d "$1" >&2`, id)
		return err
	}
	return invalidf("the queue knows flush and delete")
}

// ---- Directories -----------------------------------------------------------------------------

// DirectoryUser is a user or a group of a Samba domain.
type DirectoryUser struct {
	Name  string `json:"name"`
	Group bool   `json:"group"`
}

// Domain is a Samba domain this server controls.
type Domain struct {
	Realm string          `json:"realm"`
	Info  string          `json:"info"`
	List  []DirectoryUser `json:"list"`
}

// DomainOf reads it.
func DomainOf(ctx context.Context, h Host) (Domain, error) {
	out, err := sh(ctx, h, `command -v samba-tool >/dev/null 2>&1 || { echo "Samba AD is not installed on this server." >&2; exit 44; }
r=$(testparm -s --parameter-name=realm 2>/dev/null); role=$(testparm -s --parameter-name='server role' 2>/dev/null); echo @@realm; case $role in *domain\ controller*) echo "$r" ;; *) exit 0 ;; esac
echo @@info; samba-tool domain level show 2>/dev/null; echo @@users; samba-tool user list 2>/dev/null; echo @@groups; samba-tool group list 2>/dev/null`)
	if err != nil {
		return Domain{}, err
	}
	s := sections(out)
	d := Domain{Realm: strings.TrimSpace(s["realm"]), Info: strings.TrimSpace(s["info"]), List: []DirectoryUser{}}
	for _, u := range lines(s["users"]) {
		d.List = append(d.List, DirectoryUser{Name: u})
	}
	for _, g := range lines(s["groups"]) {
		d.List = append(d.List, DirectoryUser{Name: g, Group: true})
	}
	return d, nil
}

// DomainChange is one change of a Samba domain.
type DomainChange struct {
	Action   string `json:"action"` // provision, user, password, enable, disable, deleteuser, group, deletegroup, member, unmember
	Name     string `json:"name"`
	Group    string `json:"group"`
	Realm    string `json:"realm"`
	Password string `json:"password"`
}

// ChangeDomain does it.
func ChangeDomain(ctx context.Context, h Host, c DomainChange) error {
	name := regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9 _.-]{0,63}$`)
	if strings.ContainsAny(c.Password, "\r\n") {
		return invalidf("the password is one line")
	}
	pw := []byte(c.Password + "\n" + c.Password + "\n")
	if c.Action == "provision" {
		realm := strings.ToUpper(c.Realm)
		short, _, two := strings.Cut(realm, ".")
		if !two || !domainRE.MatchString(strings.ToLower(realm)) || len(short) > 15 || len(c.Password) < 8 {
			return invalidf("a domain looks like ad.example.com, and its administrator has a password of at least 8 characters")
		}
		_, err := run(ctx, h, pw, `command -v samba-tool >/dev/null || { echo "Samba AD is not installed on this server." >&2; exit 1; }
[ ! -e /var/lib/samba/private/sam.ldb ] || { echo "There is a domain on this server already." >&2; exit 1; }
d=$(ss -Htlnp 2>/dev/null | awk '$4~/:53$/&&$4!~/^(127\.|\[::1\])/{print $6;exit}' | sed 's/^users:(("\([^"]*\)".*/\1/'); [ -z "$d" ] || { echo "A domain brings its own DNS server, but $d answers DNS on this server already: stop it first." >&2; exit 1; }
v=`+versionsDir+`/etc/samba/smb.conf; umask 077; mkdir -p "$v"; [ ! -e /etc/samba/smb.conf ] || mv /etc/samba/smb.conf "$v/$(date +%Y%m%dT%H%M%S)"; umask 022
IFS= read -r p; f=$(mktemp); printf '%s' "$p" >"$f"; samba-tool domain provision --use-rfc2307 --realm="$1" --domain="$2" --server-role=dc --dns-backend=SAMBA_INTERNAL --adminpass="$p" >/dev/null 2>"$f"; r=$?
[ $r = 0 ] || { tail -4 "$f" >&2; rm -f "$f"; o=$(ls "$v" | tail -1); [ -z "$o" ] || cp -p "$v/$o" /etc/samba/smb.conf; exit 1; }; rm -f "$f"; cp /var/lib/samba/private/krb5.conf /etc/krb5.conf 2>/dev/null
systemctl disable --now smbd nmbd winbind smb nmb >/dev/null 2>&1
if [ ! -d /run/systemd/system ] && grep -qs '^daemon_list=' /etc/conf.d/samba; then sed -i 's/^daemon_list=.*/daemon_list="samba"/' /etc/conf.d/samba; fi # Alpine's one service starts what this names
for u in samba-ad-dc samba; do [ "$(systemctl show --value -p LoadState $u)" = loaded ] || continue; systemctl unmask $u >/dev/null 2>&1; systemctl enable --now $u >&2 || exit 1
sleep 4; systemctl is-active -q $u || { journalctl -q --no-pager -n 6 -o cat -u $u >&2; echo "The domain is made, but Samba does not run." >&2; exit 1; }; break; done`, realm, short)
		return err
	}
	if !name.MatchString(c.Name) || c.Group != "" && !name.MatchString(c.Group) {
		return invalidf("a name has letters, digits, spaces and dashes")
	}
	script := map[string]string{
		"user": `samba-tool user create "$1" >/dev/null`, "password": `samba-tool user setpassword "$1" >/dev/null`,
		"enable": `samba-tool user enable "$1" >/dev/null`, "disable": `samba-tool user disable "$1" >/dev/null`, "deleteuser": `samba-tool user delete "$1" >/dev/null`,
		"group": `samba-tool group add "$1" >/dev/null`, "deletegroup": `samba-tool group delete "$1" >/dev/null`,
		"member": `samba-tool group addmembers "$2" "$1" >/dev/null`, "unmember": `samba-tool group removemembers "$2" "$1" >/dev/null`}[c.Action]
	if script == "" || strings.HasSuffix(c.Action, "member") && c.Group == "" {
		return invalidf("a domain does not know %q", c.Action)
	}
	if (c.Action == "user" || c.Action == "password") && len(c.Password) < 7 {
		return invalidf("the password has at least 7 characters")
	}
	if c.Action == "deleteuser" && slices.Contains([]string{"administrator", "krbtgt"}, strings.ToLower(c.Name)) {
		return refusedf("the domain needs %s", c.Name)
	}
	_, err := run(ctx, h, pw, script, c.Name, c.Group)
	return err
}

// LDAP searches the OpenLDAP server of this machine as its root; LDIFs change it.
func LDAP(ctx context.Context, h Host, base, filter string) (string, error) {
	if filter == "" {
		filter = "(objectClass=*)"
	}
	if strings.ContainsAny(base+filter, "\r\n\x00") || strings.HasPrefix(filter, "-") {
		return "", invalidf("that is not a filter")
	}
	out, err := sh(ctx, h, `command -v ldapsearch >/dev/null 2>&1 || { echo "OpenLDAP is not installed on this server." >&2; exit 44; }
b=$1; [ -n "$b" ] || b=$(ldapsearch -LLL -Q -Y EXTERNAL -H ldapi:/// -s base -b '' namingContexts 2>/dev/null | sed -n 's/^namingContexts: //p' | head -1); ldapsearch -LLL -Q -Y EXTERNAL -H ldapi:/// -z 1000 -b "$b" "$2" 2>&1 | grep -viE '^userPassword:' | head -c 1000000`, base, filter)
	return string(out), err
}

// ChangeLDAP applies LDIF.
func ChangeLDAP(ctx context.Context, h Host, ldif string) error {
	if strings.TrimSpace(ldif) == "" || len(ldif) > 1<<20 {
		return invalidf("write the changes as LDIF")
	}
	_, err := run(ctx, h, []byte(ldif), `command -v ldapmodify >/dev/null || { echo "OpenLDAP's tools are not installed on this server." >&2; exit 1; }; ldapmodify -a -Q -Y EXTERNAL -H ldapi:/// >/dev/null`)
	return err
}

func parseLetter(l string) (Letter, bool) {
	var j struct {
		Name       string `json:"queue_name"`
		ID         string `json:"queue_id"`
		At         int64  `json:"arrival_time"`
		Size       int64  `json:"message_size"`
		Sender     string `json:"sender"`
		Recipients []struct {
			Address string `json:"address"`
			Reason  string `json:"delay_reason"`
		} `json:"recipients"`
	}
	if json.Unmarshal([]byte(l), &j) != nil || j.ID == "" {
		return Letter{}, false
	}
	q := Letter{ID: j.ID, From: j.Sender, To: []string{}, Size: j.Size, Queue: j.Name, At: j.At}
	for _, r := range j.Recipients {
		q.To = append(q.To, r.Address)
		if q.Reason == "" {
			q.Reason = r.Reason
		}
	}
	return q, true
}
