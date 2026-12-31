package admin

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SSHSettings are the ones of the SSH server that people change.
type SSHSettings struct {
	Port         int      `json:"port"`
	RootLogin    string   `json:"rootLogin"` // yes, no, prohibit-password
	Passwords    bool     `json:"passwords"`
	Keys         bool     `json:"keys"`
	MaxTries     int      `json:"maxTries"`
	AllowUsers   []string `json:"allowUsers"`
	AllowGroups  []string `json:"allowGroups"`
	Forwarding   bool     `json:"forwarding"`
	X11          bool     `json:"x11"`
	IdleSeconds  int      `json:"idleSeconds"`
	GraceSeconds int      `json:"graceSeconds"`
	// KeyUsers have a key that signs them in; without one, passwords are not turned off.
	KeyUsers []string `json:"keyUsers"`
}

const sshdFile = "/etc/ssh/sshd_config.d/00-virtomir.conf"

// SSHOf reads the settings that are in force.
func SSHOf(ctx context.Context, h Host) (SSHSettings, error) {
	out, err := sh(ctx, h, `mkdir -p /run/sshd; b=$(command -v sshd) || { echo "There is no SSH server here." >&2; exit 44; }
echo @@t; "$b" -T 2>/dev/null || "$b" -T -C user=root,host=localhost,addr=127.0.0.1; echo @@keys
getent passwd | while IFS=: read -r u _ _ _ _ d _; do [ -s "$d/.ssh/authorized_keys" ] && grep -qE '(ssh|ecdsa|sk)-' "$d/.ssh/authorized_keys" && echo "$u"; done; true`)
	if err != nil {
		return SSHSettings{}, err
	}
	sec := sections(out)
	s := SSHSettings{AllowUsers: []string{}, AllowGroups: []string{}, KeyUsers: lines(sec["keys"])}
	for _, l := range lines(sec["t"]) {
		k, v, _ := strings.Cut(l, " ")
		n, _ := strconv.Atoi(v)
		switch strings.ToLower(k) { // OpenSSH 10 writes them as in the manual: PermitRootLogin
		case "port":
			if s.Port == 0 {
				s.Port = n
			}
		case "permitrootlogin":
			s.RootLogin = strings.Replace(v, "without-password", "prohibit-password", 1)
		case "passwordauthentication":
			s.Passwords = v == "yes"
		case "pubkeyauthentication":
			s.Keys = v == "yes"
		case "maxauthtries":
			s.MaxTries = n
		case "allowusers":
			s.AllowUsers = append(s.AllowUsers, strings.Fields(v)...)
		case "allowgroups":
			s.AllowGroups = append(s.AllowGroups, strings.Fields(v)...)
		case "allowtcpforwarding":
			s.Forwarding = v == "yes"
		case "x11forwarding":
			s.X11 = v == "yes"
		case "clientaliveinterval":
			s.IdleSeconds = n
		case "logingracetime":
			s.GraceSeconds = n
		}
	}
	return s, nil
}

// SetSSH changes them, on trial, in a file of its own that comes before the others.
func SetSSH(ctx context.Context, h Host, s SSHSettings) error {
	if s.Port < 1 || s.Port > 65535 {
		return invalidf("the port is between 1 and 65535")
	}
	if !slices.Contains([]string{"yes", "no", "prohibit-password"}, s.RootLogin) {
		return invalidf("root signs in: yes, no or prohibit-password")
	}
	if s.MaxTries < 1 || s.MaxTries > 20 || s.IdleSeconds < 0 || s.IdleSeconds > 86400 || s.GraceSeconds < 0 || s.GraceSeconds > 3600 {
		return invalidf("tries are 1 to 20, times are not negative")
	}
	for _, u := range slices.Concat(s.AllowUsers, s.AllowGroups) {
		if !regexp.MustCompile(`^[A-Za-z0-9_*?][A-Za-z0-9_.@*?/:-]*$`).MatchString(u) {
			return invalidf("%q is not a user or group name", u)
		}
	}
	now, err := SSHOf(ctx, h)
	if err != nil {
		return err
	}
	if !s.Passwords && !s.Keys {
		return invalidf("with passwords and keys both off nobody could sign in")
	}
	if !s.Passwords && now.Passwords && len(now.KeyUsers) == 0 {
		return refusedf("nobody on this server has an SSH key yet: add one to a user first, or the change would lock everybody out")
	}
	if r, ok := h.(*Remote); ok {
		if r.User == "root" && s.RootLogin == "no" {
			return refusedf("VirtoMir itself signs in as root here: add the server with another user first")
		}
		if !s.Keys {
			return refusedf("VirtoMir itself signs in with a key here")
		}
		if len(s.AllowUsers) > 0 && !slices.Contains(s.AllowUsers, r.User) {
			return refusedf("VirtoMir itself signs in as %s here: keep it among the users who may", r.User)
		}
		if s.Port != now.Port {
			return refusedf("VirtoMir reaches this server by port %d: change the port in a terminal, then add the server again with the new one", now.Port)
		}
	}
	yn := func(b bool) string { return map[bool]string{true: "yes", false: "no"}[b] }
	b := &strings.Builder{}
	fmt.Fprintf(b, "# Made by VirtoMir. The first value of a setting counts, so these come before sshd_config.\nPort %d\nPermitRootLogin %s\nPasswordAuthentication %s\nKbdInteractiveAuthentication %s\nPubkeyAuthentication %s\nMaxAuthTries %d\nAllowTcpForwarding %s\nX11Forwarding %s\nClientAliveInterval %d\nLoginGraceTime %d\n",
		s.Port, s.RootLogin, yn(s.Passwords), yn(s.Passwords), yn(s.Keys), s.MaxTries, yn(s.Forwarding), yn(s.X11), s.IdleSeconds, s.GraceSeconds)
	if len(s.AllowUsers) > 0 {
		b.WriteString("AllowUsers " + strings.Join(s.AllowUsers, " ") + "\n")
	}
	if len(s.AllowGroups) > 0 {
		b.WriteString("AllowGroups " + strings.Join(s.AllowGroups, " ") + "\n")
	}
	// What ran before is written down: after a failed start a service no longer counts as active,
	// and undoing the change has to bring it back all the same.
	const again = `systemctl daemon-reload; systemctl reset-failed ssh.service sshd.service ssh.socket sshd.socket >/dev/null 2>&1 || true
for u in $(cat ` + trialDir + `/state); do systemctl restart "$u"; done`
	t := trial{what: "SSH settings", paths: []string{"/etc/ssh/sshd_config", "/etc/ssh/sshd_config.d"}, restore: again,
		before: `for u in ssh.socket sshd.socket ssh.service sshd.service; do ! systemctl is-active -q $u || echo $u; done`}
	// openSUSE keeps the main file in /usr/etc until somebody makes one in /etc.
	// Port is the one setting that adds up instead of the first one counting; AllowUsers too.
	return t.run(ctx, h, []byte(b.String()), `set -e
mkdir -p /etc/ssh/sshd_config.d /run/sshd; cat >`+sshdFile+`; chmod 600 `+sshdFile+`
i='^ *Include +(/etc/ssh/)?sshd_config\.d/'; m=/etc/ssh/sshd_config
[ -f $m ] || grep -Eiq "$i" /usr/etc/ssh/sshd_config || cp /usr/etc/ssh/sshd_config $m
[ ! -f $m ] || grep -Eiq "$i" $m || sed -i '1i Include /etc/ssh/sshd_config.d/*.conf' $m
for f in $m /etc/ssh/sshd_config.d/*.conf; do [ ! -f "$f" ] || [ "$f" = `+sshdFile+` ] || sed -i -E 's/^[ \t]*(Port|AllowUsers|AllowGroups)[ \t]/#&/I' "$f"; done
if [ "$1" != "$2" ] && [ "$(getenforce 2>/dev/null)" = Enforcing ]; then command -v semanage >/dev/null || { echo "SELinux allows SSH only on its own port, and semanage (policycoreutils-python-utils) is missing to change that."; exit 1; }; semanage port -a -t ssh_port_t -p tcp "$1" 2>/dev/null || semanage port -m -t ssh_port_t -p tcp "$1"; fi
"$(command -v sshd)" -t
`+again, strconv.Itoa(s.Port), strconv.Itoa(now.Port))
}

// Jail is one of Fail2ban's.
type Jail struct {
	Name   string   `json:"name"`
	Failed int      `json:"failed"`
	Total  int      `json:"total"`
	Banned []string `json:"banned"`
}

// Jails lists them with the addresses that are shut out.
func Jails(ctx context.Context, h Host) ([]Jail, error) {
	out, err := sh(ctx, h, `command -v fail2ban-client >/dev/null 2>&1 || { echo "Fail2ban is not installed on this server." >&2; exit 44; }
fail2ban-client ping >/dev/null 2>&1 || exit 0
for j in $(fail2ban-client status | sed -n 's/.*Jail list:[ \t]*//p' | tr -d ,); do echo "@@$j"; fail2ban-client status "$j"; done`)
	if err != nil {
		return nil, err
	}
	l := []Jail{}
	for n, text := range sections(out) {
		if n == "" {
			continue
		}
		j := Jail{Name: n, Banned: []string{}}
		for _, x := range lines(text) {
			_, v, _ := strings.Cut(x, ":")
			switch {
			case strings.Contains(x, "Currently failed"):
				j.Failed, _ = strconv.Atoi(strings.TrimSpace(v))
			case strings.Contains(x, "Total banned"):
				j.Total, _ = strconv.Atoi(strings.TrimSpace(v))
			case strings.Contains(x, "Banned IP list"):
				j.Banned = strings.Fields(v)
			}
		}
		l = append(l, j)
	}
	slices.SortFunc(l, func(a, b Jail) int { return strings.Compare(a.Name, b.Name) })
	return l, nil
}

// Ban shuts an address out of a jail's service, or lets it in again.
func Ban(ctx context.Context, h Host, jail, ip string, ban bool) error {
	if _, err := netip.ParseAddr(ip); err != nil || !serviceRE.MatchString(jail) {
		return invalidf("%q is not an address", ip)
	}
	_, err := sh(ctx, h, `fail2ban-client set "$1" "$2" "$3" >/dev/null`, jail, map[bool]string{true: "banip", false: "unbanip"}[ban], ip)
	return err
}

// Certificate is one that a server of this machine shows, or could.
type Certificate struct {
	Path    string    `json:"path"`
	Key     string    `json:"key,omitempty"`
	Subject string    `json:"subject"`
	Names   []string  `json:"names"`
	Issuer  string    `json:"issuer"`
	Expires time.Time `json:"expires"`
	// Days are left; negative: it has expired.
	Days int `json:"days"`
	// Name of it in certbot, which renews it by itself.
	Certbot    string   `json:"certbot,omitempty"`
	SelfSigned bool     `json:"selfSigned"`
	UsedBy     []string `json:"usedBy"`
}

// Certificates finds them where Let's Encrypt keeps them and where configurations point to.
func Certificates(ctx context.Context, h Host) ([]Certificate, error) {
	out, err := sh(ctx, h, `command -v openssl >/dev/null 2>&1 || { echo "openssl is not installed on this server." >&2; exit 1; }
u=$(mktemp); grep -rhosE '^[ \t]*(ssl_certificate|SSLCertificateFile|ssl_cert|smtpd_tls_cert_file|smtpd_tls_chain_files|ssl_cert_file|tls_server_cert_file)[ \t=<]+[^ ;]+' /etc/nginx /etc/apache2 /etc/httpd /etc/dovecot /etc/postfix/main.cf /etc/postgresql /etc/vsftpd.conf /etc/haproxy --with-filename 2>/dev/null | sed -E 's/^([^:]+):.*[ \t=<"]+([^ "]+)"?$/\2 \1/' | sort -u >"$u"
{ ls /etc/letsencrypt/live/*/fullchain.pem /etc/ssl/virtomir/*.crt 2>/dev/null; awk '{print $1}' "$u"; } | sort -u | head -200 | while IFS= read -r c; do [ -f "$c" ] || continue
echo "@@$c"; openssl x509 -in "$c" -noout -subject -issuer -enddate -nameopt RFC2253 2>/dev/null; openssl x509 -in "$c" -noout -ext subjectAltName 2>/dev/null | grep -E 'DNS:|IP Address:'
awk -v c="$c" '$1==c{print "used=" $2}' "$u"; done; rm -f "$u"; echo @@now; date +%s`)
	if err != nil {
		return nil, err
	}
	s := sections(out)
	sec, _ := strconv.ParseInt(strings.TrimSpace(s["now"]), 10, 64)
	now := time.Unix(sec, 0)
	l := []Certificate{}
	for file, text := range s {
		if !strings.HasPrefix(file, "/") {
			continue
		}
		c := Certificate{Path: file, Names: []string{}, UsedBy: []string{}}
		for _, x := range lines(text) {
			k, v, _ := strings.Cut(x, "=")
			switch k {
			case "subject":
				c.Subject = strings.TrimSpace(v)
			case "issuer":
				c.Issuer = strings.TrimSpace(v)
			case "notAfter":
				c.Expires, _ = time.Parse("Jan _2 15:04:05 2006 MST", strings.TrimSpace(v))
			case "used":
				c.UsedBy = append(c.UsedBy, v)
			default:
				for _, n := range strings.Split(x, ",") {
					if _, d, ok := strings.Cut(strings.TrimSpace(n), ":"); ok && !slices.Contains(c.Names, d) {
						c.Names = append(c.Names, d)
					}
				}
			}
		}
		if c.Expires.IsZero() {
			continue // not a certificate, or one openssl cannot read
		}
		c.Days = int(c.Expires.Sub(now).Hours() / 24)
		c.SelfSigned = c.Subject == c.Issuer
		if n, ok := strings.CutPrefix(file, "/etc/letsencrypt/live/"); ok {
			c.Certbot, _, _ = strings.Cut(n, "/")
			c.Key = "/etc/letsencrypt/live/" + c.Certbot + "/privkey.pem"
		} else if n, ok := strings.CutSuffix(file, ".crt"); ok && strings.HasPrefix(file, "/etc/ssl/virtomir/") {
			c.Key = n + ".key"
		}
		l = append(l, c)
	}
	slices.SortFunc(l, func(a, b Certificate) int { return a.Expires.Compare(b.Expires) })
	return l, nil
}

// NewCertificate is one to get from Let's Encrypt, or to make here.
type NewCertificate struct {
	Domains []string `json:"domains"`
	Email   string   `json:"email"`
	// How the domain is proved: nginx, apache, standalone, webroot; self: signed by itself.
	How     string `json:"how"`
	Webroot string `json:"webroot"`
	// Staging is Let's Encrypt's place to try things.
	Staging bool `json:"staging"`
}

func (n *NewCertificate) check() error {
	if len(n.Domains) == 0 || len(n.Domains) > 100 {
		return invalidf("name the domains")
	}
	for i, d := range n.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		n.Domains[i] = d
		if !domainRE.MatchString(d) || d == "_" || n.How != "self" && (!strings.Contains(d, ".") || strings.HasPrefix(d, "*")) {
			return invalidf("%q is not a domain Let's Encrypt can check from outside", d)
		}
	}
	if n.How != "self" && !regexp.MustCompile(`^[^\s@'"-][^\s@'"]*@[^\s@'"]+\.[a-zA-Z0-9-]+$`).MatchString(n.Email) {
		return invalidf("Let's Encrypt wants an e-mail address")
	}
	if !slices.Contains([]string{"nginx", "apache", "standalone", "webroot", "self"}, n.How) {
		return invalidf("%q is not a way to prove a domain", n.How)
	}
	if n.How == "webroot" && !plainRE.MatchString(n.Webroot) {
		return invalidf("the folder of the site starts at the root, like /var/www/site")
	}
	return nil
}

// GetCertificate gets it; renewing it is the server's own timer's work from then on.
func GetCertificate(ctx context.Context, h Host, n NewCertificate) error {
	if err := n.check(); err != nil {
		return err
	}
	if n.How == "self" {
		san := []string{}
		for _, d := range n.Domains {
			san = append(san, "DNS:"+d)
		}
		_, err := sh(ctx, h, `command -v openssl >/dev/null 2>&1 || { echo "openssl is not installed on this server: install that package first." >&2; exit 1; }
set -e; umask 077; mkdir -p /etc/ssl/virtomir; chmod 755 /etc/ssl/virtomir; f=/etc/ssl/virtomir/$1
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 825 -subj "/CN=$1" -addext "subjectAltName=$2" -keyout "$f.key" -out "$f.crt" 2>/dev/null; chmod 644 "$f.crt"`, strings.TrimPrefix(n.Domains[0], "*."), strings.Join(san, ","))
		return err
	}
	args := []string{n.How, n.Email, n.Webroot, map[bool]string{true: "--staging"}[n.Staging]}
	_, err := sh(ctx, h, `command -v certbot >/dev/null 2>&1 || { echo "Certbot is not installed on this server: install it under Software first." >&2; exit 1; }
how=$1; mail=$2; root=$3; st=$4; shift 4; first=$1; ds=; for d; do ds="$ds -d $d"; done
c='systemctl reload'; r=; [ -d /run/systemd/system ] || { c=rc-service; r=' reload'; }
reload=; for u in nginx apache2 httpd haproxy postfix dovecot; do systemctl is-active -q $u && reload="$reload $c $u$r;"; done
case $how in webroot) w="--webroot -w $root" ;; standalone) w=--standalone ;; *) certbot plugins 2>/dev/null | grep -q "^\* $how" || { echo "Certbot lacks its $how plugin (python3-certbot-$how)." >&2; exit 1; }; w="--$how" ;; esac
certbot certonly -n --agree-tos -m "$mail" --cert-name "$first" --expand $w $st $ds ${reload:+--deploy-hook "$reload"} >&2 || exit 1
for t in certbot.timer certbot-renew.timer; do systemctl enable --now $t >/dev/null 2>&1; done; true`, append(args, n.Domains...)...)
	return err
}

// CertificateAction renews or forgets one of certbot's.
func CertificateAction(ctx context.Context, h Host, name, action string) error {
	if !domainRE.MatchString(name) {
		return invalidf("%q is not a certificate", name)
	}
	switch action {
	case "renew":
		_, err := sh(ctx, h, `certbot renew -n --no-random-sleep-on-renew --cert-name "$1" --force-renewal >&2`, name)
		return err
	case "delete":
		_, err := sh(ctx, h, `if used=$(grep -rlsF "/etc/letsencrypt/live/$1/" /etc/nginx /etc/apache2 /etc/httpd /etc/postfix /etc/dovecot /etc/haproxy 2>/dev/null | head -3) && [ -n "$used" ]; then echo "It is still used by $used" >&2; exit 1; fi; certbot delete -n --cert-name "$1" >&2`, name)
		return err
	}
	return invalidf("a certificate is renewed or deleted")
}

// MAC is the state of SELinux or AppArmor.
type MAC struct {
	Kind     string    `json:"kind"` // selinux, apparmor or empty
	Mode     string    `json:"mode"` // enforcing, permissive, disabled
	AtBoot   string    `json:"atBoot"`
	Booleans []MACItem `json:"booleans"`
	Profiles []MACItem `json:"profiles"`
	// Denials are the newest refusals.
	Denials []string `json:"denials"`
}

// MACItem is a switch of SELinux or a profile of AppArmor with its mode.
type MACItem struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MACOf reads it.
func MACOf(ctx context.Context, h Host) (MAC, error) {
	out, err := sh(ctx, h, `if command -v getenforce >/dev/null 2>&1; then echo @@kind; echo selinux; echo @@mode; getenforce; echo @@boot; sed -n 's/^SELINUX=//p' /etc/selinux/config; echo @@bools; getsebool -a 2>/dev/null
echo @@denials; { ausearch -m avc -ts recent 2>/dev/null || journalctl -q --no-pager -n 400 _TRANSPORT=audit 2>/dev/null; } | grep -E 'avc: +denied' | tail -30
elif [ -d /sys/kernel/security/apparmor ]; then echo @@kind; echo apparmor; echo @@mode; echo enforcing; echo @@profiles; cat /sys/kernel/security/apparmor/profiles 2>/dev/null | sort
echo @@denials; journalctl -q -k --no-pager -n 2000 2>/dev/null | grep 'apparmor="DENIED"' | tail -30; fi; true`)
	if err != nil {
		return MAC{}, err
	}
	s := sections(out)
	m := MAC{Kind: strings.TrimSpace(s["kind"]), Mode: strings.ToLower(strings.TrimSpace(s["mode"])), AtBoot: strings.TrimSpace(s["boot"]), Booleans: []MACItem{}, Profiles: []MACItem{}, Denials: lines(s["denials"])}
	for _, l := range lines(s["bools"]) {
		if k, v, ok := strings.Cut(l, " --> "); ok {
			m.Booleans = append(m.Booleans, MACItem{k, strings.Fields(v + " ?")[0]})
		}
	}
	for _, l := range lines(s["profiles"]) {
		if i := strings.LastIndex(l, " ("); i > 0 {
			m.Profiles = append(m.Profiles, MACItem{l[:i], strings.Trim(l[i+1:], "()")})
		}
	}
	return m, nil
}

// MACChange sets the mode of SELinux (Name empty), one of its switches, or a profile's mode.
type MACChange struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// SetMAC changes it, now and at the next start.
func SetMAC(ctx context.Context, h Host, c MACChange) error {
	switch {
	case c.Name == "" && (c.Value == "enforcing" || c.Value == "permissive"):
		_, err := sh(ctx, h, `[ "$(getenforce)" != Disabled ] || { echo "SELinux is off since the start of the server: it can be turned on in /etc/selinux/config, and the restart then labels every file." >&2; exit 1; }
setenforce "$2" && sed -i "s/^SELINUX=.*/SELINUX=$1/" /etc/selinux/config`, c.Value, map[string]string{"enforcing": "1", "permissive": "0"}[c.Value])
		return err
	case regexp.MustCompile(`^[a-z0-9_]+$`).MatchString(c.Name) && (c.Value == "on" || c.Value == "off"):
		_, err := sh(ctx, h, `setsebool -P "$1" "$2"`, c.Name, c.Value)
		return err
	case c.Value == "enforce" || c.Value == "complain":
		_, err := sh(ctx, h, `command -v "aa-$2" >/dev/null || { echo "The package apparmor-utils is missing on this server." >&2; exit 1; }
f=$(grep -rlsE "^(profile +)?\"?$(printf %s "$1" | sed 's/[][\.*^$+?(){}|]/\\&/g')\"?[ {]" /etc/apparmor.d --include='*' | head -1); [ -n "$f" ] || { echo "The file of this profile was not found." >&2; exit 44; }; "aa-$2" "$f" >&2`, c.Name, c.Value)
		return err
	}
	return invalidf("that is not a setting of SELinux or AppArmor")
}

// Finding is something the security scan looked at.
type Finding struct {
	ID     string `json:"id"`
	Level  string `json:"level"` // ok, note, warn, bad
	Detail string `json:"detail,omitempty"`
}

// Scan looks for the usual holes. What a finding means and what to do is the UI's text, by ID.
func Scan(ctx context.Context, h Host) ([]Finding, error) {
	out, err := sh(ctx, h, sshPortScript+pmScript+`f() { printf '%s\t%s\t%s\n' "$1" "$2" "$3"; }
mkdir -p /run/sshd; if s=$("$(command -v sshd 2>/dev/null)" -T 2>/dev/null); then
g() { printf '%s\n' "$s" | awk -v k="$1" 'tolower($1)==k{print $2;exit}'; }
[ "$(g permitrootlogin)" = yes ] && [ "$(g passwordauthentication)" = yes ] && f ssh-root bad || f ssh-root ok
[ "$(g passwordauthentication)" = yes ] && f ssh-password warn || f ssh-password ok
[ "$(g permitemptypasswords)" = yes ] && f ssh-empty bad || f ssh-empty ok; fi
e=$(awk -F: '$2==""{print $1}' /etc/shadow 2>/dev/null | tr '\n' ' '); [ -n "$e" ] && f empty-password bad "$e" || f empty-password ok
e=$(awk -F: '$3==0&&$1!="root"{print $1}' /etc/passwd | tr '\n' ' '); [ -n "$e" ] && f second-root bad "$e" || f second-root ok
e=$(grep -rhsE '^[^#]*NOPASSWD: *ALL' /etc/sudoers /etc/sudoers.d | awk '{print $1}' | sort -u | tr '\n' ' '); [ -n "$e" ] && f sudo-nopasswd note "$e" || f sudo-nopasswd ok
fw=no; case $(fwtool) in firewalld) systemctl is-active -q firewalld && fw=yes ;; ufw) ufw status 2>/dev/null | grep -q 'Status: active' && fw=yes ;; esac; [ $fw = no ] && nft list ruleset 2>/dev/null | grep -qE 'hook input.*policy drop|hook input' && fw=yes; [ $fw = yes ] && f firewall ok || f firewall warn
e=$(ss -H -tlnp 2>/dev/null | awk '{print $4}' | grep -vE '^(127\.|\[::1\])' | sed -nE 's/.*:(3306|5432|6379|27017|11211|9200|2375|5900|23|111|445)$/\1/p' | sort -un | tr '\n' ' '); [ -n "$e" ] && f open-service warn "$e" || f open-service ok
e=$(find /etc -xdev -type f -perm -0002 2>/dev/null | head -5 | tr '\n' ' '); [ -n "$e" ] && f writable-etc bad "$e" || f writable-etc ok
e=$(find /usr/bin /usr/sbin /usr/local /opt /home /tmp /var/tmp -xdev -type f -perm -4000 2>/dev/null | grep -vE '/(sudo|su|passwd|chsh|chfn|gpasswd|newgrp|mount|umount|fusermount3?|pkexec|chage|unix_chkpwd|pam_timestamp_check|crontab|at|ssh-keysign|newuidmap|newgidmap|sudoedit|expiry|ntfs-3g|userhelper|grub2-set-bootflag|mount\.nfs|mount\.cifs|Xorg\.wrap|polkit-agent-helper-1|dbus-daemon-launch-helper|sg|wodim|staprun|traceroute6\.iputils|ping6?|arping|vmware-user-suid-wrapper|spice-client-glib-usb-acl-helper|chrome-sandbox)$' | head -5 | tr '\n' ' '); [ -n "$e" ] && f suid warn "$e" || f suid ok
[ "$(stat -Lc %a /etc/shadow 2>/dev/null | tail -c 2)" = 0 ] && f shadow ok || f shadow bad
if command -v getenforce >/dev/null 2>&1; then [ "$(getenforce)" = Enforcing ] && f mac ok SELinux || f mac warn "SELinux $(getenforce)"; elif [ -d /sys/kernel/security/apparmor ]; then f mac ok AppArmor; else f mac note; fi
[ "$(timedatectl show -p NTPSynchronized --value 2>/dev/null)" = no ] && f clock warn || f clock ok
e=$({ journalctl -q --no-pager --since -24h -u ssh -u sshd 2>/dev/null || true; } | grep -c 'Failed password'); [ "$e" -gt 50 ] && f guessing warn "$e" || f guessing ok "$e"
[ "$e" -gt 50 ] && ! systemctl is-active -q fail2ban && f fail2ban warn || true
for k in kernel.randomize_va_space:2 net.ipv4.tcp_syncookies:1 fs.protected_symlinks:1 fs.protected_hardlinks:1; do v=$(sysctl -n "${k%%:*}" 2>/dev/null); [ -z "$v" ] || [ "$v" -ge "${k##*:}" ] || f sysctl warn "${k%%:*}=$v"; done
for x in telnet.socket rsh.socket rlogin.socket tftp.socket vsftpd.service; do systemctl is-active -q $x 2>/dev/null && f plain-service warn "$x"; done; true`)
	if err != nil {
		return nil, err
	}
	l := []Finding{}
	for _, x := range lines(string(out)) {
		p := append(strings.Split(x, "\t"), "", "")
		l = append(l, Finding{ID: p[0], Level: p[1], Detail: strings.TrimSpace(p[2])})
	}
	if u, err := Waiting(ctx, h, false); err == nil {
		n := 0
		for _, p := range u.Packages {
			if p.Security {
				n++
			}
		}
		switch {
		case n > 0:
			l = append(l, Finding{ID: "security-updates", Level: "bad", Detail: strconv.Itoa(n)})
		default:
			l = append(l, Finding{ID: "security-updates", Level: "ok"})
		}
		if u.Automatic == "" || u.Automatic == "off" {
			l = append(l, Finding{ID: "automatic-updates", Level: "note"})
		} else {
			l = append(l, Finding{ID: "automatic-updates", Level: "ok"})
		}
	}
	if cs, err := Certificates(ctx, h); err == nil {
		for _, c := range cs {
			if c.Days < 21 && len(c.UsedBy) > 0 {
				l = append(l, Finding{ID: "certificate", Level: map[bool]string{true: "bad", false: "warn"}[c.Days < 0], Detail: c.Path + " " + strconv.Itoa(c.Days)})
			}
		}
	}
	rank := map[string]int{"bad": 0, "warn": 1, "note": 2, "ok": 3}
	slices.SortStableFunc(l, func(a, b Finding) int { return rank[a.Level] - rank[b.Level] })
	return l, nil
}
