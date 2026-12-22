package driver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cloudWorld is a cluster with two nodes and a service, and a VirtoMir with an SDN.
type cloudWorld struct {
	t      *testing.T
	nodes  []map[string]any
	svc    map[string]any
	lbs    []map[string]any
	writes []string
}

func (w *cloudWorld) kube(rw http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(rw).Encode(v) }
	if r.Header.Get("Authorization") != "Bearer sa" {
		w.t.Error("no service account token")
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes":
		reply(map[string]any{"items": w.nodes})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/services":
		reply(map[string]any{"items": []any{w.svc}})
	case r.Method == http.MethodPatch:
		raw, _ := io.ReadAll(r.Body)
		w.writes = append(w.writes, r.URL.Path+" "+string(raw))
		if strings.HasSuffix(r.URL.Path, "/services/web") {
			var p struct{ Metadata map[string]any }
			_ = json.Unmarshal(raw, &p)
			w.svc["metadata"].(map[string]any)["finalizers"] = p.Metadata["finalizers"]
		}
		reply(map[string]any{})
	default:
		w.t.Errorf("Kubernetes got %s %s", r.Method, r.URL)
	}
}

func (w *cloudWorld) virtomir(rw http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(rw).Encode(v) }
	p := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	switch {
	case p == "cluster":
		reply(map[string]any{"enabled": false})
	case p == "domains/aaaa":
		reply(map[string]any{"uuid": "aaaa", "devices": []any{map[string]any{"kind": "interface", "addresses": []string{"10.0.0.11/24"}}}})
	case p == "domains/bbbb":
		reply(map[string]any{"uuid": "bbbb"})
	case p == "sdn/subnets":
		reply(map[string]any{"subnets": []any{map[string]any{"vpcId": "prod", "cidr": "10.0.0.0/24", "logicalSwitch": "ls-a"}, map[string]any{"vpcId": "other", "cidr": "10.9.0.0/24", "logicalSwitch": "ls-x"}}})
	case p == "sdn/load-balancers" && r.Method == http.MethodGet:
		reply(map[string]any{"loadBalancers": w.lbs})
	case p == "sdn/load-balancers" && r.Method == http.MethodPost:
		var lb map[string]any
		_ = json.NewDecoder(r.Body).Decode(&lb)
		lb["id"] = lb["name"]
		w.lbs = append(w.lbs, lb)
		reply(lb)
	case strings.HasPrefix(p, "sdn/load-balancers/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(p, "sdn/load-balancers/")
		for i, lb := range w.lbs {
			if lb["id"] == id {
				w.lbs = append(w.lbs[:i], w.lbs[i+1:]...)
				break
			}
		}
	case strings.HasPrefix(p, "sdn/load-balancers/") && r.Method == http.MethodPut:
		var lb map[string]any
		_ = json.NewDecoder(r.Body).Decode(&lb)
		id := strings.TrimPrefix(p, "sdn/load-balancers/")
		for i := range w.lbs {
			if w.lbs[i]["id"] == id {
				lb["id"] = id
				w.lbs[i] = lb
			}
		}
	default:
		w.t.Errorf("VirtoMir got %s %s", r.Method, r.URL)
	}
}

func testNodeOf(name, uuid, ip, ready string) map[string]any {
	n := map[string]any{"metadata": map[string]any{"name": name, "resourceVersion": "1"}, "spec": map[string]any{"taints": []any{map[string]any{"key": newTaint, "effect": "NoSchedule"}, map[string]any{"key": "mine", "effect": "NoSchedule"}}},
		"status": map[string]any{"nodeInfo": map[string]any{"systemUUID": strings.ToUpper(uuid)}, "conditions": []any{map[string]any{"type": "Ready", "status": ready}}}}
	if ip != "" {
		n["status"].(map[string]any)["addresses"] = []any{map[string]any{"type": "InternalIP", "address": ip}}
	}
	return n
}

func TestCloudController(t *testing.T) {
	w := &cloudWorld{t: t, nodes: []map[string]any{testNodeOf("n1", "aaaa", "", "True"), testNodeOf("n2", "bbbb", "10.0.0.12", "True")},
		svc: map[string]any{"metadata": map[string]any{"name": "web", "namespace": "shop", "uid": "u1"}, "spec": map[string]any{"type": "LoadBalancer",
			"ports": []any{map[string]any{"port": 80, "nodePort": 30080, "protocol": "TCP"}, map[string]any{"port": 443, "nodePort": 30443}}}}}
	// Another load balancer has the first address already.
	w.lbs = []map[string]any{{"id": "x", "name": "manual", "vip": "100.64.200.1"}}
	k, v := httptest.NewServer(http.HandlerFunc(w.kube)), httptest.NewServer(http.HandlerFunc(w.virtomir))
	defer k.Close()
	defer v.Close()
	api, _ := NewAPI(v.URL, "t", false)
	c := &Cloud{API: api, Kube: &Kube{Base: k.URL, HTTP: k.Client(), Token: func() (string, error) { return "sa", nil }}, Log: slog.New(slog.DiscardHandler), Range: DefaultLBRange}

	if err := c.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(w.writes, "\n")
	for _, want := range []string{`/nodes/n1/status {"status":{"addresses":[{"type":"InternalIP","address":"10.0.0.11"}`, `"providerID":"virtomir://bbbb"`, `"taints":[{"key":"mine"`, `"finalizers":["virtomir.io/load-balancer"]`} {
		if !strings.Contains(all, want) {
			t.Errorf("lacks %s in\n%s", want, all)
		}
	}
	if len(w.lbs) != 1 {
		t.Fatalf("a load balancer before the finalizer: %v", w.lbs)
	}
	// The kubelet's address is there now.
	w.nodes[0] = testNodeOf("n1", "aaaa", "10.0.0.11", "True")
	w.writes = nil
	if err := c.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(w.lbs) != 3 || w.lbs[1]["vip"] != "100.64.200.2" || w.lbs[2]["vip"] != "100.64.200.2" {
		t.Fatalf("%v", w.lbs)
	}
	if m, _ := json.Marshal(w.lbs[1]["members"]); string(m) != `["10.0.0.11:30080","10.0.0.12:30080"]` {
		t.Errorf("members %s", m)
	}
	if !strings.Contains(strings.Join(w.writes, "\n"), `"ingress":[{"ip":"100.64.200.2"}]`) {
		t.Errorf("status %v", w.writes)
	}
	// A node that is not ready leaves; a port that is gone takes its load balancer along.
	w.nodes[1] = testNodeOf("n2", "bbbb", "10.0.0.12", "False")
	w.svc["spec"].(map[string]any)["ports"] = []any{map[string]any{"port": 80, "nodePort": 30080}}
	if err := c.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m, _ := json.Marshal(w.lbs[1]["members"]); len(w.lbs) != 2 || string(m) != `["10.0.0.11:30080"]` {
		t.Errorf("%v", w.lbs)
	}
	// Deleted: only its own go, and the finalizer last.
	w.svc["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-22T00:00:00Z"
	if err := c.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fin := w.svc["metadata"].(map[string]any)["finalizers"]; len(w.lbs) != 1 || w.lbs[0]["id"] != "x" || len(fin.([]any)) != 0 {
		t.Errorf("%v %v", w.lbs, fin)
	}
}

func TestCloudAddresses(t *testing.T) {
	for _, bad := range []string{"", "10.0.0.1", "10.0.0.9-10.0.0.1", "a-b", "fd00::1-fd00::9"} {
		if _, _, err := parseRange(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	c := &Cloud{Range: "10.0.0.1-10.0.0.1"}
	taken := []loadBalancer{{ID: "a", VIP: "10.0.0.1"}}
	if _, err := c.vip(service{}, nil, taken); err == nil {
		t.Error("a full range")
	}
	s := service{}
	s.Metadata.Annotations = map[string]string{vipNote: "10.0.0.1"}
	if _, err := c.vip(s, nil, taken); err == nil {
		t.Error("somebody else's address")
	}
	if ip, err := c.vip(s, taken, taken); err != nil || ip != "10.0.0.1" {
		t.Error("its own address", err)
	}
}
