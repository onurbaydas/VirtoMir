package connect

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// Proxy publishes something under a domain: requests for it come to a server, which hands them
// to what is behind.
type Proxy struct {
	ID     string `json:"id"`
	Server string `json:"server"`
	// Engine is nginx or caddy.
	Engine   string    `json:"engine"`
	Domains  []string  `json:"domains"`
	Backends []Backend `json:"backends"`
	// Balance among several: round, least or address (the same visitor, the same back end).
	Balance string `json:"balance"`
	// Health is the path that a back end answers with 2xx while it is well. Only Caddy asks by
	// itself; Nginx leaves one out for ten seconds after three failed requests.
	Health string `json:"health,omitempty"`

	// HTTPS is auto (Let's Encrypt), files, or none.
	HTTPS       string `json:"https"`
	Email       string `json:"email,omitempty"`
	Certificate string `json:"certificate,omitempty"`
	Key         string `json:"key,omitempty"`
	// Remember tells browsers to never come over plain HTTP again (HSTS).
	Remember bool `json:"remember,omitempty"`

	// Headers go to the visitor with every answer.
	Headers []Header `json:"headers,omitempty"`
	// Users may come in with a password; empty: everybody.
	Users []ProxyUser `json:"users,omitempty"`
	// Forward asks a sign-in service (Authelia, Authentik, oauth2-proxy …) about each request.
	Forward *ForwardAuth `json:"forward,omitempty"`
	// Allow are the networks that may come in; empty: all.
	Allow []netip.Prefix `json:"allow,omitempty"`
	// MaxBodyMiB bounds an upload, PerSecond the requests of one visitor, Timeout the seconds a
	// back end may think; 0: the default.
	MaxBodyMiB int `json:"maxBodyMiB,omitempty"`
	PerSecond  int `json:"perSecond,omitempty"`
	Timeout    int `json:"timeout,omitempty"`

	// Guard is the web application firewall (guard.go): "" off, watch or block. Fine are
	// its exceptions.
	Guard string   `json:"guard,omitempty"`
	Fine  []Exempt `json:"fine,omitempty"`

	// Written is the hash of the configuration as it was written: another one was changed by hand.
	Written string    `json:"written,omitempty"`
	Last    *Answer   `json:"last,omitempty"`
	Changed time.Time `json:"changed,omitzero"`
}

// Backend is one server of what is published.
type Backend struct {
	// Address is a name or an address. With Machine it is filled in from there, and followed.
	Address string `json:"address"`
	Machine string `json:"machine,omitempty"`
	Port    int    `json:"port"`
	TLS     bool   `json:"tls,omitempty"`
}

// Header is one of an answer.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ProxyUser may come in. The password is only in requests, the hash only here.
type ProxyUser struct {
	Name     string `json:"name"`
	Password string `json:"password,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

// ForwardAuth is a sign-in service.
type ForwardAuth struct {
	// URL answers 2xx when the visitor may pass.
	URL string `json:"url"`
	// SignIn is where Nginx sends who may not; Caddy hands on what the service answers.
	SignIn string `json:"signIn,omitempty"`
	// Headers of its answer that the back end gets, like Remote-User.
	Headers []string `json:"headers,omitempty"`
}

var (
	headerRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,60}$`)
	// No quotes, dollars, braces, percent signs or backslashes: they mean something to one of the two.
	valueRE = regexp.MustCompile(`^[A-Za-z0-9 .,;:=/_@*()+?&'-]{1,1000}$`)
	pathRE  = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,200}$`)
	urlRE   = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/=-]*)?(\?[A-Za-z0-9._~/=&-]*)?$`)
	uuidRE  = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	hashRE  = regexp.MustCompile(`^\$(6|2[aby])\$[A-Za-z0-9./$=]{20,150}$`)
)

const acmeRoot = "/var/www/virtomir-acme" // under /var/www, where SELinux lets web servers read

// Check refuses what would not work or could mean something else in a configuration.
func (p *Proxy) Check() error {
	if err := checkServer(p.Server); err != nil {
		return err
	}
	if p.ID != "" && !idRE.MatchString(p.ID) {
		return admin.NotFoundf("there is no such proxy")
	}
	if p.Engine != "nginx" && p.Engine != "caddy" {
		return admin.Invalidf("the proxy is nginx or caddy")
	}
	if len(p.Domains) == 0 || len(p.Domains) > 50 {
		return admin.Invalidf("name the domain")
	}
	for i, d := range p.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		p.Domains[i] = d
		if !domainRE.MatchString(d) || slices.Contains(p.Domains[:i], d) {
			return admin.Invalidf("%q is not a domain, or named twice", d)
		}
		if strings.HasPrefix(d, "*") && p.HTTPS == "auto" {
			return admin.Invalidf("Let's Encrypt gives a certificate for %s only through DNS: use certificate files", d)
		}
	}
	if len(p.Backends) == 0 || len(p.Backends) > 50 {
		return admin.Invalidf("say what is behind the domain")
	}
	for i, b := range p.Backends {
		if b.Machine != "" && !uuidRE.MatchString(b.Machine) {
			return admin.Invalidf("choose the machine")
		}
		if b.Machine == "" || b.Address != "" {
			if err := checkHost(b.Address); err != nil {
				return err
			}
		}
		if err := checkPort(b.Port); err != nil {
			return err
		}
		if b.TLS != p.Backends[0].TLS {
			return admin.Invalidf("the servers behind one domain speak either HTTP or HTTPS, not both")
		}
		if slices.Contains(p.Backends[:i], b) {
			return admin.Invalidf("%s stands there twice", b.hostPort())
		}
	}
	if p.Balance == "" {
		p.Balance = "round"
	}
	if !slices.Contains([]string{"round", "least", "address"}, p.Balance) {
		return admin.Invalidf("requests are shared by round, least or address")
	}
	if p.Health != "" && !pathRE.MatchString(p.Health) {
		return admin.Invalidf("the health check is a path like /healthz")
	}
	switch p.HTTPS {
	case "auto":
		if !emailRE.MatchString(p.Email) {
			return admin.Invalidf("Let's Encrypt wants an e-mail address")
		}
		p.Certificate, p.Key = "", ""
	case "files":
		if !fileRE.MatchString(p.Certificate) || !fileRE.MatchString(p.Key) || strings.Contains(p.Certificate+p.Key, "..") {
			return admin.Invalidf("HTTPS needs the certificate and its key, both as files on the server")
		}
	case "none":
		p.Certificate, p.Key, p.Remember = "", "", false
	default:
		return admin.Invalidf("HTTPS is auto, files or none")
	}
	for _, h := range p.Headers {
		if !headerRE.MatchString(h.Name) || !valueRE.MatchString(h.Value) {
			return admin.Invalidf("the header %q has signs that cannot be passed on", h.Name)
		}
	}
	for i, u := range p.Users {
		if !userRE.MatchString(u.Name) || slices.ContainsFunc(p.Users[:i], func(o ProxyUser) bool { return o.Name == u.Name }) {
			return admin.Invalidf("%q is not a user name of small letters and digits, or named twice", u.Name)
		}
	}
	if len(p.Users) > 0 && p.HTTPS == "none" {
		return admin.Invalidf("passwords are only asked for over HTTPS: without it anybody on the way reads them")
	}
	if f := p.Forward; f != nil {
		if len(p.Users) > 0 {
			return admin.Invalidf("choose either users with passwords or a sign-in service")
		}
		if !isURL(f.URL) || f.SignIn != "" && !isURL(f.SignIn) {
			return admin.Invalidf("the sign-in service has an address like http://127.0.0.1:9091/api/authz/auth-request")
		}
		for _, h := range f.Headers {
			if !headerRE.MatchString(h) {
				return admin.Invalidf("%q is not the name of a header", h)
			}
		}
	}
	if p.MaxBodyMiB < 0 || p.MaxBodyMiB > 1<<20 || p.PerSecond < 0 || p.PerSecond > 100000 || p.Timeout < 0 || p.Timeout > 86400 {
		return admin.Invalidf("a limit is out of range")
	}
	if p.PerSecond > 0 && p.Engine == "caddy" {
		return admin.Invalidf("Caddy cannot limit requests per visitor without a plugin: choose Nginx")
	}
	return p.checkGuard()
}

// isURL takes a web address of signs that mean nothing in a configuration, with a real host.
func isURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || !urlRE.MatchString(s) || checkHost(u.Hostname()) != nil {
		return false
	}
	n, err := strconv.Atoi(u.Port())
	return u.Port() == "" || err == nil && checkPort(n) == nil
}

func (b Backend) hostPort() string { return hostPort(b.Address, b.Port) }

func (p Proxy) scheme() string {
	return map[bool]string{true: "https", false: "http"}[p.Backends[0].TLS]
}

func (p Proxy) secure() bool     { return p.HTTPS != "none" }
func (p Proxy) mark() string     { return "# VirtoMir proxy " + p.ID }
func (p Proxy) certName() string { return "virtomir-" + p.ID }
func (p Proxy) name() string     { return "virtomir-proxy-" + p.ID }

// certificate is where it lies once it is there.
func (p Proxy) certificate() (cert, key string) {
	if p.HTTPS == "files" {
		return p.Certificate, p.Key
	}
	return "/etc/letsencrypt/live/" + p.certName() + "/fullchain.pem", "/etc/letsencrypt/live/" + p.certName() + "/privkey.pem"
}

// ---- Nginx -----------------------------------------------------------------------------------

// Nginx writes a site. Without ready the certificate is not there yet: the site only answers
// Let's Encrypt's question and says 503 to everybody else.
func (p Proxy) Nginx(ready bool) string {
	b := &strings.Builder{}
	line := func(f string, a ...any) { fmt.Fprintf(b, f+"\n", a...) }
	names := strings.Join(p.Domains, " ")
	acme := "    location ^~ /.well-known/acme-challenge/ {\n        root " + acmeRoot + ";\n        default_type text/plain;\n    }\n"
	line("%s", p.mark())
	if !ready {
		line("server {\n    listen 80;\n    listen [::]:80;\n    server_name %s;\n\n%s    location / {\n        return 503;\n    }\n}", names, acme)
		return b.String()
	}
	id := "vm_" + p.ID
	line("upstream %s {", id)
	if m := map[string]string{"least": "least_conn", "address": "ip_hash"}[p.Balance]; m != "" {
		line("    %s;", m)
	}
	for _, x := range p.Backends {
		line("    server %s max_fails=3 fail_timeout=10s;", x.hostPort())
	}
	line("}\nmap $http_upgrade $%s_up {\n    default upgrade;\n    '' close;\n}", id)
	if p.PerSecond > 0 {
		line("limit_req_zone $binary_remote_addr zone=%s:10m rate=%dr/s;", id, p.PerSecond)
	}
	if p.secure() {
		line("server {\n    listen 80;\n    listen [::]:80;\n    server_name %s;\n\n%s    location / {\n        return 301 https://$host$request_uri;\n    }\n}", names, acme)
		cert, key := p.certificate()
		line("server {\n    listen 443 ssl;\n    listen [::]:443 ssl;\n    server_name %s;\n    ssl_certificate %s;\n    ssl_certificate_key %s;\n    ssl_protocols TLSv1.2 TLSv1.3;", names, cert, key)
	} else {
		line("server {\n    listen 80;\n    listen [::]:80;\n    server_name %s;", names)
	}
	size := "0"
	if p.MaxBodyMiB > 0 {
		size = strconv.Itoa(p.MaxBodyMiB) + "m"
	}
	line("    client_max_body_size %s;", size)
	if p.Guard != "" {
		line("    modsecurity on;\n    modsecurity_rules_file /etc/nginx/%s.guard;", p.name())
	}
	if p.Remember {
		line("    add_header Strict-Transport-Security \"max-age=31536000\" always;")
	}
	for _, h := range p.Headers {
		line("    add_header %s \"%s\" always;", h.Name, h.Value)
	}
	for _, a := range p.Allow {
		line("    allow %s;", a)
	}
	if len(p.Allow) > 0 {
		line("    deny all;")
	}
	if len(p.Users) > 0 {
		line("    auth_basic \"Sign in\";\n    auth_basic_user_file /etc/nginx/%s.users;", p.name())
	}
	line("\n    location / {")
	if p.PerSecond > 0 {
		line("        limit_req zone=%s burst=%d nodelay;\n        limit_req_status 429;", id, p.PerSecond*2)
	}
	if f := p.Forward; f != nil {
		line("        auth_request /virtomir-sign-in;")
		for i, h := range f.Headers {
			v := "$" + id + "_auth" + strconv.Itoa(i)
			line("        auth_request_set %s $upstream_http_%s;\n        proxy_set_header %s %s;", v, strings.ToLower(strings.ReplaceAll(h, "-", "_")), h, v)
		}
		if f.SignIn != "" {
			line("        error_page 401 = @virtomir_sign_in;")
		}
	}
	line("        proxy_pass %s://%s;\n        proxy_http_version 1.1;\n        proxy_set_header Host $host;\n        proxy_set_header X-Real-IP $remote_addr;\n        proxy_set_header X-Forwarded-For $remote_addr;\n        proxy_set_header X-Forwarded-Proto $scheme;\n        proxy_set_header X-Forwarded-Host $host;\n        proxy_set_header Upgrade $http_upgrade;\n        proxy_set_header Connection $%s_up;\n        proxy_buffering off;", p.scheme(), id, id)
	if p.scheme() == "https" {
		line("        proxy_ssl_server_name on;\n        proxy_ssl_name $host;")
	}
	line("        proxy_connect_timeout 10s;")
	timeout := p.Timeout
	if timeout == 0 {
		timeout = 3600 // web sockets are silent for long
	}
	line("        proxy_read_timeout %ds;\n        proxy_send_timeout %ds;\n    }", timeout, timeout)
	if f := p.Forward; f != nil {
		line("\n    location = /virtomir-sign-in {\n        internal;\n        proxy_pass %s;\n        proxy_pass_request_body off;\n        proxy_set_header Content-Length \"\";\n        proxy_set_header X-Original-URL $scheme://$host$request_uri;\n        proxy_set_header X-Original-Method $request_method;\n        proxy_set_header X-Forwarded-For $remote_addr;\n        proxy_set_header X-Forwarded-Proto $scheme;\n        proxy_set_header X-Forwarded-Host $host;\n        proxy_set_header X-Forwarded-Uri $request_uri;\n    }", f.URL)
		if f.SignIn != "" {
			sep := map[bool]string{true: "&", false: "?"}[strings.Contains(f.SignIn, "?")]
			line("\n    location @virtomir_sign_in {\n        return 302 %s%srd=$scheme://$host$request_uri;\n    }", f.SignIn, sep)
		}
	}
	line("}")
	return b.String()
}

// nginxFiles is the site and, each after a mark, the files with the passwords and with the
// rules of the firewall.
func (p Proxy) nginxFiles(ready bool) []byte {
	b := &strings.Builder{}
	b.WriteString(p.Nginx(ready))
	if len(p.Users) > 0 {
		b.WriteString("@@users\n")
		for _, u := range p.Users {
			b.WriteString(u.Name + ":" + u.Hash + "\n")
		}
	}
	if p.Guard != "" && ready {
		b.WriteString("@@guard\n" + p.GuardRules())
	}
	return []byte(b.String())
}

// ---- Caddy -----------------------------------------------------------------------------------

// Caddy writes a site; it gets its certificates by itself.
func (p Proxy) Caddy() string {
	b := &strings.Builder{}
	line := func(f string, a ...any) { fmt.Fprintf(b, f+"\n", a...) }
	names := slices.Clone(p.Domains)
	if !p.secure() {
		for i := range names {
			names[i] = "http://" + names[i]
		}
	}
	line("%s\n%s {", p.mark(), strings.Join(names, ", "))
	switch p.HTTPS {
	case "auto":
		line("\ttls %s", p.Email)
	case "files":
		line("\ttls %s %s", p.Certificate, p.Key)
	}
	if len(p.Allow) > 0 {
		line("\t@others not remote_ip %s\n\tabort @others", strings.Join(texts(p.Allow), " "))
	}
	if p.MaxBodyMiB > 0 {
		line("\trequest_body {\n\t\tmax_size %dMiB\n\t}", p.MaxBodyMiB)
	}
	if p.Remember || len(p.Headers) > 0 {
		line("\theader {")
		if p.Remember {
			line("\t\tStrict-Transport-Security \"max-age=31536000\"")
		}
		for _, h := range p.Headers {
			line("\t\t%s \"%s\"", h.Name, h.Value)
		}
		line("\t}")
	}
	if len(p.Users) > 0 {
		line("\tbasic_auth {")
		for _, u := range p.Users {
			line("\t\t%s %s", u.Name, u.Hash)
		}
		line("\t}")
	}
	if f := p.Forward; f != nil {
		u, _ := url.Parse(f.URL) // checked
		line("\tforward_auth %s://%s {\n\t\turi %s", u.Scheme, u.Host, u.RequestURI())
		if len(f.Headers) > 0 {
			line("\t\tcopy_headers %s", strings.Join(f.Headers, " "))
		}
		line("\t}")
	}
	to := []string{}
	for _, x := range p.Backends {
		to = append(to, p.scheme()+"://"+x.hostPort())
	}
	line("\treverse_proxy %s {\n\t\tlb_policy %s\n\t\tfail_duration 10s\n\t\tmax_fails 3", strings.Join(to, " "), map[string]string{"round": "round_robin", "least": "least_conn", "address": "ip_hash"}[p.Balance])
	if len(to) > 1 {
		line("\t\tlb_try_duration 5s")
	}
	if p.Health != "" {
		line("\t\thealth_uri %s\n\t\thealth_interval 10s", p.Health)
	}
	if p.scheme() == "https" {
		line("\t\theader_up Host {host}")
	}
	line("\t\theader_up X-Real-IP {remote_host}")
	if p.Timeout > 0 || p.scheme() == "https" {
		line("\t\ttransport http {")
		if p.Timeout > 0 {
			line("\t\t\tresponse_header_timeout %ds", p.Timeout)
		}
		if p.scheme() == "https" { // as Nginx does: encrypted, but the back end does not prove itself
			line("\t\t\ttls_insecure_skip_verify")
		}
		line("\t\t}")
	}
	line("\t}\n}")
	return b.String()
}

// ---- On the server ---------------------------------------------------------------------------

// sureScript begins what replaces a configuration: the old state is set aside and comes back
// when the tool itself does not take the new one. $1 is the hash of what was written last:
// another file was changed by hand, and is left alone unless $2 is "force".
const sureScript = `umask 022; keep=$(mktemp -d) || exit 1; trap 'rm -rf "$keep"' EXIT
byhand() { [ "$2" = force ] || [ ! -e "$3" ] || { [ -n "$1" ] && [ "$(sha256sum <"$3" | cut -d' ' -f1)" = "$1" ]; } || { echo "$3 was changed by hand since. Look at it, or replace it." >&2; exit 45; }; }
save() { i=0; for x; do i=$((i+1)); [ ! -e "$x" ] || cp -p "$x" "$keep/$i"; done; }
back() { i=0; for x; do i=$((i+1)); if [ -e "$keep/$i" ]; then cp -p "$keep/$i" "$x"; else rm -f "$x"; fi; done; }
label() { ! command -v restorecon >/dev/null 2>&1 || restorecon "$@" >/dev/null 2>&1; true; }
reach() { if command -v setsebool >/dev/null 2>&1 && [ "$(getenforce 2>/dev/null)" = Enforcing ]; then setsebool -P "$1" 1; fi; true; }
up() { systemctl enable "$1" >/dev/null 2>&1; systemctl reload-or-restart "$1" && sleep 1 && systemctl is-active -q "$1"; }
`

// nginxScript: $3 name, $4 "off" to take the site away.
const nginxScript = sureScript + admin.SiteDirs + `f="$a/$3$x"; u=/etc/nginx/$3.users; g=/etc/nginx/$3.guard; j=` + guardLog + `${3#virtomir-proxy-}.json; l=; [ -z "$e" ] || l="$e/$3"
byhand "$1" "$2" "$f"; save "$f" "$u" "$g"; had=; [ -z "$l" ] || [ ! -e "$l" ] || had=1
undo() { back "$f" "$u" "$g"; [ -z "$l" ] || if [ -n "$had" ]; then [ -e "$l" ] || ln -s "$f" "$l"; else rm -f "$l"; fi; }
if [ "$4" = off ]; then rm -f "$f" "$u" "$g" "$j"; [ -z "$l" ] || rm -f "$l"
else
  mkdir -p ` + acmeRoot + `; awk -v f="$keep/site" -v u="$keep/users" -v g="$keep/guard" '$0=="@@users"{f=u;next}$0=="@@guard"{f=g;next}{print >f}' && cat "$keep/site" >"$f" || { undo; exit 1; }
  if [ -s "$keep/users" ]; then ( umask 077; cat "$keep/users" >"$u" ); w=$(sed -n 's/^[ \t]*user[ \t][ \t]*\([^ ;]*\).*/\1/p' /etc/nginx/nginx.conf | head -1); chgrp "$(id -gn "${w:-nginx}" 2>/dev/null || echo root)" "$u"; chmod 640 "$u"; else rm -f "$u"; fi
  if [ -s "$keep/guard" ]; then
    s=/etc/modsecurity/crs/crs-setup.conf; r=/usr/share/modsecurity-crs/rules
    [ -d $r ] || { s=/etc/httpd/modsecurity.d/crs-setup.conf; r=/usr/share/mod_modsecurity_crs/rules; }
    sed -e "s#@setup@#$s#" -e "s#@rules@#$r#" "$keep/guard" >"$g"
    [ ! -d /etc/logrotate.d ] || printf '%s\n' "` + guardLog + `*.json {" '  size 20M' '  rotate 2' '  copytruncate' '  compress' '  missingok' '  notifempty' '}' >/etc/logrotate.d/virtomir-guard
  else rm -f "$g" "$j"; fi
  [ -z "$l" ] || [ -e "$l" ] || ln -s "$f" "$l"; label -R "$f" "$g" ` + acmeRoot + `; reach httpd_can_network_connect
fi
if ! why=$(nginx -t 2>&1); then undo; echo "Not changed. Nginx says:" >&2; echo "$why" | tail -4 >&2; exit 1; fi
if [ "$4" != off ] && ! nginx -T 2>/dev/null | grep -qxF "# configuration file ${l:-$f}:"; then undo; echo "Not changed: nginx.conf does not read the files in $a." >&2; exit 1; fi
up nginx || { undo; systemctl restart nginx; echo "Nginx did not start with it, so the old state is back." >&2; exit 1; }`

const caddyScript = sureScript + `command -v caddy >/dev/null || { echo "Caddy is not installed on this server." >&2; exit 1; }
m=/etc/caddy/Caddyfile; d=/etc/caddy/virtomir.d; f=$d/$3.caddy; mkdir -p "$d"; touch "$m"
byhand "$1" "$2" "$f"; save "$m" "$f"; undo() { back "$m" "$f"; }
if [ "$4" = off ]; then rm -f "$f"; else cat >"$f"; chgrp caddy "$f" 2>/dev/null; chmod 640 "$f"; fi
grep -qxF "import $d/*.caddy" "$m" || printf '\nimport %s/*.caddy\n' "$d" >>"$m"; label "$f"; reach httpd_can_network_connect
if ! why=$(caddy validate --config "$m" --adapter caddyfile 2>&1); then undo; echo "Not changed. Caddy says:" >&2; echo "$why" | tail -4 >&2; exit 1; fi
up caddy || { undo; systemctl restart caddy; echo "Caddy did not start with it, so the old state is back." >&2; exit 1; }`

// certbotScript gets one certificate: $1 its name, $2 e-mail, then the domains. Renewing it is
// the work of certbot's own timer.
const certbotScript = `command -v certbot >/dev/null || { echo "Certbot is not installed on this server." >&2; exit 1; }
n=$1; mail=$2; shift 2; ds=; for d; do ds="$ds -d $d"; done
if [ -d /run/systemd/system ]; then h="systemctl reload nginx"; else h="rc-service nginx reload"; fi
certbot certonly -n --agree-tos -m "$mail" --cert-name "$n" --renew-with-new-domains --keep-until-expiring --webroot -w ` + acmeRoot + ` $ds --deploy-hook "$h" >&2 || exit 1
for t in certbot.timer certbot-renew.timer; do systemctl enable --now $t >/dev/null 2>&1; done; true`

// resolve fills in where machines are now.
func (m *Manager) resolve(bs []Backend) error {
	for i := range bs {
		b := &bs[i]
		if b.Machine == "" {
			continue
		}
		if m.o.MachineAddress == nil {
			return admin.Refusedf("the addresses of machines are not known here")
		}
		a, err := m.o.MachineAddress(b.Machine)
		if err == nil {
			err = checkHost(a)
		}
		if err != nil {
			if b.Address != "" {
				continue // it is off right now: the last address stays
			}
			return admin.Refusedf("the address of the machine is not known; start it, or enter the address: %v", err)
		}
		b.Address = a
	}
	return nil
}

// secrets hashes new passwords and takes the old hashes for those that stay.
func (m *Manager) secrets(us []ProxyUser, old []ProxyUser, engine string) error {
	for i := range us {
		u := &us[i]
		u.Hash = ""
		switch {
		case u.Password == "":
			j := slices.IndexFunc(old, func(o ProxyUser) bool { return o.Name == u.Name })
			if j < 0 || !hashRE.MatchString(old[j].Hash) {
				return admin.Invalidf("set a password for %s", u.Name)
			}
			u.Hash = old[j].Hash
		case len(u.Password) < 8 || len(u.Password) > 72 || strings.ContainsAny(u.Password, "\r\n\x00"):
			return admin.Invalidf("a password has 8 to 72 characters")
		case engine == "caddy":
			h, err := bcrypt.GenerateFromPassword([]byte(u.Password), 10)
			if err != nil {
				return err
			}
			u.Hash = string(h)
		case m.o.Hash == nil:
			return admin.Refusedf("passwords cannot be made here")
		default:
			h, err := m.o.Hash(u.Password)
			if err != nil {
				return err
			}
			u.Hash = h
		}
		u.Password = ""
	}
	return nil
}

// PreviewProxy is the configuration a proxy would get, with nothing asked or changed.
func (m *Manager) PreviewProxy(p Proxy) (string, error) {
	if err := p.Check(); err != nil {
		return "", err
	}
	if p.ID == "" {
		p.ID = "00000000"
	}
	if err := m.resolve(p.Backends); err != nil {
		return "", err
	}
	for i := range p.Users {
		p.Users[i].Hash = "(hash)"
	}
	if p.Engine == "caddy" {
		return p.Caddy(), nil
	}
	return p.Nginx(true), nil
}

func (m *Manager) proxy(id string) (Proxy, error) {
	st := m.State()
	i := slices.IndexFunc(st.Proxies, func(p Proxy) bool { return p.ID == id })
	if i < 0 {
		return Proxy{}, admin.NotFoundf("there is no such proxy")
	}
	return st.Proxies[i], nil
}

// SaveProxy makes a proxy, or changes one. force replaces a configuration that somebody
// changed by hand.
func (m *Manager) SaveProxy(ctx context.Context, p Proxy, force bool, w io.Writer) (Proxy, error) {
	if err := p.Check(); err != nil {
		return p, err
	}
	end, err := m.begin()
	if err != nil {
		return p, err
	}
	defer end()
	var old *Proxy
	p.Written, p.Last = "", nil
	var was []ProxyUser
	if p.ID == "" {
		p.ID = newID()
	} else {
		o, err := m.proxy(p.ID)
		if err != nil {
			return p, err
		}
		if o.Server != p.Server || o.Engine != p.Engine {
			return p, admin.Invalidf("a proxy stays on its server and with its program: make a new one there")
		}
		old, was, p.Written = &o, o.Users, o.Written
	}
	for _, o := range m.State().Proxies {
		if o.Server != p.Server || o.ID == p.ID {
			continue
		}
		if o.Engine != p.Engine {
			return p, admin.Refusedf("%s publishes with %s already, and both want the ports 80 and 443", m.o.Servers.Name(p.Server), o.Engine)
		}
		for _, d := range p.Domains {
			if slices.Contains(o.Domains, d) {
				return p, admin.Refusedf("%s is published there already", d)
			}
		}
	}
	if err := m.secrets(p.Users, was, p.Engine); err != nil {
		return p, err
	}
	if err := m.resolve(p.Backends); err != nil {
		return p, err
	}
	h, err := m.host(p.Server)
	if err != nil {
		return p, err
	}
	if err := m.portsFree(ctx, h, p); err != nil {
		return p, err
	}
	need := []string{p.Engine}
	if p.HTTPS == "auto" && p.Engine == "nginx" {
		need = append(need, "certbot")
	}
	for _, s := range need {
		if err := ensure(ctx, h, s, func() error {
			say(w, "Installing %s…", s)
			return admin.Install(ctx, h, s, w)
		}); err != nil {
			return p, err
		}
	}
	if p.Guard != "" {
		if err := m.ensureGuard(ctx, h, w); err != nil {
			return p, err
		}
	}
	say(w, "Letting web traffic in…")
	if _, err := m.safely(ctx, w, []change{{server: p.Server, risky: admin.Risky{What: "Web ports", Firewall: true}, apply: `openport 80/tcp 443/tcp`}}); err != nil {
		return p, err
	}
	p.Changed = m.now().UTC()
	if err := m.writeProxy(ctx, h, &p, old, force, w); err != nil {
		return p, err
	}
	// Saved before the test: the site is there, whatever it answers.
	if err := m.putProxy(p); err != nil {
		return p, err
	}
	say(w, "Asking for %s…", p.Domains[0])
	a := m.ask(ctx, h, p)
	p.Last = &a
	say(w, "%s", a)
	return p, m.putProxy(p)
}

func (m *Manager) putProxy(p Proxy) error {
	return m.update(func(s *State) {
		if i := slices.IndexFunc(s.Proxies, func(o Proxy) bool { return o.ID == p.ID }); i >= 0 {
			s.Proxies[i] = p
		} else {
			s.Proxies = append(s.Proxies, p)
		}
	})
}

// portsFree: another program at 80 or 443 would leave the proxy without its ports.
func (m *Manager) portsFree(ctx context.Context, h admin.Host, p Proxy) error {
	out, err := admin.Script(ctx, h, nil, `ss -Htlnp 2>/dev/null | awk '$4~/:(80|443)$/{print $6}' | sed -n 's/^users:(("\([^"]*\)".*/\1/p' | sort -u; true`)
	if err != nil {
		return err
	}
	for _, by := range strings.Fields(string(out)) {
		if by != p.Engine {
			return admin.Refusedf("%s answers at port 80 or 443 of this server already: stop it first, or publish on another server", by)
		}
	}
	return nil
}

func forced(b bool) string { return map[bool]string{true: "force"}[b] }

func (m *Manager) writeProxy(ctx context.Context, h admin.Host, p, old *Proxy, force bool, w io.Writer) error {
	if p.Engine == "caddy" {
		text := p.Caddy()
		if _, err := admin.Script(ctx, h, []byte(text), caddyScript, p.Written, forced(force), p.name(), ""); err != nil {
			return err
		}
		p.Written = sum(text)
		return nil
	}
	put := func(x Proxy, ready, force bool) error {
		if _, err := admin.Script(ctx, h, x.nginxFiles(ready), nginxScript, p.Written, forced(force), p.name(), ""); err != nil {
			return err
		}
		p.Written = sum(x.Nginx(ready))
		return nil
	}
	if p.HTTPS == "auto" {
		first := old == nil
		if first {
			if err := put(*p, false, force); err != nil {
				return err
			}
		} else if old.HTTPS == "none" {
			// Its site of port 80 hands everything on: Let's Encrypt's question has to be answered here.
			if err := put(*p, false, force); err != nil {
				return err
			}
		}
		say(w, "Getting a certificate from Let's Encrypt…")
		if _, err := admin.Script(ctx, h, nil, certbotScript, append([]string{p.certName(), p.Email}, p.Domains...)...); err != nil {
			// What was there before comes back; a new site goes away again.
			ctx = context.WithoutCancel(ctx)
			if first {
				_, uerr := admin.Script(ctx, h, nil, nginxScript, "", "force", p.name(), "off")
				m.warn("take the unfinished site away", uerr)
			} else if old.HTTPS == "none" {
				m.warn("put the site back", put(*old, true, true))
			}
			return admin.Refusedf("no certificate: %s must lead to this server, and port 80 be open from the Internet. %v", strings.Join(p.Domains, ", "), err)
		}
	}
	return put(*p, true, force)
}

// DeleteProxy takes a site away, and its certificate.
func (m *Manager) DeleteProxy(ctx context.Context, id string, force bool) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	p, err := m.proxy(id)
	if err != nil {
		return err
	}
	h, err := m.host(p.Server)
	if err != nil {
		return err
	}
	script := map[string]string{"nginx": nginxScript, "caddy": caddyScript}[p.Engine]
	if _, err := admin.Script(ctx, h, nil, script, p.Written, forced(force), p.name(), "off"); err != nil {
		return err
	}
	if p.HTTPS == "auto" && p.Engine == "nginx" {
		_, err := admin.Script(ctx, h, nil, `! command -v certbot >/dev/null || certbot delete -n --cert-name "$1" >&2`, p.certName())
		m.warn("delete the certificate of "+p.Domains[0], err)
	}
	return m.update(func(s *State) {
		s.Proxies = slices.DeleteFunc(s.Proxies, func(o Proxy) bool { return o.ID == id })
	})
}

// follow writes the proxies again whose machines have another address now.
func (m *Manager) follow(ctx context.Context) {
	for _, p := range m.State().Proxies {
		next := clone(p)
		if m.resolve(next.Backends) != nil || slices.Equal(next.Backends, p.Backends) {
			continue
		}
		h, err := m.host(p.Server)
		if err == nil {
			err = m.writeProxy(ctx, h, &next, &p, false, io.Discard)
		}
		if err == nil {
			err = m.putProxy(next)
		}
		m.warn("the proxy for "+p.Domains[0]+" follows its machine", err)
	}
}

// ---- A test call -----------------------------------------------------------------------------

// Answer is what a test call brought.
type Answer struct {
	At     time.Time `json:"at"`
	Status int       `json:"status"`
	Millis int       `json:"millis"`
	Error  string    `json:"error,omitempty"`
	// Leads: the domain's DNS brings visitors to an address of this server; nil: not known,
	// as behind NAT.
	Leads *bool `json:"leads,omitempty"`
}

func (a Answer) String() string {
	switch {
	case a.Error != "":
		return "No answer: " + a.Error
	case a.Status == 502 || a.Status == 503 || a.Status == 504:
		return fmt.Sprintf("The proxy answers, but nothing behind it does (%d).", a.Status)
	}
	return fmt.Sprintf("It answers with %d after %d ms.", a.Status, a.Millis)
}

// askScript calls the site on the server itself, whatever the DNS says.
const askScript = `command -v curl >/dev/null 2>&1 || { echo "curl is not installed on this server, so nothing was tried." >&2; exit 1; }
i=0; while :; do o=$(curl -sS -k -o /dev/null -m 20 --noproxy '*' --resolve "$1:$2:127.0.0.1" -w '%{http_code} %{time_total}' "$3://$1/" 2>&1); r=$?
[ $r != 0 ] && [ $i -lt "$4" ] || break; i=$((i+1)); sleep 3; done; echo "$o"; exit $r`

func (m *Manager) ask(ctx context.Context, h admin.Host, p Proxy) Answer {
	a := Answer{At: m.now().UTC()}
	port, scheme, tries := "80", "http", "1"
	if p.secure() {
		port, scheme = "443", "https"
		if p.Engine == "caddy" && p.HTTPS == "auto" {
			tries = "6" // the certificate comes first
		}
	}
	name := strings.Replace(p.Domains[0], "*", "test", 1)
	out, err := admin.Script(ctx, h, nil, askScript, name, port, scheme, tries)
	if err != nil {
		a.Error = err.Error()
		return a
	}
	code, sec, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	a.Status, _ = strconv.Atoi(code)
	s, _ := strconv.ParseFloat(sec, 64)
	a.Millis = int(s * 1000)
	if f, err := m.Look(ctx, p.Server); err == nil && !f.Private {
		if ips, err := (&net.Resolver{}).LookupHost(ctx, name); err == nil {
			yes := slices.ContainsFunc(ips, func(ip string) bool { return slices.Contains(f.Addresses, ip) })
			a.Leads = &yes
		}
	}
	return a
}

// TestProxy calls a site now.
func (m *Manager) TestProxy(ctx context.Context, id string) (Answer, error) {
	p, err := m.proxy(id)
	if err != nil {
		return Answer{}, err
	}
	h, err := m.host(p.Server)
	if err != nil {
		return Answer{}, err
	}
	a := m.ask(ctx, h, p)
	return a, m.update(func(s *State) {
		for j := range s.Proxies {
			if s.Proxies[j].ID == id {
				s.Proxies[j].Last = &a
			}
		}
	})
}

// Public is a proxy without the hashes, for the UI.
func (p Proxy) Public() Proxy {
	p.Users = slices.Clone(p.Users)
	for i := range p.Users {
		p.Users[i].Hash = ""
	}
	return p
}
