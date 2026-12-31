package admin

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Software is something a server can do for others, and what running it takes: its packages
// on each family of distributions, its units, and where its configuration and logs are. One
// table serves them all; what a file has to pass before it counts is in checkers.
type Software struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Kind  string `json:"kind"` // web, database, sharing, network, mail, directory, security, system
	About string `json:"about"`

	apt, dnf, zypper, pacman string // the packages; empty: the distribution has none
	units                    []string
	configs                  []string // files and folders; the first that is there is the main one
	logs                     []string
	bins                     []string // any of them means it is installed
}

// Catalogue is every software that is known.
var Catalogue = []Software{
	{ID: "nginx", Name: "Nginx", Kind: "web", About: "Web server and reverse proxy", apt: "nginx", dnf: "nginx", zypper: "nginx", pacman: "nginx", units: []string{"nginx.service"}, configs: []string{"/etc/nginx"}, logs: []string{"/var/log/nginx"}, bins: []string{"nginx"}},
	{ID: "apache", Name: "Apache", Kind: "web", About: "Web server", apt: "apache2", dnf: "httpd mod_ssl", zypper: "apache2", pacman: "apache", units: []string{"apache2.service", "httpd.service"}, configs: []string{"/etc/apache2", "/etc/httpd"}, logs: []string{"/var/log/apache2", "/var/log/httpd"}, bins: []string{"apache2", "httpd", "apache2ctl"}},
	{ID: "caddy", Name: "Caddy", Kind: "web", About: "Web server that gets its certificates by itself", apt: "caddy", dnf: "caddy", zypper: "caddy", pacman: "caddy", units: []string{"caddy.service"}, configs: []string{"/etc/caddy"}, bins: []string{"caddy"}},
	{ID: "haproxy", Name: "HAProxy", Kind: "web", About: "Load balancer", apt: "haproxy", dnf: "haproxy", zypper: "haproxy", pacman: "haproxy", units: []string{"haproxy.service"}, configs: []string{"/etc/haproxy"}, bins: []string{"haproxy"}},
	{ID: "php", Name: "PHP", Kind: "web", About: "PHP for web servers (FPM)", apt: "php-fpm", dnf: "php-fpm", zypper: "php8-fpm", pacman: "php-fpm", units: []string{"php-fpm.service", "php8.4-fpm.service", "php8.3-fpm.service", "php8.2-fpm.service", "php8.1-fpm.service", "php7.4-fpm.service"}, configs: []string{"/etc/php", "/etc/php-fpm.d", "/etc/php.ini"}, logs: []string{"/var/log/php-fpm"}, bins: []string{"php-fpm", "php-fpm8.4", "php-fpm8.3", "php-fpm8.2", "php-fpm8.1", "php-fpm7.4"}},
	{ID: "mariadb", Name: "MariaDB / MySQL", Kind: "database", About: "Relational database", apt: "mariadb-server", dnf: "mariadb-server", zypper: "mariadb", pacman: "mariadb", units: []string{"mariadb.service", "mysql.service", "mysqld.service"}, configs: []string{"/etc/mysql", "/etc/my.cnf.d", "/etc/my.cnf"}, logs: []string{"/var/log/mysql", "/var/log/mariadb"}, bins: []string{"mariadbd", "mysqld"}},
	{ID: "postgresql", Name: "PostgreSQL", Kind: "database", About: "Relational database", apt: "postgresql", dnf: "postgresql-server", zypper: "postgresql-server", pacman: "postgresql", units: []string{"postgresql.service"}, configs: []string{"/etc/postgresql", "/var/lib/pgsql/data"}, logs: []string{"/var/log/postgresql"}, bins: []string{"psql", "postgres"}},
	{ID: "redis", Name: "Redis / Valkey", Kind: "database", About: "Key-value store in memory", apt: "redis-server", dnf: "valkey", zypper: "redis", pacman: "valkey", units: []string{"redis-server.service", "redis.service", "valkey.service"}, configs: []string{"/etc/redis", "/etc/valkey", "/etc/redis.conf"}, logs: []string{"/var/log/redis", "/var/log/valkey"}, bins: []string{"redis-server", "valkey-server"}},
	{ID: "mongodb", Name: "MongoDB", Kind: "database", About: "Document database, from its own repository", units: []string{"mongod.service"}, configs: []string{"/etc/mongod.conf"}, logs: []string{"/var/log/mongodb"}, bins: []string{"mongod"}},
	{ID: "samba", Name: "Samba", Kind: "sharing", About: "Shared folders for Windows, macOS and Linux", apt: "samba", dnf: "samba", zypper: "samba", pacman: "samba", units: []string{"smbd.service", "smb.service", "nmbd.service", "nmb.service"}, configs: []string{"/etc/samba"}, logs: []string{"/var/log/samba"}, bins: []string{"smbd"}},
	{ID: "samba-ad", Name: "Samba AD", Kind: "directory", About: "Active Directory domain controller", apt: "samba-ad-dc", dnf: "samba-dc", zypper: "samba-ad-dc", units: []string{"samba-ad-dc.service", "samba.service"}, configs: []string{"/etc/samba"}, logs: []string{"/var/log/samba"}, bins: []string{"samba-tool"}},
	{ID: "nfs", Name: "NFS", Kind: "sharing", About: "Shared folders for Linux and UNIX", apt: "nfs-kernel-server", dnf: "nfs-utils", zypper: "nfs-kernel-server", pacman: "nfs-utils", units: []string{"nfs-server.service"}, configs: []string{"/etc/exports", "/etc/exports.d", "/etc/nfs.conf"}, bins: []string{"exportfs"}},
	{ID: "vsftpd", Name: "vsftpd", Kind: "sharing", About: "FTP server", apt: "vsftpd", dnf: "vsftpd", zypper: "vsftpd", pacman: "vsftpd", units: []string{"vsftpd.service"}, configs: []string{"/etc/vsftpd.conf", "/etc/vsftpd"}, bins: []string{"vsftpd"}},
	{ID: "bind", Name: "BIND", Kind: "network", About: "DNS server", apt: "bind9", dnf: "bind", zypper: "bind", pacman: "bind", units: []string{"named.service", "bind9.service"}, configs: []string{"/etc/bind", "/etc/named.conf", "/etc/named", "/var/named"}, logs: []string{"/var/log/named"}, bins: []string{"named"}},
	{ID: "dnsmasq", Name: "dnsmasq", Kind: "network", About: "Small DNS and DHCP server", apt: "dnsmasq", dnf: "dnsmasq", zypper: "dnsmasq", pacman: "dnsmasq", units: []string{"dnsmasq.service"}, configs: []string{"/etc/dnsmasq.conf", "/etc/dnsmasq.d"}, bins: []string{"dnsmasq"}},
	{ID: "dhcpd", Name: "ISC DHCP / Kea", Kind: "network", About: "DHCP server", apt: "kea-dhcp4-server", dnf: "kea", zypper: "kea", pacman: "kea", units: []string{"kea-dhcp4-server.service", "kea-dhcp4.service", "isc-dhcp-server.service", "dhcpd.service"}, configs: []string{"/etc/kea", "/etc/dhcp"}, logs: []string{"/var/log/kea"}, bins: []string{"kea-dhcp4", "dhcpd"}},
	{ID: "squid", Name: "Squid", Kind: "network", About: "Web proxy", apt: "squid", dnf: "squid", zypper: "squid", pacman: "squid", units: []string{"squid.service"}, configs: []string{"/etc/squid"}, logs: []string{"/var/log/squid"}, bins: []string{"squid"}},
	{ID: "wireguard", Name: "WireGuard", Kind: "network", About: "VPN", apt: "wireguard-tools", dnf: "wireguard-tools", zypper: "wireguard-tools", pacman: "wireguard-tools", units: []string{"wg-quick@wg0.service"}, configs: []string{"/etc/wireguard"}, bins: []string{"wg"}},
	{ID: "openvpn", Name: "OpenVPN", Kind: "network", About: "VPN", apt: "openvpn", dnf: "openvpn", zypper: "openvpn", pacman: "openvpn", units: []string{"openvpn-server@server.service", "openvpn@server.service"}, configs: []string{"/etc/openvpn"}, logs: []string{"/var/log/openvpn"}, bins: []string{"openvpn"}},
	{ID: "postfix", Name: "Postfix", Kind: "mail", About: "Mail server (SMTP)", apt: "postfix", dnf: "postfix", zypper: "postfix", pacman: "postfix", units: []string{"postfix.service"}, configs: []string{"/etc/postfix"}, logs: []string{"/var/log/mail.log", "/var/log/maillog"}, bins: []string{"postfix"}},
	{ID: "dovecot", Name: "Dovecot", Kind: "mail", About: "Mailboxes over IMAP and POP3", apt: "dovecot-imapd", dnf: "dovecot", zypper: "dovecot", pacman: "dovecot", units: []string{"dovecot.service"}, configs: []string{"/etc/dovecot"}, bins: []string{"dovecot"}},
	{ID: "openldap", Name: "OpenLDAP", Kind: "directory", About: "LDAP directory", apt: "slapd ldap-utils", dnf: "openldap-servers openldap-clients", zypper: "openldap2", pacman: "openldap", units: []string{"slapd.service"}, configs: []string{"/etc/ldap", "/etc/openldap"}, bins: []string{"slapd"}},
	{ID: "sshd", Name: "OpenSSH", Kind: "system", About: "Sign-in over SSH", apt: "openssh-server", dnf: "openssh-server", zypper: "openssh", pacman: "openssh", units: []string{"ssh.service", "sshd.service"}, configs: []string{"/etc/ssh"}, bins: []string{"sshd"}},
	{ID: "fail2ban", Name: "Fail2ban", Kind: "security", About: "Shuts out addresses that guess passwords", apt: "fail2ban", dnf: "fail2ban", zypper: "fail2ban", pacman: "fail2ban", units: []string{"fail2ban.service"}, configs: []string{"/etc/fail2ban"}, logs: []string{"/var/log/fail2ban.log"}, bins: []string{"fail2ban-client"}},
	{ID: "certbot", Name: "Certbot", Kind: "security", About: "Certificates from Let's Encrypt", apt: "certbot", dnf: "certbot", zypper: "certbot", pacman: "certbot", units: []string{"certbot.timer", "certbot-renew.timer"}, configs: []string{"/etc/letsencrypt/renewal", "/etc/letsencrypt"}, logs: []string{"/var/log/letsencrypt"}, bins: []string{"certbot"}},
	{ID: "chrony", Name: "chrony", Kind: "system", About: "Keeps the clock right", apt: "chrony", dnf: "chrony", zypper: "chrony", pacman: "chrony", units: []string{"chrony.service", "chronyd.service"}, configs: []string{"/etc/chrony", "/etc/chrony.conf"}, bins: []string{"chronyd"}},
	{ID: "docker", Name: "Docker", Kind: "system", About: "Containers", apt: "docker.io docker-compose-v2|docker-compose|", dnf: "moby-engine|docker docker-compose|", zypper: "docker docker-compose|", pacman: "docker docker-compose", units: []string{"docker.service"}, configs: []string{"/etc/docker"}, bins: []string{"dockerd"}},
	{ID: "podman", Name: "Podman", Kind: "system", About: "Containers without a daemon", apt: "podman podman-compose|", dnf: "podman podman-compose|", zypper: "podman podman-compose|", pacman: "podman podman-compose|", units: []string{"podman.socket"}, configs: []string{"/etc/containers"}, bins: []string{"podman"}},
	{ID: "firewall", Name: "Firewall", Kind: "security", About: "Decides which ports others reach", apt: "ufw", dnf: "firewalld", zypper: "firewalld", pacman: "ufw", units: []string{"ufw.service", "firewalld.service"}, configs: []string{"/etc/default/ufw", "/etc/firewalld/firewalld.conf"}, bins: []string{"ufw", "firewall-cmd"}},
	{ID: "guest-agent", Name: "QEMU guest agent", Kind: "system", About: "Lets VirtoMir speak with this machine", apt: "qemu-guest-agent", dnf: "qemu-guest-agent", zypper: "qemu-guest-agent", pacman: "qemu-guest-agent", units: []string{"qemu-guest-agent.service"}, configs: []string{"/etc/qemu"}, bins: []string{"qemu-ga"}},
}

// SoftwareState is what a server has of one.
type SoftwareState struct {
	Software
	Installed bool     `json:"installed"`
	Units     []Unit   `json:"units"`
	Configs   []string `json:"configs"`
	Logs      []string `json:"logs"`
	// Offered: the distribution has packages of it.
	Offered bool `json:"offered"`
}

func softwareOf(id string) (Software, error) {
	i := slices.IndexFunc(Catalogue, func(s Software) bool { return s.ID == id })
	if i < 0 {
		return Software{}, notFoundf("VirtoMir does not know the software %q", id)
	}
	return Catalogue[i], nil
}

func (s Software) packages(pm string) []string {
	return strings.Fields(map[string]string{"apt-get": s.apt, "dnf": s.dnf, "yum": s.dnf, "zypper": s.zypper, "pacman": s.pacman}[pm])
}

// Softwares says for each of the catalogue whether the server has it and how it does.
func Softwares(ctx context.Context, h Host) ([]SoftwareState, error) {
	var units, bins, paths []string
	for _, s := range Catalogue {
		units, bins, paths = append(units, s.units...), append(bins, s.bins...), append(append(paths, s.configs...), s.logs...)
	}
	out, err := sh(ctx, h, pmScript+`echo @@pm; pm; echo @@bins; for b in $1; do command -v "$b" >/dev/null 2>&1 && echo "$b"; done
echo @@paths; for p in $2; do [ -e "$p" ] && echo "$p"; done
echo @@units; systemctl show --no-pager -p Id,Names,Description,LoadState,ActiveState,SubState,UnitFileState -- $3 2>/dev/null; true`,
		strings.Join(bins, " "), strings.Join(paths, " "), strings.Join(units, " "))
	if err != nil {
		return nil, err
	}
	s := sections(out)
	pm := strings.TrimSpace(s["pm"])
	hasBin, hasPath := lines(s["bins"]), lines(s["paths"])
	type known struct {
		Unit
		names []string
	}
	var loaded []known
	for _, b := range strings.Split(s["units"], "\n\n") {
		if p := pairs(b); p["Id"] != "" && p["LoadState"] != "not-found" {
			loaded = append(loaded, known{Unit{Name: p["Id"], Type: p["Id"][strings.LastIndex(p["Id"], ".")+1:], Description: p["Description"], Active: p["ActiveState"], Sub: p["SubState"], Startup: p["UnitFileState"], Carrier: slices.Contains(h.Carrier(), p["Id"])}, strings.Fields(p["Names"])})
		}
	}
	list := []SoftwareState{}
	for _, c := range Catalogue {
		x := SoftwareState{Software: c, Units: []Unit{}, Configs: []string{}, Logs: []string{}, Offered: len(c.packages(pm)) > 0,
			Installed: slices.ContainsFunc(c.bins, func(b string) bool { return slices.Contains(hasBin, b) })}
		if x.Installed {
			for _, u := range loaded {
				if slices.ContainsFunc(c.units, func(n string) bool { return slices.Contains(u.names, n) }) && !slices.ContainsFunc(x.Units, func(o Unit) bool { return o.Name == u.Name }) {
					x.Units = append(x.Units, u.Unit)
				}
			}
			for _, p := range c.configs {
				if slices.Contains(hasPath, p) {
					x.Configs = append(x.Configs, p)
				}
			}
			for _, p := range c.logs {
				if slices.Contains(hasPath, p) {
					x.Logs = append(x.Logs, p)
				}
			}
		}
		list = append(list, x)
	}
	return list, nil
}

// PackagesOf are the packages of a software on this server.
func PackagesOf(ctx context.Context, h Host, id string) ([]string, error) {
	c, err := softwareOf(id)
	if err != nil {
		return nil, err
	}
	out, err := sh(ctx, h, pmScript+`pm`)
	if err != nil {
		return nil, err
	}
	pm, ps := strings.TrimSpace(string(out)), []string{}
	for _, p := range c.packages(pm) {
		// a|b is the first one the distribution has; a trailing | says it works without, too.
		names := strings.Split(p, "|")
		if len(names) == 1 {
			ps = append(ps, p)
			continue
		}
		found, err := sh(ctx, h, `pm=$1; shift
for p; do case $pm in
apt-get) [ -n "$(apt-cache policy -- "$p" 2>/dev/null | grep 'Candidate: [^(]')" ] ;;
dnf | yum) $pm -q info "$p" >/dev/null 2>&1 ;;
zypper) zypper -nq info "$p" 2>/dev/null | grep -q '^Version' ;;
*) pacman -Si -- "$p" >/dev/null 2>&1 ;;
esac && { echo "$p"; break; }; done; true`, append([]string{pm}, slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == "" })...)...)
		if err != nil {
			return nil, err
		}
		if n := strings.TrimSpace(string(found)); n != "" {
			ps = append(ps, n)
		} else if names[len(names)-1] != "" {
			ps = nil
			break
		}
	}
	if len(ps) == 0 {
		return nil, refusedf("this distribution has no package of %s", c.Name)
	}
	return ps, nil
}

// StartSoftware starts what was just installed, now and at every start; PostgreSQL of the Red
// Hat family needs its database made first.
func StartSoftware(ctx context.Context, h Host, id string) error {
	c, err := softwareOf(id)
	if err != nil {
		return err
	}
	// Turning a firewall on is a change on trial of its own (ChangeFirewall): SSH may be on another port.
	if id == "firewall" {
		return nil
	}
	// Fail2ban guards nothing after its installation on Fedora and RHEL: SSH is what it is for.
	_, err = sh(ctx, h, `[ -d /run/systemd/system ] || exit 0
systemctl daemon-reload
if [ "$1" = fail2ban ] && ! grep -rqsE '^ *enabled *= *true' /etc/fail2ban/jail.d /etc/fail2ban/jail.local; then printf '[sshd]\nenabled = true\nbackend = systemd\n' >/etc/fail2ban/jail.d/virtomir.conf; fi
if [ "$1" = postgresql ] && command -v postgresql-setup >/dev/null 2>&1 && [ ! -e /var/lib/pgsql/data/PG_VERSION ]; then postgresql-setup --initdb >/dev/null || exit 1; fi
if [ "$1" = mariadb ] && command -v mariadb-install-db >/dev/null 2>&1 && [ ! -d /var/lib/mysql/mysql ]; then mariadb-install-db --user=mysql --basedir=/usr --datadir=/var/lib/mysql >/dev/null 2>&1; fi
shift
for u; do case $u in *@*) continue ;; esac; u=$(systemctl show --value -p Id -- "$u"); [ "$(systemctl show --value -p LoadState -- "$u")" = loaded ] || continue; systemctl enable --now -- "$u" 2>&1 || { systemctl status --no-pager -n 5 -- "$u" >&2; exit 1; }; done`, append([]string{id}, c.units...)...)
	return err
}

// ---- Web sites -----------------------------------------------------------------------------

// Site is a site of Nginx: static files, PHP, or another server behind it.
type Site struct {
	Name    string   `json:"name"`
	Domains []string `json:"domains"`
	Kind    string   `json:"kind"`   // files, php, proxy
	Target  string   `json:"target"` // a folder, or http://127.0.0.1:3000
	Port    int      `json:"port"`
	// HTTPS: a certificate of the server's is used, and http leads there.
	Certificate string `json:"certificate,omitempty"`
	Key         string `json:"key,omitempty"`
	Path        string `json:"path"`
	Enabled     bool   `json:"enabled"`
	// Ours: made here, so the form can show all of it; others are edited as text.
	Ours bool `json:"ours"`
}

var (
	domainRE = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$|^_$`)
	siteRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,60}$`)
	targetRE = regexp.MustCompile(`^https?://[A-Za-z0-9.\[\]:_-]+(/[A-Za-z0-9._/-]*)?$`)
	plainRE  = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]+$`)
)

// phpSocketRE is where the socket of the server's PHP was filled in.
var phpSocketRE = regexp.MustCompile(`fastcgi_pass unix:/[^;\s]+;`)

const siteMark = "# VirtoMir site: "

const siteDirs = `if [ -d /etc/nginx/sites-available ]; then a=/etc/nginx/sites-available; e=/etc/nginx/sites-enabled; x=; elif [ -d /etc/nginx/vhosts.d ]; then a=/etc/nginx/vhosts.d; e=; x=.conf; elif [ -d /etc/nginx ]; then a=/etc/nginx/conf.d; e=; x=.conf; mkdir -p $a; else echo "Nginx is not installed on this server." >&2; exit 1; fi
`

// Sites lists the sites of Nginx.
func Sites(ctx context.Context, h Host) ([]Site, error) {
	out, err := sh(ctx, h, siteDirs+`for f in "$a"/*; do [ -f "$f" ] || continue; case $f in *.conf|*.conf.disabled) ;; *) [ -n "$e" ] || continue ;; esac
on=no; if [ -n "$e" ]; then for l in "$e"/*; do [ "$(readlink -f "$l")" = "$f" ] && on=yes; done; else case $f in *.disabled) ;; *) on=yes ;; esac; fi
echo "@@$on $f"; head -c 50000 "$f"; echo; done; true`)
	if err != nil {
		return nil, err
	}
	list := []Site{}
	for k, text := range sections(out) {
		on, file, ok := strings.Cut(k, " ")
		if !ok {
			continue
		}
		s := Site{Name: strings.TrimSuffix(strings.TrimSuffix(path.Base(file), ".disabled"), ".conf"), Path: file, Enabled: on == "yes", Domains: []string{}, Kind: "other"}
		if first, _, _ := strings.Cut(text, "\n"); strings.HasPrefix(first, siteMark) {
			var mine Site
			if json.Unmarshal([]byte(strings.TrimPrefix(first, siteMark)), &mine) == nil {
				mine.Path, mine.Enabled, mine.Name, mine.Ours = s.Path, s.Enabled, s.Name, siteText(mine) == phpSocketRE.ReplaceAllString(strings.TrimRight(text, "\n"), "fastcgi_pass unix:@PHP@;")+"\n"
				list = append(list, mine)
				continue
			}
		}
		for _, l := range lines(text) {
			f := strings.Fields(strings.TrimRight(strings.TrimSpace(l), ";"))
			if len(f) > 1 && f[0] == "server_name" {
				s.Domains = append(s.Domains, f[1:]...)
			}
		}
		slices.Sort(s.Domains)
		s.Domains = slices.Compact(s.Domains)
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b Site) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

func (s *Site) check() error {
	if !siteRE.MatchString(s.Name) {
		return invalidf("the name takes small letters, digits, dots and dashes")
	}
	if len(s.Domains) == 0 {
		return invalidf("name at least one domain")
	}
	for i, d := range s.Domains {
		s.Domains[i] = strings.ToLower(strings.TrimSpace(d))
		if !domainRE.MatchString(s.Domains[i]) {
			return invalidf("%q is not a domain", d)
		}
	}
	if s.Port == 0 {
		s.Port = 80
	}
	if s.Port < 1 || s.Port > 65535 {
		return invalidf("the port is between 1 and 65535")
	}
	switch s.Kind {
	case "proxy":
		if !targetRE.MatchString(s.Target) {
			return invalidf("the other server looks like http://127.0.0.1:3000")
		}
	case "files", "php":
		if !plainRE.MatchString(s.Target) || strings.Contains(s.Target, "..") {
			return invalidf("the folder starts at the root, like /var/www/site")
		}
	default:
		return invalidf("a site shows files, php or a proxy")
	}
	if (s.Certificate == "") != (s.Key == "") || s.Certificate != "" && (!plainRE.MatchString(s.Certificate) || !plainRE.MatchString(s.Key)) {
		return invalidf("HTTPS needs the certificate and its key, both as files on the server")
	}
	return nil
}

// siteText writes the configuration; its first line lets the form open it again.
func siteText(s Site) string {
	s.Path, s.Enabled, s.Ours = "", false, false
	mark, _ := json.Marshal(s)
	names := strings.Join(s.Domains, " ")
	port := strconv.Itoa(s.Port)
	b := &strings.Builder{}
	b.WriteString(siteMark + string(mark) + "\n")
	if s.Certificate != "" {
		b.WriteString("server {\n    listen " + port + ";\n    listen [::]:" + port + ";\n    server_name " + names + ";\n    return 301 https://$host$request_uri;\n}\n\n")
		b.WriteString("server {\n    listen 443 ssl;\n    listen [::]:443 ssl;\n    server_name " + names + ";\n    ssl_certificate " + s.Certificate + ";\n    ssl_certificate_key " + s.Key + ";\n    ssl_protocols TLSv1.2 TLSv1.3;\n")
	} else {
		b.WriteString("server {\n    listen " + port + ";\n    listen [::]:" + port + ";\n    server_name " + names + ";\n")
	}
	switch s.Kind {
	case "proxy":
		b.WriteString("\n    location / {\n        proxy_pass " + s.Target + ";\n        proxy_http_version 1.1;\n        proxy_set_header Host $host;\n        proxy_set_header X-Real-IP $remote_addr;\n        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n        proxy_set_header X-Forwarded-Proto $scheme;\n        proxy_set_header Upgrade $http_upgrade;\n        proxy_set_header Connection \"upgrade\";\n    }\n")
	case "files":
		b.WriteString("    root " + s.Target + ";\n    index index.html;\n\n    location / {\n        try_files $uri $uri/ =404;\n    }\n")
	case "php":
		b.WriteString("    root " + s.Target + ";\n    index index.php index.html;\n\n    location / {\n        try_files $uri $uri/ /index.php?$query_string;\n    }\n    location ~ \\.php$ {\n        try_files $uri =404;\n        include fastcgi_params;\n        fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\n        fastcgi_pass unix:@PHP@;\n    }\n    location ~ /\\.(?!well-known) {\n        deny all;\n    }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// SaveSite writes a site, lets Nginx check everything, and reloads it.
func SaveSite(ctx context.Context, h Host, s Site) error {
	if err := s.check(); err != nil {
		return err
	}
	_, err := run(ctx, h, []byte(siteText(s)), siteDirs+`f="$a/$1$x"; new=$(mktemp); cat >"$new"
if [ -e "$f" ] && ! head -1 "$f" | grep -q '^# VirtoMir site: '; then echo "$f was not made here: change it with the editor." >&2; rm -f "$new"; exit 1; fi
if [ "$2" = php ]; then s=$(ls /run/php/php*-fpm.sock /run/php-fpm/www.sock /run/php-fpm/php-fpm.sock 2>/dev/null | head -1); [ -n "$s" ] || { echo "PHP is not running on this server: install it first." >&2; rm -f "$new"; exit 1; }; sed -i "2,\$s|@PHP@|$s|" "$new"; fi
old=$(mktemp); had=; [ -e "$f" ] && { cp -p "$f" "$old"; had=1; }
[ "$2" = proxy ] || [ -d "$3" ] || { mkdir -p "$3" && [ -e "$3/index.html" ] || echo "<h1>$1</h1>" >"$3/index.html"; }
cat "$new" >"$f"; chmod 644 "$f"; linked=
if [ -n "$e" ] && [ ! -e "$e/$1" ]; then ln -s "$f" "$e/$1"; linked=1; fi
command -v restorecon >/dev/null 2>&1 && restorecon -R "$f" "$3" >/dev/null 2>&1
if [ "$2" = proxy ] && command -v setsebool >/dev/null 2>&1 && [ "$(getenforce 2>/dev/null)" = Enforcing ]; then setsebool -P httpd_can_network_connect 1; fi
if ! why=$(nginx -t 2>&1); then [ -n "$had" ] && cat "$old" >"$f" || rm -f "$f"; [ -z "$linked" ] || rm -f "$e/$1"; rm -f "$old" "$new"; echo "Not saved. Nginx says:" >&2; echo "$why" | tail -4 >&2; exit 1; fi
rm -f "$old" "$new"; systemctl reload-or-restart nginx`, s.Name, s.Kind, s.Target)
	return err
}

// SiteAction enables, disables or deletes a site; the folder with its files stays.
func SiteAction(ctx context.Context, h Host, name, action string) error {
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,100}$`).MatchString(name) {
		return invalidf("%q is not a site", name)
	}
	if !slices.Contains([]string{"enable", "disable", "delete"}, action) {
		return invalidf("a site knows enable, disable and delete, not %q", action)
	}
	_, err := sh(ctx, h, siteDirs+`f="$a/$1$x"; [ -e "$f" ] || [ -e "$f.disabled" ] || { echo "There is no site $1." >&2; exit 44; }
case $2 in
enable) if [ -n "$e" ]; then [ -e "$e/$1" ] || ln -s "$f" "$e/$1"; else [ -e "$f" ] || mv "$f.disabled" "$f"; fi
  if ! why=$(nginx -t 2>&1); then if [ -n "$e" ]; then rm -f "$e/$1"; else mv "$f" "$f.disabled"; fi; echo "Nginx does not take it:" >&2; echo "$why" | tail -4 >&2; exit 1; fi ;;
disable) if [ -n "$e" ]; then rm -f "$e/$1"; elif [ -e "$f" ]; then mv "$f" "$f.disabled"; fi ;;
delete) v=/var/lib/virtomir-admin/versions$f; umask 077; mkdir -p "$v"; for g in "$f" "$f.disabled"; do [ ! -e "$g" ] || { cp -p "$g" "$v/$(date +%Y%m%dT%H%M%S)" && rm -f "$g"; }; done; [ -z "$e" ] || rm -f "$e/$1" ;;
esac
systemctl reload-or-restart nginx`, name, action)
	return err
}
