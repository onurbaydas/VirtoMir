package api

import (
	"net/http"
	"testing"

	"github.com/onurbaydas/virtomir/internal/auth"
)

func TestHypervisorRoles(t *testing.T) {
	const m = "/api/v1/hypervisors/incus/machines/default:web"
	for _, c := range []struct {
		method, path string
		want         auth.Role
	}{
		{"GET", "/api/v1/hypervisors/machines", auth.Viewer}, {"GET", m, auth.Viewer}, {"GET", m + "/console", auth.Operator},
		{"POST", m + "/actions/stop", auth.Operator}, {"POST", m + "/snapshots", auth.Operator}, {"POST", m + "/snapshots/a/revert", auth.Operator},
		{"DELETE", m + "/snapshots/a", auth.Admin}, {"DELETE", m, auth.Admin}, {"POST", "/api/v1/hypervisors/incus/machines", auth.Admin},
		{"POST", "/api/v1/hypervisors/incus/prepare", auth.Admin}, {"PUT", "/api/v1/hypervisors/kubeconfig", auth.Admin}, {"POST", "/api/v1/hypervisors/remotes", auth.Admin},
	} {
		if got := requiredRole(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
}

func TestHypervisorAPI(t *testing.T) {
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/api/v1/hypervisors", "", http.StatusOK},
		{"GET", "/api/v1/hypervisors/vbox/options", "", http.StatusNotFound},
		{"POST", "/api/v1/hypervisors/crosvm/machines/none/actions/explode", "", http.StatusUnprocessableEntity},
		{"POST", "/api/v1/hypervisors/crosvm/machines/none/actions/start", "", http.StatusNotFound},
		{"POST", "/api/v1/hypervisors/remotes", `{"kind":"xen","name":"a","address":"-oProxyCommand=id"}`, http.StatusUnprocessableEntity},
		{"PUT", "/api/v1/hypervisors/kubeconfig", `{"kubeconfig":"nonsense"}`, http.StatusUnprocessableEntity},
		{"POST", "/api/v1/hypervisors/xen/prepare", "{}", http.StatusUnprocessableEntity},
	} {
		if rec := serveReq(newTestServer(&fakeBackend{}, &fakeLive{}), c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
}
