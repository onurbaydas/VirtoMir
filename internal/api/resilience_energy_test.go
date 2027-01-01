package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/energy"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func TestMeanLoad(t *testing.T) {
	snap := func(host, vm float64) live.Snapshot {
		return live.Snapshot{Connected: true, Host: live.HostLive{CPUPercent: host, MemTotalKiB: 100}, Domains: []live.DomainLive{
			{Domain: virt.Domain{UUID: "a", Name: "web", State: virt.StateRunning, VCPUs: 4, MemoryKiB: 40}, CPUPercent: vm},
			{Domain: virt.Domain{UUID: "b", Name: "off", State: virt.StateShutoff, VCPUs: 4, MemoryKiB: 40}}}}
	}
	l := meanLoad([]live.Snapshot{snap(20, 50), snap(40, 100)}, 8)
	if l.CPUPct != 30 || len(l.Machines) != 1 || l.Machines[0] != (energy.MachineLoad{UUID: "a", Name: "web", Cores: 3, MemKiB: 40}) {
		t.Errorf("%+v", l)
	}
}

func TestEnergy(t *testing.T) {
	a, b := newTestNode(t, "alpha", []virt.Domain{{UUID: "a1", Name: "web", State: virt.StateRunning}}), newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	e := a.api.resilience.energy
	now := time.Now().Truncate(time.Minute)
	load := energy.Load{CPUPct: 50, CPUs: 2, MemKiB: 100, Machines: []energy.MachineLoad{{UUID: "a1", Name: "web", Cores: 1, MemKiB: 50}, {UUID: "x", Name: "deleted", MemKiB: 50}}}
	for i := range 3 {
		if err := e.meter.Step(now.Add(time.Duration(i-2)*time.Minute), energy.Reading{Watts: 120, Source: energy.FromBMC}, energy.HostWatts{}, load); err != nil {
			t.Fatal(err)
		}
	}
	admin := a.signIn(t, "onur")
	resp, body := admin.req("GET", "/api/v1/resilience/energy", "")
	var v EnergyView
	if err := json.Unmarshal([]byte(body), &v); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if v.Watts != 120 || !v.Whole || v.KWh < 0.0019 && now.Minute() > 2 || len(v.Machines) != 2 || v.Machines[1].Name != "web" && v.Machines[0].Name != "web" {
		t.Errorf("%+v", v)
	}
	for _, m := range v.Machines {
		if m.Gone != (m.UUID == "x") || m.Watts != 60 {
			t.Errorf("%+v", m)
		}
	}
	if resp, _ := admin.req("GET", "/api/v1/resilience/energy?month=..", ""); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("month: %d", resp.StatusCode)
	}

	id := b.store.SelfID()
	resp, body = admin.req("PUT", "/api/v1/resilience/energy/settings", `{"pricePerKWh":0.2,"currency":"try","country":"TUR","overhead":1.4,"gramsPerKWh":0,"hosts":{"`+id+`":{"idle":50,"full":200}}}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"currency":"TRY"`) || strings.Contains(body, `"grams":0,`) {
		t.Errorf("settings: %d %.300s", resp.StatusCode, body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for b.api.resilience.energy.doc.Get().Hosts[id].Full != 200 {
		if time.Now().After(deadline) {
			t.Fatal("beta did not hear of it")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, bad := range []string{`{"overhead":9}`, `{"hosts":{"nobody":{"idle":1,"full":2}}}`} {
		if resp, _ := admin.req("PUT", "/api/v1/resilience/energy/settings", bad); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
	}
	if resp, _ := a.signIn(t, "view").req("PUT", "/api/v1/resilience/energy/settings", `{}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a viewer set the price: %d", resp.StatusCode)
	}
	if _, body := admin.req("GET", "/api/v1/metrics", ""); !strings.Contains(body, `virtomir_host_electricity_watts{source="bmc"} 120`) {
		t.Errorf("metrics miss it")
	}
}
