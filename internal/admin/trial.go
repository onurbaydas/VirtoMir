package admin

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// A change that can cut the server off (network, firewall, SSH) is on trial: the server itself
// puts the old state back unless somebody who can still reach it says to keep the new one. The
// timer runs there, so it works with every connection gone.

const (
	trialDir     = "/var/lib/virtomir-admin/trial"
	trialSeconds = 90
)

// Trial is a change that waits to be confirmed.
type Trial struct {
	Pending bool      `json:"pending"`
	What    string    `json:"what,omitempty"`
	Until   time.Time `json:"until,omitzero"`
	// Seconds are left, by the server's own clock.
	Seconds int `json:"seconds,omitempty"`
}

type trial struct {
	what string
	// paths are files and folders that change; they are kept and put back.
	paths []string
	// before prints what restore needs besides the files; restore finds it in $d/state.
	before string
	// restore runs when the files are back.
	restore string
}

// trialTimer has what undoes a change that nobody keeps: a timer of systemd's, or without it a
// process that sleeps and belongs to no session.
const trialTimer = `timeroff() { if [ -d /run/systemd/system ]; then systemctl stop virtomir-trial.timer >/dev/null 2>&1; else p=$(cat "$d/pid" 2>/dev/null) && kill -- "-$p" 2>/dev/null; rm -f "$d/pid"; fi; }
timeron() { if [ -d /run/systemd/system ]; then systemctl is-active -q virtomir-trial.timer || systemctl is-active -q virtomir-trial.service; else kill -0 "$(cat "$d/pid" 2>/dev/null)" 2>/dev/null; fi; }
`

// quote makes one word of a shell command of s.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (t trial) script(apply string) string {
	b := &strings.Builder{}
	b.WriteString(trialTimer + `d=` + trialDir + `
[ -d /run/systemd/system ] || command -v setsid >/dev/null || { echo "This change could cut the server off, and neither systemd nor setsid is there to undo it." >&2; exit 1; }
if [ -e "$d/restore.sh" ]; then echo "Another change waits to be kept or undone first." >&2; exit 1; fi
umask 077; rm -rf "$d"; mkdir -p "$d/files" || exit 1
printf '%s\n' ` + quote(t.what) + ` >"$d/what"
`)
	for i, p := range t.paths {
		n := strconv.Itoa(i)
		b.WriteString("if [ -e " + quote(p) + " ]; then cp -a -- " + quote(p) + " \"$d/files/" + n + "\" || exit 1; fi\n")
	}
	if t.before != "" {
		b.WriteString("{ " + t.before + "\n} >\"$d/state\" 2>/dev/null\n")
	}
	b.WriteString("cat >\"$d/restore.sh\" <<'VIRTOMIR_END'\nexport LC_ALL=C PATH=\"$PATH:/usr/local/sbin:/usr/sbin:/sbin\"\n" + openrc + "d=" + trialDir + "\n")
	for i, p := range t.paths {
		n := strconv.Itoa(i)
		b.WriteString("rm -rf -- " + quote(p) + "; [ ! -e \"$d/files/" + n + "\" ] || cp -a -- \"$d/files/" + n + "\" " + quote(p) + "\n")
	}
	b.WriteString(t.restore + "\nrm -rf \"$d\"\nVIRTOMIR_END\n")
	b.WriteString(`timeroff; systemctl reset-failed virtomir-trial.service virtomir-trial.timer >/dev/null 2>&1
echo $(($(date +%s) + ` + strconv.Itoa(trialSeconds) + `)) >"$d/until"
if [ -d /run/systemd/system ]; then systemd-run -q --collect --unit=virtomir-trial --timer-property=AccuracySec=1s --on-active=` + strconv.Itoa(trialSeconds) + `s /bin/sh "$d/restore.sh"
else setsid /bin/sh -c 'echo $$ >"$1/pid"; sleep "$2"; exec /bin/sh "$1/restore.sh"' sh "$d" ` + strconv.Itoa(trialSeconds) + ` </dev/null >/dev/null 2>&1 & fi || { rm -rf "$d"; echo "The server cannot set a timer to undo this, so it was not done." >&2; exit 1; }
umask 022
cat >"$d/apply.sh" <<'VIRTOMIR_END'
export LC_ALL=C PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"
` + openrc + apply + `
VIRTOMIR_END
if ! why=$(/bin/sh "$d/apply.sh" "$@" 2>&1); then
  timeroff; /bin/sh "$d/restore.sh" >/dev/null 2>&1
  echo "Not changed, the old state is in place:" >&2; printf '%s\n' "$why" | tail -5 >&2; exit 1
fi`)
	return b.String()
}

func (t trial) run(ctx context.Context, h Host, in []byte, apply string, args ...string) error {
	_, err := run(ctx, h, in, t.script(apply), args...)
	return err
}

// TrialOf says whether a change waits. One whose timer went with a restart is undone now.
func TrialOf(ctx context.Context, h Host) (Trial, error) {
	if _, ok := h.(Windows); ok {
		return Trial{}, nil // nothing there is tried first
	}
	out, err := sh(ctx, h, trialTimer+`d=`+trialDir+`; [ -e "$d/restore.sh" ] || exit 0
if ! timeron; then /bin/sh "$d/restore.sh" >/dev/null 2>&1; exit 0; fi
date +%s; cat "$d/until" "$d/what"`)
	if err != nil {
		return Trial{}, err
	}
	l := lines(string(out))
	if len(l) < 3 {
		return Trial{}, nil
	}
	now, _ := strconv.ParseInt(l[0], 10, 64)
	until, _ := strconv.ParseInt(l[1], 10, 64)
	return Trial{Pending: true, What: l[2], Until: time.Unix(until, 0).UTC(), Seconds: int(max(until-now, 0))}, nil
}

// EndTrial keeps the change, or undoes it now.
func EndTrial(ctx context.Context, h Host, keep bool) error {
	_, err := sh(ctx, h, trialTimer+`d=`+trialDir+`; [ -e "$d/restore.sh" ] || { echo "There is no change to decide on: it was undone, or kept already." >&2; exit 44; }
if [ "$1" = keep ]; then timeroff || exit 1; rm -rf "$d"; exit 0; fi
if [ ! -d /run/systemd/system ]; then timeroff; exec setsid /bin/sh "$d/restore.sh" </dev/null >/dev/null 2>&1; fi
systemctl start --no-block virtomir-trial.service || exit 1; i=0; while [ -e "$d/restore.sh" ] && [ $i -lt 10 ]; do sleep 1; i=$((i+1)); done; true`, map[bool]string{true: "keep", false: "undo"}[keep])
	return err
}
