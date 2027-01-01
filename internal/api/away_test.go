package api

import (
	"testing"

	"github.com/onurbaydas/virtomir/internal/auth"
)

func TestAwayIsForAdmins(t *testing.T) {
	for _, p := range []string{"/api/v1/away", "/api/v1/away/clusters/x/default/pods/y/logs", "/api/v1/away/services", "/api/v1/away/registries"} {
		for _, m := range []string{"GET", "PUT", "POST", "DELETE"} {
			if got := requiredRole(m, p); got != auth.Admin {
				t.Errorf("%s %s: %v", m, p, got)
			}
		}
	}
	p, _, _ := permServerWith(t, nil)
	boss := signIn(t, p.h, "onur")
	p.want("onur", 200, "GET", "away", "", boss, "")
	p.want("onur", 200, "GET", "away/clusters", "", boss, "")
	p.want("onur", 200, "GET", "away/services", "", boss, "")
	p.want("onur", 404, "GET", "away/clusters/cloud-1", "", boss, "")
	p.want("onur", 404, "DELETE", "away/places/away-1", "", boss, "")
	p.want("onur", 404, "GET", "containers?server=away-1", "", boss, "")
	p.want("onur", 422, "PUT", "away/places", `{"kind":"docker","address":"10.0.0.1:2375"}`, boss, "")
	p.want("onur", 422, "PUT", "away/places", `{"kind":"kubernetes","kubeconfig":"x"}`, boss, "")
}
