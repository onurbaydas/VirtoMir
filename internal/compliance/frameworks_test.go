package compliance

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestFrameworks(t *testing.T) {
	// Every check of the host is really called what the catalogue calls it.
	known := map[string]bool{EvSignIn: true, EvSecond: true, EvTLS: true, EvLog: true, EvApproval: true, EvBackup: true, EvRestore: true, EvEncryption: true, EvFirewall: true, EvAlerts: true, EvHA: true}
	var all []Evidence
	for _, c := range AllChecks() {
		known[c(t.Context(), NewReader(t.TempDir())).ID] = true
	}
	for id := range known {
		all = append(all, Evidence{ID: id, Title: id, Status: StatusPass})
	}
	for _, f := range Frameworks(all) {
		seen := map[string]bool{}
		for _, c := range f.Controls {
			if seen[c.Ref+c.Title] {
				t.Errorf("%s %s twice", f.ID, c.Ref)
			}
			seen[c.Ref+c.Title] = true
			for _, id := range c.Evidence {
				if !known[id] {
					t.Errorf("%s %s: nothing is called %s", f.ID, c.Ref, id)
				}
			}
			if want := map[bool]Status{true: StatusYours, false: StatusPass}[len(c.Evidence) == 0]; c.Status != want {
				t.Errorf("%s %s%s: %s", f.ID, c.Ref, c.Title, c.Status)
			}
			if c.Status == StatusYours && c.Yours == "" {
				t.Errorf("%s %s says nothing", f.ID, c.Ref)
			}
		}
	}
	// Evidence nobody gathered is not a pass, and the worst one counts.
	for _, f := range Frameworks(nil) {
		for _, c := range f.Controls {
			if c.Status == StatusPass {
				t.Errorf("%s %s passes with nothing looked at", f.ID, c.Title)
			}
		}
	}
	for i := range all {
		if all[i].ID == EvRestore {
			all[i].Status, all[i].Title, all[i].Detail = StatusFail, "=1+1", "None"
		}
	}
	fs := Frameworks(all)
	if fs[0].Controls[12].Title != "Yedekleme" || fs[0].Controls[12].Status != StatusFail {
		t.Errorf("%+v", fs[0].Controls[12])
	}
	csv := string(FrameworkCSV(fs[0], all, "@host", "now"))
	if !strings.Contains(csv, "'=1+1 [fail]: None") || !strings.Contains(csv, "'@host") || strings.Count(csv, "KVKK,") != 17 {
		t.Error(csv)
	}
}

// The demo shows the same catalogue.
func TestDemoHasTheSameCatalogue(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/lib/demo/frameworks.json")
	if err != nil {
		t.Fatal(err)
	}
	var demo []Framework
	if err := json.Unmarshal(raw, &demo); err != nil {
		t.Fatal(err)
	}
	here := Frameworks(nil)
	for i := range here {
		for j := range here[i].Controls {
			here[i].Controls[j].Status = ""
		}
	}
	if !reflect.DeepEqual(demo, here) {
		t.Error("web/src/lib/demo/frameworks.json differs from frameworks.go")
	}
}
