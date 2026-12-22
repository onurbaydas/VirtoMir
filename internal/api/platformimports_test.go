package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformImports(t *testing.T) {
	srv := newTestServer(&fakeBackend{}, &fakeLive{})
	dir := t.TempDir()
	vmdk := "# Disk DescriptorFile\nCID=1\nparentCID=ffffffff\ncreateType=\"monolithicFlat\"\nRW 2048 ZERO\n"
	for name, text := range map[string]string{"a.vmx": "displayName = \"a\"\nscsi0:0.fileName = \"a.vmdk\"\n", "a.vmdk": vmdk} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rec := serveReq(srv, http.MethodPost, "/api/v1/imports/inventory", `{"kind":"vmx","address":"`+dir+`"}`)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"id":"a.vmx"`) || !strings.Contains(body, `"capacityBytes":1048576`) {
		t.Errorf("inventory: %d %s", rec.Code, body)
	}
	for _, bad := range []string{`{"kind":"vmx","address":"relative"}`, `{"kind":"proxmox","address":"-oProxyCommand=id"}`, `{"kind":"xen","address":"h"}`, `{"kind":"qnx","address":"h"}`} {
		if rec := serveReq(srv, http.MethodPost, "/api/v1/imports/inventory", bad); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if r := requiredRole(http.MethodPost, "/api/v1/imports/inventory"); r.String() != "admin" {
		t.Errorf("role: %s", r)
	}
}
