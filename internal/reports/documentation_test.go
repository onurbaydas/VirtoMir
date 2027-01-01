package reports

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDocumentation(t *testing.T) {
	s, now := open(t)
	f := facts(now)
	f.Hosts[0].Networks = []Network{{Name: "default", Mode: "nat", Active: true, Subnet: "10.0.0.1/24"}}
	db := &f.Hosts[0].Machines[0]
	db.Description, db.Cards = "Orders | <b>do not</b> restart", []Card{{Network: "default", Addresses: []string{"10.0.0.5"}}}
	text := func(format Format, f Facts) (string, string) {
		t.Helper()
		m, err := s.Generate(Documented, format, f, "onur", "")
		if err != nil {
			t.Fatal(err)
		}
		_, b, err := s.Get(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return m.Summary, string(b)
	}

	_, h := text(HTML, f)
	for _, want := range []string{"web&lt;script&gt;", "db 10.0.0.5", "every day, the newest is from", "every day, there is none yet", "&lt;b&gt;do not&lt;/b&gt;"} {
		if !strings.Contains(h, want) {
			t.Errorf("no %q", want)
		}
	}
	if strings.Contains(h, "What changed") || strings.Contains(h, "web<script>") {
		t.Error("the first one has nothing to compare with, and a name is no markup")
	}

	// hv2 does not answer: its machine is not gone.
	g := facts(now)
	g.Hosts[0].Machines = append(g.Hosts[0].Machines[1:], Machine{UUID: "u-new", Name: "new"})
	g.Hosts[0].Machines[0].VCPUs = 4
	g.Hosts = g.Hosts[:1]
	g.Missing = []string{"hv2", "hv3"}
	sum, raw := text(JSON, g)
	var d Documentation
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	want := []string{"Machine db is gone from hv1", "Machine new is new on hv1", "Machine web<script>: 4 vCPUs, was 2", "Network default is gone from hv1"}
	if !slices.Equal(d.Changes, want) || d.Since == nil || !strings.Contains(sum, "4 changes since") {
		t.Errorf("%s\n%q", sum, d.Changes)
	}

	// It is back, and its machine moved meanwhile.
	g = facts(now)
	g.Hosts[0].Machines = append(g.Hosts[0].Machines, g.Hosts[1].Machines[0])
	g.Hosts[1].Machines = nil
	g.Missing = nil
	_, md := text(Markdown, g)
	if !strings.Contains(md, "Machine app: moved from hv2 to hv1") || strings.Contains(md, "Host hv2 is new") || strings.Contains(md, "<script>") {
		t.Error(md)
	}
	if _, err := s.Generate(Documented, CSV, g, "onur", ""); err == nil {
		t.Error("as CSV")
	}
	if _, err := s.Generate(Inventory, Markdown, g, "onur", ""); err == nil {
		t.Error("an inventory as Markdown")
	}
	if _, err := s.PutSchedule(Schedule{Name: "x", Kind: Documented, Format: CSV, Every: "daily", At: "03:00"}); err == nil {
		t.Error("a schedule that can only fail")
	}
}
