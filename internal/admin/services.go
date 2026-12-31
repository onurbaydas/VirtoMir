package admin

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Unit is a systemd unit: a service, a timer, a socket …
type Unit struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
	// Active is active, inactive, failed, activating …; Sub is the finer word.
	Active string `json:"active"`
	Sub    string `json:"sub"`
	// Startup is enabled, disabled, static, masked …
	Startup string `json:"startup,omitempty"`
	// Carrier: VirtoMir reaches the server through it, so it is not stopped from here.
	Carrier bool `json:"carrier,omitempty"`
}

// UnitTypes are the kinds that are listed.
var UnitTypes = []string{"service", "timer", "socket", "mount", "path", "target"}

var unitRE = regexp.MustCompile(`^[A-Za-z0-9_@.:\\][A-Za-z0-9_@.:\\-]{0,250}\.(service|timer|socket|mount|path|target|slice|scope|automount|swap)$`)

func checkUnit(u string) error {
	if !unitRE.MatchString(u) || strings.Contains(u, "..") {
		return invalidf("%q is not a systemd unit (like nginx.service)", u)
	}
	return nil
}

const needSystemd = `[ -d /run/systemd/system ] || { echo "This server does not run systemd." >&2; exit 1; }
`

// Units lists units of one type, loaded or only installed.
func Units(ctx context.Context, h Host, kind string) ([]Unit, error) {
	if w, ok := h.(Windows); ok && kind == "service" {
		return w.units(ctx)
	}
	if !slices.Contains(UnitTypes, kind) {
		return nil, invalidf("%q is not a type of unit", kind)
	}
	out, err := sh(ctx, h, needInit+`[ -d /run/systemd/system ] || [ "$1" = service ] || exit 0 # OpenRC knows nothing else
echo @@units; systemctl list-units --all --plain --no-legend --full --no-pager --type="$1"
echo @@files; systemctl list-unit-files --no-legend --full --no-pager --type="$1"`, kind)
	if err != nil {
		return nil, err
	}
	return parseUnits(out, kind, h.Carrier()), nil
}

func parseUnits(out []byte, kind string, carrier []string) []Unit {
	s := sections(out)
	list := []Unit{}
	at := map[string]int{}
	for _, l := range lines(s["units"]) {
		f := strings.Fields(strings.TrimLeft(l, "●*× "))
		if len(f) < 4 || f[1] == "not-found" {
			continue
		}
		at[f[0]] = len(list)
		list = append(list, Unit{Name: f[0], Type: kind, Active: f[2], Sub: f[3], Description: strings.Join(f[4:], " "), Carrier: slices.Contains(carrier, f[0])})
	}
	for _, l := range lines(s["files"]) {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		if i, ok := at[f[0]]; ok {
			list[i].Startup = f[1]
		} else if f[1] != "alias" {
			list = append(list, Unit{Name: f[0], Type: kind, Active: "inactive", Sub: "dead", Startup: f[1], Carrier: slices.Contains(carrier, f[0])})
		}
	}
	slices.SortFunc(list, func(a, b Unit) int { return strings.Compare(a.Name, b.Name) })
	return list
}

// UnitDetail is everything about one unit.
type UnitDetail struct {
	Unit
	Path      string    `json:"path"`
	Text      string    `json:"text"`
	DropIns   []string  `json:"dropIns"`
	Since     time.Time `json:"since,omitzero"`
	PID       int       `json:"pid,omitempty"`
	Memory    int64     `json:"memoryBytes,omitempty"`
	CPUSec    float64   `json:"cpuSeconds,omitempty"`
	Tasks     int       `json:"tasks,omitempty"`
	Restarts  int       `json:"restarts"`
	Result    string    `json:"result,omitempty"`
	User      string    `json:"user,omitempty"`
	Command   string    `json:"command,omitempty"`
	Requires  []string  `json:"requires"`
	After     []string  `json:"after"`
	NeededBy  []string  `json:"neededBy"`
	Triggers  []string  `json:"triggers"`
	Next      time.Time `json:"next,omitzero"`
	Last      time.Time `json:"last,omitzero"`
	Documents []string  `json:"documents"`
	// Own: the file is the administrator's (under /etc), so it may be edited and deleted.
	Own bool `json:"own"`
	// Override is the text of the drop-in VirtoMir writes.
	Override string `json:"override"`
}

// UnitOf describes one unit.
func UnitOf(ctx context.Context, h Host, name string) (UnitDetail, error) {
	if w, ok := h.(Windows); ok {
		return w.unitOf(ctx, name)
	}
	if err := checkUnit(name); err != nil {
		return UnitDetail{}, err
	}
	out, err := sh(ctx, h, needInit+`echo @@show; systemctl show --no-pager -- "$1"
echo @@stamps; for k in ActiveEnterTimestamp NextElapseUSecRealtime LastTriggerUSec; do v=$(systemctl show --value -p $k -- "$1"); case $v in ''|n/a|0) ;; *) echo "$k=$(date -d "$v" +%s 2>/dev/null)" ;; esac; done
echo @@text; p=$(systemctl show --value -p FragmentPath -- "$1"); [ -z "$p" ] || head -c 200000 "$p"
echo; echo @@override; cat "/etc/systemd/system/$1.d/virtomir.conf" 2>/dev/null; true`, name)
	if err != nil {
		return UnitDetail{}, err
	}
	return parseUnit(out, name, h.Carrier())
}

func parseUnit(out []byte, name string, carrier []string) (UnitDetail, error) {
	s := sections(out)
	p, st := pairs(s["show"]), pairs(s["stamps"])
	if p["LoadState"] == "not-found" {
		return UnitDetail{}, notFoundf("this server has no %s", name)
	}
	num := func(k string) int64 {
		n, err := strconv.ParseInt(p[k], 10, 64)
		if err != nil { // "[not set]", or 2⁶⁴-1 for the same
			return 0
		}
		return n
	}
	at := func(k string) time.Time {
		if n, err := strconv.ParseInt(st[k], 10, 64); err == nil && n > 0 {
			return time.Unix(n, 0).UTC()
		}
		return time.Time{}
	}
	words := func(ks ...string) []string {
		out := []string{}
		for _, k := range ks {
			out = append(out, strings.Fields(p[k])...)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	d := UnitDetail{Unit: Unit{Name: p["Id"], Type: name[strings.LastIndex(name, ".")+1:], Description: p["Description"], Active: p["ActiveState"], Sub: p["SubState"], Startup: p["UnitFileState"]},
		Path: p["FragmentPath"], Text: strings.TrimRight(s["text"], "\n") + "\n", DropIns: words("DropInPaths"), PID: int(num("MainPID")), Memory: num("MemoryCurrent"), CPUSec: float64(num("CPUUsageNSec")) / 1e9,
		Tasks: int(num("TasksCurrent")), Restarts: int(num("NRestarts")), Result: p["Result"], User: p["User"], Requires: words("Requires", "Wants", "Requisite", "BindsTo"),
		After: words("After"), NeededBy: words("RequiredBy", "WantedBy", "BoundBy"), Triggers: words("Triggers", "TriggeredBy"), Documents: words("Documentation"),
		Since: at("ActiveEnterTimestamp"), Next: at("NextElapseUSecRealtime"), Last: at("LastTriggerUSec"),
		Own: strings.HasPrefix(p["FragmentPath"], "/etc/systemd/system/"), Override: s["override"]}
	if d.Name == "" {
		d.Name = name
	}
	d.Carrier = slices.Contains(carrier, d.Name)
	if _, argv, ok := strings.Cut(p["ExecStart"], "argv[]="); ok {
		d.Command, _, _ = strings.Cut(argv, " ;")
	}
	return d, nil
}

// UnitActions are what can be done to a unit.
var UnitActions = []string{"start", "stop", "restart", "reload", "enable", "disable", "mask", "unmask", "reset-failed", "kill"}

// UnitAction does one of them.
func UnitAction(ctx context.Context, h Host, name, action string) error {
	if w, ok := h.(Windows); ok {
		return w.unitAction(ctx, name, action)
	}
	if err := checkUnit(name); err != nil {
		return err
	}
	if !slices.Contains(UnitActions, action) {
		return invalidf("a unit knows %s, not %q", strings.Join(UnitActions, ", "), action)
	}
	if slices.Contains(h.Carrier(), name) && slices.Contains([]string{"stop", "disable", "mask", "kill"}, action) {
		return refusedf("VirtoMir reaches this server through %s: without it nothing could start it again from here", name)
	}
	// An alias (sshd for ssh) is the same unit.
	_, err := sh(ctx, h, needInit+`id=$(systemctl show --value -p Id -- "$1")
case $2 in stop|disable|mask|kill) case " $3 " in *" $id "*) echo "VirtoMir reaches this server through $id: without it nothing could start it again from here." >&2; exit 1 ;; esac ;; esac
if ! systemctl --no-pager "$2" -- "$1"; then systemctl status --no-pager -n 5 -- "$1" >&2; exit 1; fi`, name, action, strings.Join(h.Carrier(), " "))
	return err
}

// SaveUnit writes a unit of the administrator's own, or with override a drop-in next to the
// packaged one; an empty override takes it away. systemd checks it before it counts.
func SaveUnit(ctx context.Context, h Host, name, text string, override bool) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	path := "/etc/systemd/system/" + name
	if override {
		path += ".d/virtomir.conf"
	} else if strings.TrimSpace(text) == "" {
		return invalidf("the unit is empty")
	}
	_, err := run(ctx, h, []byte(text), needSystemd+`set -e
f=$1; u=$2; d=${f%/*}; mkdir -p "$d"
old=$(mktemp); new=$(mktemp); had=; if [ -e "$f" ]; then cp -p "$f" "$old"; had=1; fi
cat >"$new"
back() { if [ -n "$had" ]; then cp -p "$old" "$f"; else rm -f "$f"; fi; systemctl daemon-reload; rm -f "$old" "$new"; }
if [ -s "$new" ]; then cat "$new" >"$f"; chmod 644 "$f"; else rm -f "$f"; rmdir "$d" 2>/dev/null || true; fi
command -v restorecon >/dev/null 2>&1 && restorecon "$f" 2>/dev/null || true
systemctl daemon-reload
if [ -s "$new" ] && command -v systemd-analyze >/dev/null 2>&1; then
  if ! why=$(systemd-analyze verify --man=no "$u" 2>&1); then back; echo "systemd refuses it: $why" >&2; exit 1; fi
fi
state=$(systemctl show --value -p LoadState -- "$u")
case $state in bad-setting|error) why=$(systemctl show --value -p LoadError -- "$u"); back; echo "systemd refuses it: $why" >&2; exit 1 ;; esac
rm -f "$old" "$new"`, path, name)
	return err
}

// DeleteUnit stops and removes a unit of the administrator's own.
func DeleteUnit(ctx context.Context, h Host, name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	if slices.Contains(h.Carrier(), name) {
		return refusedf("VirtoMir reaches this server through %s", name)
	}
	_, err := sh(ctx, h, needSystemd+`f=/etc/systemd/system/$1
[ -f "$f" ] && [ ! -L "$f" ] || { echo "$1 belongs to a package: remove the package, or disable it." >&2; exit 1; }
systemctl disable --now -- "$1" >/dev/null 2>&1; rm -f "$f"; rm -f "$f.d/virtomir.conf"; rmdir "$f.d" 2>/dev/null; systemctl daemon-reload`, name)
	return err
}

// ---- Processes -----------------------------------------------------------------------------

// Process is a running program.
type Process struct {
	PID     int     `json:"pid"`
	Parent  int     `json:"parent"`
	User    string  `json:"user"`
	State   string  `json:"state"`
	Nice    int     `json:"nice"`
	Threads int     `json:"threads"`
	CPU     float64 `json:"cpuPercent"` // of one CPU, over the last second
	Memory  int64   `json:"memoryBytes"`
	Seconds int64   `json:"seconds"`
	Command string  `json:"command"`
}

// Processes lists them; the CPU use is measured over a second, not since each one's start.
func Processes(ctx context.Context, h Host) ([]Process, error) {
	if w, ok := h.(Windows); ok {
		return w.processes(ctx)
	}
	out, err := sh(ctx, h, `ticks() { cat /proc/[0-9]*/stat 2>/dev/null; }
echo @@hz; getconf CLK_TCK; echo @@a; cut -d' ' -f1 /proc/uptime; ticks; sleep 1; echo @@b; cut -d' ' -f1 /proc/uptime; ticks
echo @@ps; if p=$(ps -eo pid=,ppid=,user:32=,stat=,ni=,nlwp=,rss=,etimes=,args= -ww 2>/dev/null); then printf '%s\n' "$p" | cut -c1-600; exit; fi
# BusyBox's ps knows little of that; /proc has it all.
up=$(cut -d. -f1 /proc/uptime); hz=$(getconf CLK_TCK 2>/dev/null || echo 100); for d in /proc/[0-9]*; do { read -r s <"$d/stat"; } 2>/dev/null || continue
c=$(tr '\000\n' '  ' <"$d/cmdline" 2>/dev/null); n=${s#*(}; n=${n%)*}; set -- ${s##*) }; i=0; while read -r k v _; do [ "$k" != Uid: ] || { i=$v; break; }; done <"$d/status" 2>/dev/null
echo "${d#/proc/} $2 $i $1 ${17} ${18} $((${22} * 4)) $((up - ${20} / hz)) ${c:-[$n]}"; done | awk 'NR==FNR{split($0,a,":");u[a[3]]=a[1];next}{if($3 in u)$3=u[$3];print}' /etc/passwd - | cut -c1-600`)
	if err != nil {
		return nil, err
	}
	return parseProcesses(out), nil
}

func parseProcesses(out []byte) []Process {
	s := sections(out)
	hz, _ := strconv.ParseFloat(strings.TrimSpace(s["hz"]), 64)
	if hz <= 0 {
		hz = 100
	}
	type use struct{ ticks, start float64 }
	read := func(text string) (at float64, m map[int]use) {
		m = map[int]use{}
		for i, l := range lines(text) {
			if i == 0 {
				at, _ = strconv.ParseFloat(strings.TrimSpace(l), 64)
				continue
			}
			id, _, _ := strings.Cut(l, " ")
			rest := l[strings.LastIndex(l, ")")+1:] // the name in between may hold anything
			f := strings.Fields(rest)
			if pid, err := strconv.Atoi(id); err == nil && len(f) > 19 {
				u, _ := strconv.ParseFloat(f[11], 64)
				k, _ := strconv.ParseFloat(f[12], 64)
				st, _ := strconv.ParseFloat(f[19], 64)
				m[pid] = use{u + k, st}
			}
		}
		return at, m
	}
	t0, a := read(s["a"])
	t1, b := read(s["b"])
	list := []Process{}
	for _, l := range lines(s["ps"]) {
		f := strings.Fields(l)
		if len(f) < 9 {
			continue
		}
		p := Process{User: f[2], State: f[3], Command: strings.Join(f[8:], " ")}
		p.PID, _ = strconv.Atoi(f[0])
		p.Parent, _ = strconv.Atoi(f[1])
		p.Nice, _ = strconv.Atoi(f[4])
		p.Threads, _ = strconv.Atoi(f[5])
		kib, _ := strconv.ParseInt(f[6], 10, 64)
		p.Memory = kib << 10
		p.Seconds, _ = strconv.ParseInt(f[7], 10, 64)
		if y, ok := b[p.PID]; ok && t1 > t0 {
			if x, ok := a[p.PID]; ok && x.start == y.start && y.ticks > x.ticks {
				p.CPU = (y.ticks - x.ticks) / hz / (t1 - t0) * 100
			}
		}
		list = append(list, p)
	}
	return list
}

// Signals a process can get from here.
var Signals = []string{"TERM", "KILL", "HUP", "INT", "STOP", "CONT", "USR1", "USR2"}

// Signal sends one to a process.
func Signal(ctx context.Context, h Host, pid int, sig string) error {
	if w, ok := h.(Windows); ok {
		if pid < 5 {
			return invalidf("Windows itself is not ended")
		}
		return w.ps(ctx, nil, `Stop-Process -Id ([int]$a[0]) -Force`, strconv.Itoa(pid))
	}
	if !slices.Contains(Signals, sig) {
		return invalidf("%q is not a signal that is sent from here", sig)
	}
	if pid < 2 {
		return refusedf("process %d is the system itself: restart the server instead", pid)
	}
	_, err := sh(ctx, h, `[ -d "/proc/$1" ] || { echo "Process $1 has already ended." >&2; exit 44; }
kill -s "$2" "$1"`, strconv.Itoa(pid), sig)
	return err
}

// Renice changes a process's priority: -20 goes first, 19 last.
func Renice(ctx context.Context, h Host, pid, nice int) error {
	if pid < 1 || nice < -20 || nice > 19 {
		return invalidf("the priority is between -20 (first) and 19 (last)")
	}
	_, err := sh(ctx, h, `renice -n "$2" -p "$1" >/dev/null`, strconv.Itoa(pid), strconv.Itoa(nice))
	return err
}
