package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
)

func TestOpenAPI(t *testing.T) {
	rec := serve(t, &fakeBackend{}, http.MethodGet, "/api/v1/openapi.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var doc struct {
		OpenAPI string
		Paths   map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Summary     string
			Description string
			Parameters  []struct{ Name, In string }
		}
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	get := doc.Paths["/api/v1/domains/{uuid}"]["get"]
	if get.OperationID != "getDomain" || get.Summary != "Get domain" || get.Description != "Needs role: viewer." {
		t.Errorf("GET domain = %+v", get)
	}
	if len(get.Parameters) != 1 || get.Parameters[0].Name != "uuid" || get.Parameters[0].In != "path" {
		t.Errorf("parameters = %+v", get.Parameters)
	}
	if d := doc.Paths["/api/v1/domains/{uuid}"]["delete"].Description; d != "Needs role: admin." {
		t.Errorf("DELETE domain: %q", d)
	}
	if d := doc.Paths["/api/v1/auth/login"]["post"].Description; d != "No sign-in needed." {
		t.Errorf("login: %q", d)
	}
	for p := range doc.Paths {
		if len(p) > 20 && p[:20] == "/api/v1/cluster/peer" {
			t.Errorf("host-to-host route listed: %s", p)
		}
	}
	if _, ok := doc.Paths["/api/v1/metrics"]; !ok {
		t.Error("metrics missing")
	}
	if d := doc.Paths["/api/v1/vmware/connection"]["get"].Description; d != "Needs role: admin." {
		t.Errorf("GET vmware connection role: %q", d)
	}
	if d := doc.Paths["/api/v1/vmware/import"]["post"].Description; d != "Needs role: admin." {
		t.Errorf("POST vmware import role: %q", d)
	}
	for _, s := range []string{"complianceResult", "hostCompliance", "fipsInfo", "auditVerification", "ContentItem", "Blueprint", "CatalogRequest", "PricingConfig", "ShowbackReport"} {
		if _, ok := doc.Components.Schemas[s]; !ok {
			t.Errorf("schema %q missing from components.schemas", s)
		}
	}
}

func TestSentence(t *testing.T) {
	for in, want := range map[string]string{"listDomains": "List domains", "getDomainXML": "Get domain XML", "addDHCPHost": "Add DHCP host"} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTypeSchema(t *testing.T) {
	type inner struct {
		ID string `json:"id"`
	}
	type node struct {
		inner
		When   time.Time         `json:"when,omitzero"`
		Role   auth.Role         `json:"role"`
		Kids   []*node           `json:"kids,omitempty"`
		Labels map[string]uint64 `json:"labels"`
		Hidden string            `json:"-"`
		secret string
	}
	_ = node{secret: ""}
	got, _ := json.Marshal(schemaFor[node]())
	want := `{"properties":{"id":{"type":"string"},"kids":{"items":{"type":"object"},"type":"array"},"labels":{"additionalProperties":{"type":"integer"},"type":"object"},"role":{"type":"string"},"when":{"format":"date-time","type":"string"}},"type":"object"}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// TestTypedRoutesExist: a renamed route must not leave its description behind.
func TestTypedRoutesExist(t *testing.T) {
	doc := loadOpenAPI(t)
	for p := range typedBodies {
		if doc.Paths[p]["post"]["requestBody"] == nil && doc.Paths[p]["put"]["requestBody"] == nil {
			t.Errorf("%s takes no body", p)
		}
	}
	for r := range responseSchemas {
		m, p, _ := strings.Cut(r, " ")
		if doc.Paths[p][strings.ToLower(m)] == nil {
			t.Errorf("no route %s", r)
		}
	}
}
