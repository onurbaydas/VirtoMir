package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const guestID = "11111111-2222-3333-4444-555555555555"

// agentBackend is a machine whose guest agent runs programs here, without any rights. Its
// systemctl is a stand-in from bin that only writes down what it was asked: the real one would
// ask whoever sits at this computer for a password, and restart their services.
type agentBackend struct {
	fakeBackend
	calls int
	bin   string
}

func (a *agentBackend) GuestExecIn(ctx context.Context, uuid string, argv []string, in []byte) ([]byte, []byte, int, error) {
	a.calls++
	if uuid != guestID {
		return nil, nil, 0, virt.ErrNotFound
	}
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out, errout bytes.Buffer
	c.Env = append(os.Environ(), "PATH="+a.bin+":"+os.Getenv("PATH"))
	c.Stdin, c.Stdout, c.Stderr = bytes.NewReader(in), &out, &errout
	err := c.Run()
	if _, ok := err.(*exec.ExitError); ok {
		err = nil
	}
	return out.Bytes(), errout.Bytes(), c.ProcessState.ExitCode(), err
}

func adminServer(t *testing.T, change func(*Options)) (http.Handler, *agentBackend, *activity.Log) {
	t.Helper()
	b := &agentBackend{fakeBackend: fakeBackend{domains: []virt.Domain{{UUID: guestID, Name: "web", State: virt.StateRunning}}}, bin: t.TempDir()}
	if err := os.WriteFile(filepath.Join(b.bin, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >> \"$0.asked\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := auth.New(stubAuthn{}, func(u string) auth.Role {
		return map[string]auth.Role{"onur": auth.Admin, "op": auth.Operator, "view": auth.Viewer}[u]
	})
	log, _ := activity.Open("")
	o := Options{Backend: b, Live: &fakeLive{}, Auth: m, Activity: log, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if change != nil {
		change(&o)
	}
	return NewServer(o).Handler(), b, log
}

func TestServersAreForAdmins(t *testing.T) {
	h, b, _ := adminServer(t, nil)
	op := signIn(t, h, "op")
	paths := []string{"/api/v1/servers/vm-" + guestID + "/system", "/api/v1/containers?server=vm-" + guestID, "/api/v1/engines/images?server=host1", "/api/v1/servers/host/files/download?path=/etc/shadow"}
	for _, c := range serverCalls {
		if method, path, _ := strings.Cut(c.pattern, " "); method == "GET" {
			paths = append(paths, "/api/v1/servers/vm-"+guestID+path)
		}
	}
	for _, p := range paths {
		if rec := do(h, "GET", p, "", op); rec.Code != http.StatusForbidden {
			t.Errorf("an operator reads %s: %d", p, rec.Code)
		}
	}
	if b.calls != 0 {
		t.Errorf("%d programs ran", b.calls)
	}
}

func TestServerThroughAgent(t *testing.T) {
	h, _, log := adminServer(t, nil)
	a := signIn(t, h, "onur")
	var l struct{ Servers []serverRow }
	rec := do(h, "GET", "/api/v1/servers", "", a)
	if json.Unmarshal(rec.Body.Bytes(), &l) != nil || len(l.Servers) != 2 || l.Servers[1].ID != "vm-"+guestID || l.Servers[1].Way != "agent" {
		t.Fatalf("servers: %s", rec.Body)
	}
	at := "/api/v1/servers/vm-" + guestID
	dir := t.TempDir()
	if rec = do(h, "POST", at+"/files", `{"action":"folder","paths":["`+dir+`/a"]}`, a); rec.Code != http.StatusNoContent {
		t.Fatalf("a new folder: %d %s", rec.Code, rec.Body)
	}
	if e := log.List(1, activity.Filter{}); len(e) != 1 || !strings.Contains(e[0].Detail, "on web") || !strings.Contains(e[0].Detail, dir) {
		t.Errorf("the activity log says %+v", e)
	}
	if rec = do(h, "GET", at+"/folder?path="+dir, "", a); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"a"`) {
		t.Errorf("the folder: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "GET", at+"/folder?path=/nowhere/at/all", "", a); rec.Code != http.StatusNotFound {
		t.Errorf("a missing folder: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "PUT", at+"/text", `{"path":"relative"}`, a); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a relative path: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "PUT", at+"/text", `{"nonsense":1}`, a); rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "GET", "/api/v1/servers/ssh-none/system", "", a); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown server: %d", rec.Code)
	}
	if rec = do(h, "POST", "/api/v1/servers/host/power/reboot", "", a); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"machines"`) {
		t.Errorf("rebooting a host with machines: %d %s", rec.Code, rec.Body)
	}
}

func TestServerAdminOff(t *testing.T) {
	h, b, _ := adminServer(t, func(o *Options) { o.ServerAdminOff = true })
	a := signIn(t, h, "onur")
	for _, p := range []string{"/api/v1/servers/host/system", "/api/v1/servers/vm-" + guestID + "/system", "/api/v1/containers?server=vm-" + guestID} {
		if rec := do(h, "GET", p, "", a); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if rec := do(h, "POST", "/api/v1/servers", `{"address":"127.0.0.1:1"}`, a); rec.Code != http.StatusForbidden {
		t.Errorf("adding a server: %d", rec.Code)
	}
	if b.calls != 0 {
		t.Errorf("%d programs ran", b.calls)
	}
	// Without programs in machines, a machine needs its own sign-in over SSH.
	reg, _ := admin.OpenRegistry("")
	h, b, _ = adminServer(t, func(o *Options) { o.GuestExecOff, o.Servers = true, reg })
	a = signIn(t, h, "onur")
	if rec := do(h, "GET", "/api/v1/servers/vm-"+guestID+"/system", "", a); rec.Code != http.StatusForbidden || b.calls != 0 {
		t.Errorf("a machine without programs: %d, %d calls", rec.Code, b.calls)
	}
	e, err := reg.Put(admin.Entry{Name: "web", Address: "127.0.0.1:1", User: "root", VM: guestID})
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, "GET", "/api/v1/servers", "", a); !strings.Contains(rec.Body.String(), `"way":"ssh"`) || strings.Contains(rec.Body.String(), "sudo") {
		t.Errorf("the list: %s", rec.Body)
	}
	if rec := do(h, "DELETE", "/api/v1/servers/"+e.ID, "", a); rec.Code != http.StatusNoContent || len(reg.List()) != 0 {
		t.Errorf("removing it: %d", rec.Code)
	}
}

// TestServerGrant: a right on one server opens that one, only as far as it goes, and a right on
// the whole cluster or on the machine around it opens none.
func TestServerGrant(t *testing.T) {
	store, err := perm.Open("")
	if err != nil {
		t.Fatal(err)
	}
	h, b, _ := adminServer(t, func(o *Options) { o.Perms = store })
	at := "/api/v1/servers/vm-" + guestID
	grant := func(id, user, kind, object string, rel ...string) {
		g, err := perm.Grant{ID: id, Subject: perm.Subject{Kind: "user", Name: user}, Rule: perm.Rule{Object: perm.Object{Kind: kind, ID: object}, Relations: rel}}.Tidy()
		if err == nil {
			err = store.Create(g)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// Everything, everywhere: still nothing inside the servers.
	grant("a", "view", perm.Cluster, "", perm.View, perm.Operate, perm.Edit)
	grant("b", "view", perm.Machine, guestID, perm.View, perm.Operate, perm.Edit)
	view, op := signIn(t, h, "view"), signIn(t, h, "op")
	check := func(who string, c *http.Cookie, method, path string, allowed bool) {
		t.Helper()
		w := do(h, method, path, "{}", c)
		if refused := w.Code == http.StatusForbidden; refused == allowed {
			t.Errorf("%s: %s %s answered %d %s", who, method, path, w.Code, w.Body)
		}
	}
	check("a right on the machine", view, "GET", at+"/system", false)
	if w := do(h, "GET", "/api/v1/servers", "", view); w.Code != 200 || strings.Contains(w.Body.String(), guestID) {
		t.Errorf("the list shows servers without a right: %d %s", w.Code, w.Body)
	}

	grant("c", "op", perm.Server, "vm-"+guestID, perm.Operate)
	grant("d", "view", perm.Server, "vm-"+guestID, perm.View)
	if w := do(h, "GET", "/api/v1/servers", "", view); !strings.Contains(w.Body.String(), guestID) || strings.Contains(w.Body.String(), `"id":"host"`) {
		t.Errorf("the list with a right on one: %s", w.Body)
	}
	for _, x := range []struct {
		method, path  string
		view, operate bool
	}{
		{"GET", "/system", true, true}, {"GET", "/units", true, true}, {"GET", "/processes", false, true}, {"GET", "/journal", false, true},
		{"POST", "/units/nginx.service/actions/restart", false, true}, {"POST", "/units/nginx.service/actions/mask", false, false},
		{"GET", "/text?path=/etc/shadow", false, false}, {"GET", "/files/download?path=/etc/shadow", false, false}, {"POST", "/run", false, false},
		{"POST", "/packages/install", false, false}, {"POST", "/packages/remove", false, false}, {"GET", "/shell", false, false}, {"PUT", "/ssh", false, false},
		{"POST", "/users", false, false}, {"PUT", "/watch", false, false}, {"DELETE", "", false, false}, {"POST", "/units/../run", false, false},
	} {
		check("view", view, x.method, at+x.path, x.view)
		check("operate", op, x.method, at+x.path, x.operate)
	}
	if asked, _ := os.ReadFile(filepath.Join(b.bin, "systemctl.asked")); !strings.Contains(string(asked), "restart -- nginx.service") || strings.Contains(string(asked), "mask") {
		t.Errorf("systemctl was asked: %s", asked)
	}
	check("another server", op, "GET", "/api/v1/servers/host/system", false)
	check("containers of it", op, "GET", "/api/v1/containers?server=vm-"+guestID, false)
}
