package hypervisors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGJhc2U2NA test@example"

func testSystem(t *testing.T) system {
	return system{run: &fakeHost{}, look: func(string) (string, error) { return "", os.ErrNotExist }, incusSocket: filepath.Join(t.TempDir(), "no.sock"),
		dir: t.TempDir(), exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, libvirt: func(string) string { return "/nonexistent" }}
}

func TestSpecCheck(t *testing.T) {
	o := Options{Types: []Choice{{Value: "vm"}, {Value: "container"}}, Images: []Choice{{Value: "a"}, {Value: "c", Types: []string{"container"}}}, Networks: []Choice{{Value: "net"}}}
	good := Spec{Name: "web-1", Type: "vm", Image: "a", VCPUs: 2, MemoryMiB: 1024}
	s := good
	if err := s.check(o, 4, 4096); err != nil || s.Network != "net" {
		t.Fatalf("%v, network %q (the only one should be taken)", err, s.Network)
	}
	for what, change := range map[string]func(*Spec){
		"name":                          func(s *Spec) { s.Name = "../x" },
		"too many CPUs":                 func(s *Spec) { s.VCPUs = 5 },
		"too much memory":               func(s *Spec) { s.MemoryMiB = 8192 },
		"unknown image":                 func(s *Spec) { s.Image = "/etc/shadow" },
		"image of a container for a VM": func(s *Spec) { s.Image = "c" },
		"no such question":              func(s *Spec) { s.Storage = "x" },
		"key with a second line":        func(s *Spec) { s.SSHKey = testKey + "\nruncmd: x" },
	} {
		s := good
		change(&s)
		if err := s.check(o, 4, 4096); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestRemotes(t *testing.T) {
	m, err := open(t.TempDir(), testSystem(t), quiet)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Remote{{Kind: Incus, Name: "a", Address: "root@h"}, {Kind: Xen, Name: "A b", Address: "root@h"}, {Kind: Xen, Name: "a", Address: "-oProxyCommand=x@h"}, {Kind: Xen, Name: "a", Address: "root@h;id"}, {Kind: Xen, Name: "a", Address: "h"}} {
		if _, err := m.AddRemote(t.Context(), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	args := sshArgs("root@xen-01:2222", "xen:///system")
	if i := slices.Index(args, "--"); i < 0 || args[i+1] != "root@xen-01" || !slices.Contains(args, "2222") {
		t.Errorf("args = %q", args)
	}
	if err := m.RemoveRemote("xen@a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove: %v", err)
	}
	if _, err := m.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	for _, i := range m.Infos(t.Context()) {
		if i.State == "running" || i.Message == "" {
			t.Errorf("an empty host: %+v", i)
		}
	}
}

// The definitions follow libvirt's own schema, when it is installed.
func TestLibvirtDefinitions(t *testing.T) {
	sys := testSystem(t)
	sys.exists = func(p string) bool { return strings.HasSuffix(p, "CLOUDHV.fd") }
	for _, c := range []struct{ kind, typ, want string }{
		{CloudHypervisor, "vm", "<kernel>/usr/share/cloud-hypervisor/CLOUDHV.fd</kernel>"},
		{Xen, "hvm", `dev="hda"`}, {Xen, "pv", "<bootloader>pygrub</bootloader>"}, {Xen, "pvh", ">xenpvh</type>"}, {Bhyve, "vm", `master="/dev/nmdm-web.A"`},
	} {
		addr := ""
		if c.kind == Bhyve {
			addr = "root@bsd"
		}
		x, err := newLibvirt(c.kind, c.kind, addr, sys, quiet).domain(Spec{Name: "web", Type: c.typ, VCPUs: 2, MemoryMiB: 512, Network: "default"}, "/images/web.raw").Marshal()
		if err != nil || !strings.Contains(x, c.want) {
			t.Fatalf("%s %s: %v\n%s", c.kind, c.typ, err, x)
		}
		if _, err := exec.LookPath("virt-xml-validate"); err != nil {
			continue
		}
		f := filepath.Join(t.TempDir(), "d.xml")
		if err := os.WriteFile(f, []byte(x), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("virt-xml-validate", f, "domain").CombinedOutput(); err != nil {
			t.Errorf("%s %s: %s\n%s", c.kind, c.typ, out, x)
		}
	}
}

func TestIncusSizes(t *testing.T) {
	for s, want := range map[string]int64{"2GiB": 2 << 30, "512MB": 512e6, "1024": 1024, "50%": 0, "": 0} {
		if got := parseSize(s); got != want {
			t.Errorf("%q = %d", s, got)
		}
	}
	for s, want := range map[string]int{"4": 4, "0-3,8": 5, "x": 0, "": 0} {
		if got := cpuCount(s); got != want {
			t.Errorf("%q = %d", s, got)
		}
	}
	for _, id := range []string{"web", "default:../x", ":a", "a:"} {
		if _, err := instancePath(id, ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v", id, err)
		}
	}
}

type fakeUnit struct {
	cmd  *exec.Cmd
	done chan struct{}
}

// fakeHost plays systemd, ip and virsh, and runs everything else for real.
type fakeHost struct {
	mu    sync.Mutex
	units map[string]*fakeUnit
	taps  []string
}

func (h *fakeHost) alive(unit string) bool {
	u := h.units[unit]
	if u == nil {
		return false
	}
	select {
	case <-u.done:
		return false
	default:
		return true
	}
}

func (h *fakeHost) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	last := ""
	if len(args) > 0 {
		last = args[len(args)-1]
	}
	switch name {
	case "virsh":
		if slices.Contains(args, "net-list") {
			return []byte("default\n"), nil
		}
		return []byte("Name:           default\nBridge:         virbr0\n"), nil
	case "ip":
		if args[0] == "tuntap" {
			h.taps = append(h.taps, args[3])
		}
		if args[0] == "-j" {
			return []byte("[]"), nil
		}
		return nil, nil
	case "systemctl":
		switch args[0] {
		case "show":
			if h.alive(last) {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), nil
		case "stop":
			if u := h.units[last]; u != nil {
				_ = u.cmd.Process.Kill()
			}
		}
		return nil, nil
	case "systemd-run":
		unit := strings.TrimPrefix(args[0], "--unit=")
		i := slices.Index(args, "--")
		c := exec.Command(args[i+1], args[i+2:]...)
		if err := c.Start(); err != nil {
			return nil, err
		}
		u := &fakeUnit{cmd: c, done: make(chan struct{})}
		go func() { _ = c.Wait(); close(u.done) }()
		if h.units == nil {
			h.units = map[string]*fakeUnit{}
		}
		h.units[unit] = u
		return nil, nil
	}
	return exec.CommandContext(ctx, name, args...).Output()
}

func TestMicroVM(t *testing.T) {
	for _, bin := range []string{"mkfs.ext4", "debugfs", "resize2fs", "e2fsck"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	sys := testSystem(t)
	host := sys.run.(*fakeHost)
	bin := filepath.Join(t.TempDir(), "crosvm")
	// A "machine" that prints and echoes what is typed.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = version ] && echo 'crosvm 0.1' && exit\necho booted\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sys.look = func(string) (string, error) { return bin, nil }
	sys.exists = func(p string) bool {
		if p == "/dev/kvm" {
			return true
		}
		_, err := os.Stat(p)
		return err == nil
	}
	h := newMicroVM(Crosvm, sys, quiet)
	if err := os.MkdirAll(h.images(), 0o755); err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, "root"), 0o700); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(h.images(), "tiny.ext4")
	if out, err := exec.Command("mkfs.ext4", "-q", "-F", "-d", tree, img, "8M").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	spec := Spec{Name: "web", VCPUs: 1, MemoryMiB: 128, DiskGiB: 1, SSHKey: testKey, Start: true, Autostart: true}
	if _, err := h.Create(t.Context(), spec, func(string) {}); !errors.Is(err, ErrBusy) {
		t.Fatalf("without a kernel: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.images(), "vmlinux-1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := h.Create(t.Context(), spec, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Action(context.Background(), id, "poweroff") }()
	if _, err := h.Create(t.Context(), spec, func(string) {}); !errors.Is(err, ErrBusy) {
		t.Errorf("the same name twice: %v", err)
	}
	disk := filepath.Join(h.dir(id), "rootfs.ext4")
	out, err := exec.Command("debugfs", "-R", "stat /root/.ssh/authorized_keys", disk).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Mode:  0600") {
		t.Errorf("key file: %v %s", err, out)
	}
	if out, err := exec.Command("e2fsck", "-f", "-n", disk).CombinedOutput(); err != nil {
		t.Errorf("the file system is damaged: %v %s", err, out)
	}
	d, err := h.Machine(t.Context(), id)
	if err != nil || d.State != "running" || d.Disks[0].SizeBytes != 1<<30 || len(host.taps) != 1 || len(host.taps[0]) > 15 {
		t.Fatalf("%v %+v taps %q", err, d, host.taps)
	}

	term, err := h.Console(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := term.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	b := make([]byte, 100)
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(got.String(), "booted\nhello") && time.Now().Before(deadline); {
		n, err := term.Read(b)
		got.Write(b[:n])
		if err != nil {
			break
		}
	}
	if got.String() != "booted\nhello\n" {
		t.Errorf("console = %q", got.String())
	}
	_ = term.Close()
	if d, _ := h.Machine(t.Context(), id); d.State != "running" {
		t.Error("closing the console stopped the machine")
	}

	if err := h.Delete(t.Context(), id); !errors.Is(err, ErrBusy) {
		t.Errorf("deleting a running machine: %v", err)
	}
	stopped := func() {
		t.Helper()
		if err := h.Action(t.Context(), id, "poweroff"); err != nil {
			t.Fatal(err)
		}
		for range 50 {
			if h.state(t.Context(), id) == "stopped" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("still running")
	}
	stopped()
	// virtomird starts with the host: the machine comes up. It restarts later: a machine that
	// was stopped by hand stays stopped.
	h.autostart(t.Context())
	if h.state(t.Context(), id) != "running" {
		t.Error("autostart did not start it")
	}
	stopped()
	h.autostart(t.Context())
	if h.state(t.Context(), id) != "stopped" {
		t.Error("a restart of virtomird started a stopped machine")
	}
	if err := h.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.dir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the files are still there: %v", err)
	}
	for _, bad := range []string{"..", "../images", ""} {
		if err := h.Delete(t.Context(), bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("delete %q: %v", bad, err)
		}
	}
}

func TestDownloadChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "evil") }))
	defer srv.Close()
	h := newMicroVM(Firecracker, testSystem(t), quiet)
	p := filepath.Join(t.TempDir(), "f")
	if err := h.fetch(t.Context(), download{srv.URL, strings.Repeat("0", 64)}, p, 0o755); err == nil {
		t.Error("a file with a wrong checksum was accepted")
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Error("and it is there")
	}
}

func TestKubeVirt(t *testing.T) {
	var mu sync.Mutex
	calls := []string{}
	var created map[string]any
	vm := func(status string) string {
		return `{"metadata":{"name":"db","namespace":"prod","managedFields":[1]},"spec":{"runStrategy":"Always","template":{"spec":{"domain":{"cpu":{"cores":2},"memory":{"guest":"2Gi"},"devices":{}},
"networks":[{"name":"default","pod":{}}],"volumes":[{"name":"root","dataVolume":{"name":"db-root"}}]}}},"status":{"printableStatus":"` + status + `"}}`
	}
	mux := http.NewServeMux()
	reply := func(p, body string) {
		mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
	}
	reply("GET /apis/kubevirt.io/v1/kubevirts", `{"items":[{"status":{"observedKubeVirtVersion":"v1.6.0"}}]}`)
	reply("GET /apis/kubevirt.io/v1/virtualmachines", `{"items":[`+vm("Running")+`]}`)
	reply("GET /apis/kubevirt.io/v1/virtualmachineinstances", `{"items":[{"metadata":{"name":"db","namespace":"prod"},"status":{"interfaces":[{"name":"default","ipAddress":"10.0.0.5","mac":"02:00:00:00:00:01"}]}}]}`)
	reply("GET /apis/kubevirt.io/v1/namespaces/prod/virtualmachines/db", vm("Running"))
	reply("GET /apis/kubevirt.io/v1/namespaces/prod/virtualmachineinstances/db", `{"status":{"interfaces":[{"name":"default","ipAddress":"10.0.0.5","mac":"02:00:00:00:00:01"}]}}`)
	reply("GET /api/v1/namespaces", `{"items":[{"metadata":{"name":"kube-system"}},{"metadata":{"name":"prod"}}]}`)
	reply("GET /apis/storage.k8s.io/v1/storageclasses", `{"items":[{"metadata":{"name":"slow"}},{"metadata":{"name":"fast","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}]}`)
	reply("GET /apis/cdi.kubevirt.io/v1beta1", `{}`)
	mux.HandleFunc("POST /apis/kubevirt.io/v1/namespaces/prod/virtualmachines", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&created)
		_, _ = io.WriteString(w, "{}")
	})
	mux.HandleFunc("PUT /apis/subresources.kubevirt.io/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.Path[strings.Index(r.URL.Path, "prod/"):])
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"not found"}`)
	})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			w.WriteHeader(401)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	kc := fmt.Sprintf(`{current-context: a, contexts: [{name: a, context: {cluster: c, user: u}}], clusters: [{name: c, cluster: {server: "%s", certificate-authority-data: %s}}], users: [{name: u, user: {token: s3cret}}]}`, srv.URL, ca)

	sys := testSystem(t)
	dir := t.TempDir()
	m, err := open(dir, sys, quiet)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(kc, "token: s3cret", "client-certificate: /etc/shadow", 1), strings.Replace(kc, "token: s3cret", "exec: {command: id}", 1), strings.Replace(kc, "https", "http", 1), "x"} {
		if _, err := m.SetKubeconfig(t.Context(), bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad kubeconfig: %v", err)
		}
	}
	info, err := m.SetKubeconfig(t.Context(), kc)
	if err != nil || info.State != "running" || info.Version != "1.6.0" {
		t.Fatalf("%v %+v", err, info)
	}
	if fi, err := os.Stat(filepath.Join(dir, "hypervisors.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("settings: %v %v", err, fi.Mode())
	}
	if m, err = open(dir, sys, quiet); err != nil { // and after a restart
		t.Fatal(err)
	}
	ms, errs := m.Machines(t.Context())
	if len(errs) > 0 || len(ms) != 1 || ms[0].ID != "prod:db" || ms[0].State != "running" || ms[0].VCPUs != 2 || ms[0].MemoryMiB != 2048 || !slices.Equal(ms[0].Addresses, []string{"10.0.0.5"}) {
		t.Fatalf("%v %+v", errs, ms)
	}
	h, _ := m.Get(KubeVirt)
	d, err := h.Machine(t.Context(), "prod:db")
	if err != nil || len(d.Disks) != 1 || d.Disks[0].Source != "dataVolume db-root" || d.NICs[0].MAC == "" || strings.Contains(d.Definition, "managedFields") {
		t.Fatalf("%v %+v", err, d)
	}
	for _, a := range Actions {
		if err := h.Action(t.Context(), "prod:db", a); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	want := []string{"prod/virtualmachines/db/start", "prod/virtualmachines/db/stop", "prod/virtualmachines/db/restart", "prod/virtualmachines/db/stop", "prod/virtualmachineinstances/db/pause", "prod/virtualmachineinstances/db/unpause"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q", calls)
	}
	if err := h.Delete(t.Context(), "prod:db"); !errors.Is(err, ErrBusy) {
		t.Errorf("deleting a running machine: %v", err)
	}
	o, err := h.Options(t.Context())
	if err != nil || o.Missing != "" || len(o.Groups) != 1 || o.Storages[0].Value != "fast" {
		t.Fatalf("%v %+v", err, o)
	}
	id, err := h.Create(t.Context(), Spec{Name: "new", Image: o.Images[0].Value, VCPUs: 1, MemoryMiB: 1024, Storage: "fast", SSHKey: testKey, Start: true, Autostart: true}, func(string) {})
	if err != nil || id != "prod:new" || created["spec"].(map[string]any)["runStrategy"] != "Always" {
		t.Errorf("%v %q %v", err, id, created)
	}
	if _, err := h.Machine(t.Context(), "prod:gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing machine: %v", err)
	}
}
