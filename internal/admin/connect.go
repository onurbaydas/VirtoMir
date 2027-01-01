package admin

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// What internal/connect needs of this package: scripts, changes on trial and packages. The
// rules are the same: arguments are $1, $2 …, never part of a script's text.

// Script runs a script as root on a server and returns what it printed.
func Script(ctx context.Context, h Host, in []byte, script string, args ...string) ([]byte, error) {
	return run(ctx, h, in, script, args...)
}

// Sections splits the answer of a script that asks several things: "@@name" starts each.
func Sections(out []byte) map[string]string { return sections(out) }

// Invalidf, Refusedf and NotFoundf are errors that the API tells apart.
func Invalidf(f string, a ...any) error  { return invalidf(f, a...) }
func Refusedf(f string, a ...any) error  { return refusedf(f, a...) }
func NotFoundf(f string, a ...any) error { return notFoundf(f, a...) }

// SiteDirs finds the folders of Nginx's sites: $a the files, $e the links to them (may be
// empty), $x the ending of their names.
const SiteDirs = siteDirs

// Risky is a change that could cut a server off. Before prints KEY=value lines that Restore
// finds in $d/state; Restore runs when Paths are back.
type Risky struct {
	What            string
	Paths           []string
	Before, Restore string
	// Firewall: the change opens or closes ports too (openport, closeport).
	Firewall bool
}

// ports are for scripts that let others in: through firewalld or ufw, where one of them runs.
const ports = `fwd() { command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active -q firewalld; }
ufwon() { command -v ufw >/dev/null 2>&1 && ufw status | grep -q 'Status: active'; }
openport() { for p; do if fwd; then firewall-cmd -q --permanent --add-port="$p" && firewall-cmd -q --add-port="$p" || return 1; elif ufwon; then ufw allow "$p" >/dev/null || return 1; fi; done; }
closeport() { for p; do if fwd; then firewall-cmd -q --permanent --remove-port="$p"; firewall-cmd -q --remove-port="$p"; elif ufwon; then ufw delete allow "$p" >/dev/null; fi; done; true; }
`

// Try makes the change; the server undoes it by itself unless EndTrial keeps it in time.
func Try(ctx context.Context, h Host, r Risky, in []byte, apply string, args ...string) error {
	if IsWindows(h) {
		return refusedf("this works on servers with Linux")
	}
	t := trial{what: r.What, paths: r.Paths, before: r.Before, restore: r.Restore}
	if r.Firewall {
		t.paths = append(append([]string{}, r.Paths...), firewallTrial.paths...)
		t.before = r.Before + "\n" + firewallTrial.before
		t.restore = firewallTrial.restore + "\n" + r.Restore
		apply = ports + apply
	}
	return t.run(ctx, h, in, apply, args...)
}

// IsWindows tells a server whose shell is PowerShell.
func IsWindows(h Host) bool { _, ok := h.(Windows); return ok }

// Reached is the address VirtoMir reaches a server at over SSH, without the port; empty: another way.
func Reached(h Host) string {
	if r, ok := h.(*Remote); ok {
		host, _, _ := net.SplitHostPort(r.Addr)
		return host
	}
	return ""
}

// Reconnect drops the connection, so that the next call proves that a new one can be made.
func Reconnect(h Host) {
	if c, ok := h.(interface{ Close() }); ok {
		c.Close()
	}
}

// Install installs a software of the catalogue, with the repository it comes from.
func Install(ctx context.Context, h Host, id string, w io.Writer) error {
	if err := PrepareSoftware(ctx, h, id, w); err != nil {
		return err
	}
	ps, err := PackagesOf(ctx, h, id)
	if err != nil {
		return err
	}
	return PackageJob(ctx, h, "install", ps, w)
}

// ---- Through another server ------------------------------------------------------------------

// dialSSH connects to addr, through via where that is given: what ssh calls ProxyJump. The
// jump host only passes bytes on; the server behind it is signed in to from here.
func dialSSH(ctx context.Context, via *Remote, addr string) (net.Conn, error) {
	if via == nil {
		d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 20 * time.Second}
		return d.DialContext(ctx, "tcp", addr)
	}
	return DialThrough(ctx, via, addr)
}

// DialThrough opens a TCP connection to addr from the server via.
func DialThrough(ctx context.Context, via *Remote, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for try := 0; ; try++ {
		c, err := via.client(ctx)
		if err != nil {
			return nil, err
		}
		conn, err := c.DialContext(ctx, "tcp", addr)
		if err == nil {
			return &throughConn{Conn: conn}, nil
		}
		var no *ssh.OpenChannelError
		if errors.As(err, &no) {
			if no.Reason == ssh.Prohibited {
				return nil, refusedf("%s does not pass connections on: allow TCP forwarding in its SSH settings", via.Addr)
			}
			return nil, refusedf("%s does not reach %s: %s", via.Addr, addr, no.Message)
		}
		if try > 0 || ctx.Err() != nil {
			return nil, refusedf("%s does not reach %s: %v", via.Addr, addr, err)
		}
		via.Close() // it died in its sleep
	}
}

// throughConn gives a channel the deadlines that SSH's own connections lack: one that passes
// ends the connection.
type throughConn struct {
	net.Conn
	mu sync.Mutex
	t  *time.Timer
}

func (c *throughConn) SetDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.t != nil {
		c.t.Stop()
		c.t = nil
	}
	if !at.IsZero() {
		c.t = time.AfterFunc(time.Until(at), func() { c.Conn.Close() })
	}
	return nil
}
func (c *throughConn) SetReadDeadline(at time.Time) error  { return c.SetDeadline(at) }
func (c *throughConn) SetWriteDeadline(at time.Time) error { return c.SetDeadline(at) }

// Jumps is the way to a server: the entries to go through, the nearest first. It refuses a way
// that leads in a circle or is too long.
func Jumps(id string, via func(id string) (next string, ok bool)) ([]string, error) {
	way := []string{}
	for at := id; ; {
		next, ok := via(at)
		if !ok {
			return nil, notFoundf("the server to go through is not known any more")
		}
		if next == "" {
			return way, nil
		}
		if next == id || strings.Contains(" "+strings.Join(way, " ")+" ", " "+next+" ") {
			return nil, refusedf("the way to this server leads in a circle")
		}
		if len(way) == 4 {
			return nil, refusedf("the way to a server goes through at most 4 others")
		}
		way = append([]string{next}, way...)
		at = next
	}
}
