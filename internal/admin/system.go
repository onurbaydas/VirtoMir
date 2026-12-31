package admin

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Disk is a mounted file system.
type Disk struct {
	Device string `json:"device"`
	Type   string `json:"type"`
	Path   string `json:"path"`
	Total  int64  `json:"totalBytes"`
	Used   int64  `json:"usedBytes"`
}

// System is what a server says about itself.
type System struct {
	Hostname  string     `json:"hostname"`
	OS        string     `json:"os"`
	OSID      string     `json:"osId"`
	Kernel    string     `json:"kernel"`
	Arch      string     `json:"arch"`
	Virtual   string     `json:"virtual,omitempty"`
	Boot      time.Time  `json:"boot"`
	Now       time.Time  `json:"now"`
	Timezone  string     `json:"timezone"`
	NTP       bool       `json:"ntp"`
	Synced    bool       `json:"synced"`
	Locale    string     `json:"locale"`
	CPUs      int        `json:"cpus"`
	CPUModel  string     `json:"cpuModel"`
	Load      [3]float64 `json:"load"`
	MemTotal  int64      `json:"memoryBytes"`
	MemUsed   int64      `json:"memoryUsedBytes"`
	SwapTotal int64      `json:"swapBytes"`
	SwapUsed  int64      `json:"swapUsedBytes"`
	Disks     []Disk     `json:"disks"`
	Addresses []string   `json:"addresses"`
	Failed    []string   `json:"failedUnits"`
	Reboot    bool       `json:"rebootRequired"`
	SELinux   string     `json:"selinux,omitempty"`
	Sessions  []string   `json:"sessions"`
	Systemd   bool       `json:"systemd"`
	Packages  string     `json:"packageManager"`
}

const pmScript = `pm() { for p in apt-get dnf yum zypper pacman apk; do command -v $p >/dev/null 2>&1 && { echo $p; return; }; done; }
`

const systemScript = pmScript + `echo @@os; cat /etc/os-release 2>/dev/null
echo @@uname; uname -n; uname -r; uname -m
echo @@uptime; cut -d' ' -f1 /proc/uptime; date +%s
echo @@load; cat /proc/loadavg
echo @@mem; grep -E '^(MemTotal|MemAvailable|SwapTotal|SwapFree):' /proc/meminfo
echo @@cpu; grep -c ^processor /proc/cpuinfo; grep -m1 -E '^(model name|Model)' /proc/cpuinfo | cut -d: -f2-
echo @@time; timedatectl show 2>/dev/null || { echo "Timezone=$(readlink /etc/localtime | sed -n 's|.*/zoneinfo/||p' | grep . || date +%Z)"; pidof chronyd ntpd >/dev/null && echo NTP=yes; chronyc tracking 2>/dev/null | grep -q 'Leap status.*Normal' && echo NTPSynchronized=yes; }
echo @@locale; cat /etc/locale.conf /etc/default/locale 2>/dev/null | sed -n 's/^LANG=//p' | tr -d '"' | head -1
echo @@df; df -PkT 2>/dev/null | awk 'NR>1 && $2 !~ /^(tmpfs|devtmpfs|overlay|squashfs|efivarfs)$/'
echo @@addr; ip -o addr show scope global 2>/dev/null | awk '{print $4}'
echo @@systemd; [ -d /run/systemd/system ] && echo yes
echo @@failed; systemctl list-units --failed --plain --no-legend --full 2>/dev/null | awk '{print $1}'
echo @@reboot; if [ -f /run/reboot-required ]; then echo yes; elif command -v needs-restarting >/dev/null 2>&1; then needs-restarting -r >/dev/null 2>&1; [ $? = 1 ] && echo yes; elif command -v dnf >/dev/null 2>&1; then dnf -C -q needs-restarting -r >/dev/null 2>&1; [ $? = 1 ] && echo yes; elif [ ! -d "/lib/modules/$(uname -r)" ] && [ -n "$(ls /lib/modules 2>/dev/null)" ]; then echo yes; fi
echo @@selinux; getenforce 2>/dev/null
echo @@virt; systemd-detect-virt 2>/dev/null
echo @@who; who 2>/dev/null
echo @@pm; pm
true`

// Look asks a server about itself.
func Look(ctx context.Context, h Host) (System, error) {
	if w, ok := h.(Windows); ok {
		return w.look(ctx)
	}
	out, err := sh(ctx, h, systemScript)
	if err != nil {
		return System{}, err
	}
	return parseSystem(out), nil
}

func parseSystem(out []byte) System {
	s := sections(out)
	osr, tm := pairs(s["os"]), pairs(s["time"])
	un := append(lines(s["uname"]), "", "", "")
	y := System{OS: osr["PRETTY_NAME"], OSID: osr["ID"], Hostname: un[0], Kernel: un[1], Arch: un[2], Timezone: tm["Timezone"], NTP: tm["NTP"] == "yes",
		Synced: tm["NTPSynchronized"] == "yes", Locale: strings.TrimSpace(s["locale"]), Addresses: lines(s["addr"]), Failed: lines(s["failed"]), Sessions: lines(s["who"]),
		Reboot: strings.TrimSpace(s["reboot"]) != "", SELinux: strings.TrimSpace(s["selinux"]), Virtual: strings.TrimSpace(s["virt"]),
		Systemd: strings.TrimSpace(s["systemd"]) != "", Packages: strings.TrimSpace(s["pm"]), Disks: []Disk{}}
	if y.Virtual == "none" {
		y.Virtual = ""
	}
	if up := lines(s["uptime"]); len(up) == 2 {
		sec, _ := strconv.ParseFloat(up[0], 64)
		now, _ := strconv.ParseInt(up[1], 10, 64)
		y.Now = time.Unix(now, 0).UTC()
		y.Boot = y.Now.Add(-time.Duration(sec) * time.Second)
	}
	for i, f := range strings.Fields(s["load"]) {
		if i < 3 {
			y.Load[i], _ = strconv.ParseFloat(f, 64)
		}
	}
	mem := map[string]int64{}
	for _, l := range lines(s["mem"]) {
		if f := strings.Fields(l); len(f) >= 2 {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			mem[strings.TrimSuffix(f[0], ":")] = n << 10
		}
	}
	y.MemTotal, y.MemUsed = mem["MemTotal"], mem["MemTotal"]-mem["MemAvailable"]
	y.SwapTotal, y.SwapUsed = mem["SwapTotal"], mem["SwapTotal"]-mem["SwapFree"]
	if c := lines(s["cpu"]); len(c) > 0 {
		y.CPUs, _ = strconv.Atoi(strings.TrimSpace(c[0]))
		if len(c) > 1 {
			y.CPUModel = strings.TrimSpace(c[1])
		}
	}
	for _, l := range lines(s["df"]) {
		f := strings.Fields(l)
		if len(f) < 7 {
			continue
		}
		total, _ := strconv.ParseInt(f[2], 10, 64)
		used, _ := strconv.ParseInt(f[3], 10, 64)
		d := Disk{Device: f[0], Type: f[1], Total: total << 10, Used: used << 10, Path: strings.Join(f[6:], " ")}
		if total == 0 || slices.ContainsFunc(y.Disks, func(o Disk) bool { return o.Device == d.Device && len(o.Path) <= len(d.Path) }) {
			continue // a bind mount or a subvolume of one that is listed
		}
		y.Disks = append(y.Disks, d)
	}
	return y
}

// General are the settings of a server that have one value; empty ones stay.
type General struct {
	Hostname string `json:"hostname,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	NTP      *bool  `json:"ntp,omitempty"`
	Locale   string `json:"locale,omitempty"`
}

var (
	hostRE   = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
	zoneRE   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+/-]{0,63}$`)
	localeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.@-]{0,40}$`)
)

// SetGeneral changes the ones that are given.
func SetGeneral(ctx context.Context, h Host, g General) error {
	ntp := ""
	if g.NTP != nil {
		ntp = strconv.FormatBool(*g.NTP)
	}
	switch {
	case g.Hostname != "" && (len(g.Hostname) > 64 || !hostRE.MatchString(g.Hostname)):
		return invalidf("%q is not a host name: letters, digits, dashes and dots", g.Hostname)
	case g.Timezone != "" && !zoneRE.MatchString(g.Timezone):
		return invalidf("%q is not a time zone (like Europe/Istanbul)", g.Timezone)
	case g.Locale != "" && !localeRE.MatchString(g.Locale):
		return invalidf("%q is not a locale (like en_US.UTF-8)", g.Locale)
	}
	_, err := sh(ctx, h, `set -e
[ -z "$1" ] || hostnamectl set-hostname "$1"
[ -z "$2" ] || timedatectl set-timezone "$2"
[ -z "$3" ] || timedatectl set-ntp "$3"
[ -z "$4" ] || localectl set-locale "LANG=$4"`, g.Hostname, g.Timezone, ntp, g.Locale)
	return err
}

// Zones are the time zones and locales a server has.
func Zones(ctx context.Context, h Host) (zones, locales []string, err error) {
	out, err := sh(ctx, h, `echo @@z; timedatectl list-timezones 2>/dev/null; echo @@l; localectl list-locales 2>/dev/null || locale -a; true`)
	s := sections(out)
	return lines(s["z"]), lines(s["l"]), err
}

// Power restarts a server or switches it off, a moment later so that the answer gets out.
func Power(ctx context.Context, h Host, action string) error {
	if action != "reboot" && action != "poweroff" {
		return invalidf("a server knows reboot and poweroff, not %q", action)
	}
	if w, ok := h.(Windows); ok {
		return w.power(ctx, action)
	}
	_, err := sh(ctx, h, `if command -v systemd-run >/dev/null 2>&1; then systemd-run --quiet --collect --on-active=2 systemctl "$1"; else (sleep 2; "$1") >/dev/null 2>&1 & fi`, action)
	return err
}

// ---- Kernel settings -----------------------------------------------------------------------

// Sysctl is a setting of the running kernel.
type Sysctl struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Kept: VirtoMir set it for every start.
	Kept bool `json:"kept"`
}

const sysctlFile = "/etc/sysctl.d/90-virtomir-admin.conf"

var sysctlRE = regexp.MustCompile(`^[a-z][a-zA-Z0-9_./*:@-]{1,200}$`)

// Sysctls lists the settings whose name has q.
func Sysctls(ctx context.Context, h Host, q string) ([]Sysctl, error) {
	out, err := sh(ctx, h, `echo @@all; sysctl -a 2>/dev/null | grep -iF -- "$2" | head -500; echo @@kept; cat "$1" 2>/dev/null; true`, sysctlFile, q)
	if err != nil {
		return nil, err
	}
	s := sections(out)
	kept := pairs(s["kept"])
	list := []Sysctl{}
	for _, l := range lines(s["all"]) {
		if k, v, ok := strings.Cut(l, " ="); ok {
			_, mine := kept[k]
			list = append(list, Sysctl{Key: k, Value: strings.TrimSpace(v), Kept: mine})
		}
	}
	return list, nil
}

// SetSysctl sets key now and for every start; value empty: it is no longer VirtoMir's.
func SetSysctl(ctx context.Context, h Host, key, value string) error {
	if !sysctlRE.MatchString(key) || strings.Contains(key, "..") {
		return invalidf("%q is not a kernel setting", key)
	}
	if strings.ContainsAny(value, "\n\r") {
		return invalidf("the value is one line")
	}
	_, err := sh(ctx, h, `set -e
[ -z "$3" ] || sysctl -q -w "$2=$3"
t=$(mktemp)
awk -F= -v k="$2" '{n=$1; gsub(/[ \t]/,"",n)} n!=k' "$1" 2>/dev/null >"$t" || true
[ -z "$3" ] || printf '%s=%s\n' "$2" "$3" >>"$t"
mkdir -p /etc/sysctl.d; cat "$t" >"$1"; chmod 644 "$1"; rm -f "$t"`, sysctlFile, key, value)
	return err
}

// Module is a loaded kernel module.
type Module struct {
	Name   string   `json:"name"`
	Size   int64    `json:"sizeBytes"`
	UsedBy []string `json:"usedBy"`
	Uses   int      `json:"uses"`
	// Kept: loaded at every start by a file of VirtoMir's.
	Kept bool `json:"kept"`
}

const modulesFile = "/etc/modules-load.d/virtomir-admin.conf"

var moduleRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$`)

// Modules lists the loaded kernel modules.
func Modules(ctx context.Context, h Host) ([]Module, error) {
	out, err := sh(ctx, h, `echo @@m; cat /proc/modules; echo @@kept; cat "$1" 2>/dev/null; true`, modulesFile)
	if err != nil {
		return nil, err
	}
	s := sections(out)
	kept := lines(s["kept"])
	list := []Module{}
	for _, l := range lines(s["m"]) {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		m := Module{Name: f[0], UsedBy: []string{}, Kept: slices.Contains(kept, f[0])}
		m.Size, _ = strconv.ParseInt(f[1], 10, 64)
		m.Uses, _ = strconv.Atoi(f[2])
		if f[3] != "-" {
			m.UsedBy = strings.FieldsFunc(f[3], func(r rune) bool { return r == ',' })
		}
		list = append(list, m)
	}
	slices.SortFunc(list, func(a, b Module) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// SetModule loads or unloads a module, now and, with keep, at every start.
func SetModule(ctx context.Context, h Host, name string, load, keep bool) error {
	if !moduleRE.MatchString(name) {
		return invalidf("%q is not a kernel module", name)
	}
	_, err := sh(ctx, h, `set -e
if [ "$3" = true ]; then modprobe -- "$2"; else modprobe -r -- "$2"; fi
t=$(mktemp); grep -vxF -- "$2" "$1" 2>/dev/null >"$t" || true
[ "$3$4" != truetrue ] || echo "$2" >>"$t"
mkdir -p /etc/modules-load.d; cat "$t" >"$1"; chmod 644 "$1"; rm -f "$t"`, modulesFile, name, strconv.FormatBool(load), strconv.FormatBool(keep))
	return err
}
