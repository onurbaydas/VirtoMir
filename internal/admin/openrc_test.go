package admin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyslog(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	text := `Dec 31 23:59:58 alp auth.info sshd[3250]: Accepted publickey for ops
Jan  1 09:00:00 alp daemon.err nginx: no such file
Jan  1 09:00:00 alp daemon.warn nginx[7]: careful
2027-01-01T09:30:00.123456+00:00 suse kernel: up
not a line of the log
`
	all := LogQuery{Priority: -1, Lines: 100}
	p := parseSyslog(text, all, now, time.Time{})
	if len(p.Entries) != 4 {
		t.Fatalf("%d entries: %+v", len(p.Entries), p.Entries)
	}
	e := p.Entries[0]
	if e.Time != time.Date(2026, 12, 31, 23, 59, 58, 0, time.UTC) || e.PID != 3250 || e.Unit != "sshd.service" || e.Priority != 6 || e.Message != "Accepted publickey for ops" {
		t.Errorf("first: %+v", e) // syslog leaves the year out
	}
	if p.Entries[1].Priority != 3 || p.Entries[2].Priority != 4 {
		t.Errorf("levels: %+v", p.Entries)
	}

	// Following: only what came after the cursor, also within the same second.
	head := parseSyslog(strings.Join(strings.SplitAfter(text, "\n")[:2], ""), all, now, time.Time{})
	q := all
	q.After = head.Cursor
	if next := parseSyslog(text, q, now, time.Time{}); len(next.Entries) != 2 || next.Entries[0].Message != "careful" {
		t.Errorf("after %q: %+v", head.Cursor, next.Entries)
	}
	q.After = p.Cursor
	if next := parseSyslog(text, q, now, time.Time{}); len(next.Entries) != 0 || next.Cursor != p.Cursor {
		t.Errorf("nothing new, but %+v", next)
	}

	for _, c := range []struct {
		q    LogQuery
		want int
	}{
		{LogQuery{Priority: 3, Lines: 9}, 1}, {LogQuery{Priority: -1, Lines: 9, Unit: "nginx.service"}, 2}, {LogQuery{Priority: -1, Lines: 9, Text: "PUBLICKEY"}, 1},
		{LogQuery{Priority: -1, Lines: 9, Since: "today"}, 3}, {LogQuery{Priority: -1, Lines: 9, Since: "-1h"}, 3}, {LogQuery{Priority: -1, Lines: 9, Until: "yesterday"}, 0},
		{LogQuery{Priority: -1, Lines: 9, Kernel: true}, 1}, {LogQuery{Priority: -1, Lines: 1}, 1},
	} {
		if p := parseSyslog(text, c.q, now, time.Time{}); len(p.Entries) != c.want {
			t.Errorf("%+v: %d entries, want %d", c.q, len(p.Entries), c.want)
		}
	}
}

// Through sudo a script goes in by the input: as an argument it would be in the server's log.
func TestSudoSeesNoScript(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	sudo := `#!/bin/sh
printf '%s\n' "$*" >>` + log + `
for a; do case $a in -S) IFS= read -r p; [ "$p" = secret ] || { echo wrong >&2; exit 1; } ;; esac; done
while [ "$1" != -- ]; do shift; done; shift; exec "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0o755); err != nil {
		t.Fatal(err)
	}
	argv := []string{"/bin/sh", "-c", "a='private words'\nprintf '%s|' \"$a\" \"$1\" \"$2\"; cat", "virtomir", "it's", `b "c" $d`}
	for _, pw := range []string{"", "secret"} {
		r := &Remote{User: "ops", Sudo: pw}
		c := exec.Command("/bin/sh", "-c", r.line(argv))
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		c.Stdin = strings.NewReader(string(r.stdin(argv, []byte("the input\nof it"))))
		out, err := c.CombinedOutput()
		if want := "private words|it's|b \"c\" $d|the input\nof it"; err != nil || string(out) != want {
			t.Errorf("password %q: %q %v, want %q", pw, out, err, want)
		}
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "private") || strings.Contains(string(b), "secret") || len(b) == 0 {
		t.Errorf("sudo was given %s", b)
	}
}

func TestApkNames(t *testing.T) {
	u := parseUpdates([]byte("@@pm\napk\n@@list\nInstalled:   Available:\nxz-libs-5.8.3-r0 < 5.8.5-r0\npy3-certifi-pyc-2026.2.25-r1 < 2026.10.23-r0\n"))
	if len(u.Packages) != 2 || u.Packages[0].Name != "xz-libs" || u.Packages[0].Version != "5.8.3-r0" || u.Packages[0].New != "5.8.5-r0" || u.Packages[1].Name != "py3-certifi-pyc" {
		t.Errorf("%+v", u.Packages)
	}
}
