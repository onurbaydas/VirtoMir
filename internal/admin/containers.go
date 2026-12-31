package admin

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// Engines are the container engines of a server: the same drivers as on this host, whose
// calls travel through h.
func Engines(h Host) *engines.Manager {
	m := engines.Host()
	if _, ok := h.(Local); ok {
		return m
	}
	m.Run = runner{h}
	m.Look = (&finder{h: h}).look
	m.Dial = func(ctx context.Context, socket string) (net.Conn, error) { return newCallConn(ctx, h, socket), nil }
	m.OneCall = true
	m.Term = func(ctx context.Context, argv []string) (engines.Terminal, error) {
		s, ok := h.(Sheller)
		if !ok {
			return nil, ErrNoTerminal
		}
		return s.Shell(ctx, argv)
	}
	m.Stream = func(ctx context.Context, argv []string, w io.Writer) error {
		if s, ok := h.(Streamer); ok {
			w = &lockedWriter{w: w}
			_, err := s.Stream(ctx, Cmd{Argv: argv}, w, w)
			return err
		}
		r, err := h.Do(ctx, Cmd{Argv: argv})
		if err == nil {
			_, err = w.Write(append(r.Out, r.Err...))
		}
		return err
	}
	return m
}

// ErrNoTerminal: a guest agent only runs programs to their end.
var ErrNoTerminal error = &said{ErrRefused, "The guest agent has no terminal. Add a sign-in over SSH for this machine, or use its console."}

type runner struct{ h Host }

func (r runner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	res, err := r.h.Do(ctx, Cmd{Argv: append([]string{name}, args...)})
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return res.Out, failed(res)
	}
	return res.Out, nil
}

// finder knows for a while which of the engines' programs a server has.
type finder struct {
	h    Host
	mu   sync.Mutex
	at   time.Time
	have map[string]bool
}

func (f *finder) look(cmd string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if time.Since(f.at) > 20*time.Second {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		out, err := sh(ctx, f.h, `for c in dockerd docker podman containerd ctr nerdctl; do command -v $c >/dev/null 2>&1 && echo $c; done; true`)
		if err != nil {
			return "", err
		}
		f.have, f.at = map[string]bool{}, time.Now()
		for _, l := range lines(string(out)) {
			f.have[l] = true
		}
	}
	if !f.have[cmd] {
		return "", exec.ErrNotFound
	}
	return cmd, nil
}

// callConn is a connection to a socket on a server for one HTTP call: the request goes, whole,
// into the engine's own "system dial-stdio", and its output is the answer. A guest agent can
// do no more, and over SSH it also serves users who reach the socket only with sudo.
type callConn struct {
	ctx    context.Context
	cancel context.CancelFunc
	h      Host
	socket string

	mu   sync.Mutex
	req  bytes.Buffer
	sent bool
	pr   *io.PipeReader
	pw   *io.PipeWriter
}

func newCallConn(ctx context.Context, h Host, socket string) *callConn {
	c := &callConn{h: h, socket: socket}
	// The transport ends the dial's context when the call is over, or not at all; Close does.
	c.ctx, c.cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
	c.pr, c.pw = io.Pipe()
	return c
}

// dialScript keeps the engine's end of the connection open until it has answered: an engine
// takes a closed one for a caller who has left.
const dialScript = `s=$1
[ -S "$s" ] || { echo "no socket $s" >&2; exit 3; }
case $s in *podman*) set -- podman --url "unix://$s" ;; *) set -- docker --host "unix://$s" ;; esac
command -v "$1" >/dev/null || { echo "$1 is not installed" >&2; exit 3; }
d=$(mktemp -d) || exit 3
trap 'rm -rf "$d"' EXIT
mkfifo "$d/in" || exit 3
exec 4<&0 3<>"$d/in"
cat <&4 >&3 &
"$@" system dial-stdio <"$d/in" 3>&- 4<&-`

func (c *callConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sent {
		return 0, net.ErrClosed
	}
	c.req.Write(p)
	if !wholeRequest(c.req.Bytes()) {
		return len(p), nil
	}
	c.sent = true
	in := bytes.Clone(c.req.Bytes())
	go func() {
		var err error
		if s, ok := c.h.(Streamer); ok { // logs that are followed, and the progress of a download
			var said tail
			var code int
			if code, err = s.Stream(c.ctx, scriptCmd(in, dialScript, []string{c.socket}), c.pw, &said); err == nil && code != 0 {
				err = failed(Result{Err: said.b, Code: code})
			}
		} else {
			var out []byte
			if out, err = run(c.ctx, c.h, in, dialScript, c.socket); len(out) > 0 {
				_, _ = c.pw.Write(out)
				err = nil
			}
		}
		if err == nil {
			err = io.EOF
		}
		_ = c.pw.CloseWithError(err)
	}()
	return len(p), nil
}

func wholeRequest(b []byte) bool {
	r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(b)))
	if err != nil {
		return false
	}
	_, err = io.Copy(io.Discard, r.Body)
	return err == nil
}

func (c *callConn) Read(p []byte) (int, error) { return c.pr.Read(p) }

func (c *callConn) Close() error {
	c.cancel()
	_ = c.pw.CloseWithError(net.ErrClosed)
	return c.pr.Close()
}

// tail keeps the end of what a program complains.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 8<<10 {
		t.b = bytes.Clone(t.b[len(t.b)-4<<10:])
	}
	return len(p), nil
}

type addr string

func (addr) Network() string                       { return "exec" }
func (a addr) String() string                      { return string(a) }
func (c *callConn) LocalAddr() net.Addr            { return addr("virtomir") }
func (c *callConn) RemoteAddr() net.Addr           { return addr(c.socket) }
func (*callConn) SetDeadline(time.Time) error      { return nil }
func (*callConn) SetReadDeadline(time.Time) error  { return nil }
func (*callConn) SetWriteDeadline(time.Time) error { return nil }
