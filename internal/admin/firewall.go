package admin

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Firewall is what the server lets in.
type Firewall struct {
	// Tool that keeps the rules: firewalld, ufw, nftables (a file, edited as text) or empty.
	Tool    string         `json:"tool"`
	Active  bool           `json:"active"`
	Default string         `json:"default,omitempty"` // of what comes in: deny, allow
	Zone    string         `json:"zone,omitempty"`    // firewalld: the one that counts
	Rules   []FirewallRule `json:"rules"`
	// Raw is the whole rule set as the kernel has it.
	Raw string `json:"raw"`
	// SSH is the port the server is reached by; it is let in before a firewall is turned on.
	SSH int `json:"ssh"`
}

// FirewallRule lets something in, or keeps it out.
type FirewallRule struct {
	ID     string `json:"id,omitempty"`
	Allow  bool   `json:"allow"`
	Port   string `json:"port,omitempty"` // 80, 8000-8010; empty with a service or a source alone
	Proto  string `json:"proto,omitempty"`
	Name   string `json:"service,omitempty"` // firewalld's name for a set of ports
	Source string `json:"source,omitempty"`  // an address or a network; empty: everybody
	Text   string `json:"text,omitempty"`    // as the tool prints it, for what does not fit the fields
}

const sshPortScript = `sshport() { p=$( { "$(command -v sshd)" -T 2>/dev/null; } | awk 'tolower($1)=="port"{print $2;exit}'); echo "${p:-22}"; }
fwtool() { if command -v firewall-cmd >/dev/null 2>&1; then echo firewalld; elif command -v ufw >/dev/null 2>&1; then echo ufw; elif command -v nft >/dev/null 2>&1; then echo nftables; fi; }
`

// FirewallOf reads the firewall.
func FirewallOf(ctx context.Context, h Host) (Firewall, error) {
	out, err := sh(ctx, h, sshPortScript+`t=$(fwtool); echo @@tool; echo "$t"; echo @@ssh; sshport
case $t in
firewalld) echo @@active; if systemctl is-active -q firewalld; then echo running; f() { firewall-cmd "$@" 2>/dev/null; }; l="--permanent"; else f() { firewall-offline-cmd "$@" 2>/dev/null; }; l=; fi # asking a stopped one takes minutes
  echo @@zone; f --get-default-zone; echo @@services; f $l --list-services; echo @@fwports; f $l --list-ports; echo @@rich; f $l --list-rich-rules; echo @@sources; f $l --list-sources ;;
ufw) echo @@ufw; ufw status verbose 2>/dev/null; echo @@added; ufw show added 2>/dev/null ;;
nftables) echo @@active; [ -n "$(nft list ruleset 2>/dev/null)" ] && systemctl is-active nftables 2>/dev/null ;;
esac
echo @@raw; { nft list ruleset 2>/dev/null || iptables-save 2>/dev/null; } | head -c 200000; true`)
	if err != nil {
		return Firewall{}, err
	}
	return parseFirewall(out), nil
}

var richRE = regexp.MustCompile(`^rule(?: family="\w+")?(?: source address="([^"]+)")?(?: port port="([\d-]+)" protocol="(\w+)")?(?: service name="([^"]+)")? (accept|drop|reject)$`)

func parseFirewall(out []byte) Firewall {
	s := sections(out)
	f := Firewall{Tool: strings.TrimSpace(s["tool"]), Rules: []FirewallRule{}, Raw: strings.TrimSpace(s["raw"])}
	f.SSH, _ = strconv.Atoi(strings.TrimSpace(s["ssh"]))
	switch f.Tool {
	case "firewalld":
		f.Active, f.Zone, f.Default = strings.TrimSpace(s["active"]) == "running", strings.TrimSpace(s["zone"]), "deny"
		if f.Zone == "trusted" {
			f.Default = "allow"
		}
		for _, n := range strings.Fields(s["services"]) {
			f.Rules = append(f.Rules, FirewallRule{ID: "service " + n, Allow: true, Name: n})
		}
		for _, p := range strings.Fields(s["fwports"]) {
			port, proto, _ := strings.Cut(p, "/")
			f.Rules = append(f.Rules, FirewallRule{ID: "port " + p, Allow: true, Port: port, Proto: proto})
		}
		for _, r := range lines(s["rich"]) {
			x := FirewallRule{ID: "rich " + r, Text: r}
			if m := richRE.FindStringSubmatch(r); m != nil {
				x.Source, x.Port, x.Proto, x.Name, x.Allow, x.Text = m[1], m[2], m[3], m[4], m[5] == "accept", ""
			}
			f.Rules = append(f.Rules, x)
		}
		for _, p := range strings.Fields(s["sources"]) {
			f.Rules = append(f.Rules, FirewallRule{ID: "source " + p, Allow: true, Source: p})
		}
	case "ufw":
		f.Active = strings.Contains(s["ufw"], "Status: active")
		if strings.Contains(s["ufw"], "allow (incoming)") {
			f.Default = "allow"
		} else {
			f.Default = "deny"
		}
		for _, l := range lines(s["added"]) {
			args, ok := strings.CutPrefix(l, "ufw ")
			if !ok {
				continue
			}
			f.Rules = append(f.Rules, parseUFW(args))
		}
	case "nftables":
		f.Active = strings.TrimSpace(s["active"]) == "active"
	}
	return f
}

// parseUFW reads a rule as "ufw show added" prints it, the way it is typed.
func parseUFW(args string) FirewallRule {
	r := FirewallRule{ID: args, Text: args}
	w := strings.Fields(args)
	x := r
	x.Text = ""
	if len(w) < 2 {
		return r
	}
	switch w[0] {
	case "allow", "limit":
		x.Allow = true
	case "deny", "reject":
	default:
		return r
	}
	if w = w[1:]; w[0] == "in" {
		w = w[1:]
	}
	if len(w) == 1 {
		port, proto, _ := strings.Cut(w[0], "/")
		if port == "" || port[0] < '0' || port[0] > '9' {
			x.Name = w[0]
			return x
		}
		x.Port, x.Proto = strings.ReplaceAll(port, ":", "-"), proto
		return x
	}
	for i := 0; i+1 < len(w); i += 2 {
		switch {
		case w[i] == "from" && w[i+1] != "any":
			x.Source = w[i+1]
		case w[i] == "from", w[i] == "to" && w[i+1] == "any":
		case w[i] == "port":
			x.Port = strings.ReplaceAll(w[i+1], ":", "-")
		case w[i] == "proto":
			x.Proto = w[i+1]
		default:
			return r
		}
	}
	if len(w)%2 != 0 {
		return r
	}
	return x
}

var (
	portsRE   = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?$`)
	serviceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,60}$`)
)

func (r *FirewallRule) check() error {
	if r.Port != "" {
		if !portsRE.MatchString(r.Port) {
			return invalidf("a port is a number, or a range like 8000-8010")
		}
		a, b, two := strings.Cut(r.Port, "-")
		x, _ := strconv.Atoi(a)
		y := x
		if two {
			y, _ = strconv.Atoi(b)
		}
		if x < 1 || y > 65535 || y < x {
			return invalidf("ports are between 1 and 65535")
		}
		if r.Proto == "" {
			r.Proto = "tcp"
		}
		if r.Proto != "tcp" && r.Proto != "udp" {
			return invalidf("the protocol is tcp or udp")
		}
	}
	if r.Name != "" && !serviceRE.MatchString(r.Name) {
		return invalidf("%q is not a service", r.Name)
	}
	if r.Source != "" {
		if _, err := netip.ParsePrefix(r.Source); err != nil {
			if _, err := netip.ParseAddr(r.Source); err != nil {
				return invalidf("%q is not an address or a network", r.Source)
			}
		}
	}
	if r.Port+r.Name+r.Source == "" {
		return invalidf("say which port, service or source the rule is about")
	}
	return nil
}

// FirewallChange is one change of the firewall.
type FirewallChange struct {
	Action string       `json:"action"` // on, off, add, delete
	Rule   FirewallRule `json:"rule"`
}

var firewallTrial = trial{what: "Firewall", paths: []string{"/etc/firewalld", "/etc/ufw", "/etc/default/ufw"},
	before:  `systemctl is-active -q firewalld && echo firewalld=1; systemctl is-enabled -q firewalld 2>/dev/null && echo firewalldboot=1; command -v ufw >/dev/null && ufw status | grep -q 'Status: active' && echo ufw=1`,
	restore: `firewalld=; firewalldboot=; ufw=; . "$d/state"; if command -v firewall-cmd >/dev/null; then if [ -n "$firewalld" ]; then systemctl start firewalld; firewall-cmd --reload; else systemctl stop firewalld; fi; [ -n "$firewalldboot" ] || systemctl disable firewalld; fi; if command -v ufw >/dev/null; then if [ -n "$ufw" ]; then ufw --force enable; ufw reload; else ufw --force disable; fi; fi`}

// ChangeFirewall does it, on trial. The port of SSH is let in before a firewall goes on.
func ChangeFirewall(ctx context.Context, h Host, c FirewallChange) error {
	if !slices.Contains([]string{"on", "off", "add", "delete"}, c.Action) {
		return invalidf("the firewall knows on, off, add and delete, not %q", c.Action)
	}
	if c.Action == "add" {
		if err := c.Rule.check(); err != nil {
			return err
		}
	}
	f, err := FirewallOf(ctx, h)
	if err != nil {
		return err
	}
	if f.Tool != "firewalld" && f.Tool != "ufw" {
		return refusedf("there is no firewalld or ufw on this server: install one of them, or edit /etc/nftables.conf")
	}
	ssh := strconv.Itoa(f.SSH)
	t := firewallTrial
	apply := ""
	switch c.Action {
	case "on":
		apply = "set -e\n" + map[string]string{
			"firewalld": `systemctl unmask firewalld >/dev/null 2>&1 || true; firewall-offline-cmd --add-port=` + ssh + `/tcp >/dev/null 2>&1 || true; systemctl enable --now firewalld; firewall-cmd --reload`,
			"ufw":       `ufw allow ` + ssh + `/tcp; ufw --force enable`}[f.Tool]
	case "off":
		apply = map[string]string{"firewalld": `systemctl disable --now firewalld`, "ufw": `ufw --force disable`}[f.Tool]
	case "add":
		apply, err = addRule(f, c.Rule)
	case "delete":
		if !slices.ContainsFunc(f.Rules, func(r FirewallRule) bool { return r.ID == c.Rule.ID }) || c.Rule.ID == "" {
			return notFoundf("the server has no such rule any more")
		}
		apply = dropRule(f, c.Rule.ID)
	}
	if err != nil {
		return err
	}
	return t.run(ctx, h, nil, apply)
}

func addRule(f Firewall, r FirewallRule) (string, error) {
	if f.Tool == "ufw" {
		verb := map[bool]string{true: "allow", false: "deny"}[r.Allow]
		if r.Name != "" {
			return "ufw " + verb + " " + quote(r.Name), nil
		}
		src := r.Source
		if src == "" {
			src = "any"
		}
		s := "ufw " + verb + " "
		if !r.Allow { // one that keeps out counts only before those that let in
			s = "ufw status numbered | grep -q '^\\[' && at='insert 1' || at=; ufw $at " + verb + " "
		}
		if r.Port != "" {
			s += "proto " + r.Proto + " "
		}
		s += "from " + src + " to any"
		if r.Port != "" {
			s += " port " + strings.ReplaceAll(r.Port, "-", ":")
		}
		return s, nil
	}
	cmd := "firewall-cmd -q --permanent "
	if !f.Active {
		cmd = "firewall-offline-cmd -q "
	}
	what := ""
	switch {
	case r.Allow && r.Source == "" && r.Name != "":
		what = "--add-service=" + quote(r.Name)
	case r.Allow && r.Source == "":
		what = "--add-port=" + r.Port + "/" + r.Proto
	default:
		rule := "rule"
		if r.Source != "" {
			fam := "ipv4"
			if strings.Contains(r.Source, ":") {
				fam = "ipv6"
			}
			rule += ` family="` + fam + `" source address="` + r.Source + `"`
		}
		if r.Port != "" {
			rule += ` port port="` + r.Port + `" protocol="` + r.Proto + `"`
		} else if r.Name != "" {
			rule += ` service name="` + r.Name + `"`
		}
		what = "--add-rich-rule=" + quote(rule+map[bool]string{true: " accept", false: " drop"}[r.Allow])
	}
	return "set -e\n" + cmd + what + reloadIf(f), nil
}

func reloadIf(f Firewall) string {
	if f.Active {
		return "\nfirewall-cmd -q --reload"
	}
	return ""
}

func dropRule(f Firewall, id string) string {
	if f.Tool == "ufw" {
		return "ufw --force delete " + quotes(strings.Fields(id))
	}
	kind, what, _ := strings.Cut(id, " ")
	flag := map[string]string{"service": "--remove-service=", "port": "--remove-port=", "rich": "--remove-rich-rule=", "source": "--remove-source="}[kind]
	cmd := "firewall-cmd -q --permanent "
	if !f.Active {
		cmd = "firewall-offline-cmd -q "
	}
	return "set -e\n" + cmd + flag + quote(what) + reloadIf(f)
}
