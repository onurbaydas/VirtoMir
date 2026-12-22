package api

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Dashboards, rules and templates in contrib/ may only ask for metrics that exist: a renamed
// metric would leave them silently empty.
func TestContribUsesExistingMetrics(t *testing.T) {
	src, err := os.ReadFile("metrics.go")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`virtomir_(?:host|domain|pool|alerts|libvirt|sample|up)[a-z_]*`)
	exists := map[string]bool{}
	for _, m := range name.FindAllString(string(src), -1) {
		exists[m] = true
	}
	files := 0
	for _, glob := range []string{"grafana/*.json", "prometheus/*.yml", "zabbix/*.yaml"} {
		found, _ := filepath.Glob(filepath.Join("../../contrib", glob))
		for _, f := range found {
			files++
			text, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range name.FindAllString(string(text), -1) {
				if !exists[m] {
					t.Errorf("%s asks for %s, which VirtoMir does not export", f, m)
				}
			}
		}
	}
	if files < 4 {
		t.Fatalf("only %d files looked at", files)
	}
}
