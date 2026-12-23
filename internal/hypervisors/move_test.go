package hypervisors

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

func outgoing(t *testing.T, disk []byte) imports.Outgoing {
	d := imports.OutgoingDisk{Name: "vda", Size: int64(len(disk)), Bus: "virtio", R: bytes.NewReader(disk), Data: []imports.Run{{Offset: 1 << 20, Length: 4096}}}
	d.Qcow2 = func(context.Context, func(string)) (string, func(), error) {
		p := filepath.Join(t.TempDir(), "d.qcow2")
		return p, func() {}, os.WriteFile(p, []byte("qcow2 of the disk"), 0o600)
	}
	return imports.Outgoing{Name: "web", OS: "linux", UEFI: true, SecureBoot: true, Arch: "x86_64", VCPUs: 2, MemoryMiB: 2048, Disks: []imports.OutgoingDisk{d}}
}

func testDisk() []byte {
	b := make([]byte, 3<<20)
	copy(b[1<<20:], bytes.Repeat([]byte("data"), 1024))
	return b
}

func TestIncusBothWays(t *testing.T) {
	disk := testDisk()
	var mu sync.Mutex
	var calls []string
	var instance, image string
	sync := func(w http.ResponseWriter, v string) {
		_, _ = io.WriteString(w, `{"type":"sync","status_code":200,"metadata":`+v+`}`)
	}
	async := func(w http.ResponseWriter, id string) {
		_, _ = io.WriteString(w, `{"type":"async","operation":"/1.0/operations/`+id+`","metadata":{}}`)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch p := r.URL.Path; {
		case p == "/1.0":
			sync(w, `{"environment":{"server_version":"6.0","kernel_architecture":"x86_64"}}`)
		case p == "/1.0/instances" && r.Method == http.MethodGet:
			sync(w, `[{"name":"db","project":"default","type":"virtual-machine","status":"Stopped","expanded_config":{"limits.cpu":"2","limits.memory":"2GiB","security.secureboot":"false","volatile.eth0.hwaddr":"00:16:3e:01:02:03"},
"expanded_devices":{"root":{"type":"disk","path":"/","pool":"default","size":"3MiB"},"data":{"type":"disk","path":"","pool":"default"},"eth0":{"type":"nic","network":"incusbr0"}}},
{"name":"ct","project":"default","type":"container","status":"Running"}]`)
		case p == "/1.0/images" && r.Method == http.MethodPost:
			if r.URL.Query().Get("project") != "lab" {
				t.Error("the image goes to another project")
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
				return
			}
			f, _, err := r.FormFile("rootfs.img")
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(f)
			image = string(b)
			async(w, "upload")
		case p == "/1.0/operations/upload/wait":
			sync(w, `{"status":"Success","metadata":{"fingerprint":"ffff"}}`)
		case strings.HasPrefix(p, "/1.0/operations/"):
			sync(w, `{"status":"Success"}`)
		case p == "/1.0/images", p == "/1.0/profiles":
			sync(w, `[]`)
		case p == "/1.0/networks":
			sync(w, `[{"name":"incusbr0","type":"bridge","managed":true}]`)
		case p == "/1.0/storage-pools":
			sync(w, `[{"name":"default","driver":"dir"}]`)
		case p == "/1.0/projects":
			sync(w, `[{"name":"default"},{"name":"lab"}]`)
		case p == "/1.0/instances" && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			instance = string(b)
			async(w, "make")
		case strings.HasSuffix(p, "/export"):
			tw := tar.NewWriter(w)
			_ = tw.WriteHeader(&tar.Header{Name: "backup/index.yaml", Mode: 0o600, Size: 1})
			_, _ = tw.Write([]byte("x"))
			_ = tw.WriteHeader(&tar.Header{Name: "backup/virtual-machine.img", Mode: 0o600, Size: int64(len(disk))})
			_, _ = tw.Write(disk)
			_ = tw.Close()
		default:
			async(w, "any")
		}
	}))
	defer srv.Close()
	h := &incus{id: Incus, name: "Incus", base: srv.URL, http: srv.Client()}

	ms, err := h.CopyList(t.Context())
	if err != nil || len(ms) != 2 {
		t.Fatalf("%v %+v", err, ms)
	}
	db, ct := ms[0], ms[1]
	if db.ID != "default:db" || !db.UEFI || db.SecureBoot || db.State != "off" || db.MemoryMiB != 2048 || len(db.Disks) != 1 || db.Disks[0].CapacityBytes != 3<<20 || db.NICs[0].MAC != "00:16:3e:01:02:03" || !strings.Contains(strings.Join(db.Notes, " "), "data") {
		t.Errorf("%+v", db)
	}
	if ct.Blocked == "" {
		t.Error("a container was offered")
	}
	src, err := h.CopyDisk(t.Context(), "default:db", t.TempDir(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(src.Path); !bytes.Equal(b, disk) {
		t.Error("the disk differs")
	}
	if last := calls[len(calls)-1]; !strings.HasPrefix(last, "GET /1.0/operations/") || !strings.HasPrefix(calls[len(calls)-2], "DELETE /1.0/instances/db/backups/virtomir-") {
		t.Errorf("the backup stays: %v", calls)
	}

	id, err := h.Receive(t.Context(), outgoing(t, disk), Place{Name: "web", Network: "incusbr0", Storage: "default", Group: "lab"}, func(string) {})
	if err != nil || id != "lab:web" || image != "qcow2 of the disk" {
		t.Fatal(id, image, err)
	}
	for _, want := range []string{`"limits.cpu":"2"`, `"limits.memory":"2048MiB"`, `"security.secureboot":"true"`, `"fingerprint":"ffff"`, `"network":"incusbr0"`} {
		if !strings.Contains(instance, want) {
			t.Errorf("the instance lacks %s: %s", want, instance)
		}
	}
	if !strings.Contains(strings.Join(calls, "\n"), "DELETE /1.0/images/ffff") {
		t.Error("the image stays")
	}
	two := outgoing(t, disk)
	two.Disks = append(two.Disks, two.Disks[0])
	if _, err := h.Receive(t.Context(), two, Place{Name: "web", Network: "incusbr0", Storage: "default"}, func(string) {}); !errors.Is(err, ErrBusy) {
		t.Errorf("two disks: %v", err)
	}
	if _, err := h.Receive(t.Context(), outgoing(t, disk), Place{Name: "../x", Network: "incusbr0", Storage: "default"}, func(string) {}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bad name: %v", err)
	}
}

func TestRemoteIncusByToken(t *testing.T) {
	trusted := ""
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1.0/certificates" {
			if len(r.TLS.PeerCertificates) != 1 {
				t.Error("no client certificate")
			}
			b, _ := io.ReadAll(r.Body)
			trusted = string(b)
		}
		_, _ = io.WriteString(w, `{"type":"sync","metadata":{"environment":{"server_version":"6.0"}}}`)
	}))
	srv.TLS = testTLS()
	srv.StartTLS()
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().Raw)
	token := func(print string, expires time.Time) string {
		b, _ := json.Marshal(map[string]any{"client_name": "virtomir", "fingerprint": print, "addresses": []string{"127.0.0.1:1", srv.Listener.Addr().String()}, "secret": "s", "expires_at": expires})
		return base64.StdEncoding.EncodeToString(b)
	}
	good := hex.EncodeToString(sum[:])
	dir := t.TempDir()
	m, err := open(dir, testSystem(t), quiet)
	if err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"nonsense": "x", "expired": token(good, time.Now().Add(-time.Hour)), "another server": token(strings.Repeat("0", 64), time.Time{})} {
		if _, err := m.AddRemote(t.Context(), Remote{Kind: Incus, Name: "lab", Token: tok}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	info, err := m.AddRemote(t.Context(), Remote{Kind: Incus, Name: "lab", Token: token(good, time.Time{})})
	if err != nil || info.State != "running" || !strings.Contains(trusted, `"trust_token"`) {
		t.Fatalf("%+v %v %s", info, err, trusted)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "hypervisors.json"))
	if bytes.Contains(raw, []byte(token(good, time.Time{}))) || !bytes.Contains(raw, []byte(good)) {
		t.Errorf("kept: %s", raw)
	}
	if again, err := open(dir, testSystem(t), quiet); err != nil {
		t.Error(err)
	} else if h, err := again.Get(info.ID); err != nil || h.Info(t.Context()).State != "running" {
		t.Errorf("after a restart: %v", err)
	}
}

func TestKubeVirtBothWays(t *testing.T) {
	defer func(d time.Duration) { pollEvery = d }(pollEvery)
	pollEvery = time.Millisecond
	disk := testDisk()
	var mu sync.Mutex
	var calls []string
	var machine, uploaded, secret string
	uploads := 0
	mux := http.NewServeMux()
	reply := func(p, body string) {
		mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
	}
	reply("GET /apis/kubevirt.io/v1/kubevirts", `{"items":[{"status":{"observedKubeVirtVersion":"v1.6.0"}}]}`)
	reply("GET /apis/kubevirt.io/v1/virtualmachines", `{"items":[{"metadata":{"name":"db","namespace":"prod"},"spec":{"runStrategy":"Halted","template":{"spec":{"domain":{"cpu":{"cores":2},"memory":{"guest":"2Gi"},
"firmware":{"bootloader":{"efi":{}}},"devices":{"disks":[{"name":"data","disk":{"bus":"sata"}},{"name":"cloudinitdisk","disk":{"bus":"virtio"}},{"name":"cd","cdrom":{}},{"name":"root","bootOrder":1,"disk":{"bus":"virtio"}}],"interfaces":[{"name":"default","macAddress":"02:00:00:00:00:01"}]}},
"networks":[{"name":"default","multus":{"networkName":"lan"}}],"volumes":[{"name":"root","dataVolume":{"name":"db-root"}},{"name":"data","persistentVolumeClaim":{"claimName":"db-data"}},{"name":"cloudinitdisk","cloudInitNoCloud":{}}]}}},"status":{"printableStatus":"Stopped"}}]}`)
	reply("GET /api/v1/persistentvolumeclaims", `{"items":[{"metadata":{"name":"db-root","namespace":"prod"},"status":{"capacity":{"storage":"3Mi"}}}]}`)
	reply("GET /api/v1/namespaces", `{"items":[{"metadata":{"name":"prod"}}]}`)
	reply("GET /apis/storage.k8s.io/v1/storageclasses", `{"items":[{"metadata":{"name":"fast"}}]}`)
	reply("GET /apis/cdi.kubevirt.io/v1beta1", `{}`)
	mux.HandleFunc("POST /api/v1/namespaces/prod/secrets", func(w http.ResponseWriter, r *http.Request) {
		var s struct{ StringData map[string]string }
		_ = json.NewDecoder(r.Body).Decode(&s)
		secret = s.StringData["token"]
		_, _ = io.WriteString(w, "{}")
	})
	reply("POST /apis/export.kubevirt.io/v1beta1/namespaces/prod/virtualmachineexports", `{}`)
	reply("GET /apis/export.kubevirt.io/v1beta1/namespaces/prod/virtualmachineexports/", `{"status":{"phase":"Ready","links":{"internal":{"volumes":[{"name":"db-root","formats":[{"format":"raw","url":"https://virt-export-x.prod.svc/volumes/db-root/disk.img"},{"format":"gzip","url":"https://virt-export-x.prod.svc/volumes/db-root/disk.img.gz"}]}]}}}}`)
	mux.HandleFunc("GET /api/v1/namespaces/prod/services/https:virt-export-x:443/proxy/volumes/db-root/disk.img.gz", func(w http.ResponseWriter, r *http.Request) {
		if secret == "" || r.Header.Get("X-Kubevirt-Export-Token") != secret {
			w.WriteHeader(403)
			return
		}
		z := gzip.NewWriter(w)
		_, _ = z.Write(disk)
		_ = z.Close()
	})
	mux.HandleFunc("GET /apis/cdi.kubevirt.io/v1beta1/cdiconfigs/config", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"status":{"uploadProxyURL":%q,"uploadProxyCA":%q}}`, "https://"+r.Host, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvCert(r)}))
	})
	reply("POST /apis/cdi.kubevirt.io/v1beta1/namespaces/prod/datavolumes", `{}`)
	mux.HandleFunc("GET /apis/cdi.kubevirt.io/v1beta1/namespaces/prod/datavolumes/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, map[bool]string{true: `{"status":{"phase":"UploadReady"}}`, false: `{"status":{"phase":"Succeeded"}}`}[uploaded == ""])
	})
	reply("POST /apis/upload.cdi.kubevirt.io/v1beta1/namespaces/prod/uploadtokenrequests", `{"status":{"token":"up"}}`)
	mux.HandleFunc("POST /v1beta1/upload", func(_ http.ResponseWriter, r *http.Request) {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		b, _ := io.ReadAll(z)
		mu.Lock()
		uploaded, uploads = string(b), uploads+1
		mu.Unlock()
	})
	refuse := false
	mux.HandleFunc("POST /apis/kubevirt.io/v1/namespaces/prod/virtualmachines", func(w http.ResponseWriter, r *http.Request) {
		if refuse {
			w.WriteHeader(422)
			_, _ = io.WriteString(w, `{"message":"quota"}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		machine = string(b)
		_, _ = io.WriteString(w, "{}")
	})
	mux.HandleFunc("DELETE /", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") })
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	testCert = srv.Certificate().Raw
	kc := fmt.Sprintf(`{current-context: a, contexts: [{name: a, context: {cluster: c, user: u}}], clusters: [{name: c, cluster: {server: "%s", certificate-authority-data: %s}}], users: [{name: u, user: {token: s3cret}}]}`,
		srv.URL, base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: testCert})))
	h := &kubeVirt{pasted: kc}

	ms, err := h.CopyList(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%v %+v", err, ms)
	}
	if m := ms[0]; len(m.Disks) != 2 || m.Disks[0].Name != "root" || m.Disks[0].CapacityBytes != 3<<20 || !m.UEFI || !m.SecureBoot || m.State != "off" || m.NICs[0].Network != "lan" {
		t.Errorf("%+v", m)
	}
	src, err := h.CopyDisk(t.Context(), "prod:db/db-root", t.TempDir(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(src.Path); !bytes.Equal(b, disk) {
		t.Error("the disk differs")
	}
	gone := strings.Join(calls, "\n")
	if !strings.Contains(gone, "DELETE /api/v1/namespaces/prod/secrets/virtomir-") || !strings.Contains(gone, "DELETE /apis/export.kubevirt.io") {
		t.Error("the export stays")
	}

	id, err := h.Receive(t.Context(), outgoing(t, disk), Place{Name: "web", Group: "prod", Storage: "fast"}, func(string) {})
	if err != nil || id != "prod:web" || uploaded != string(disk) {
		t.Fatal(id, len(uploaded), err)
	}
	for _, want := range []string{`"runStrategy":"Halted"`, `"cores":2`, `"guest":"2048Mi"`, `"secureBoot":true`, `"smm":{"enabled":true}`, `"dataVolume":{"name":"web-0"}`, `"bus":"virtio"`} {
		if !strings.Contains(machine, want) {
			t.Errorf("the machine lacks %s: %s", want, machine)
		}
	}
	// Refused at the end: the volumes go again.
	refuse, uploaded = true, ""
	if _, err := h.Receive(t.Context(), outgoing(t, disk), Place{Name: "web2", Group: "prod", Storage: "fast"}, func(string) {}); err == nil {
		t.Error("no error")
	}
	if !strings.Contains(strings.Join(calls, "\n"), "DELETE /apis/cdi.kubevirt.io/v1beta1/namespaces/prod/datavolumes/web2-0") {
		t.Error("the volume of a failed move stays")
	}
}

var testCert []byte

func srvCert(*http.Request) []byte { return testCert }

func testTLS() *tls.Config {
	return &tls.Config{ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS13}
}

// The token comes from somebody else: an address in it is only ever a host and a port.
func TestIncusTokenAddresses(t *testing.T) {
	m, err := open(t.TempDir(), testSystem(t), quiet)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"127.0.0.1:1/x?", "a@127.0.0.1:1", "127.0.0.1", "", "h:1#"} {
		b, _ := json.Marshal(map[string]any{"fingerprint": strings.Repeat("0", 64), "addresses": []string{a}, "secret": "s"})
		_, err := m.AddRemote(t.Context(), Remote{Kind: Incus, Name: "lab", Token: base64.StdEncoding.EncodeToString(b)})
		if err == nil || !strings.Contains(err.Error(), "is not an address") {
			t.Errorf("%q: %v", a, err)
		}
	}
	for _, a := range []string{"127.0.0.1:8443", "[fd00::1]:8443", "incus-01.example.com:8443"} {
		if !incusAddressRE.MatchString(a) {
			t.Errorf("%s was refused", a)
		}
	}
}
