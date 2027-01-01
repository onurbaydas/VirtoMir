package api

import (
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// The checks of one member reach the other, and only members may read or write the copies.
func TestResilienceAppChecksOnEveryMember(t *testing.T) {
	a := newTestNode(t, "alpha", []virt.Domain{{UUID: watchedVM, Name: "db", State: virt.StateRunning}})
	b := newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	path := "/api/v1/domains/" + watchedVM + "/app-checks"
	body := `{"enabled":true,"restartMachine":true,"checks":[{"kind":"tcp","port":5432}]}`
	for _, u := range []string{"op", "view"} {
		if resp, _ := a.signIn(t, u).req("PUT", path, body); resp.StatusCode != 403 {
			t.Errorf("%s may set checks: %d", u, resp.StatusCode)
		}
	}
	admin := a.signIn(t, "onur")
	if resp, out := admin.req("PUT", path, body); resp.StatusCode != 200 || !strings.Contains(out, `"clustered":true`) {
		t.Fatalf("saving: %d %s", resp.StatusCode, out)
	}
	for i := 0; len(b.api.resilience.apps.book.Get().Watches) == 0; i++ {
		if i > 200 {
			t.Fatal("the checks did not reach the other member")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if resp, _ := admin.req("PUT", "/api/v1/cluster/peer/resilience/apps", `{}`); resp.StatusCode < 400 {
		t.Errorf("a user wrote the copies: %d", resp.StatusCode)
	}
	if resp, _ := admin.req("GET", "/api/v1/cluster/peer/resilience/apps", ""); resp.StatusCode < 400 {
		t.Errorf("a user read the copies: %d", resp.StatusCode)
	}
}
