package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// ---- This host ------------------------------------------------------------------------------

// Local is the host VirtoMir runs on.
type Local struct{}

func (Local) Carrier() []string { return []string{"virtomird.service"} }

func (l Local) Do(ctx context.Context, c Cmd) (Result, error) {
	var out, errb bytes.Buffer
	code, err := l.Stream(ctx, c, &out, &errb)
	return Result{Out: out.Bytes(), Err: errb.Bytes(), Code: code}, err
}

func (Local) Stream(ctx context.Context, c Cmd, out, errout io.Writer) (int, error) {
	if sandboxed() {
		code, err := streamUnit(ctx, c, out, errout)
		if ctx.Err() != nil {
			err = fmt.Errorf("the command did not end in time: %w", ctx.Err())
		}
		return code, err
	}
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(c.In)
	cmd.Stdout, cmd.Stderr = out, errout
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return 0, fmt.Errorf("the command did not end in time: %w", ctx.Err())
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	}
	return 0, err
}

func (Local) Shell(ctx context.Context, argv []string) (engines.Terminal, error) {
	if len(argv) == 0 {
		argv = []string{"/bin/sh", "-c", loginShell}
	}
	if sandboxed() {
		argv = unitArgv(argv, "--pty")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	return engines.StartPTY(cmd)
}

// loginShell is the user's own shell, as after signing in.
const loginShell = `cd ~ 2>/dev/null; export TERM=xterm-256color; s=$(getent passwd "$(id -un)" | cut -d: -f7); [ -x "$s" ] || s=/bin/sh; exec "$s" -l`

// ---- A machine, through its guest agent ------------------------------------------------------

// Agent runs a program inside a machine and waits for it.
type Agent interface {
	GuestExecIn(ctx context.Context, uuid string, argv []string, in []byte) (out, errout []byte, code int, err error)
}

// Guest is a machine of this host.
type Guest struct {
	Agent Agent
	UUID  string
}

func (Guest) Carrier() []string { return []string{"qemu-guest-agent.service", "qemu-ga.service"} }

func (g Guest) Do(ctx context.Context, c Cmd) (Result, error) {
	out, errb, code, err := g.Agent.GuestExecIn(ctx, g.UUID, c.Argv, c.In)
	return Result{Out: out, Err: errb, Code: code}, err
}

// ---- A server over SSH -----------------------------------------------------------------------

// Remote is a server reached over SSH with a key; one connection serves all calls.
type Remote struct {
	Addr string // host:port
	User string
	// Sudo is User's password for sudo; empty: root, or a user whose sudo asks for none.
	Sudo   string
	Config func(addr, user string) (*ssh.ClientConfig, error)

	mu sync.Mutex
	c  *ssh.Client
}

func (*Remote) Carrier() []string {
	return []string{"ssh.service", "sshd.service", "ssh.socket", "sshd.socket"}
}

// Close ends the connection; the next call makes a new one.
func (r *Remote) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c != nil {
		r.c.Close()
		r.c = nil
	}
}

func (r *Remote) client(ctx context.Context) (*ssh.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c != nil {
		return r.c, nil
	}
	cfg, err := r.Config(r.Addr, r.User)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 20 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", r.Addr)
	if err != nil {
		return nil, refusedf("%s does not answer over SSH: %v", r.Addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	c, chans, reqs, err := ssh.NewClientConn(conn, r.Addr, cfg)
	if err != nil {
		conn.Close()
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, refusedf("%s no longer accepts VirtoMir's key for %s; give the password once more", r.Addr, r.User)
		}
		return nil, refusedf("sign in to %s: %v", r.Addr, err)
	}
	_ = conn.SetDeadline(time.Time{})
	cl := ssh.NewClient(c, chans, reqs)
	r.c = cl
	go func() {
		_ = cl.Wait()
		r.mu.Lock()
		if r.c == cl {
			r.c = nil
		}
		r.mu.Unlock()
	}()
	return cl, nil
}

func (r *Remote) session(ctx context.Context) (*ssh.Session, error) {
	for try := 0; ; try++ {
		c, err := r.client(ctx)
		if err != nil {
			return nil, err
		}
		s, err := c.NewSession()
		if err == nil {
			return s, nil
		}
		// A connection that died in its sleep is replaced once; a server that is full stays so.
		var full *ssh.OpenChannelError
		if try > 0 || errors.As(err, &full) {
			return nil, refusedf("%s opens no further session: %v", r.Addr, err)
		}
		r.Close()
	}
}

// words is argv as a line for a shell.
func words(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = quote(a)
	}
	return strings.Join(q, " ")
}

const sudoMark = "virtomir-input-follows"

// scriptOf splits a script's argv (scriptCmd): sudo writes every argument to the server's log,
// so a script goes in by the input, before what it reads itself.
func scriptOf(argv []string) (script string, rest []string, ok bool) {
	if len(argv) > 3 && argv[0] == "/bin/sh" && argv[1] == "-c" && argv[3] == "virtomir" && !strings.Contains(argv[2], sudoMark) {
		return argv[2], argv[4:], true
	}
	return "", nil, false
}

// line is argv for the server's shell, as root. sudo reads its password first, then the
// program the rest.
func (r *Remote) line(argv []string) string {
	s := words(argv)
	if r.User == "root" {
		return s
	}
	how := "sudo -n --"
	if r.Sudo != "" {
		how = "sudo -k -S -p '' --"
	}
	if _, rest, ok := scriptOf(argv); ok {
		return strings.TrimSpace(how + " /bin/sh -c 'while IFS= read -r l; do [ \"$l\" = \"$0\" ] && break; done; s=; while IFS= read -r l; do [ \"$l\" = \"$0\" ] && break; s=\"$s$l\n\"; done; exec /bin/sh -c \"$s\" virtomir \"$@\"' " + sudoMark + " " + words(rest))
	}
	if r.Sudo != "" {
		// Whether sudo asks for the password or not, the program must not see it: what comes
		// before the mark is dropped.
		return how + " /bin/sh -c 'while IFS= read -r l; do [ \"$l\" = \"$0\" ] && break; done; exec \"$@\"' " + sudoMark + " " + s
	}
	return how + " " + s
}

func (r *Remote) stdin(argv []string, in []byte) []byte {
	if r.User == "root" {
		return in
	}
	b := ""
	if r.Sudo != "" {
		b = r.Sudo + "\n" + sudoMark + "\n"
	}
	if script, _, ok := scriptOf(argv); ok {
		if r.Sudo == "" {
			b = sudoMark + "\n"
		}
		b += script + "\n" + sudoMark + "\n"
	}
	return append([]byte(b), in...)
}

func (r *Remote) Do(ctx context.Context, c Cmd) (Result, error) {
	var out, errb bytes.Buffer
	code, err := r.Stream(ctx, c, &out, &errb)
	return Result{Out: out.Bytes(), Err: errb.Bytes(), Code: code}, err
}

func (r *Remote) Stream(ctx context.Context, c Cmd, out, errb io.Writer) (int, error) {
	s, err := r.session(ctx)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	s.Stdin, s.Stdout, s.Stderr = bytes.NewReader(r.stdin(c.Argv, c.In)), out, errb
	if err := s.Start(r.line(c.Argv)); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case <-ctx.Done():
		_ = s.Signal(ssh.SIGTERM)
		s.Close()
		<-done
		return 0, fmt.Errorf("%s did not answer in time: %w", r.Addr, ctx.Err())
	case err = <-done:
	}
	var exit *ssh.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitStatus(), nil
	case err != nil:
		return 0, refusedf("the connection to %s broke: %v", r.Addr, err)
	}
	return 0, nil
}

// Shell opens a terminal. Without argv it is the signed-in user's own shell, as with ssh.
func (r *Remote) Shell(ctx context.Context, argv []string) (engines.Terminal, error) {
	s, err := r.session(ctx)
	if err != nil {
		return nil, err
	}
	in, err := s.StdinPipe()
	if err != nil {
		s.Close()
		return nil, err
	}
	pr, pw := io.Pipe()
	s.Stdout, s.Stderr = pw, pw
	err = s.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{})
	if err == nil {
		if len(argv) == 0 {
			err = s.Shell()
		} else {
			l := words(argv)
			if r.User != "root" {
				l = "sudo -- " + l // the terminal can ask
			}
			err = s.Start(l)
		}
	}
	if err != nil {
		s.Close()
		return nil, refusedf("%s gives no terminal: %v", r.Addr, err)
	}
	go func() { _ = s.Wait(); pw.Close() }()
	return &sshTerminal{s: s, in: in, out: pr}, nil
}

type sshTerminal struct {
	s   *ssh.Session
	in  io.WriteCloser
	out *io.PipeReader
}

func (t *sshTerminal) Read(p []byte) (int, error)  { return t.out.Read(p) }
func (t *sshTerminal) Write(p []byte) (int, error) { return t.in.Write(p) }
func (t *sshTerminal) Close() error                { t.out.Close(); return t.s.Close() }
func (t *sshTerminal) Resize(c, r int) error       { return t.s.WindowChange(r, c) }

// lockedWriter lets a program's two outputs share one writer.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
