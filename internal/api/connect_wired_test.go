package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/hostsetup"
)

// rootServer is an SSH server that runs nothing and answers every command with "0", as id -u of
// root does. Connections through it to a name of names lead to that address; others fail.
func rootServer(t *testing.T, names map[string]string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	sig, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(sig)
	serve := func(c net.Conn) {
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
				out, err := net.Dial("tcp", names[to.Host])
				if err != nil {
					_ = n.Reject(ssh.ConnectionFailed, "no such name")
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
						_, _ = io.WriteString(ch, "0\n")
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
						ch.Close()
					}
				}
			}()
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String()
}

// A server behind another one is added, used and kept in order through the real handlers.
func TestServerThroughAnother(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen here")
	}
	s := newTestServer(&fakeBackend{}, &fakeLive{})
	s.hostSetup = &hostsetup.Setup{Run: hostsetup.Exec{}, Look: exec.LookPath, Root: t.TempDir()}
	inner := rootServer(t, nil)
	jump := rootServer(t, map[string]string{"inner.invalid": inner})

	call := func(h http.HandlerFunc, method, id string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/", strings.NewReader(string(b)))
		r.SetPathValue("server", id)
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "x", Role: auth.Admin}))
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}
	add := func(b map[string]string) (int, map[string]string) {
		t.Helper()
		out := map[string]string{}
		w := call(s.addServer, "POST", "", b)
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if out["code"] != "fingerprint" {
			return w.Code, out
		}
		b["fingerprint"] = out["fingerprint"]
		w = call(s.addServer, "POST", "", b)
		out = map[string]string{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	code, out := add(map[string]string{"address": jump, "name": "jump"})
	if code != 201 {
		t.Fatal(code, out)
	}
	first := out["id"]
	if code, out = add(map[string]string{"address": "inner.invalid"}); code == 201 {
		t.Fatal("a name only the other server knows was reached from here")
	}
	if code, out = add(map[string]string{"address": "inner.invalid", "via": "ssh-none"}); code == 201 {
		t.Fatal("through a server nobody knows")
	}
	if code, out = add(map[string]string{"address": "inner.invalid", "name": "inner", "via": first}); code != 201 {
		t.Fatal(code, out)
	}
	second := out["id"]
	for range 2 { // the second time with connections made anew
		h, err := s.serverByID(second)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := h.Do(t.Context(), admin.Cmd{Argv: []string{"id", "-u"}}); err != nil || string(res.Out) != "0\n" {
			t.Fatalf("%q %v", res.Out, err)
		}
		s.servers.forget(first)
	}
	if w := call(s.removeServer, "DELETE", first, nil); w.Code != 409 || !strings.Contains(w.Body.String(), "inner") {
		t.Error(w.Code, w.Body)
	}
	// Two that lead through each other: an answer, no endless loop.
	e, _ := s.servers.reg.Find(func(e admin.Entry) bool { return e.ID == first })
	e.Via = second
	if _, err := s.servers.reg.Put(e); err != nil {
		t.Fatal(err)
	}
	s.servers.forget(first, second)
	h, _ := s.serverByID(first)
	if _, err := h.Do(t.Context(), admin.Cmd{Argv: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "circle") {
		t.Error(err)
	}
}

func TestConnectionsAreWired(t *testing.T) {
	for _, m := range []string{"GET", "POST", "DELETE"} {
		for _, p := range []string{"/api/v1/connections", "/api/v1/connections/proxies"} {
			if got := requiredRole(m, p); got != auth.Admin {
				t.Errorf("%s %s: %v", m, p, got)
			}
		}
	}
	if w := serve(t, &fakeBackend{}, "GET", "/api/v1/connections"); w.Code != 200 || !strings.Contains(w.Body.String(), `"networks":[]`) {
		t.Error(w.Code, w.Body)
	}
}
