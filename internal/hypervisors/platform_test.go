package hypervisors

import (
	"bytes"
	"context"
	"crypto/des"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/bits"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vmware/govmomi/simulator"

	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func manager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := Open(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m, dir
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestVMware runs the driver against govmomi's simulated vCenter.
func TestVMware(t *testing.T) {
	model := simulator.VPX()
	defer model.Remove()
	must(t, model.Create())
	model.Service.TLS = new(tls.Config)
	model.Service.Listen = &url.URL{User: url.UserPassword("user", "pass")}
	s := model.Service.NewServer()
	defer s.Close()
	m, dir := manager(t)
	ctx := t.Context()
	r := Remote{Kind: VMware, Name: "vc", Address: s.URL.Host, Username: "user", Password: "pass"}

	_, err := m.AddRemote(ctx, r)
	var cert *imports.UntrustedCert
	if !errors.As(err, &cert) || cert.Fingerprint == "" {
		t.Fatalf("a self-signed certificate was not questioned: %v", err)
	}
	r.Fingerprint = cert.Fingerprint
	info, err := m.AddRemote(ctx, r)
	must(t, err)
	if info.State != "running" || info.Version == "" {
		t.Errorf("info: %+v", info)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "hypervisors.json"))
	must(t, err)
	if bytes.Contains(raw, []byte(`"pass`)) {
		t.Error("the password is in hypervisors.json")
	}
	if raw, _ = os.ReadFile(filepath.Join(dir, "hypervisors.secrets")); len(raw) == 0 || bytes.Contains(raw, []byte("pass")) {
		t.Errorf("the secrets file is not encrypted: %q", raw)
	}
	again, err := Open(dir, slog.New(slog.DiscardHandler)) // after a restart
	must(t, err)
	ms, errs := again.Machines(ctx)
	if len(errs) > 0 || len(ms) != 4 {
		t.Fatalf("%d machines, %v", len(ms), errs)
	}
	h, err := again.Get("vmware@vc")
	must(t, err)
	inv, err := h.(Inventorier).Inventory(ctx)
	must(t, err)
	if len(inv.Nodes) != 4 || len(inv.Stores) == 0 || len(inv.Networks) == 0 {
		t.Errorf("inventory: %+v", inv)
	}
	id := ms[0].ID
	d, err := h.Machine(ctx, id)
	must(t, err)
	if len(d.Disks) == 0 || len(d.NICs) == 0 || d.State != "running" || !slices.Contains(d.Can, CanBackup) {
		t.Errorf("detail: %+v", d)
	}
	must(t, h.Snapshot(ctx, id, "take", "before"))
	if d, err = h.Machine(ctx, id); err != nil || len(d.Snapshots) != 1 || d.Snapshots[0].Name != "before" {
		t.Errorf("snapshots: %+v %v", d.Snapshots, err)
	}
	must(t, h.Snapshot(ctx, id, "delete", "before"))
	must(t, h.Action(ctx, id, "poweroff"))
	must(t, h.(Changer).Change(ctx, id, Change{VCPUs: 3, MemoryMiB: 2048}))
	if d, err = h.Machine(ctx, id); err != nil || d.VCPUs != 3 || d.MemoryMiB != 2048 || d.State != "stopped" {
		t.Errorf("after the change: %+v %v", d.Machine, err)
	}
	if err := h.(Changer).Change(ctx, id, Change{GrowDisk: d.Disks[0].Name, GrowToGiB: 1}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a disk may shrink: %v", err)
	}
	copyID, err := h.(Cloner).Clone(ctx, id, "copy-1", func(string) {})
	must(t, err)
	if d, err = h.Machine(ctx, copyID); err != nil || d.Name != "copy-1" {
		t.Errorf("clone: %+v %v", d.Machine, err)
	}
	must(t, h.Delete(ctx, copyID))
	if _, err := h.Machine(ctx, copyID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a deleted machine: %v", err)
	}
	o, err := h.Options(ctx)
	must(t, err)
	made, err := h.Create(ctx, Spec{Name: "new-1", VCPUs: 1, MemoryMiB: 1024, DiskGiB: 4, Storage: o.Storages[0].Value, Network: o.Networks[0].Value, Group: first(o.Groups), Type: "vm"}, func(string) {})
	if err != nil {
		t.Errorf("create: %v", err)
	} else if d, err = h.Machine(ctx, made); err != nil || d.Name != "new-1" || d.MemoryMiB != 1024 {
		t.Errorf("created: %+v %v", d.Machine, err)
	}

	// A host that went away keeps its machines, marked.
	again.look(ctx)
	s.Close()
	h.(*vmware).sess.drop()
	ms, errs = again.Machines(ctx)
	if errs["vmware@vc"] == "" || len(ms) != 5 || ms[0].State != "unknown" {
		t.Errorf("unreachable: %d machines, %v", len(ms), errs)
	}
	must(t, again.SetTag("vmware@vc:x", func(t *Tag) { t.Project = "p" }))
	must(t, again.RemoveRemote("vmware@vc"))
	if again.Tag("vmware@vc:x") != (Tag{}) || len(again.Seen()) != 0 || len(again.secrets) != 0 {
		t.Error("the removed host is not forgotten")
	}
}

// fakePVE answers like the API of a small Proxmox VE cluster.
func fakePVE(t *testing.T) (*httptest.Server, *[]string) {
	calls := &[]string{}
	data := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Server", "pve-api-daemon/3.0")
		p := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if p != "/access/ticket" && r.Header.Get("Authorization") != "PVEAPIToken=root@pam!made=token-secret" && !strings.Contains(r.Header.Get("Cookie"), "PVEAuthCookie=") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			*calls = append(*calls, r.Method+" "+p+" "+r.PostForm.Encode())
		}
		switch {
		case p == "/access/ticket":
			if r.PostForm.Get("password") != "secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			data(w, map[string]string{"ticket": "PVE:root@pam:1", "CSRFPreventionToken": "c"})
		case strings.HasPrefix(p, "/access/users/root@pam/token/"):
			data(w, map[string]string{"value": "token-secret"})
		case p == "/access/acl":
			data(w, nil)
		case p == "/version":
			data(w, map[string]string{"version": "9.1.1"})
		case p == "/cluster/resources":
			data(w, []map[string]any{
				{"type": "node", "node": "pve1", "status": "online", "maxcpu": 8, "maxmem": 16 << 30, "mem": 4 << 30, "cpu": 0.25},
				{"type": "node", "node": "pve2", "status": "offline"},
				{"type": "qemu", "vmid": 100, "node": "pve1", "name": "web", "status": "running", "maxcpu": 2, "maxmem": 2 << 30, "mem": 1 << 30, "cpu": 0.5, "netin": 1000, "netout": 10, "diskread": 5, "diskwrite": 6},
				{"type": "lxc", "vmid": "101", "node": "pve1", "name": "dns", "status": "stopped", "maxcpu": 1, "maxmem": 512 << 20},
				{"type": "storage", "storage": "local-lvm", "node": "pve1", "plugintype": "lvmthin", "maxdisk": 100, "disk": 10},
			})
		case p == "/nodes/pve1/qemu/100/config" && r.Method == http.MethodGet:
			data(w, map[string]any{"scsi0": "local-lvm:vm-100-disk-0,size=32G", "net0": "virtio=BC:24:11:00:00:01,bridge=vmbr0", "cores": 2, "memory": "2048", "onboot": 1})
		case strings.HasSuffix(p, "/network"):
			data(w, []map[string]string{{"iface": "vmbr0"}})
		case strings.HasSuffix(p, "/status") && strings.Contains(p, "/tasks/"):
			data(w, map[string]string{"status": "stopped", "exitstatus": "OK"})
		case r.Method == http.MethodGet:
			data(w, []any{})
		default:
			data(w, "UPID:pve1:0001:0002:0003:qmsnapshot:100:root@pam:")
		}
	})
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	return s, calls
}

func TestProxmox(t *testing.T) {
	s, calls := fakePVE(t)
	m, dir := manager(t)
	ctx := t.Context()
	host := strings.TrimPrefix(s.URL, "https://")

	found, err := m.Detect(ctx, host)
	must(t, err)
	if len(found) != 1 || found[0].Kind != Proxmox || !found[0].Sure || found[0].Address != host {
		t.Fatalf("detected %+v", found)
	}
	r := Remote{Kind: Proxmox, Name: "pve", Address: host, Username: "root@pam", Password: "wrong", Fingerprint: Fingerprinted(s)}
	if _, err := m.AddRemote(ctx, r); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("a wrong password: %v", err)
	}
	r.Password = "secret"
	info, err := m.AddRemote(ctx, r)
	must(t, err)
	if info.Version != "9.1.1" {
		t.Errorf("info %+v", info)
	}
	if m.secrets["proxmox@pve"] != "token-secret" {
		t.Error("the password was kept although a token was made")
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "hypervisors.json")); !bytes.Contains(raw, []byte("root@pam!virtomir-")) || bytes.Contains(raw, []byte("secret")) {
		t.Errorf("settings: %s", raw)
	}
	r.Name = "twice"
	if _, err := m.AddRemote(ctx, r); err == nil {
		t.Log("the same address under another user is allowed") // the user is the token now
	}
	if found, _ = m.Detect(ctx, host); len(found) != 1 || !found[0].Added {
		t.Errorf("not marked as added: %+v", found)
	}

	h, _ := newProxmox(Remote{Kind: Proxmox, Name: "pve", Address: host, Username: "root@pam!made", Password: "token-secret", Fingerprint: r.Fingerprint}), 0
	ms, err := h.Machines(ctx)
	must(t, err)
	if len(ms) != 2 || ms[0].ID != "100" || ms[0].State != "running" || ms[0].Usage == nil || ms[1].Type != "container" || ms[1].ID != "101" {
		t.Fatalf("machines %+v", ms)
	}
	d, err := h.Machine(ctx, "100")
	must(t, err)
	if len(d.Disks) != 1 || d.Disks[0].SizeBytes != 32<<30 || d.NICs[0].MAC != "bc:24:11:00:00:01" || !d.Autostart || slices.Contains(d.Can, CanMigrate) || slices.Contains(d.Can, CanBackup) {
		t.Errorf("detail %+v", d)
	}
	*calls = nil
	must(t, h.Snapshot(ctx, "100", "take", "s1"))
	if len(*calls) != 1 || !strings.HasPrefix((*calls)[0], "POST /nodes/pve1/qemu/100/snapshot ") || !strings.Contains((*calls)[0], "snapname=s1") {
		t.Errorf("calls %q", *calls)
	}
	if err := h.Delete(ctx, "100"); err == nil {
		t.Error("a running machine was deleted")
	}
	inv, err := h.Inventory(ctx)
	must(t, err)
	if len(inv.Nodes) != 2 || inv.Nodes[0].Machines != 2 || inv.Nodes[1].State != "offline" || inv.Networks[0].Name != "vmbr0" {
		t.Errorf("inventory %+v", inv)
	}
}

// Fingerprinted is the fingerprint of a test server's certificate.
func Fingerprinted(s *httptest.Server) string { return imports.Fingerprint(s.Certificate()) }

func TestRates(t *testing.T) {
	var w watcher
	w.open("", slog.New(slog.DiscardHandler))
	at := time.Now()
	read := func(sec int, cpu, in float64) []Machine {
		return []Machine{{Hypervisor: "kvm@a", ID: "x", VCPUs: 2, Usage: &Usage{}, raw: counters{at: at.Add(time.Duration(sec) * time.Second), cpu: cpu, netIn: in}}}
	}
	w.rates(read(0, 100, 1000))
	ms := read(20, 120, 3000)
	w.rates(ms)
	if u := ms[0].Usage; u.CPUPercent != 50 || u.NetIn != 100 {
		t.Errorf("usage %+v", u)
	}
	ms = read(22, 120, 9000) // too soon: the earlier rates
	w.rates(ms)
	if u := ms[0].Usage; u.NetIn != 100 {
		t.Errorf("a second look disturbs the first: %+v", u)
	}
	ms = read(40, 1, 5) // it was started again
	w.rates(ms)
	if u := ms[0].Usage; u.CPUPercent != 0 || u.NetIn != 0 {
		t.Errorf("after a restart: %+v", u)
	}
}

// vncServer speaks the server's half of the sign-in.
func vncServer(t *testing.T, c net.Conn, version, password string) {
	defer c.Close()
	_, _ = io.WriteString(c, version)
	b := make([]byte, 16)
	_, _ = io.ReadFull(c, b[:12])
	kind := byte(1)
	if password != "" {
		kind = 2
	}
	if version == "RFB 003.003\n" {
		_, _ = c.Write([]byte{0, 0, 0, kind})
	} else {
		_, _ = c.Write([]byte{1, kind})
		_, _ = io.ReadFull(c, b[:1])
	}
	if password != "" {
		challenge := bytes.Repeat([]byte{7}, 16)
		_, _ = c.Write(challenge)
		_, _ = io.ReadFull(c, b)
		var key [8]byte
		copy(key[:], password)
		for i := range key {
			key[i] = bits.Reverse8(key[i])
		}
		d, _ := des.NewCipher(key[:])
		d.Decrypt(b[:8], b[:8])
		d.Decrypt(b[8:], b[8:])
		if !bytes.Equal(b, challenge) {
			_, _ = c.Write([]byte{0, 0, 0, 1})
			return
		}
	}
	if password != "" || version == "RFB 003.008\n" {
		_, _ = c.Write([]byte{0, 0, 0, 0})
	}
	_, _ = io.ReadFull(c, b[:1]) // ClientInit
	_, _ = c.Write([]byte("init"))
}

func TestJoinScreen(t *testing.T) {
	for _, c := range []struct {
		version, server, client string
		ok                      bool
	}{
		{"RFB 003.008\n", "", "", true}, {"RFB 003.003\n", "", "", true}, {"RFB 003.007\n", "", "", true},
		{"RFB 003.008\n", "PVEVNC:ticket", "PVEVNC:ticket", true}, {"RFB 003.003\n", "secret", "secret", true},
		{"RFB 003.008\n", "secret", "wrong", false}, {"RFB 003.008\n", "secret", "", false},
	} {
		up, server := net.Pipe()
		go vncServer(t, server, c.version, c.server)
		down, browser := net.Pipe()
		got := make(chan string, 1)
		go func() {
			b := make([]byte, 12)
			_, _ = io.ReadFull(browser, b)
			_, _ = browser.Write(b)
			_, _ = io.ReadFull(browser, b[:2])
			_, _ = browser.Write([]byte{1})
			_, _ = io.ReadFull(browser, b[:4])
			_, _ = browser.Write([]byte{1}) // ClientInit
			_, _ = io.ReadFull(browser, b[:4])
			got <- string(b[:4])
		}()
		err := JoinScreen(Screen{Conn: up, Password: c.client}, down)
		if (err == nil) != c.ok {
			t.Errorf("%q with %q, %q: %v", c.version, c.server, c.client, err)
		}
		if err == nil {
			go func() { _, _ = io.Copy(up, down) }()
			go func() { _, _ = io.Copy(down, up) }()
			if s := <-got; s != "init" {
				t.Errorf("%q: the screen said %q", c.version, s)
			}
		}
		up.Close()
		browser.Close()
	}
}

func first(cs []Choice) string {
	if len(cs) == 0 {
		return ""
	}
	return cs[0].Value
}

type savedOne struct{ Hypervisor }

func (savedOne) Machine(context.Context, string) (Detail, error) {
	return Detail{Machine: Machine{Name: "Büro server/1", State: "running"}}, nil
}
func (savedOne) Save(_ context.Context, _, dir string, _ func(string)) (string, error) {
	return imports.XVA, os.WriteFile(filepath.Join(dir, "machine.xva"), []byte("disk"), 0o600)
}

func TestPlatformBackup(t *testing.T) {
	m, _ := manager(t)
	m.all["xcpng@a"] = savedOne{}
	dir := virt.BackupDir(t.TempDir())
	b, err := m.Backup(t.Context(), m.log, dir, "xcpng@a:one", true, func(string) {})
	must(t, err)
	c := virt.NewClient("", slog.New(slog.DiscardHandler))
	list, err := c.ListBackups(dir, UUID("xcpng@a:one"))
	must(t, err)
	if len(list) != 1 || list[0].ID != b.ID || list[0].Foreign == nil || list[0].Foreign.Format != imports.XVA || !list[0].Automatic || list[0].SizeBytes != 4 || list[0].Disks[0].SHA256 == "" {
		t.Fatalf("list %+v", list)
	}
	if _, err := c.VerifyBackup(t.Context(), dir, b.ID, func(string) {}); err != nil {
		t.Errorf("verify: %v", err)
	}
	_, folder, ok, err := c.ForeignBackup(t.Context(), dir, b.ID, false, func(string) {})
	if !ok || err != nil {
		t.Fatalf("find: %v %v", ok, err)
	}
	must(t, os.WriteFile(filepath.Join(folder, "machine.xva"), []byte("rot!"), 0o600))
	if _, _, _, err := c.ForeignBackup(t.Context(), dir, b.ID, false, func(string) {}); err == nil {
		t.Error("a damaged backup is restored without a word")
	}
	if n, err := c.PruneBackups(dir, UUID("xcpng@a:one"), func(ts []time.Time) []bool { return make([]bool, len(ts)) }); n != 1 || err != nil {
		t.Errorf("prune: %d %v", n, err)
	}
}

func TestKeys(t *testing.T) {
	if hv, id, ok := SplitKey(Key("incus", "default:web")); !ok || hv != "incus" || id != "default:web" {
		t.Error(hv, id, ok)
	}
	if _, _, ok := SplitKey("8f4a2f0e-0000-4000-8000-000000000001"); ok {
		t.Error("a UUID is taken for a machine of another hypervisor")
	}
	if u := UUID("a:b"); !guid.MatchString(u) || u != UUID("A:B") {
		t.Error(u)
	}
}
