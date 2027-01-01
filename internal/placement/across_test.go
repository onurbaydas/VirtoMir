package placement

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesAcrossSites(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "placement.json"))
	if err != nil {
		t.Fatal(err)
	}
	for h, site := range map[string]string{"h1": "north", "h2": "north", "h3": "south"} {
		if err := s.SetLabels(h, map[string]string{SiteLabel: site}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.AddRule(Rule{Name: "web", Kind: VMAntiAffinity, Enabled: true, Domains: []string{"a", "b"}, Across: SiteLabel})
	if err != nil {
		t.Fatal(err)
	}
	vms := []VMRef{{UUID: "a", HostID: "h1", Running: true}, {UUID: "b", HostID: "h2", Running: true}}
	// h4 has no label: a place of its own.
	ok, blocked := Rank(s.Rules(), vms, "b", []string{"h1", "h2", "h3", "h4"})
	if len(ok) != 2 || ok[0] != "h3" || ok[1] != "h4" || len(blocked) != 2 {
		t.Errorf("ok %v, blocked %v", ok, blocked)
	}
	if v := Violations(s.View().Rules, vms); len(v) != 1 || !strings.Contains(v[0].Message, "site north") {
		t.Errorf("violations %+v", v)
	}
	// Moving a host to another building changes what the rule says, without touching the rule.
	if err := s.SetLabels("h2", map[string]string{SiteLabel: "south"}); err != nil {
		t.Fatal(err)
	}
	if v := Violations(s.Rules(), vms); len(v) != 0 {
		t.Errorf("violations %+v", v)
	}
	if allowed, _ := FilterHATargets(s.Rules(), "b", []string{"h1", "h2", "h3"}, map[string]string{"a": "h1"}); len(allowed) != 2 {
		t.Errorf("allowed %v", allowed)
	}
	if b, _ := json.Marshal(s.Rules()); strings.Contains(string(b), "h1") || !strings.Contains(string(b), `"across":"site"`) {
		t.Errorf("saved as %s", b)
	}

	// Together in one site, but not on one host: fine. Together on one host: not.
	if _, err := s.AddRule(Rule{Name: "pair", Kind: VMAffinity, Enabled: true, Domains: []string{"c", "d"}, Across: SiteLabel}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRule(Rule{Name: "apart", Kind: VMAntiAffinity, Enabled: true, Domains: []string{"c", "d"}}); err != nil {
		t.Errorf("same site, other host: %v", err)
	}
	if _, err := s.AddRule(Rule{Name: "one host", Kind: VMAffinity, Enabled: true, Domains: []string{"a", "b"}}); err == nil {
		t.Errorf("conflicts with %s", r.Name)
	}
	// Two machines in two sites, both pinned to hosts of the same one.
	if _, err := s.AddRule(Rule{Name: "pin", Kind: VMHost, Enabled: true, Domains: []string{"a", "b"}, Hosts: []string{"h2", "h3"}}); err == nil {
		t.Error("both hosts are in the south")
	}
	if _, err := s.AddRule(Rule{Name: "x", Kind: VMAntiAffinity, Domains: []string{"a", "b"}, Across: "No Label"}); err == nil {
		t.Error("not a label")
	}
}

func TestLabelValue(t *testing.T) {
	for in, want := range map[string]string{"Ankara 2": "ankara-2", " İstanbul / Şişli ": "istanbul-sisli", "dc_1.a": "dc_1.a", "—": "", "": "",
		strings.Repeat("x", 40): strings.Repeat("x", 32)} {
		if got := LabelValue(in); got != want || got != "" && !labelRE.MatchString(got) {
			t.Errorf("%q: %q", in, got)
		}
	}
}
