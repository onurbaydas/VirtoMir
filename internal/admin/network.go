package admin

import (
	"context"
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Nic is a network interface.
type Nic struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind,omitempty"` // bond, vlan, bridge, wireguard …; empty: a card
	State     string   `json:"state"`
	MAC       string   `json:"mac,omitempty"`
	MTU       int      `json:"mtu"`
	Master    string   `json:"master,omitempty"`
	Addresses []string `json:"addresses"`
	// Dynamic: at least one address came from DHCP.
	Dynamic bool   `json:"dynamic"`
	Gateway string `json:"gateway,omitempty"`
}

// Route is a line of the routing table.
type Route struct {
	To  string `json:"to"`
	Via string `json:"via,omitempty"`
	Nic string `json:"nic"`
	// Source of it: kernel, dhcp, static …
	Proto string `json:"proto,omitempty"`
}

// Listening is a port that something listens on.
type Listening struct {
	Proto   string `json:"proto"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	Process string `json:"process"`
	PID     int    `json:"pid,omitempty"`
	// Open to other machines, not only to this one.
	Open bool `json:"open"`
}

// Network is all of it.
type Network struct {
	// Manager keeps the configuration: networkmanager, netplan, networkd, ifupdown, wicked.
	Manager   string      `json:"manager"`
	Nics      []Nic       `json:"nics"`
	Routes    []Route     `json:"routes"`
	DNS       []string    `json:"dns"`
	Search    []string    `json:"search"`
	Listening []Listening `json:"listening"`
	// Installed: ip and ss are there.
	Installed bool `json:"installed"`
}

const managerScript = `manager() { if command -v netplan >/dev/null 2>&1 && ls /etc/netplan/*.yaml >/dev/null 2>&1; then echo netplan
elif systemctl is-active -q NetworkManager 2>/dev/null; then echo networkmanager
elif systemctl is-active -q wicked 2>/dev/null || systemctl is-active -q wickedd 2>/dev/null; then echo wicked
elif systemctl is-active -q systemd-networkd 2>/dev/null; then echo networkd
elif [ -f /etc/network/interfaces ] && command -v ifup >/dev/null 2>&1; then echo ifupdown; fi; }
`

// Networking asks for interfaces, routes, names and open ports.
func Networking(ctx context.Context, h Host) (Network, error) {
	out, err := sh(ctx, h, managerScript+`echo @@manager; manager; echo @@tools; command -v ip; command -v ss
echo @@addr; ip -j -d addr 2>/dev/null; echo; echo @@route; ip -j route 2>/dev/null; echo; echo @@route6; ip -j -6 route 2>/dev/null; echo
echo @@dns; if command -v resolvectl >/dev/null 2>&1 && systemctl is-active -q systemd-resolved; then resolvectl dns 2>/dev/null | sed 's/^[^:]*://'; else sed -n 's/^nameserver *//p' /etc/resolv.conf; fi
echo @@search; sed -n 's/^search *//p' /etc/resolv.conf; echo @@ports; ss -H -tulpn 2>/dev/null; true`)
	if err != nil {
		return Network{}, err
	}
	return parseNetwork(out), nil
}

func parseNetwork(out []byte) Network {
	s := sections(out)
	n := Network{Manager: strings.TrimSpace(s["manager"]), Nics: []Nic{}, Routes: []Route{}, DNS: []string{}, Search: strings.Fields(s["search"]), Listening: []Listening{}, Installed: len(lines(s["tools"])) == 2}
	var addrs []struct {
		Name     string `json:"ifname"`
		State    string `json:"operstate"`
		MAC      string `json:"address"`
		MTU      int    `json:"mtu"`
		Master   string `json:"master"`
		LinkInfo struct {
			Kind string `json:"info_kind"`
		} `json:"linkinfo"`
		Addr []struct {
			Family  string `json:"family"`
			Local   string `json:"local"`
			Prefix  int    `json:"prefixlen"`
			Scope   string `json:"scope"`
			Dynamic bool   `json:"dynamic"`
		} `json:"addr_info"`
	}
	_ = json.Unmarshal([]byte(s["addr"]), &addrs)
	for _, a := range addrs {
		if a.Name == "lo" || a.Name == "" {
			continue
		}
		x := Nic{Name: a.Name, Kind: a.LinkInfo.Kind, State: strings.ToLower(a.State), MAC: a.MAC, MTU: a.MTU, Master: a.Master, Addresses: []string{}}
		for _, i := range a.Addr {
			if i.Scope == "link" || i.Local == "" {
				continue
			}
			x.Addresses = append(x.Addresses, i.Local+"/"+strconv.Itoa(i.Prefix))
			x.Dynamic = x.Dynamic || i.Dynamic && (i.Family == "inet" || i.Prefix == 128) // IPv6 addresses from the router's prefix are not DHCP's
		}
		n.Nics = append(n.Nics, x)
	}
	for _, k := range []string{"route", "route6"} {
		var rs []struct{ Dst, Gateway, Dev, Protocol string }
		_ = json.Unmarshal([]byte(s[k]), &rs)
		for _, r := range rs {
			if r.Dev == "lo" || strings.HasPrefix(r.Dst, "fe80:") || strings.HasPrefix(r.Dst, "ff00:") {
				continue
			}
			n.Routes = append(n.Routes, Route{To: r.Dst, Via: r.Gateway, Nic: r.Dev, Proto: r.Protocol})
			if i := slices.IndexFunc(n.Nics, func(x Nic) bool { return x.Name == r.Dev }); r.Dst == "default" && i >= 0 && n.Nics[i].Gateway == "" {
				n.Nics[i].Gateway = r.Gateway
			}
		}
	}
	for _, d := range strings.Fields(s["dns"]) {
		if !slices.Contains(n.DNS, d) {
			n.DNS = append(n.DNS, d)
		}
	}
	proc := regexp.MustCompile(`\(\("([^"]+)",pid=(\d+)`)
	for _, l := range lines(s["ports"]) {
		f := strings.Fields(l)
		if len(f) < 5 {
			continue
		}
		i := strings.LastIndex(f[4], ":")
		if i < 0 {
			continue
		}
		addr, _, _ := strings.Cut(f[4][:i], "%") // [fe80::1]%eth0
		addr = strings.Trim(addr, "[]")
		x := Listening{Proto: f[0], Address: addr}
		x.Port, _ = strconv.Atoi(f[4][i+1:])
		if m := proc.FindStringSubmatch(l); m != nil {
			x.Process = m[1]
			x.PID, _ = strconv.Atoi(m[2])
		}
		ip, err := netip.ParseAddr(addr)
		x.Open = err != nil || !ip.IsLoopback()
		if !slices.Contains(n.Listening, x) {
			n.Listening = append(n.Listening, x)
		}
	}
	slices.SortStableFunc(n.Listening, func(a, b Listening) int { return a.Port - b.Port })
	return n
}

// NicChange is how an interface is to be; a bond, VLAN or bridge that is not there is made.
type NicChange struct {
	Name      string   `json:"name"`
	DHCP      bool     `json:"dhcp"`
	Addresses []string `json:"addresses"` // 192.168.1.10/24
	Gateway   string   `json:"gateway"`
	Gateway6  string   `json:"gateway6"`
	DNS       []string `json:"dns"`
	Search    []string `json:"search"`
	Routes    []Route  `json:"routes"`
	MTU       int      `json:"mtu"`
	Kind      string   `json:"kind"` // "", bond, vlan, bridge
	Members   []string `json:"members"`
	BondMode  string   `json:"bondMode"`
	Parent    string   `json:"parent"`
	VLAN      int      `json:"vlan"`
	Remove    bool     `json:"remove"` // a bond, VLAN or bridge made here goes
}

var (
	nicRE     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)
	bondModes = []string{"active-backup", "802.3ad", "balance-rr", "balance-xor", "broadcast", "balance-tlb", "balance-alb"}
)

func (c *NicChange) check() error {
	if !nicRE.MatchString(c.Name) || c.Name == "lo" {
		return invalidf("%q is not a network interface", c.Name)
	}
	for _, a := range c.Addresses {
		if p, err := netip.ParsePrefix(a); err != nil || p.Addr().IsUnspecified() || p.Addr().IsMulticast() {
			return invalidf("%q is not an address with its prefix, like 192.168.1.10/24", a)
		}
	}
	if !c.DHCP && !c.Remove && len(c.Addresses) == 0 && c.Gateway+c.Gateway6 != "" {
		return invalidf("a gateway needs an address on the interface")
	}
	for _, g := range []struct {
		ip string
		v4 bool
	}{{c.Gateway, true}, {c.Gateway6, false}} {
		if g.ip == "" {
			continue
		}
		ip, err := netip.ParseAddr(g.ip)
		if err != nil || ip.Is4() != g.v4 {
			return invalidf("%q is not a gateway address", g.ip)
		}
		if !c.DHCP && !ip.IsLinkLocalUnicast() && !slices.ContainsFunc(c.Addresses, func(a string) bool { p, _ := netip.ParsePrefix(a); return p.Contains(ip) }) {
			return invalidf("the gateway %s is not in the network of any address of the interface: the server would lose its way out", g.ip)
		}
	}
	for _, d := range c.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			return invalidf("%q is not the address of a DNS server", d)
		}
	}
	for _, d := range c.Search {
		if !domainRE.MatchString(d) || d == "_" {
			return invalidf("%q is not a domain", d)
		}
	}
	for _, r := range c.Routes {
		p, err := netip.ParsePrefix(r.To)
		via, err2 := netip.ParseAddr(r.Via)
		if err != nil || err2 != nil || p.Addr().Is4() != via.Is4() {
			return invalidf("a route looks like 10.0.0.0/8 through 192.168.1.1")
		}
	}
	if c.MTU != 0 && (c.MTU < 576 || c.MTU > 65535) {
		return invalidf("the MTU is between 576 and 65535")
	}
	switch c.Kind {
	case "":
		if c.Remove {
			return invalidf("a card is not removed")
		}
	case "bond", "bridge":
		if len(c.Members) == 0 && !c.Remove {
			return invalidf("choose the interfaces it is made of")
		}
		for _, m := range c.Members {
			if !nicRE.MatchString(m) || m == c.Name {
				return invalidf("%q is not a network interface", m)
			}
		}
		if c.Kind == "bond" {
			if c.BondMode == "" {
				c.BondMode = "active-backup"
			}
			if !slices.Contains(bondModes, c.BondMode) {
				return invalidf("%q is not a bond mode", c.BondMode)
			}
		}
	case "vlan":
		if !c.Remove && (!nicRE.MatchString(c.Parent) || c.VLAN < 1 || c.VLAN > 4094) {
			return invalidf("a VLAN has an interface below it and a number from 1 to 4094")
		}
	default:
		return invalidf("an interface is a card, bond, VLAN or bridge")
	}
	return nil
}

// byFamily splits addresses by family.
func (c NicChange) byFamily() (v4, v6 []string) {
	for _, a := range c.Addresses {
		if p, _ := netip.ParsePrefix(a); p.Addr().Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	return
}

func (c NicChange) dnsByFamily() (v4, v6 []string) {
	for _, a := range c.DNS {
		if p, _ := netip.ParseAddr(a); p.Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	return
}

// SetNic writes the configuration in the way of the server's own manager and applies it, on
// trial.
func SetNic(ctx context.Context, h Host, c NicChange) error {
	if err := c.check(); err != nil {
		return err
	}
	out, err := sh(ctx, h, managerScript+`manager`)
	if err != nil {
		return err
	}
	t := trial{what: "Network of " + c.Name}
	var apply string
	switch m := strings.TrimSpace(string(out)); m {
	case "networkmanager":
		t.paths, t.restore, apply = nmChange(c)
	case "netplan":
		t.paths, t.restore, apply = netplanChange(c)
	case "networkd":
		t.paths, t.restore, apply = networkdChange(c)
	case "ifupdown":
		t.paths, t.restore, apply = ifupdownChange(c)
	case "wicked":
		t.paths, t.restore, apply = wickedChange(c)
	default:
		return refusedf("nothing on this server manages its network that VirtoMir knows (NetworkManager, netplan, systemd-networkd, ifupdown, wicked)")
	}
	return t.run(ctx, h, nil, apply)
}

func nmChange(c NicChange) ([]string, string, string) {
	n := quote(c.Name)
	paths := []string{"/etc/NetworkManager/system-connections", "/etc/sysconfig/network-scripts"}
	restore := `nmcli con reload; ` + map[bool]string{true: `nmcli device delete ` + n + ` 2>/dev/null; `, false: ``}[c.Kind != ""] + `for i in ` + quotes(append([]string{c.Name}, append(c.Members, c.Parent)...)) + `; do nmcli device connect "$i"; done`
	if c.Remove {
		return paths, restore, `set -e; for u in $(nmcli -t -f UUID,DEVICE con show | awk -F: -v d=` + n + ` '$2==d{print $1}'); do nmcli con delete "$u"; done
for u in $(nmcli -t -f UUID con show); do m=$(nmcli -g connection.master con show "$u"); [ "$m" != ` + n + ` ] || nmcli con delete "$u"; done`
	}
	v4, v6 := c.byFamily()
	d4, d6 := c.dnsByFamily()
	var r4, r6 []string
	for _, r := range c.Routes {
		if p, _ := netip.ParsePrefix(r.To); p.Addr().Is4() {
			r4 = append(r4, r.To+" "+r.Via)
		} else {
			r6 = append(r6, r.To+" "+r.Via)
		}
	}
	set := func(fam, auto string, a, d, r []string, gw string) string {
		method := auto
		if !c.DHCP {
			method = "disabled"
			if len(a) > 0 {
				method = "manual"
			}
		}
		if fam == "ipv6" && !c.DHCP && len(a) == 0 {
			method = "auto" // router advertisements go on
		}
		q := func(l []string) string { return quote(strings.Join(l, ",")) }
		return ` ` + fam + `.addresses ` + q(a) + ` ` + fam + `.gateway ` + quote(gw) + ` ` + fam + `.routes ` + q(r) + ` ` + fam + `.dns ` + q(d) + ` ` + fam + `.method ` + method
	}
	b := &strings.Builder{}
	b.WriteString("set -e\nc=$(nmcli -t -f UUID,DEVICE con show --active | awk -F: -v d=" + n + " '$2==d{print $1;exit}')\n")
	b.WriteString("[ -n \"$c\" ] || c=$(nmcli -t -f UUID con show | while read -r u; do [ \"$(nmcli -g connection.interface-name con show \"$u\")\" != " + n + " ] || { echo \"$u\"; break; }; done)\n")
	kind := "ethernet"
	extra := ""
	switch c.Kind {
	case "bond":
		kind, extra = "bond", " bond.options "+quote("mode="+c.BondMode+",miimon=100")
	case "bridge":
		kind = "bridge"
	case "vlan":
		kind, extra = "vlan", " dev "+quote(c.Parent)+" id "+strconv.Itoa(c.VLAN)
	}
	b.WriteString("if [ -z \"$c\" ]; then nmcli con add type " + kind + " ifname " + n + " con-name " + n + extra + "; c=$(nmcli -g connection.uuid con show " + n + "); fi\n")
	b.WriteString("nmcli con mod \"$c\"" + set("ipv4", "auto", v4, d4, r4, c.Gateway) + set("ipv6", "auto", v6, d6, r6, c.Gateway6) + " ipv4.dns-search " + quote(strings.Join(c.Search, ",")) + " connection.autoconnect yes\n")
	if c.MTU > 0 && c.Kind != "bond" {
		b.WriteString("nmcli con mod \"$c\" " + map[string]string{"": "802-3-ethernet.mtu ", "bridge": "bridge.mtu ", "vlan": "802-3-ethernet.mtu "}[c.Kind] + strconv.Itoa(c.MTU) + " || true\n")
	}
	for _, m := range c.Members {
		mq := quote(m)
		b.WriteString("nmcli con show " + quote(c.Name+"-"+m) + " >/dev/null 2>&1 || nmcli con add type ethernet ifname " + mq + " con-name " + quote(c.Name+"-"+m) + " master " + n + " slave-type " + c.Kind + "\nnmcli con up " + quote(c.Name+"-"+m) + "\n")
	}
	b.WriteString("nmcli con up \"$c\"")
	return paths, restore, b.String()
}

func quotes(l []string) string {
	var o []string
	for _, s := range l {
		if s != "" {
			o = append(o, quote(s))
		}
	}
	return strings.Join(o, " ")
}

func jsonList(l []string) string {
	if l == nil {
		l = []string{}
	}
	b, _ := json.Marshal(l)
	return string(b)
}

func netplanChange(c NicChange) ([]string, string, string) {
	section := map[string]string{"": "ethernets", "bond": "bonds", "bridge": "bridges", "vlan": "vlans"}[c.Kind]
	at := section + "." + strings.ReplaceAll(c.Name, ".", `\.`)
	paths := []string{"/etc/netplan", "/etc/cloud/cloud.cfg.d/99-virtomir-network.cfg"}
	gone := ""
	if c.Kind != "" {
		gone = "ip link delete " + quote(c.Name) + " 2>/dev/null; "
	}
	restore := gone + `netplan apply`
	b := &strings.Builder{}
	b.WriteString("set -e\n[ ! -d /etc/cloud/cloud.cfg.d ] || echo 'network: {config: disabled}' >/etc/cloud/cloud.cfg.d/99-virtomir-network.cfg\n")
	if c.Remove {
		b.WriteString("netplan set " + quote(at+"=null") + "\nnetplan generate\n" + gone + "netplan apply")
		return paths, restore, b.String()
	}
	for _, k := range []string{"addresses", "gateway4", "gateway6", "routes", "nameservers", "dhcp4", "dhcp6", "dhcp4-overrides"} {
		b.WriteString("netplan set " + quote(at+"."+k+"=null") + " 2>/dev/null || true\n")
	}
	var parts []string
	add := func(k, v string) { parts = append(parts, strconv.Quote(k)+": "+v) }
	add("dhcp4", strconv.FormatBool(c.DHCP))
	if len(c.Addresses) > 0 {
		add("addresses", jsonList(c.Addresses))
	}
	var rs []string
	for _, g := range []string{c.Gateway, c.Gateway6} {
		if g != "" {
			to := "0.0.0.0/0"
			if strings.Contains(g, ":") {
				to = "::/0"
			}
			rs = append(rs, `{"to": "`+to+`", "via": "`+g+`"}`)
		}
	}
	for _, r := range c.Routes {
		rs = append(rs, `{"to": "`+r.To+`", "via": "`+r.Via+`"}`)
	}
	if len(rs) > 0 {
		add("routes", "["+strings.Join(rs, ", ")+"]")
	}
	if len(c.DNS)+len(c.Search) > 0 {
		add("nameservers", `{"addresses": `+jsonList(c.DNS)+`, "search": `+jsonList(c.Search)+`}`)
	}
	if c.MTU > 0 {
		add("mtu", strconv.Itoa(c.MTU))
	}
	switch c.Kind {
	case "bond":
		add("interfaces", jsonList(c.Members))
		add("parameters", `{"mode": "`+c.BondMode+`", "mii-monitor-interval": 100}`)
	case "bridge":
		add("interfaces", jsonList(c.Members))
	case "vlan":
		add("id", strconv.Itoa(c.VLAN))
		add("link", strconv.Quote(c.Parent))
	}
	for _, m := range append(slices.Clone(c.Members), c.Parent) {
		if m != "" {
			b.WriteString("netplan get " + quote("ethernets."+strings.ReplaceAll(m, ".", `\.`)) + " 2>/dev/null | grep -qv '^null$' || netplan set " + quote("ethernets."+strings.ReplaceAll(m, ".", `\.`)+`={"dhcp4": false}`) + "\n")
		}
	}
	b.WriteString("netplan set " + quote(at+"={"+strings.Join(parts, ", ")+"}") + "\nnetplan generate\nnetplan apply")
	return paths, restore, b.String()
}

func networkdChange(c NicChange) ([]string, string, string) {
	dir := "/etc/systemd/network/"
	file := dir + "05-virtomir-" + c.Name
	gone := ""
	if c.Kind != "" {
		gone = "ip link delete " + quote(c.Name) + " 2>/dev/null; "
	}
	all := quotes(append([]string{c.Name}, append(slices.Clone(c.Members), c.Parent)...))
	reload := `networkctl reload; for i in ` + all + `; do [ ! -e "/sys/class/net/$i" ] || networkctl reconfigure "$i"; done`
	paths := []string{"/etc/systemd/network"}
	if c.Remove {
		return paths, gone + reload, "rm -f " + quote(file+".network") + " " + quote(file+".netdev") + " " + dir + "05-virtomir-" + quote(c.Name) + "+*.network; " + gone + reload
	}
	b := &strings.Builder{}
	write := func(name, text string) {
		b.WriteString("cat >" + quote(name) + " <<'VIRTOMIR_FILE'\n" + text + "VIRTOMIR_FILE\nchmod 644 " + quote(name) + "\n")
	}
	b.WriteString("set -e\nmkdir -p " + dir + "\n")
	n := &strings.Builder{}
	n.WriteString("[Match]\nName=" + c.Name + "\n\n")
	if c.MTU > 0 {
		n.WriteString("[Link]\nMTUBytes=" + strconv.Itoa(c.MTU) + "\n\n")
	}
	n.WriteString("[Network]\nDHCP=" + map[bool]string{true: "yes", false: "no"}[c.DHCP] + "\n")
	for _, a := range c.Addresses {
		n.WriteString("Address=" + a + "\n")
	}
	for _, g := range []string{c.Gateway, c.Gateway6} {
		if g != "" {
			n.WriteString("Gateway=" + g + "\n")
		}
	}
	for _, d := range c.DNS {
		n.WriteString("DNS=" + d + "\n")
	}
	if len(c.Search) > 0 {
		n.WriteString("Domains=" + strings.Join(c.Search, " ") + "\n")
	}
	for _, r := range c.Routes {
		n.WriteString("\n[Route]\nDestination=" + r.To + "\nGateway=" + r.Via + "\n")
	}
	write(file+".network", n.String())
	switch c.Kind {
	case "bond":
		write(file+".netdev", "[NetDev]\nName="+c.Name+"\nKind=bond\n\n[Bond]\nMode="+c.BondMode+"\nMIIMonitorSec=100ms\n")
	case "bridge":
		write(file+".netdev", "[NetDev]\nName="+c.Name+"\nKind=bridge\n")
	case "vlan":
		write(file+".netdev", "[NetDev]\nName="+c.Name+"\nKind=vlan\n\n[VLAN]\nId="+strconv.Itoa(c.VLAN)+"\n")
		// The interface below keeps its own file; a drop-in adds the VLAN to it.
		b.WriteString("p=$(networkctl status " + quote(c.Parent) + " 2>/dev/null | sed -n 's/^ *Network File: //p'); case $p in /*) ;; *) p=" + dir + "06-virtomir-" + c.Parent + ".network; printf '[Match]\\nName=%s\\n' " + quote(c.Parent) + " >$p ;; esac\n")
		b.WriteString("q=" + dir + "$(basename \"$p\").d; mkdir -p \"$q\"; printf '[Network]\\nVLAN=%s\\n' " + quote(c.Name) + " >\"$q/virtomir-" + c.Name + ".conf\"; chmod 755 \"$q\"; chmod 644 \"$q\"/*\n")
	}
	for _, m := range c.Members {
		write(dir+"05-virtomir-"+c.Name+"+"+m+".network", "[Match]\nName="+m+"\n\n[Network]\n"+map[string]string{"bond": "Bond=", "bridge": "Bridge="}[c.Kind]+c.Name+"\n")
	}
	b.WriteString("systemctl enable systemd-networkd >/dev/null 2>&1\n" + reload)
	return paths, gone + reload, b.String()
}

func ifupdownChange(c NicChange) ([]string, string, string) {
	paths := []string{"/etc/network/interfaces", "/etc/network/interfaces.d"}
	n, file := quote(c.Name), "/etc/network/interfaces.d/virtomir-"+c.Name
	redo := `ifdown --force ` + n + ` 2>/dev/null; ip addr flush dev ` + n + ` 2>/dev/null; `
	restore := `ifdown --force ` + n + ` 2>/dev/null; ip addr flush dev ` + n + ` 2>/dev/null; ifup ` + n
	b := &strings.Builder{}
	// The stanzas of this interface leave the files that are there.
	b.WriteString(`for f in /etc/network/interfaces /etc/network/interfaces.d/*; do [ -f "$f" ] || continue; t=$(mktemp); awk -v i=` + n + ` '/^[ \t]*(auto|allow-|iface|mapping|source)/{skip=0} $1=="iface"&&$2==i{skip=1} ($1=="auto"||$1~/^allow-/)&&NF==2&&$2==i{next} !skip{print}' "$f" >"$t" && cat "$t" >"$f"; rm -f "$t"; done
grep -Eq '^ *source(-directory)? +/etc/network/interfaces\.d' /etc/network/interfaces || echo 'source /etc/network/interfaces.d/*' >>/etc/network/interfaces
`)
	if c.Remove {
		return paths, restore, redo + b.String() + "rm -f " + quote(file) + "; ip link delete " + n + " 2>/dev/null; true"
	}
	v4, v6 := c.byFamily()
	t := &strings.Builder{}
	t.WriteString("auto " + c.Name + "\n")
	extra := func() {
		if c.MTU > 0 {
			t.WriteString("    mtu " + strconv.Itoa(c.MTU) + "\n")
		}
		switch c.Kind {
		case "bond":
			t.WriteString("    bond-slaves " + strings.Join(c.Members, " ") + "\n    bond-mode " + c.BondMode + "\n    bond-miimon 100\n")
		case "bridge":
			t.WriteString("    bridge_ports " + strings.Join(c.Members, " ") + "\n    bridge_stp off\n    bridge_fd 0\n")
		case "vlan":
			t.WriteString("    vlan-raw-device " + c.Parent + "\n    vlan-id " + strconv.Itoa(c.VLAN) + "\n")
		}
		if len(c.DNS) > 0 {
			t.WriteString("    dns-nameservers " + strings.Join(c.DNS, " ") + "\n")
		}
		if len(c.Search) > 0 {
			t.WriteString("    dns-search " + strings.Join(c.Search, " ") + "\n")
		}
		for _, r := range c.Routes {
			t.WriteString("    up ip route replace " + r.To + " via " + r.Via + "\n")
		}
	}
	first := true
	stanza := func(fam, method, addr, gw string) {
		t.WriteString("\niface " + c.Name + " " + fam + " " + method + "\n")
		if addr != "" {
			t.WriteString("    address " + addr + "\n")
		}
		if gw != "" {
			t.WriteString("    gateway " + gw + "\n")
		}
		if first {
			extra()
			first = false
		}
	}
	if c.DHCP {
		stanza("inet", "dhcp", "", "")
	}
	for i, a := range v4 {
		stanza("inet", "static", a, map[bool]string{true: c.Gateway}[i == 0 && !c.DHCP])
	}
	for i, a := range v6 {
		stanza("inet6", "static", a, map[bool]string{true: c.Gateway6}[i == 0])
	}
	if first {
		stanza("inet", "manual", "", "")
	}
	need := ""
	switch c.Kind {
	case "bond":
		need = "[ -e /etc/network/if-pre-up.d/ifenslave ] || { echo 'A bond needs the package ifenslave here: install it first.'; exit 1; }\n"
	case "bridge":
		need = "command -v brctl >/dev/null || [ -d /usr/share/ifupdown-ng ] || { echo 'A bridge needs the package bridge-utils here: install it first.'; exit 1; }\n"
	}
	return paths, restore, need + redo + b.String() + "mkdir -p /etc/network/interfaces.d\ncat >" + quote(file) + " <<'VIRTOMIR_FILE'\n" + t.String() + "VIRTOMIR_FILE\nifup " + n
}

func wickedChange(c NicChange) ([]string, string, string) {
	dir := "/etc/sysconfig/network/"
	n := quote(c.Name)
	paths := []string{"/etc/sysconfig/network"}
	restore := `wicked ifreload all; netconfig update -f`
	if c.Remove {
		return paths, restore, "wicked ifdown --delete " + n + "; rm -f " + dir + "ifcfg-" + n + " " + dir + "ifroute-" + n + "; true"
	}
	t := &strings.Builder{}
	line := func(k, v string) { t.WriteString(k + "='" + v + "'\n") }
	line("STARTMODE", "auto")
	line("BOOTPROTO", map[bool]string{true: "dhcp", false: "static"}[c.DHCP])
	for i, a := range c.Addresses {
		line("IPADDR"+map[bool]string{true: "", false: "_" + strconv.Itoa(i)}[i == 0], a)
	}
	if c.MTU > 0 {
		line("MTU", strconv.Itoa(c.MTU))
	}
	switch c.Kind {
	case "bond":
		line("BONDING_MASTER", "yes")
		line("BONDING_MODULE_OPTS", "mode="+c.BondMode+" miimon=100")
		for i, m := range c.Members {
			line("BONDING_SLAVE_"+strconv.Itoa(i), m)
		}
	case "bridge":
		line("BRIDGE", "yes")
		line("BRIDGE_PORTS", strings.Join(c.Members, " "))
		line("BRIDGE_STP", "off")
		line("BRIDGE_FORWARDDELAY", "0")
	case "vlan":
		line("ETHERDEVICE", c.Parent)
		line("VLAN_ID", strconv.Itoa(c.VLAN))
	}
	r := &strings.Builder{}
	for _, g := range []string{c.Gateway, c.Gateway6} {
		if g != "" {
			r.WriteString("default " + g + " - " + c.Name + "\n")
		}
	}
	for _, x := range c.Routes {
		r.WriteString(x.To + " " + x.Via + " - " + c.Name + "\n")
	}
	s := "set -e\ncat >" + dir + "ifcfg-" + n + " <<'VIRTOMIR_FILE'\n" + t.String() + "VIRTOMIR_FILE\ncat >" + dir + "ifroute-" + n + " <<'VIRTOMIR_FILE'\n" + r.String() + "VIRTOMIR_FILE\n"
	for _, m := range c.Members {
		s += "[ -e " + dir + "ifcfg-" + quote(m) + " ] && sed -i \"s/^BOOTPROTO=.*/BOOTPROTO='none'/\" " + dir + "ifcfg-" + quote(m) + " || printf \"BOOTPROTO='none'\\nSTARTMODE='hotplug'\\n\" >" + dir + "ifcfg-" + quote(m) + "\n"
	}
	if len(c.DNS)+len(c.Search) > 0 {
		s += "sed -i -e " + quote(`s/^NETCONFIG_DNS_STATIC_SERVERS=.*/NETCONFIG_DNS_STATIC_SERVERS="`+strings.Join(c.DNS, " ")+`"/`) + " -e " + quote(`s/^NETCONFIG_DNS_STATIC_SEARCHLIST=.*/NETCONFIG_DNS_STATIC_SEARCHLIST="`+strings.Join(c.Search, " ")+`"/`) + " " + dir + "config\n"
	}
	return paths, restore, s + "wicked ifreload " + quotes(append([]string{c.Name}, c.Members...)) + "\nnetconfig update -f || true"
}
