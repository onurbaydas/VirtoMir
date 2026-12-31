package hostsetup

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshServer accepts root with password "secret" and records the commands it is sent.
type sshServer struct {
	addr string
	key  ssh.PublicKey
	ec   ssh.PublicKey // servers have a key of every kind
	mu   sync.Mutex
	cmds []string
	// ended has the outcome of each handshake, nil once somebody signed in; asked counts the
	// sign-ins that were tried.
	ended chan error
	asked atomic.Int32
}

func newSSHServer(t *testing.T) *sshServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := &sshServer{ended: make(chan error, 16)}
	cfg := &ssh.ServerConfig{AuthLogCallback: func(ssh.ConnMetadata, string, error) { srv.asked.Add(1) }, PasswordCallback: func(m ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if m.User() == "root" && string(p) == "secret" {
			return nil, nil
		}
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(signer)
	ecPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ec, err := ssh.NewSignerFromKey(ecPriv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AddHostKey(ec)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	srv.addr, srv.key, srv.ec = ln.Addr().String(), signer.PublicKey(), ec.PublicKey()
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(nc, cfg)
		}
	}()
	return srv
}

func (srv *sshServer) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	select {
	case srv.ended <- err:
	default:
	}
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		ch, in, _ := nch.Accept()
		go func() {
			for r := range in {
				if r.Type == "exec" {
					var p struct{ Cmd string }
					_ = ssh.Unmarshal(r.Payload, &p)
					srv.mu.Lock()
					srv.cmds = append(srv.cmds, p.Cmd)
					srv.mu.Unlock()
					_ = r.Reply(true, nil)
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					ch.Close()
					return
				}
				_ = r.Reply(false, nil)
			}
		}()
	}
}

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoKey virtomir@hv-01"

func TestCopyKeyWithPassword(t *testing.T) {
	srv := newSSHServer(t)
	s, _ := newSetup(t)
	ctx := context.Background()

	if err := s.CopyKey(ctx, srv.addr, "wrong", testKey); !errors.Is(err, ErrPassword) {
		t.Errorf("wrong password: %v", err)
	}
	if err := s.CopyKey(ctx, srv.addr, "secret", testKey); err != nil {
		t.Fatal(err)
	}
	if len(srv.cmds) != 1 || !strings.Contains(srv.cmds[0], "'"+testKey+"' >> ~/.ssh/authorized_keys") || !strings.Contains(srv.cmds[0], "grep -qF 'AAAAC3NzaC1lZDI1NTE5AAAAIDemoKey'") {
		t.Errorf("commands %q", srv.cmds)
	}
	for _, bad := range []string{"ssh-ed25519 AAAA'; reboot; '", "command=\"x\" " + testKey} {
		if err := s.CopyKey(ctx, srv.addr, "secret", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("key %q: %v", bad, err)
		}
	}
}

func TestCopyKeyRefusesAChangedHostKey(t *testing.T) {
	srv := newSSHServer(t)
	s, _ := newSetup(t)
	// known_hosts has another key for this address.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(other)
	write(t, s, "/root/.ssh/known_hosts", knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, otherSigner.PublicKey())+"\n")
	if err := s.CopyKey(context.Background(), srv.addr, "secret", testKey); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "different SSH identity") {
		t.Errorf("changed host key: %v", err)
	}
	if len(srv.cmds) != 0 {
		t.Errorf("sent commands to an impostor: %q", srv.cmds)
	}
	// The right key there: fine.
	write(t, s, "/root/.ssh/known_hosts", knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, srv.key)+"\n")
	if err := s.CopyKey(context.Background(), srv.addr, "secret", testKey); err != nil {
		t.Errorf("known host: %v", err)
	}
}

// What a person confirmed is what the sign-in after it meets, whichever kind of key it is.
func TestConfirmedHostKey(t *testing.T) {
	srv := newSSHServer(t)
	s, _ := newSetup(t)
	ctx := context.Background()
	fp, known, err := s.HostKey(ctx, srv.addr)
	if err != nil || known || fp != ssh.FingerprintSHA256(srv.key) {
		t.Fatalf("%s %v %v", fp, known, err)
	}
	if err := <-srv.ended; err == nil || srv.asked.Load() != 0 {
		t.Fatalf("asking for the identity went on to sign in: %v, %d tries", err, srv.asked.Load())
	}
	if err := s.Trust(ctx, srv.addr, "SHA256:other"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("trusted another key: %v", err)
	}
	if err := s.Trust(ctx, srv.addr, fp); err != nil {
		t.Fatal(err)
	}
	if err := s.CopyKeyAs(ctx, SSHTarget{User: "root", Host: srv.addr}, "secret", testKey); err != nil {
		t.Fatal(err)
	}

	other := newSSHServer(t)
	if err := s.Trust(ctx, other.addr, ssh.FingerprintSHA256(other.key)); err != nil {
		t.Fatal(err)
	}
	// One that this host has long known by its ECDSA key only.
	old := newSSHServer(t)
	s2, _ := newSetup(t)
	p := s2.path(knownHosts)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(knownhosts.Line([]string{knownhosts.Normalize(old.addr)}, old.ec)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fp, known, err := s2.HostKey(ctx, old.addr); err != nil || !known || fp != ssh.FingerprintSHA256(old.ec) {
		t.Fatalf("%s %v %v", fp, known, err)
	}
	if err := s2.CopyKeyAs(ctx, SSHTarget{User: "root", Host: old.addr}, "secret", testKey); err != nil {
		t.Fatal(err)
	}
}
