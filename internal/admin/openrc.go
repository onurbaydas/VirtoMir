package admin

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// openrc comes before every script. On a server that OpenRC runs (Alpine, Gentoo) it gives the
// scripts a systemctl that does with OpenRC what they ask systemd for, so that each of them is
// written once. Its services are called nginx.service here as well.
const openrc = `if [ ! -d /run/systemd/system ] && command -v rc-service >/dev/null 2>&1; then
systemctl() (
  now=; quiet=; value=; props=; failed=; cmd=
  while [ $# -gt 0 ]; do case $1 in
    --now) now=1 ;; -q | --quiet) quiet=1 ;; --value) value=1 ;; --failed) failed=1 ;; -p) props=$2; shift ;; -n) shift ;; --) shift; break ;; -*) ;;
    *) [ -z "$cmd" ] || break; cmd=$1 ;; esac; shift; done
  [ "$1" != -- ] || shift
  st() { if [ -e "/run/openrc/failed/$1" ] || rc-status -C -c 2>/dev/null | grep -qx "[ ]*$1"; then echo failed failed; elif [ -e "/run/openrc/started/$1" ]; then echo active running; elif [ -e "/run/openrc/starting/$1" ] || [ -e "/run/openrc/inactive/$1" ]; then echo activating start; else echo inactive dead; fi; }
  en() { ls /etc/runlevels/*/"$1" >/dev/null 2>&1 && echo enabled || echo disabled; }
  about() { sed -n 's/^description="\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "/etc/init.d/$1" | head -1; }
  case $cmd in
  daemon-reload | reset-failed) exit 0 ;;
  list-units | list-unit-files)
    if [ -n "$failed" ]; then rc-status -C -c 2>/dev/null | awk 'NF==1{print $1 ".service"}'; exit 0; fi
    for f in /etc/init.d/*; do n=${f##*/}; [ -x "$f" ] && case $n in functions.sh | *.*) continue ;; esac
      if [ "$cmd" = list-units ]; then echo "$n.service loaded $(st "$n") $(about "$n")"; else echo "$n.service $(en "$n")"; fi; done; exit 0 ;;
  esac
  r=0; for u; do n=${u%.service}
    case $n in smbd) [ -e /etc/init.d/smbd ] || n=samba ;; wg-quick@*) n=wg-quick.${n#*@}; [ -e "/etc/init.d/$n" ] || [ ! -e "/etc/wireguard/${n#*.}.conf" ] || ln -s wg-quick "/etc/init.d/$n" ;; esac; f=/etc/init.d/$n
    if [ "$cmd" = show ]; then
      if [ -f "$f" ]; then set -- $(st "$n"); a=$1; s=$2; l=loaded; id=$n.service; e=$(en "$n"); d=$(about "$n"); p=$(cat "/run/$n.pid" "/run/$n/$n.pid" 2>/dev/null | head -1); else a=inactive; s=dead; l=not-found; id=$u; e=; d=; f=; p=; fi
      if [ -n "$value" ]; then case $props in Id) echo "$id" ;; LoadState) echo $l ;; ActiveState) echo "$a" ;; SubState) echo "$s" ;; UnitFileState) echo "$e" ;; FragmentPath) echo "$f" ;; MainPID) echo "${p:-0}" ;; Description) echo "$d" ;; *) echo ;; esac
      else printf 'Id=%s\nNames=%s %s\nDescription=%s\nLoadState=%s\nActiveState=%s\nSubState=%s\nUnitFileState=%s\nFragmentPath=%s\nMainPID=%s\n\n' "$id" "$id" "$u" "$d" $l "$a" "$s" "$e" "$f" "${p:-0}"; fi
      continue
    fi
    if [ ! -x "$f" ]; then [ -n "$quiet" ] || case $cmd in is-*) echo inactive ;; *) echo "This server has no service $n." >&2 ;; esac; r=5; continue; fi
    case $cmd in
    reload-or-restart) c=restart; ! [ -e "/run/openrc/started/$n" ] || c=reload; rc-service "$n" $c >&2 || rc-service "$n" restart >&2 || r=1 ;;
    start | stop | restart | reload) if o=$(rc-service "$n" "$cmd" 2>&1); then :; else r=$?; printf '%s\n' "$o" >&2; fi ;;
    enable) rc-update -q add "$n" default >/dev/null 2>&1; [ "$(en "$n")" = enabled ] || r=1; [ -z "$now" ] || rc-service "$n" start >&2 || r=1 ;;
    disable) rc-update -q -a del "$n" >/dev/null 2>&1; [ -z "$now" ] || rc-service "$n" stop >&2 || r=1 ;;
    is-active) set -- $(st "$n"); [ -n "$quiet" ] || echo "$1"; [ "$1" = active ] || r=3 ;;
    is-enabled) [ -n "$quiet" ] || en "$n"; [ "$(en "$n")" = enabled ] || r=1 ;;
    status) rc-service "$n" status || r=3; tail -n 5 "/var/log/$n.log" 2>/dev/null ;;
    *) echo "OpenRC, which runs the services of this server, has no \"$cmd\"." >&2; r=1 ;;
    esac; done; exit $r
)
fi
`

// needInit lets a script run where systemd or OpenRC runs the services.
const needInit = `[ -d /run/systemd/system ] || command -v rc-service >/dev/null 2>&1 || { echo "Neither systemd nor OpenRC runs the services of this server." >&2; exit 1; }
`

// The log of a server without systemd's journal: what syslog wrote. A line is like
//
//	Dec 31 17:00:04 host auth.info sshd[3250]: text
var syslogRE = regexp.MustCompile(`^(?:(\w{3} [ \d]\d \d\d:\d\d:\d\d)|(\d{4}-\d\d-\d\dT\S+)) \S+ (?:(\w+)\.(\w+) )?([^\s:\[]+)(?:\[(\d+)\])?: ?(.*)$`)

func parseSyslog(text string, q LogQuery, now, boot time.Time) LogPage {
	p := LogPage{Entries: []LogEntry{}, Cursor: q.After}
	since, until := when(q.Since, now), when(q.Until, now)
	if q.Boot {
		since = boot
	}
	var after time.Time
	seen := 0
	if s, n, ok := strings.Cut(strings.TrimPrefix(q.After, "syslog="), ";"); ok && q.After != "" {
		sec, _ := strconv.ParseInt(s, 10, 64)
		after = time.Unix(sec, 0)
		seen, _ = strconv.Atoi(n)
	}
	levels := map[string]int{"emerg": 0, "panic": 0, "alert": 1, "crit": 2, "err": 3, "error": 3, "warn": 4, "warning": 4, "notice": 5, "info": 6, "debug": 7}
	var last time.Time
	same := 0
	for _, l := range lines(text) {
		m := syslogRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		e := LogEntry{Source: m[5], Unit: m[5] + ".service", Priority: 6, Message: strings.ToValidUTF8(m[7], "�")}
		if m[2] != "" {
			e.Time, _ = time.Parse(time.RFC3339, m[2])
		} else if t, err := time.ParseInLocation("Jan _2 15:04:05 2006", m[1]+" "+strconv.Itoa(now.Year()), now.Location()); err == nil {
			if t.After(now.Add(24 * time.Hour)) { // syslog leaves the year out: this is last year's
				t = t.AddDate(-1, 0, 0)
			}
			e.Time = t
		}
		e.Time = e.Time.UTC()
		if n, ok := levels[m[4]]; ok {
			e.Priority = n
		}
		e.PID, _ = strconv.Atoi(m[6])
		if e.Time.Unix() == last.Unix() {
			same++
		} else {
			last, same = e.Time, 1
		}
		if q.After != "" && (e.Time.Unix() < after.Unix() || e.Time.Unix() == after.Unix() && same <= seen) {
			continue
		}
		p.Cursor = "syslog=" + strconv.FormatInt(e.Time.Unix(), 10) + ";" + strconv.Itoa(same)
		if ownNote(e) || q.Priority >= 0 && e.Priority > q.Priority || q.Unit != "" && !strings.HasPrefix(e.Source, strings.TrimSuffix(q.Unit, ".service")) || q.Kernel && e.Source != "kernel" ||
			q.Text != "" && !strings.Contains(strings.ToLower(e.Source+" "+e.Message), strings.ToLower(q.Text)) || !since.IsZero() && e.Time.Before(since) || !until.IsZero() && e.Time.After(until) {
			continue
		}
		p.Entries = append(p.Entries, e)
	}
	p.Entries = slices.Clone(p.Entries[max(0, len(p.Entries)-q.Lines):])
	return p
}

// when reads what journalctl takes as a time: -1h, today, 2026-12-31 10:00.
func when(s string, now time.Time) time.Time {
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch s {
	case "":
		return time.Time{}
	case "now":
		return now
	case "today":
		return midnight
	case "yesterday":
		return midnight.AddDate(0, 0, -1)
	}
	if m := regexp.MustCompile(`^-?(\d+)([a-z]+)$`).FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		return now.Add(-time.Duration(n) * map[string]time.Duration{"s": time.Second, "m": time.Minute, "min": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour}[m[2]])
	}
	for _, f := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(f, strings.Replace(s, "T", " ", 1), now.Location()); err == nil {
			return t
		}
	}
	return time.Time{}
}

func syslog(ctx context.Context, h Host, q LogQuery) (LogPage, error) {
	out, err := sh(ctx, h, `f=; for x in /var/log/messages /var/log/syslog; do [ -f "$x" ] && { f=$x; break; }; done
[ -n "$f" ] || { echo "This server has neither systemd's journal nor a syslog in /var/log/messages." >&2; exit 1; }
echo @@now; date +%s; date +%z; cut -d. -f1 /proc/uptime; echo @@log; cat "$f.0" "$f.1" "$f" 2>/dev/null | tail -c 1500000`)
	if err != nil {
		return LogPage{}, err
	}
	s := sections(out)
	f := append(lines(s["now"]), "", "", "")
	sec, _ := strconv.ParseInt(f[0], 10, 64)
	up, _ := strconv.ParseInt(f[2], 10, 64)
	zone := time.UTC
	if z, err := time.Parse("-0700", f[1]); err == nil {
		zone = z.Location()
	}
	return parseSyslog(s["log"], q, time.Unix(sec, 0).In(zone), time.Unix(sec-up, 0)), nil
}
