package admin

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// LogQuery narrows the journal.
type LogQuery struct {
	Unit     string
	Priority int    // 0–7: this and worse; negative: all
	Text     string // has to be in the message
	Since    string // like "-1h", "today", "2026-12-31 10:00"
	Until    string
	Boot     bool   // since the last start
	Kernel   bool   // the kernel's own messages
	After    string // the cursor of the last entry: only what came later
	Lines    int
}

// LogEntry is one message of the journal.
type LogEntry struct {
	Time     time.Time `json:"time"`
	Priority int       `json:"priority"`
	Source   string    `json:"source"`
	Unit     string    `json:"unit,omitempty"`
	PID      int       `json:"pid,omitempty"`
	Message  string    `json:"message"`
}

// LogPage is a stretch of the journal, the oldest first; Cursor asks for what follows.
type LogPage struct {
	Entries []LogEntry `json:"entries"`
	Cursor  string     `json:"cursor"`
}

var (
	whenRE   = regexp.MustCompile(`^(-?\d{1,6}(s|m|min|h|d|w)|today|yesterday|now|\d{4}-\d\d-\d\d([ T]\d\d:\d\d(:\d\d)?)?)$`)
	cursorRE = regexp.MustCompile(`^[a-z0-9=;-]{10,300}$`)
)

// Journal reads the journal.
func Journal(ctx context.Context, h Host, q LogQuery) (LogPage, error) {
	if w, ok := h.(Windows); ok {
		return w.journal(ctx, q)
	}
	if q.Lines <= 0 || q.Lines > 2000 {
		q.Lines = 300
	}
	a := []string{"--no-pager", "--output=json", "--all", "--lines=" + strconv.Itoa(q.Lines)}
	if q.Unit != "" {
		if err := checkUnit(q.Unit); err != nil {
			return LogPage{}, err
		}
		a = append(a, "--unit="+q.Unit)
	}
	if q.Priority >= 0 && q.Priority <= 7 {
		a = append(a, "--priority="+strconv.Itoa(q.Priority))
	}
	for flag, v := range map[string]string{"--since=": q.Since, "--until=": q.Until} {
		if v == "" {
			continue
		}
		if !whenRE.MatchString(v) {
			return LogPage{}, invalidf("%q is not a time (like -1h, today or 2026-12-31 10:00)", v)
		}
		a = append(a, flag+strings.Replace(v, "T", " ", 1))
	}
	if q.Boot {
		a = append(a, "--boot")
	}
	if q.Kernel {
		a = append(a, "--dmesg")
	}
	if q.After != "" {
		if !cursorRE.MatchString(q.After) {
			return LogPage{}, invalidf("that is not a place in the journal")
		}
		a = append(a, "--after-cursor="+q.After)
	}
	// --grep came with systemd 237 and is missing where it was built without PCRE: the text is
	// looked for here instead, in more lines than are shown.
	if q.Text != "" {
		a[3] = "--lines=20000"
	}
	out, err := sh(ctx, h, `t=$1; n=$2; shift 2; command -v journalctl >/dev/null || { echo @@syslog; exit 0; }
if [ -z "$t" ]; then journalctl "$@" | head -c 2000000; else journalctl "$@" | grep -aiF -- "$t" | tail -n "$n" | head -c 2000000; fi`, append([]string{q.Text, strconv.Itoa(q.Lines)}, a...)...)
	if err != nil {
		return LogPage{}, err
	}
	if strings.HasPrefix(string(out), "@@syslog") {
		return syslog(ctx, h, q)
	}
	p := parseJournal(out)
	if p.Cursor == "" {
		p.Cursor = q.After
	}
	return p, nil
}

// ownNote is what sudo writes down of VirtoMir's own scripts: page after page of shell.
func ownNote(e LogEntry) bool {
	return e.Source == "sudo" && (strings.Contains(e.Message, "(command continued)") || strings.Contains(e.Message, sudoMark))
}

func parseJournal(out []byte) LogPage {
	p := LogPage{Entries: []LogEntry{}}
	for _, l := range lines(string(out)) {
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(l), &m) != nil {
			continue
		}
		get := func(k string) string {
			var s string
			if json.Unmarshal(m[k], &s) == nil {
				return s
			}
			var raw []byte // not text: an array of numbers
			var ns []int
			if json.Unmarshal(m[k], &ns) == nil {
				for _, n := range ns {
					raw = append(raw, byte(n))
				}
			}
			return strings.ToValidUTF8(string(raw), "�")
		}
		e := LogEntry{Source: get("SYSLOG_IDENTIFIER"), Unit: get("_SYSTEMD_UNIT"), Message: get("MESSAGE"), Priority: 6}
		if e.Source == "" {
			e.Source = get("_COMM")
		}
		if n, err := strconv.Atoi(get("PRIORITY")); err == nil {
			e.Priority = n
		}
		e.PID, _ = strconv.Atoi(get("_PID"))
		us, _ := strconv.ParseInt(get("__REALTIME_TIMESTAMP"), 10, 64)
		e.Time = time.UnixMicro(us).UTC()
		if len(e.Message) > 8000 {
			e.Message = strings.ToValidUTF8(e.Message[:8000], "") + "…"
		}
		p.Cursor = get("__CURSOR")
		if !ownNote(e) {
			p.Entries = append(p.Entries, e)
		}
	}
	return p
}

// JournalUse says how much the journal takes; Vacuum shrinks it to at most mib.
func JournalUse(ctx context.Context, h Host) (string, error) {
	out, err := sh(ctx, h, `journalctl --disk-usage 2>&1`)
	return strings.TrimSpace(string(out)), err
}

// Vacuum deletes the oldest archived journals until mib are left.
func Vacuum(ctx context.Context, h Host, mib int) error {
	if mib < 16 {
		return invalidf("leave the journal at least 16 MiB")
	}
	_, err := sh(ctx, h, `journalctl --rotate >/dev/null 2>&1; journalctl --vacuum-size="$1M"`, strconv.Itoa(mib))
	return err
}

// LogFile is a file under /var/log.
type LogFile struct {
	Path    string    `json:"path"`
	Size    int64     `json:"sizeBytes"`
	Changed time.Time `json:"changed"`
}

// LogFiles lists the text logs, the newest first.
func LogFiles(ctx context.Context, h Host) ([]LogFile, error) {
	out, err := sh(ctx, h, `find /var/log -xdev -type f ! -path '/var/log/journal/*' ! -name '*.gz' ! -name '*.xz' ! -name '*.zst' ! -name '*.bz2' ! -name wtmp ! -name btmp ! -name lastlog -exec stat -c '%Y %s %n' {} + 2>/dev/null | sort -rn | head -500`)
	if err != nil {
		return nil, err
	}
	list := []LogFile{}
	for _, l := range lines(string(out)) {
		f := strings.SplitN(l, " ", 3)
		if len(f) < 3 {
			continue
		}
		at, _ := strconv.ParseInt(f[0], 10, 64)
		n, _ := strconv.ParseInt(f[1], 10, 64)
		list = append(list, LogFile{Path: f[2], Size: n, Changed: time.Unix(at, 0).UTC()})
	}
	return list, nil
}

// TailLog is the end of a file under /var/log, or its last lines with text.
func TailLog(ctx context.Context, h Host, path, text string, n int) (string, error) {
	if err := checkPath(path); err != nil {
		return "", err
	}
	if n <= 0 || n > 5000 {
		n = 500
	}
	out, err := sh(ctx, h, `p=$(readlink -f -- "$1") || exit 44
case $p in /var/log/*) ;; *) echo "Only files under /var/log are logs." >&2; exit 1 ;; esac
[ -f "$p" ] || { echo "$1 is not there." >&2; exit 44; }
if [ -z "$2" ]; then tail -n "$3" -- "$p"; else grep -aiF -- "$2" "$p" | tail -n "$3"; fi | tail -c 1500000`, path, text, strconv.Itoa(n))
	return strings.ToValidUTF8(string(out), "�"), err
}
