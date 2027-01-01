package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/diagnose"
	"github.com/onurbaydas/virtomir/internal/diagnose/whatif"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const slowUUID = "11111111-2222-3333-4444-555555555555"

func diagnoseServer(t *testing.T, xml string) (http.Handler, *Server) {
	t.Helper()
	d := virt.Domain{UUID: slowUUID, Name: "web", State: virt.StateRunning, VCPUs: 2, MaxMemoryKiB: 2 << 20}
	snap, _ := json.Marshal(live.Snapshot{Time: time.Now(), Connected: true, Host: live.HostLive{CPUPercent: 20, MemTotalKiB: 16 << 20, MemUsedKiB: 4 << 20},
		Domains: []live.DomainLive{{Domain: d, CPUPercent: 20, Disks: []live.DiskLive{{Name: "vda", ReadIops: 99}}}}})
	b := &fakeBackend{host: virt.HostInfo{Hostname: "hv1", CPUs: 8, MemoryKiB: 16 << 20}, domains: []virt.Domain{d}, xml: xml}
	s := newTestServer(b, &fakeLive{backlog: [][]byte{snap}})
	e, err := alerts.Open(filepath.Join(t.TempDir(), "alerts.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.alerts = e
	a := newDiagnoseAPI(s)
	a.probe = diagnose.Probe{Root: t.TempDir(), Wait: time.Millisecond}
	mux := newRouteMux()
	a.routes(mux)
	return mux, s
}

func getDiag(t *testing.T, h http.Handler, path string, out any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v %s", path, err, rec.Body)
		}
	}
	return rec.Code
}

const slowXML = `<domain type='kvm'><name>web</name><memory unit='GiB'>2</memory><vcpu>2</vcpu><devices>
<disk type='file' device='disk'><source file='/var/lib/libvirt/images/web.qcow2'/><target dev='vda' bus='virtio'/><iotune><read_iops_sec>100</read_iops_sec></iotune></disk>
<interface type='network'><source network='default'/></interface></devices></domain>`

func TestDiagnosis(t *testing.T) {
	h, _ := diagnoseServer(t, slowXML)
	var a diagnose.Answer
	if code := getDiag(t, h, "/api/v1/domains/"+slowUUID+"/diagnosis", &a); code != 200 || a.State != "found" || a.Causes[0].Code != "disk-limit" {
		t.Fatalf("%d %+v", code, a)
	}
	if x := a.Causes[0].Action; x.Path != "/api/v1/domains/"+slowUUID+"/disks/vda/qos" || x.Method != "PUT" {
		t.Errorf("%+v", x)
	}
	if code := getDiag(t, h, "/api/v1/domains/nope/diagnosis", nil); code != 404 {
		t.Error(code)
	}
	if code := getDiag(t, h, "/api/v1/host/diagnosis", &a); code != 200 || a.State != "nothing" {
		t.Errorf("%d %+v", code, a.Causes)
	}
}

func TestWhatIfAndIncidentsAlone(t *testing.T) {
	h, _ := diagnoseServer(t, slowXML)
	var r whatif.Result
	if code := getDiag(t, h, "/api/v1/whatif?kind=network&name=default", &r); code != 200 || len(r.Cut) != 1 {
		t.Errorf("%d %+v", code, r)
	}
	if code := getDiag(t, h, "/api/v1/whatif?kind=host", &r); code != 200 || len(r.Stops) != 1 || r.Next != nil {
		t.Errorf("%d %+v", code, r)
	}
	if code := getDiag(t, h, "/api/v1/whatif?kind=pool&name=nope", nil); code != 404 {
		t.Error(code)
	}
	var c whatif.Capacity
	if code := getDiag(t, h, "/api/v1/whatif/capacity", &c); code != 200 || c.Enough {
		t.Errorf("%d %+v", code, c)
	}
	var in struct{ Incidents []diagnose.Incident }
	if code := getDiag(t, h, "/api/v1/incidents", &in); code != 200 || in.Incidents == nil || len(in.Incidents) != 0 {
		t.Errorf("%d %+v", code, in)
	}
}

func TestNoLoginsInInventory(t *testing.T) {
	for in, want := range map[string]string{
		"rest:https://me:secret@backup:8000/x?token=1": "rest:https://backup:8000/x",
		"/mnt/usb/restic": "/mnt/usb/restic", "sftp:backup@host:/srv": "sftp:backup@host:/srv",
	} {
		if got := offsiteName(in); got != want || strings.Contains(got, "secret") {
			t.Errorf("%s → %s", in, got)
		}
	}
}
