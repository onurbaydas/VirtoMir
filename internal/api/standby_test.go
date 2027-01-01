package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/standby"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func TestStandbyAccount(t *testing.T) {
	for _, m := range []string{"GET", "PUT", "POST", "DELETE"} {
		if requiredRole(m, "/api/v1/standby/plans/u1") != auth.Admin || requiredRole(m, "/api/v1/standby") != auth.Admin {
			t.Errorf("%s is for admins", m)
		}
	}
	p, _, srv := permServerWith(t, nil)
	onur := signIn(t, p.h, "onur")
	rule := `{"name":"Shop","on":false,"account":"prod","region":"eu-central-1","size":"t3.small","image":"ami-1","metric":"cpu","above":80,"below":40,"minutes":5,"max":1}`
	p.want("onur", http.StatusOK, "PUT", "standby/rules", rule, onur, "")
	p.want("onur", http.StatusUnprocessableEntity, "PUT", "standby/rules", `{"name":"x","account":"nobody"}`, onur, "")
	p.want("onur", http.StatusConflict, "DELETE", "clouds/prod", "", onur, "") // its machines would stay and cost money
	if _, ok := srv.clouds.Get("prod"); !ok {
		t.Error("the account is gone")
	}
	if err := srv.standby.svc.DeleteRule(t.Context(), srv.standby.svc.Rules()[0].ID, func(string) {}); err != nil {
		t.Fatal(err)
	}
	p.want("onur", http.StatusNoContent, "DELETE", "clouds/prod", "", onur, "")
}

func TestLiveLoad(t *testing.T) {
	var none *LiveLoad
	if _, ok := none.Of(nil); ok {
		t.Error("nothing is known")
	}
	l := &LiveLoad{}
	dom := func(id string, cpu float64, state virt.DomainState) live.DomainLive {
		return live.DomainLive{Domain: virt.Domain{UUID: id, State: state}, CPUPercent: cpu, GuestMemUsedKiB: 1, GuestMemTotalKiB: 4}
	}
	s := live.Snapshot{Time: time.Now(), Connected: true, Host: live.HostLive{CPUPercent: 70, MemUsedKiB: 1, MemTotalKiB: 2}, Domains: []live.DomainLive{dom("a", 90, virt.StateRunning), dom("b", 50, virt.StateRunning), dom("c", 0, virt.StateShutoff)}}
	l.Observe(s)
	if x, ok := l.Of(nil); !ok || x != (standby.Load{CPU: 70, Memory: 50}) {
		t.Error(x)
	}
	if x, ok := l.Of([]string{"A", "b", "c"}); !ok || x != (standby.Load{CPU: 70, Memory: 25}) {
		t.Error(x)
	}
	if _, ok := l.Of([]string{"c"}); ok {
		t.Error("a machine that is off says nothing")
	}
	s.Time = time.Now().Add(-2 * time.Minute)
	if l.Observe(s); true {
		if _, ok := l.Of(nil); ok {
			t.Error("an old sample")
		}
	}
}
