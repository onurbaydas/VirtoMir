package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/connect"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// scriptless answers what a new private network asks, and runs nothing.
type scriptless struct{}

func (scriptless) Carrier() []string { return nil }
func (scriptless) Do(_ context.Context, c admin.Cmd) (admin.Result, error) {
	out := ""
	switch s := c.Argv[2]; {
	case strings.Contains(s, "restore.sh"):
	case strings.Contains(s, "&& echo yes"):
		out = "yes\n"
	case strings.Contains(s, "wg genkey"):
		out = strings.Repeat("K", 43) + "=\n"
	case strings.Contains(s, "wg show"):
		out = "1000\n"
	case strings.Contains(s, "@@addresses"):
		out = "@@addresses\n2: e inet 192.0.2.7/24 x\n@@routes\n@@tools\n@@udp\n@@tcp\n"
	}
	return admin.Result{Out: []byte(out)}, nil
}

type scriptlessServers struct{}

func (scriptlessServers) Host(string) (admin.Host, error) { return scriptless{}, nil }
func (scriptlessServers) Name(id string) string           { return id }

func connectCall(a *connectAPI, role auth.Role, method, path, body string) *httptest.ResponseRecorder {
	mux := newRouteMux()
	a.routes(mux)
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "x", Role: role}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestConnections(t *testing.T) {
	b := &fakeBackend{detail: virt.DomainDetail{Devices: []virt.Device{{Kind: "interface", Addresses: []string{"fe80::1/64", "fd00::5/64", "10.0.0.5/24"}}}}}
	s := newTestServer(b, &fakeLive{})
	a := newConnectAPI(s, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if ip, err := a.machineAddress("x"); err != nil || ip != "10.0.0.5" {
		t.Errorf("%q %v", ip, err)
	}
	for _, c := range [][2]string{{"GET", ""}, {"GET", "/servers/host"}, {"POST", "/networks"}, {"PUT", "/proxies"}, {"POST", "/tunnels"}} {
		if w := connectCall(a, auth.Operator, c[0], "/api/v1/connections"+c[1], "{}"); w.Code != http.StatusForbidden {
			t.Errorf("an operator: %s %s: %d", c[0], c[1], w.Code)
		}
	}
	for path, body := range map[string]string{
		"POST /networks": `{"name":"x","members":[{"server":"host"}]}`,
		"PUT /proxies":   `{"server":"host","engine":"nginx","domains":["a.b; id"],"https":"none","backends":[{"address":"10.0.0.5","port":80}]}`,
	} {
		m, p, _ := strings.Cut(path, " ")
		if w := connectCall(a, auth.Admin, m, "/api/v1/connections"+p, body); w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	a.m, _ = connect.Open("", connect.Options{Servers: scriptlessServers{}, Hash: virt.HashForRequests})
	if w := connectCall(a, auth.Admin, "POST", "/api/v1/connections/networks", `{"name":"Office","members":[{"server":"host","endpoint":"vpn.example.com"}]}`); w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for range 200 {
		if len(a.m.State().Networks) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	id := a.m.State().Networks[0].ID
	w := connectCall(a, auth.Admin, "POST", "/api/v1/connections/networks/"+id+"/devices", `{"name":"Phone","gateway":"host","full":true}`)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "data:image/png;base64,") || !strings.Contains(w.Body.String(), "0.0.0.0/0") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := connectCall(a, auth.Admin, "GET", "/api/v1/connections", ""); strings.Contains(w.Body.String(), "PrivateKey") || !strings.Contains(w.Body.String(), `"Phone"`) {
		t.Errorf("%s", w.Body)
	}
}

func TestHashForRequests(t *testing.T) {
	h, err := virt.HashForRequests("correct horse")
	if err != nil || !strings.HasPrefix(h, "$6$") || strings.Contains(h, "rounds=") {
		t.Errorf("%s %v", h, err)
	}
}
