package admin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sshServer is one that runs nothing and answers every command with its name; with pass it
// hands connections on, as a jump host does.
func sshServer(t *testing.T, name string, pass bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer(t))
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for n := range chans {
					if n.ChannelType() == "direct-tcpip" {
						var to struct {
							Host  string
							Port  uint32
							From  string
							FPort uint32
						}
						_ = ssh.Unmarshal(n.ExtraData(), &to)
						if !pass {
							_ = n.Reject(ssh.Prohibited, "no")
							continue
						}
						out, err := net.Dial("tcp", net.JoinHostPort(to.Host, itoa(to.Port)))
						if err != nil {
							_ = n.Reject(ssh.ConnectionFailed, err.Error())
							continue
						}
						ch, rs, _ := n.Accept()
						go ssh.DiscardRequests(rs)
						go func() { _, _ = io.Copy(out, ch); out.Close() }()
						go func() { _, _ = io.Copy(ch, out); ch.Close() }()
						continue
					}
					ch, rs, _ := n.Accept()
					go func() {
						for r := range rs {
							_ = r.Reply(r.Type == "exec", nil)
							if r.Type == "exec" {
								_, _ = io.WriteString(ch, name)
								_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								ch.Close()
							}
						}
					}()
				}
			}()
		}
	}()
	return l.Addr().String()
}

func itoa(n uint32) string {
	_, p, _ := net.SplitHostPort((&net.TCPAddr{Port: int(n)}).String())
	return p
}

func anyKey(string, string) (*ssh.ClientConfig, error) {
	return &ssh.ClientConfig{User: "root", HostKeyCallback: ssh.InsecureIgnoreHostKey()}, nil // a server made above
}

// TestThroughAnotherServer signs in to a server that only the jump host connects to.
func TestThroughAnotherServer(t *testing.T) {
	ctx := t.Context()
	behind := sshServer(t, "behind", false)
	jump := &Remote{Addr: sshServer(t, "jump", true), User: "root", Config: anyKey}
	defer jump.Close()
	conn, err := dialSSH(ctx, jump, behind)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	cfg, _ := anyKey("", "")
	c, chans, reqs, err := ssh.NewClientConn(conn, behind, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Time{})
	s, err := ssh.NewClient(c, chans, reqs).NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.Output("x"); err != nil || string(out) != "behind" {
		t.Errorf("%q %v", out, err)
	}
	c.Close()

	closed := &Remote{Addr: sshServer(t, "closed", false), User: "root", Config: anyKey}
	defer closed.Close()
	if _, err := dialSSH(ctx, closed, behind); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "forwarding") {
		t.Errorf("a server that passes nothing on: %v", err)
	}
	if _, err := dialSSH(ctx, jump, "127.0.0.1:1"); !errors.Is(err, ErrRefused) {
		t.Errorf("nobody there: %v", err)
	}
	// A deadline that passes ends a connection that says nothing.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	if conn, err = dialSSH(ctx, jump, silent.Addr().String()); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("it read something")
	}
}

func TestJumps(t *testing.T) {
	via := map[string]string{"a": "b", "b": "c", "c": "", "x": "y", "y": "x", "1": "2", "2": "3", "3": "4", "4": "5", "5": "6", "6": "", "lost": "gone"}
	get := func(id string) (string, bool) { n, ok := via[id]; return n, ok }
	if w, err := Jumps("a", get); err != nil || strings.Join(w, " ") != "c b" {
		t.Errorf("%v %v", w, err)
	}
	for _, id := range []string{"x", "1", "lost"} {
		if w, err := Jumps(id, get); err == nil {
			t.Errorf("%s: %v", id, w)
		}
	}
}

func TestTryIsShell(t *testing.T) {
	var script string
	h := script1{&script}
	if err := Try(t.Context(), h, Risky{What: "it's", Paths: []string{"/nowhere"}, Before: "echo a=1", Restore: "true", Firewall: true}, nil, "openport 80/tcp"); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("/bin/sh", "-n")
	c.Stdin = strings.NewReader(script)
	if out, err := c.CombinedOutput(); err != nil {
		t.Errorf("%s", out)
	}
	if !strings.Contains(script, "/etc/firewalld") || !strings.Contains(script, "openport()") {
		t.Error("the firewall is not part of the trial")
	}
	if Try(t.Context(), Windows{}, Risky{}, nil, "") == nil {
		t.Error("Windows")
	}
}

// script1 keeps the script and runs nothing.
type script1 struct{ s *string }

func (script1) Carrier() []string { return nil }
func (h script1) Do(_ context.Context, c Cmd) (Result, error) {
	*h.s = c.Argv[2]
	return Result{}, nil
}
