package connect

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// The web application firewall of a published site: ModSecurity in Nginx with the OWASP Core
// Rule Set, both from the packages of the server's distribution. It either only writes down
// what looks like an attack, or stops it too.

// Exempt is a rule that does not count, on one path or ("") everywhere.
type Exempt struct {
	Rule int    `json:"rule"`
	Path string `json:"path,omitempty"`
}

const (
	guardWatch = "watch"
	guardBlock = "block"
	// guardLog has no .log in its name: Nginx's own log rotation would move it away, and
	// ModSecurity goes on writing into the moved one.
	guardLog  = "/var/log/nginx/virtomir-guard-"
	guardTail = 3 << 20
)

// exemptPathRE takes what means nothing in a rule.
var exemptPathRE = regexp.MustCompile(`^/[A-Za-z0-9._~/@:+,-]{0,300}$`)

func (p *Proxy) checkGuard() error {
	if p.Guard == "" {
		p.Fine = nil
		return nil
	}
	if p.Guard != guardWatch && p.Guard != guardBlock {
		return admin.Invalidf("the web application firewall is off, watch or block")
	}
	if p.Engine != "nginx" {
		return admin.Invalidf("Caddy has no web application firewall without a plugin: choose Nginx")
	}
	if len(p.Fine) > 500 {
		return admin.Invalidf("that is too many exceptions: turn the firewall off for this site instead")
	}
	for i, x := range p.Fine {
		if x.Rule < 1000 || x.Rule > 9_999_999 || x.Path != "" && !exemptPathRE.MatchString(x.Path) {
			return admin.Invalidf("an exception names a rule like 942100, and a path like /search or none")
		}
		if x.Rule/1000 == 949 || x.Rule/1000 == 901 || x.Rule/1000 == 959 {
			return admin.Invalidf("rule %d adds up what the others found: make an exception for one of those", x.Rule)
		}
		if slices.Contains(p.Fine[:i], x) {
			return admin.Invalidf("rule %d is excepted twice", x.Rule)
		}
	}
	return nil
}

// GuardRules is what ModSecurity reads for this site. The script puts the folders of the
// distribution in for @setup@ and @rules@.
func (p Proxy) GuardRules() string {
	b := &strings.Builder{}
	line := func(f string, a ...any) { fmt.Fprintf(b, f+"\n", a...) }
	line("%s: what looks like an attack", p.mark())
	line("SecRuleEngine %s", map[string]string{guardWatch: "DetectionOnly", guardBlock: "On"}[p.Guard])
	// Only the first 12 MiB of an upload are looked at, and answers never: they stream.
	line("SecRequestBodyAccess On\nSecRequestBodyLimit 12582912\nSecRequestBodyLimitAction ProcessPartial\nSecResponseBodyAccess Off")
	// No headers and bodies in the log: they have passwords and sessions in them.
	line("SecAuditEngine RelevantOnly\nSecAuditLogParts AHZ\nSecAuditLogType Serial\nSecAuditLogFormat JSON\nSecAuditLog %s%s.json", guardLog, p.ID)
	line(`SecRule REQUEST_HEADERS:Content-Type "@rx ^(?:application(?:/soap\+|/)|text/)xml" "id:9100001,phase:1,t:none,t:lowercase,pass,nolog,ctl:requestBodyProcessor=XML"`)
	line(`SecRule REQUEST_HEADERS:Content-Type "@rx ^application/(?:[a-z0-9.-]+\+)?json" "id:9100002,phase:1,t:none,t:lowercase,pass,nolog,ctl:requestBodyProcessor=JSON"`)
	line("Include @setup@")
	line(`SecAction "id:9100003,phase:1,pass,t:none,nolog,setvar:'tx.allowed_methods=GET HEAD POST OPTIONS PUT PATCH DELETE'"`)
	for i, x := range p.Fine {
		if x.Path != "" {
			line(`SecRule REQUEST_FILENAME "@streq %s" "id:%d,phase:1,pass,t:none,nolog,ctl:ruleRemoveById=%d"`, x.Path, 9100100+i, x.Rule)
		}
	}
	line("Include @rules@/*.conf")
	for _, x := range p.Fine {
		if x.Path == "" {
			line("SecRuleRemoveById %d", x.Rule)
		}
	}
	return b.String()
}

// guardScript says what is still to be installed: "ok", "apt", "dnf" or "none".
const guardScript = `m=; for f in /usr/lib/nginx/modules /usr/lib64/nginx/modules; do [ ! -e $f/ngx_http_modsecurity_module.so ] || m=1; done
r=; for f in /usr/share/modsecurity-crs/rules /usr/share/mod_modsecurity_crs/rules; do [ ! -d $f ] || r=1; done
if [ -n "$m$r" ] && [ "$m$r" = 11 ]; then echo ok; elif command -v apt-get >/dev/null; then echo apt; elif command -v dnf >/dev/null; then echo dnf; else echo none; fi`

func (m *Manager) ensureGuard(ctx context.Context, h admin.Host, w io.Writer) error {
	out, err := admin.Script(ctx, h, nil, guardScript)
	if err != nil {
		return err
	}
	var names []string
	switch strings.TrimSpace(string(out)) {
	case "ok":
		return nil
	case "apt":
		names = []string{"libnginx-mod-http-modsecurity", "modsecurity-crs"}
	case "dnf":
		names = []string{"nginx-mod-modsecurity", "mod_security_crs"}
	default:
		return admin.Refusedf("this server's distribution has no packages of ModSecurity for Nginx: Debian, Ubuntu, Fedora and Red Hat systems with EPEL do")
	}
	say(w, "Installing the web application firewall…")
	return admin.PackageJob(ctx, h, "install", names, w)
}

// Catch is a rule that found something.
type Catch struct {
	Rule int    `json:"rule"`
	What string `json:"what"`
	// Times it matched, and how many of those requests were over the limit: stopped, or
	// while it only watches, such that they would have been.
	Times   int       `json:"times"`
	Stopped int       `json:"stopped"`
	Last    time.Time `json:"last"`
	// Paths and From are the first few of each, Example what it found last.
	Paths   []string `json:"paths"`
	From    []string `json:"from"`
	Example string   `json:"example"`
}

// Caught is what the firewall of a site has found lately.
type Caught struct {
	Mode     string    `json:"mode"`
	Requests int       `json:"requests"` // with a finding
	Stopped  int       `json:"stopped"`
	Since    time.Time `json:"since,omitzero"`
	Catches  []Catch   `json:"catches"`
}

// CaughtBy reads what the firewall of a site has written down.
func (m *Manager) CaughtBy(ctx context.Context, id string) (Caught, error) {
	p, err := m.proxy(id)
	if err != nil {
		return Caught{}, err
	}
	if p.Guard == "" {
		return Caught{}, admin.Refusedf("this site has no web application firewall")
	}
	h, err := m.host(p.Server)
	if err != nil {
		return Caught{}, err
	}
	out, err := admin.Script(ctx, h, nil, `date +%z; [ ! -f "$1" ] || tail -c "$2" -- "$1"`, guardLog+p.ID+".json", strconv.Itoa(guardTail))
	if err != nil {
		return Caught{}, err
	}
	zone, log, _ := bytes.Cut(out, []byte("\n"))
	c := readCaught(log, string(bytes.TrimSpace(zone)))
	c.Mode = p.Guard
	return c, nil
}

// readCaught reads ModSecurity's JSON log; zone is the server's, like +0300.
func readCaught(log []byte, zone string) Caught {
	c := Caught{Catches: []Catch{}}
	at := time.UTC
	if t, err := time.Parse("-0700", zone); err == nil {
		at = t.Location()
	}
	found := map[int]*Catch{}
	in := bufio.NewScanner(bytes.NewReader(log))
	in.Buffer(nil, guardTail+1)
	for in.Scan() {
		var l struct {
			Transaction struct {
				Client  string `json:"client_ip"`
				Time    string `json:"time_stamp"`
				Request struct {
					URI string `json:"uri"`
				} `json:"request"`
				Messages []struct {
					Message string `json:"message"`
					Details struct {
						Rule string `json:"ruleId"`
						Data string `json:"data"`
					} `json:"details"`
				} `json:"messages"`
			} `json:"transaction"`
		}
		if json.Unmarshal(in.Bytes(), &l) != nil { // the first line may be half a one
			continue
		}
		t := l.Transaction
		when, _ := time.ParseInLocation(time.ANSIC, t.Time, at)
		when = when.UTC()
		path, _, _ := strings.Cut(t.Request.URI, "?")
		over := false
		for _, x := range t.Messages {
			over = over || x.Details.Rule == "949110"
		}
		seen := map[int]bool{}
		for _, x := range t.Messages {
			n, _ := strconv.Atoi(x.Details.Rule)
			if k := n / 1000; n == 0 || seen[n] || k == 949 || k == 959 || k == 980 {
				continue
			}
			seen[n] = true
			e := found[n]
			if e == nil {
				e = &Catch{Rule: n, Paths: []string{}, From: []string{}}
				found[n] = e
			}
			e.What, e.Example, e.Last = x.Message, short(x.Details.Data), when
			e.Times++
			if over {
				e.Stopped++
			}
			for _, a := range []struct {
				to *[]string
				s  string
			}{{&e.Paths, short(path)}, {&e.From, t.Client}} {
				if len(*a.to) < 5 && !slices.Contains(*a.to, a.s) {
					*a.to = append(*a.to, a.s)
				}
			}
		}
		if len(seen) == 0 && !over {
			continue
		}
		if c.Requests++; c.Since.IsZero() {
			c.Since = when
		}
		if over {
			c.Stopped++
		}
	}
	for _, e := range found {
		c.Catches = append(c.Catches, *e)
	}
	slices.SortFunc(c.Catches, func(a, b Catch) int {
		return cmp.Or(cmp.Compare(b.Stopped, a.Stopped), cmp.Compare(b.Times, a.Times), cmp.Compare(a.Rule, b.Rule))
	})
	return c
}

func short(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}
