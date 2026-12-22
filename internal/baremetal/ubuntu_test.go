package baremetal

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchUbuntu(t *testing.T) {
	var pack bytes.Buffer
	z := gzip.NewWriter(&pack)
	tw := tar.NewWriter(z)
	for name, body := range map[string]string{"./amd64/linux": "kernel", "./amd64/initrd": "initrd", "./amd64/pxelinux.0": "no", "../../escape": "no"} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(body)), Mode: 0o644, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = z.Close()
	files := map[string][]byte{"ubuntu-24.04.3-netboot-amd64.tar.gz": pack.Bytes(), "ubuntu-24.04.3-live-server-amd64.iso": []byte("the iso")}
	gets, broken := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "SHA256SUMS" {
			for n, b := range files {
				s := sha256.Sum256(b)
				fmt.Fprintf(w, "%s *%s\n", hex.EncodeToString(s[:]), n)
			}
			fmt.Fprintf(w, "%064d *ubuntu-24.04.3-desktop-amd64.iso\n", 0)
			return
		}
		b, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		gets++
		if broken && strings.HasSuffix(name, ".iso") {
			b = []byte("changed on the way")
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	dir := t.TempDir()
	if InstallerReady(dir, OSUbuntu) {
		t.Error("ready before the download")
	}
	broken = true
	if err := FetchUbuntu(t.Context(), srv.Client(), srv.URL, dir, func(string) {}); err == nil || !strings.Contains(err.Error(), "checksum") || InstallerReady(dir, OSUbuntu) {
		t.Errorf("a changed ISO was taken: %v", err)
	}
	broken = false
	if err := FetchUbuntu(t.Context(), srv.Client(), srv.URL, dir, func(string) {}); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"linux": "kernel", "initrd": "initrd", "server.iso": "the iso"} {
		if b, _ := os.ReadFile(filepath.Join(dir, OSUbuntu, n)); string(b) != want {
			t.Errorf("%s = %q", n, b)
		}
	}
	if !InstallerReady(dir, OSUbuntu) || InstallerReady(dir, OSDebian) {
		t.Error("which installers are ready")
	}
	before := gets
	if err := FetchUbuntu(t.Context(), srv.Client(), srv.URL, dir, func(string) {}); err != nil || gets != before {
		t.Errorf("downloaded again: %d, %v", gets-before, err)
	}
}

func TestAutoinstall(t *testing.T) {
	h := host()
	h.OS, h.Token, h.Name = OSUbuntu, "t0k", "hv3"
	h.Static = &Static{Address: "10.0.0.21/24", Gateway: "10.0.0.1", DNS: []string{"9.9.9.9"}}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	read := func(h Host) map[string]any {
		doc := Autoinstall(h, settings())
		_, body, _ := strings.Cut(doc, "disk.\n")
		var x struct{ Autoinstall map[string]any }
		if !strings.HasPrefix(doc, "#cloud-config\n") || json.Unmarshal([]byte(body), &x) != nil {
			t.Fatalf("not cloud-init data:\n%s", doc)
		}
		return x.Autoinstall
	}
	a := read(h)
	j := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if s := j(a["network"]); !strings.Contains(s, `"macaddress":"52:54:00:aa:bb:01"`) || !strings.Contains(s, `"addresses":["10.0.0.21/24"]`) || !strings.Contains(s, `"via":"10.0.0.1"`) || !strings.Contains(s, `"dhcp4":false`) {
		t.Error(s)
	}
	if s := j(a["storage"]); !strings.Contains(s, `"size":"largest"`) {
		t.Error(s)
	}
	if s := j(a["late-commands"]); !strings.Contains(s, "http://10.0.0.11:8424/boot/t0k/late.sh") {
		t.Error(s)
	}
	h.Disk, h.PasswordHash = "/dev/nvme0n1", ""
	a = read(h)
	if s := j(a["storage"]); !strings.Contains(s, `"path":"/dev/nvme0n1"`) {
		t.Error(s)
	}
	if a["ssh"].(map[string]any)["allow-pw"] != false || a["identity"].(map[string]any)["password"] != "!" {
		t.Error("a host without a password lets passwords in")
	}
	if s := ubuntuIPXE(h, "http://10.0.0.11:8424"); !strings.Contains(s, "ds=nocloud-net;s=http://10.0.0.11:8424/boot/t0k/ ") || !strings.Contains(s, " autoinstall ") {
		t.Error(s)
	}
}
