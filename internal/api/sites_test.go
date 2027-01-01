package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/ha"
)

// The site of a host is a label every member knows; other labels stay.
func TestHostSites(t *testing.T) {
	a, b := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	st, err := ha.Open(filepath.Join(t.TempDir(), "ha.json"))
	if err != nil {
		t.Fatal(err)
	}
	a.api.ha = st
	a.api.SetHA(ha.NewManager(st, a.api.HATransport(), nil, t.TempDir(), a.api.log))
	if err := a.placement.SetLabels(b.store.SelfID(), map[string]string{"rack": "r2"}); err != nil {
		t.Fatal(err)
	}
	admin := a.signIn(t, "onur")
	put := func(id, site string) (int, ha.Status) {
		resp, body := admin.req("PUT", "/api/v1/ha/nodes/"+id+"/site", `{"site":"`+site+`"}`)
		var s ha.Status
		_ = json.Unmarshal([]byte(body), &s)
		return resp.StatusCode, s
	}
	if code, s := put(a.store.SelfID(), "Ankara 2"); code != http.StatusOK || len(s.Sites) != 0 {
		t.Errorf("first site: %d %+v", code, s.Sites)
	}
	code, s := put(b.store.SelfID(), "İzmir")
	if code != http.StatusOK || len(s.Sites) != 2 || s.Sites[0].Name != "ankara-2" || s.Sites[1].Name != "izmir" || s.Sites[0].Quorate {
		t.Errorf("two sites: %d %+v", code, s.Sites)
	}
	if l := b.placement.Labels()[b.store.SelfID()]; l["site"] != "izmir" || l["rack"] != "r2" {
		t.Errorf("labels at beta: %v", l)
	}
	if resp, body := admin.req("POST", "/api/v1/ha/sites/izmir/simulate", ""); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"hosts":["beta"]`) {
		t.Errorf("simulate: %d %s", resp.StatusCode, body)
	}
	if resp, _ := admin.req("POST", "/api/v1/ha/sites/van/simulate", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("no such site: %d", resp.StatusCode)
	}
	if code, _ := put(b.store.SelfID(), "!!"); code != http.StatusUnprocessableEntity {
		t.Errorf("not a name: %d", code)
	}
	if code, _ := put("0000", "x"); code != http.StatusNotFound {
		t.Errorf("not a member: %d", code)
	}
	if code, s := put(b.store.SelfID(), ""); code != http.StatusOK || len(s.Sites) != 0 || b.placement.Sites()[b.store.SelfID()] != "" {
		t.Errorf("taken away: %d %+v", code, s.Sites)
	}
	if resp, _ := a.signIn(t, "view").req("PUT", "/api/v1/ha/nodes/"+b.store.SelfID()+"/site", `{"site":"x"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a viewer changed it: %d", resp.StatusCode)
	}
}
