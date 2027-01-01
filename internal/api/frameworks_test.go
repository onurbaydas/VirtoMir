package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/compliance"
	"github.com/onurbaydas/virtomir/internal/reports"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func TestFrameworksView(t *testing.T) {
	n := newTestNode(t, "alpha", []virt.Domain{{UUID: watchedVM, Name: "web", State: virt.StateRunning}, {UUID: "t", Name: "tmpl", Template: true}})
	path := "/api/v1/compliance/frameworks"
	for _, u := range []string{"op", "view"} {
		if resp, _ := n.signIn(t, u).req("GET", path, ""); resp.StatusCode != 403 {
			t.Errorf("%s: %d", u, resp.StatusCode)
		}
	}
	admin := n.signIn(t, "onur")
	n.api.approvals.admins = func() []string { return []string{"onur"} }
	_, body := admin.req("GET", path, "")
	var v frameworksView
	if err := json.Unmarshal([]byte(body), &v); err != nil || len(v.Frameworks) != 3 {
		t.Fatalf("%v %s", err, body)
	}
	got := map[string]compliance.Evidence{}
	for _, e := range v.Evidence {
		got[e.ID] = e
	}
	for id, want := range map[string]compliance.Status{
		compliance.EvSignIn: "pass", compliance.EvTLS: "pass", compliance.EvLog: "pass", compliance.EvApproval: "warn",
		compliance.EvAlerts: "fail", compliance.EvBackup: "fail", compliance.EvRestore: "fail", compliance.EvHA: "fail",
	} {
		if got[id].Status != want {
			t.Errorf("%s: %+v, want %s", id, got[id], want)
		}
	}
	if strings.Contains(body, "tmpl") {
		t.Error("a template is counted as a machine")
	}
	if resp, csv := admin.req("GET", path+"?format=csv&framework=kvkk", ""); resp.StatusCode != 200 || !strings.Contains(csv, "Yedekleme (Backup),fail") {
		t.Errorf("csv: %d %s", resp.StatusCode, csv)
	}
	if resp, _ := admin.req("GET", path+"?format=csv&framework=x", ""); resp.StatusCode != 422 {
		t.Errorf("unknown standard: %d", resp.StatusCode)
	}
}

func TestBackedUp(t *testing.T) {
	now := time.Now()
	f := reports.HostFacts{Schedules: []reports.BackupSchedule{{DomainUUID: "a", Interval: 24 * time.Hour}, {DomainUUID: "b", Interval: 24 * time.Hour}},
		Backups: []reports.Backup{{DomainUUID: "a", Created: now.Add(-30 * time.Hour)}, {DomainUUID: "b", Created: now.Add(-40 * time.Hour)}, {DomainUUID: "c", Created: now}}}
	if !backedUp(f, "A", now) || backedUp(f, "b", now) || backedUp(f, "c", now) {
		t.Error("recent and scheduled is the only thing that counts")
	}
}
