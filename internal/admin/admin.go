// Package admin manages the operating system of a server: its services, processes, logs,
// packages, users, files and the software on it (ADR-0087). A server is this host, a machine
// through its guest agent, or any Linux reached over SSH; nothing is installed on it. Every
// module speaks to it through Host, with one POSIX shell script per question, and keeps
// nothing of its own: the server is the only source of truth.
package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// Errors the API tells apart.
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
	// ErrRefused is a no of the server, or of VirtoMir on its behalf, in words for a person.
	ErrRefused = errors.New("refused")
	// ErrChanged: the file is not the one that was read.
	ErrChanged = errors.New("changed meanwhile")
)

type said struct {
	class error
	text  string
}

func (e *said) Error() string { return e.text }
func (e *said) Unwrap() error { return e.class }

func invalidf(f string, a ...any) error  { return &said{ErrInvalid, fmt.Sprintf(f, a...)} }
func refusedf(f string, a ...any) error  { return &said{ErrRefused, fmt.Sprintf(f, a...)} }
func notFoundf(f string, a ...any) error { return &said{ErrNotFound, fmt.Sprintf(f, a...)} }

// Cmd is a program to run as root, with what it reads.
type Cmd struct {
	Argv []string
	In   []byte
}

// Result is what a program left behind.
type Result struct {
	Out, Err []byte
	Code     int
}

// Host runs programs on a server. An error means that the program could not be run at all; one
// that ran and failed has its Code.
type Host interface {
	Do(ctx context.Context, c Cmd) (Result, error)
	// Carrier is the unit the connection hangs on (sshd, the guest agent, virtomird): it is
	// not stopped from here.
	Carrier() []string
}

// Sheller is a Host with a terminal; argv empty: a root shell.
type Sheller interface {
	Shell(ctx context.Context, argv []string) (engines.Terminal, error)
}

// Streamer is a Host whose programs can be followed while they run.
type Streamer interface {
	Stream(ctx context.Context, c Cmd, out, errout io.Writer) (code int, err error)
}

// maxOut bounds one answer: a guest agent's passes libvirt in one message of at most 4 MiB.
const maxOut = 2 << 20

// run gives script its args as $1, $2 …, never as part of its text, and returns what it
// printed. A failure carries the script's last words.
func run(ctx context.Context, h Host, in []byte, script string, args ...string) ([]byte, error) {
	r, err := h.Do(ctx, scriptCmd(in, script, args))
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return r.Out, failed(r)
	}
	return r.Out, nil
}

func scriptCmd(in []byte, script string, args []string) Cmd {
	return Cmd{Argv: append([]string{"/bin/sh", "-c", "export LC_ALL=C PATH=\"$PATH:/usr/local/sbin:/usr/sbin:/sbin\"\n" + openrc + script, "virtomir"}, args...), In: in}
}

func sh(ctx context.Context, h Host, script string, args ...string) ([]byte, error) {
	return run(ctx, h, nil, script, args...)
}

// Exit codes the scripts use to say what went wrong.
const (
	codeNotFound = 44
	codeChanged  = 45
)

func failed(r Result) error {
	msg := lastWords(string(r.Err))
	if msg == "" {
		msg = lastWords(string(r.Out))
	}
	if msg == "" {
		msg = fmt.Sprintf("the command failed with code %d", r.Code)
	}
	switch r.Code {
	case codeNotFound:
		return &said{ErrNotFound, msg}
	case codeChanged:
		return &said{ErrChanged, msg}
	}
	return &said{ErrRefused, msg}
}

// lastWords are the last lines of a complaint, the part that says why.
func lastWords(s string) string {
	lines := strings.Split(strings.TrimSpace(strings.ToValidUTF8(s, "�")), "\n")
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	s = strings.TrimSpace(strings.Join(lines, "\n"))
	if len(s) > 900 {
		s = s[len(s)-900:]
		for !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
	}
	return s
}

// sections splits the answer of a script that asks several things: a line "@@name" starts each.
func sections(out []byte) map[string]string {
	m := map[string]string{}
	name := ""
	var b strings.Builder
	for l := range strings.Lines(string(out)) {
		if n, ok := strings.CutPrefix(l, "@@"); ok {
			m[name] = b.String()
			b.Reset()
			name = strings.TrimSpace(n)
			continue
		}
		b.WriteString(l)
	}
	m[name] = b.String()
	return m
}

// pairs reads KEY=value lines; quotes around a value go.
func pairs(s string) map[string]string {
	m := map[string]string{}
	for l := range strings.Lines(s) {
		if k, v, ok := strings.Cut(strings.TrimRight(l, "\r\n"), "="); ok {
			if len(v) > 1 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
			m[strings.TrimSpace(k)] = v
		}
	}
	return m
}

func lines(s string) []string {
	out := []string{}
	for l := range strings.Lines(s) {
		if l = strings.TrimRight(l, "\r\n"); strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// stream runs a script that takes long and tells w what it prints, as it comes where the
// connection can; its last words explain a failure.
func stream(ctx context.Context, h Host, script string, w io.Writer, args ...string) error {
	c := scriptCmd(nil, script, args)
	var end tail
	w = io.MultiWriter(w, &end)
	if s, ok := h.(Streamer); ok {
		code, err := s.Stream(ctx, c, w, w)
		if err == nil && code != 0 {
			err = failed(Result{Err: end.b, Code: code})
		}
		return err
	}
	r, err := h.Do(ctx, c)
	if err != nil {
		return err
	}
	_, _ = w.Write(r.Out)
	if r.Code != 0 {
		return failed(r)
	}
	return nil
}

// Run runs a line of shell as root and returns both outputs, the first 512 KiB of them.
func Run(ctx context.Context, h Host, command string) (string, int, error) {
	if strings.TrimSpace(command) == "" || len(command) > 100000 {
		return "", 0, invalidf("write the command to run")
	}
	if w, ok := h.(Windows); ok {
		var out struct {
			Text string
			Code int
		}
		err := w.ps(ctx, &out, `$t=& powershell.exe -NoProfile -NonInteractive -Command $a[0] 2>&1|Out-String;@{Text=$t;Code=$LASTEXITCODE}|ConvertTo-Json -Compress`, command)
		return out.Text, out.Code, err
	}
	r, err := h.Do(ctx, scriptCmd([]byte(command), `o=$(mktemp) || exit 1; t=$(mktemp); cat >"$t"; cd / ; /bin/sh "$t" >"$o" 2>&1 </dev/null; c=$?; head -c 524288 "$o"; rm -f "$o" "$t"; exit $c`, nil))
	return strings.ToValidUTF8(string(r.Out), "�"), r.Code, err
}
