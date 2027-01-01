package clouds

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

// fake answers for a cloud: "METHOD host/path" → what comes back (a string is sent as it is,
// a func gets the body), and remembers every change that was asked for.
type fake struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]any
	sent   []string // METHOD path body
	lax    bool     // a change that is not in routes is fine
	absent string   // what has this in its path is not there
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	key := r.Method + " " + r.URL.Host + r.URL.Path
	if strings.HasPrefix(r.URL.Host, "ec2.") {
		q, _ := url.ParseQuery(string(body))
		key = "EC2 " + strings.Split(r.URL.Host, ".")[1] + " " + q.Get("Action")
		body = []byte(strings.ReplaceAll(q.Encode(), "&", " "))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.sent = append(f.sent, key+" "+string(body))
	}
	res := &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{}, Request: r}
	v, ok := f.routes[key]
	if fn, is := v.(func(url.Values, string) any); is {
		v = fn(r.URL.Query(), string(body))
	}
	if code, is := v.(int); is {
		res.StatusCode, res.Status, v = code, http.StatusText(code), "{}"
	}
	if !ok && f.lax && r.Method != http.MethodGet && !strings.HasPrefix(key, "EC2 ") {
		ok, v = true, "{}"
		if r.URL.Host == "compute.googleapis.com" {
			v = `{"status":"DONE"}`
		}
	}
	if !ok && f.absent != "" && r.Method == http.MethodGet && strings.Contains(key, f.absent) {
		ok, res.StatusCode, res.Status, v = true, 404, "404", "{}"
	}
	if !ok {
		f.t.Errorf("nobody expected %s %s", key, body)
		res.StatusCode, res.Status, v = 418, "418", "{}" // not 500: that would be tried again for half a minute
	}
	text, is := v.(string)
	if !is {
		b, _ := json.Marshal(v)
		text = string(b)
	}
	res.Body = io.NopCloser(strings.NewReader(text))
	return res, nil
}

func (f *fake) changed(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, w := range want {
		parts := strings.Split(w, " … ")
		if !slices.ContainsFunc(f.sent, func(s string) bool {
			for _, p := range parts {
				i := strings.Index(s, p)
				if i < 0 {
					return false
				}
				s = s[i+len(p):]
			}
			return true
		}) {
			t.Errorf("no request like %q among\n%s", w, strings.Join(f.sent, "\n"))
		}
	}
	f.sent = nil
}

type jso = map[string]any

func dial(t *testing.T, c imports.Cloud, routes map[string]any) (Provider, *fake) {
	t.Helper()
	old := pollEvery
	pollEvery = time.Millisecond
	t.Cleanup(func() { pollEvery = old })
	f := &fake{t: t, routes: routes}
	c.Name = "test"
	if c.Secret == "" {
		c.Secret = "secret"
	}
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	p, err := open(c, f)
	if err != nil {
		t.Fatal(err)
	}
	return p, f
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func quiet(string) {}

const testKey = "ssh-ed25519 AAAATEST onur@desk"

func rsaKey(t *testing.T) string {
	k := must(x509.MarshalPKCS8PrivateKey(must(rsa.GenerateKey(rand.Reader, 2048))))
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))
}

func TestRule(t *testing.T) {
	r := Rule{Protocol: " TCP", Ports: "80 - 90", Source: "203.0.113.7"}
	ok(t, r.Check())
	if r.Protocol != "tcp" || r.Ports != "80-90" || r.Source != "203.0.113.7/32" {
		t.Error(r)
	}
	r = Rule{Protocol: "icmp", Ports: "5"}
	ok(t, r.Check())
	if r.Ports != "" || r.Source != "0.0.0.0/0" {
		t.Error(r)
	}
	for _, bad := range []Rule{{Protocol: "gre"}, {Protocol: "tcp", Ports: "0"}, {Protocol: "tcp", Ports: "9-3"}, {Protocol: "tcp", Ports: "x"}, {Protocol: "tcp", Source: "somewhere"}} {
		if err := bad.Check(); !errors.Is(err, imports.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if n := len(starter(Rule{Protocol: "tcp", Ports: "22", Source: "0.0.0.0/0"})); n != 3 {
		t.Error("SSH twice", n)
	}
}

func TestKept(t *testing.T) {
	var k kept[int]
	asked := 0
	ask := func(context.Context) (int, error) { asked++; return 7, nil }
	for range 3 {
		if v := must(k.get(t.Context(), "a", ask)); v != 7 {
			t.Error(v)
		}
	}
	bad := func(context.Context) (int, error) { asked++; return 0, errors.New("no") }
	k.maybe(t.Context(), "b", bad)
	k.maybe(t.Context(), "b", bad)
	if asked != 2 {
		t.Errorf("asked %d times", asked)
	}
}

func TestHetzner(t *testing.T) {
	typ := jso{"name": "cx23", "cores": 2, "memory": 4.0, "disk": 40, "architecture": "x86", "prices": []jso{{"location": "fsn1", "price_monthly": jso{"net": "3.4900"}}},
		"locations": []jso{{"name": "fsn1", "available": true}}}
	server := jso{"id": 42, "name": "web", "status": "off", "created": "2026-01-02T03:04:05+00:00", "server_type": typ, "location": jso{"name": "fsn1"}, "primary_disk_size": 40,
		"public_net": jso{"ipv4": jso{"ip": "203.0.113.5"}, "ipv6": jso{"ip": "2001:db8::/64"}, "firewalls": []jso{}}, "private_net": []jso{}, "volumes": []int{}, "image": jso{"description": "Debian 13"}}
	done := jso{"action": jso{"id": 1, "status": "running"}}
	const h = "api.hetzner.cloud/v1"
	routes := map[string]any{
		"GET " + h + "/servers":                          jso{"servers": []jso{server}, "meta": jso{"pagination": jso{"next_page": nil}}},
		"GET " + h + "/servers/42":                       jso{"server": server},
		"GET " + h + "/actions/1":                        jso{"action": jso{"id": 1, "status": "success"}},
		"GET " + h + "/images":                           jso{"images": []jso{{"id": 9, "type": "snapshot", "description": "before", "created_from": jso{"id": 42}}, {"id": 10, "type": "snapshot", "description": "other", "created_from": jso{"id": 1}}}},
		"GET " + h + "/server_types":                     jso{"server_types": []jso{typ, {"name": "old", "locations": []jso{{"name": "fsn1", "available": false}}}}},
		"GET " + h + "/networks":                         jso{"networks": []jso{{"id": 3, "name": "lan"}}},
		"GET " + h + "/ssh_keys":                         jso{"ssh_keys": []jso{{"id": 5, "public_key": "ssh-ed25519 AAAATEST other comment"}}},
		"POST " + h + "/servers":                         jso{"server": jso{"id": 42}, "action": done["action"]},
		"POST " + h + "/servers/42/actions/rebuild":      done,
		"POST " + h + "/servers/42/actions/create_image": done,
		"POST " + h + "/servers/42/actions/poweron":      done,
		"POST " + h + "/servers/42/actions/change_type":  done,
		"POST " + h + "/firewalls":                       jso{},
		"POST " + h + "/firewalls/7/actions/set_rules":   jso{"actions": []jso{{"id": 1, "status": "success"}}},
		"DELETE " + h + "/images/9":                      "",
		"DELETE " + h + "/servers/42":                    done,
		"DELETE " + h + "/firewalls/7":                   "",
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Hetzner}, routes)
	ctx := t.Context()
	m := must(p.Machines(ctx))[0]
	if m.ID != "42" || m.State != "stopped" || m.VCPUs != 2 || m.MemoryMiB != 4096 || m.Monthly != 3.49 || m.Currency != "EUR" || m.Addresses[0] != "203.0.113.5" {
		t.Errorf("%+v", m)
	}
	d := must(p.Machine(ctx, "42"))
	if len(d.Snapshots) != 1 || d.Snapshots[0].Name != "before" || d.Firewall.On || d.Disks[0].GiB != 40 {
		t.Errorf("%+v", d)
	}
	o := must(p.Offer(ctx, "fsn1"))
	if len(o.Sizes) != 1 || o.Sizes[0].Monthly != 3.49 || len(o.Networks) != 2 {
		t.Errorf("%+v", o)
	}
	id := must(p.Create(ctx, New{Name: "web", Region: "fsn1", Size: "cx23", Image: "1", Network: "3", SSHKey: testKey, Start: true}, quiet))
	if id != "42" {
		t.Error(id)
	}
	f.changed(t, `/servers {"image":"1" … "networks":[3] … "ssh_keys":["5"]`)
	ok(t, p.Snapshot(ctx, "42", "restore", "before"))
	ok(t, p.Snapshot(ctx, "42", "delete", "before"))
	ok(t, p.Power(ctx, "42", "start"))
	ok(t, p.Resize(ctx, "42", "cx33", quiet))
	f.changed(t, `rebuild {"image":"9"}`, "DELETE api.hetzner.cloud/v1/images/9", "actions/poweron", `change_type {"server_type":"cx33","upgrade_disk":false}`)
	if err := p.Snapshot(ctx, "42", "restore", "nothing"); !errors.Is(err, ErrGone) {
		t.Error(err)
	}
	// The first rule switches a firewall on, and SSH stays open.
	ok(t, p.Allow(ctx, "42", Rule{Protocol: "tcp", Ports: "443", Source: "0.0.0.0/0"}))
	f.changed(t, `/firewalls {"apply_to" … "port":"22" … "port":"443"`)
	server["public_net"].(jso)["firewalls"] = []jso{{"id": 7}}
	wall := jso{"id": 7, "labels": jso{mark: "42"}, "applied_to": []jso{{"type": "server", "server": jso{"id": 42}}}, "rules": []jso{{"direction": "in", "protocol": "tcp", "port": "22", "source_ips": []string{"0.0.0.0/0", "::/0"}}, {"direction": "out", "protocol": "tcp", "port": "any", "destination_ips": []string{"0.0.0.0/0"}}}}
	routes["GET "+h+"/firewalls/7"] = jso{"firewall": wall}
	d = must(p.Machine(ctx, "42"))
	if !d.Firewall.On || len(d.Firewall.Rules) != 2 || d.Firewall.Rules[0].Shared {
		t.Fatalf("%+v", d.Firewall)
	}
	ok(t, p.Revoke(ctx, "42", d.Firewall.Rules[0].ID))
	f.changed(t, `set_rules {"rules":[{"direction":"in","source_ips":["::/0"] … "direction":"out"`)
	wall["applied_to"] = []jso{{"type": "label_selector"}}
	d = must(p.Machine(ctx, "42"))
	if err := p.Revoke(ctx, "42", d.Firewall.Rules[0].ID); !errors.Is(err, imports.ErrInvalid) {
		t.Error("a shared rule was removed", err)
	}
	wall["applied_to"] = []jso{{"type": "server", "server": jso{"id": 42}}}
	ok(t, p.Delete(ctx, "42"))
	f.changed(t, "DELETE api.hetzner.cloud/v1/servers/42", "DELETE api.hetzner.cloud/v1/firewalls/7")
	if _, err := p.Machine(ctx, "42/../../images"); !errors.Is(err, ErrGone) {
		t.Error("a path as an ID", err)
	}
}

func TestDigitalOcean(t *testing.T) {
	drop := jso{"id": 42, "name": "web", "memory": 1024, "vcpus": 1, "disk": 25, "status": "active", "created_at": "2026-01-02T03:04:05Z", "size_slug": "s-1vcpu-1gb", "size": jso{"price_monthly": 6.0},
		"image": jso{"distribution": "Debian", "name": "13 x64"}, "region": jso{"slug": "fra1"}, "networks": jso{"v4": []jso{{"ip_address": "10.0.0.2", "type": "private"}, {"ip_address": "203.0.113.5", "type": "public"}}}}
	walls := []jso{}
	const h = "api.digitalocean.com/v2"
	act := jso{"action": jso{"id": 1, "status": "in-progress"}}
	routes := map[string]any{
		"GET " + h + "/droplets":              jso{"droplets": []jso{drop}, "links": jso{}},
		"GET " + h + "/droplets/42":           jso{"droplet": drop},
		"GET " + h + "/droplets/42/snapshots": jso{"snapshots": []jso{{"id": 9, "name": "before", "created_at": "2026-01-02T03:04:05Z"}}},
		"GET " + h + "/droplets/42/firewalls": func(url.Values, string) any { return jso{"firewalls": walls} },
		"POST " + h + "/droplets/42/actions":  act,
		"GET " + h + "/actions/1":             jso{"action": jso{"id": 1, "status": "completed"}},
		"GET " + h + "/account/keys":          jso{"ssh_keys": []jso{}},
		"POST " + h + "/account/keys":         jso{"ssh_key": jso{"id": 5}},
		"POST " + h + "/droplets":             jso{"droplet": jso{"id": 42}},
		"POST " + h + "/firewalls":            jso{},
		"DELETE " + h + "/firewalls/f1/rules": "",
		"DELETE " + h + "/firewalls/f1":       "",
		"DELETE " + h + "/droplets/42":        "",
	}
	p, f := dial(t, imports.Cloud{Kind: imports.DigitalOcean}, routes)
	ctx := t.Context()
	m := must(p.Machines(ctx))[0]
	if m.State != "running" || m.Monthly != 6 || m.Addresses[0] != "203.0.113.5" || m.Image != "Debian 13 x64" {
		t.Errorf("%+v", m)
	}
	must(p.Create(ctx, New{Name: "web", Region: "fra1", Size: "s", Image: "7", Network: "v1", SSHKey: testKey}, quiet))
	f.changed(t, "account/keys", `/droplets {"image":7 … "ssh_keys":[5] … "vpc_uuid":"v1"`, `{"type":"power_off"}`)
	ok(t, p.Snapshot(ctx, "42", "restore", "before"))
	f.changed(t, `{"image":9,"type":"restore"}`)
	if err := p.Resize(ctx, "42", "x", quiet); !errors.Is(err, imports.ErrInvalid) {
		t.Error("a running machine was resized", err)
	}
	ok(t, p.Allow(ctx, "42", Rule{Protocol: "udp", Ports: "53", Source: "::/0"}))
	f.changed(t, `/firewalls {"droplet_ids":[42],"inbound_rules":[{"protocol":"tcp","ports":"22" … "ports":"53" … "outbound_rules"`)
	walls = append(walls, jso{"id": "f1", "name": mark + "-42", "droplet_ids": []int{42}, "inbound_rules": []jso{{"protocol": "tcp", "ports": "22", "sources": jso{"addresses": []string{"0.0.0.0/0"}}}}})
	d := must(p.Machine(ctx, "42"))
	ok(t, p.Revoke(ctx, "42", d.Firewall.Rules[0].ID))
	ok(t, p.Delete(ctx, "42"))
	f.changed(t, `f1/rules {"inbound_rules":[{"protocol":"tcp","ports":"22","sources":{"addresses":["0.0.0.0/0"]}}]}`, "DELETE "+h+"/firewalls/f1")
}

func TestVultr(t *testing.T) {
	inst := jso{"id": "abc-1", "os": "Debian 13", "ram": 1024, "disk": 25, "plan": "vc2-1c-1gb", "main_ip": "203.0.113.5", "vcpu_count": 1, "region": "ams", "status": "active", "power_status": "stopped", "server_status": "ok", "label": "web", "firewall_group_id": ""}
	const h = "api.vultr.com/v2"
	routes := map[string]any{
		"GET " + h + "/instances":                jso{"instances": []jso{inst}},
		"GET " + h + "/instances/abc-1":          jso{"instance": inst},
		"GET " + h + "/plans":                    jso{"plans": []jso{{"id": "vc2-1c-1gb", "vcpu_count": 1, "ram": 1024, "disk": 25, "monthly_cost": 5, "locations": []string{"ams"}, "deploy_ondemand": true}}},
		"GET " + h + "/blocks":                   jso{"blocks": []jso{}},
		"GET " + h + "/snapshots":                jso{"snapshots": []jso{{"id": "s1", "description": "virtomir abc-1 before"}, {"id": "s2", "description": "mine"}}},
		"POST " + h + "/instances/abc-1/restore": "",
		"POST " + h + "/firewalls":               jso{"firewall_group": jso{"id": "g1"}},
		"POST " + h + "/firewalls/g1/rules":      "",
		"PATCH " + h + "/instances/abc-1":        "",
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Vultr}, routes)
	ctx := t.Context()
	if m := must(p.Machines(ctx))[0]; m.State != "stopped" || m.Monthly != 5 || m.Name != "web" {
		t.Errorf("%+v", m)
	}
	d := must(p.Machine(ctx, "abc-1"))
	if len(d.Snapshots) != 1 || d.Snapshots[0].Name != "before" {
		t.Errorf("%+v", d.Snapshots)
	}
	ok(t, p.Snapshot(ctx, "abc-1", "restore", "before"))
	ok(t, p.Allow(ctx, "abc-1", Rule{Protocol: "tcp", Ports: "80-90", Source: "2001:db8::/32"}))
	f.changed(t, `{"snapshot_id":"s1"}`, `"ip_type":"v4","notes":"","port":"22"`, `"ip_type":"v6","notes":"","port":"80:90","protocol":"tcp","subnet":"2001:db8::","subnet_size":32`, `{"firewall_group_id":"g1"}`)
}

func TestLinode(t *testing.T) {
	inst := jso{"id": 42, "label": "web", "status": "offline", "created": "2026-01-02T03:04:05", "image": "linode/debian13", "region": "br-gru", "type": "g6-nanode-1", "ipv4": []string{"192.168.1.2", "203.0.113.5"}, "ipv6": "2001:db8::1/128",
		"specs": jso{"memory": 1024, "vcpus": 1, "disk": 25600}, "backups": jso{"enabled": true}}
	walls := []jso{}
	const h = "api.linode.com/v4"
	page := func(v any) any { return jso{"data": v, "pages": 1} }
	routes := map[string]any{
		"GET " + h + "/linode/instances":                       page([]jso{inst}),
		"GET " + h + "/linode/instances/42":                    inst,
		"GET " + h + "/linode/types":                           page([]jso{{"id": "g6-nanode-1", "price": jso{"monthly": 5}, "region_prices": []jso{{"id": "br-gru", "monthly": 7}}}}),
		"GET " + h + "/linode/instances/42/disks":              page([]jso{{"id": 1, "label": "Debian", "size": 25088}}),
		"GET " + h + "/linode/instances/42/volumes":            page([]jso{}),
		"GET " + h + "/linode/instances/42/firewalls":          func(url.Values, string) any { return page(walls) },
		"GET " + h + "/linode/instances/42/backups":            jso{"automatic": []jso{}, "snapshot": jso{"current": jso{"id": 9, "label": "before"}}},
		"POST " + h + "/linode/instances/42/backups/9/restore": "{}",
		"POST " + h + "/networking/firewalls":                  "{}",
		"PUT " + h + "/networking/firewalls/7/rules":           "{}",
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Linode}, routes)
	ctx := t.Context()
	if m := must(p.Machines(ctx))[0]; m.State != "stopped" || m.Monthly != 7 || m.Addresses[0] != "203.0.113.5" || m.Created.IsZero() {
		t.Errorf("%+v", m)
	}
	ok(t, p.Snapshot(ctx, "42", "restore", "before"))
	ok(t, p.Allow(ctx, "42", Rule{Protocol: "tcp", Ports: "443", Source: "0.0.0.0/0"}))
	f.changed(t, `{"linode_id":42,"overwrite":true}`, `"inbound":[{"action":"ACCEPT" … "ports":"22" … "ports":"443" … "inbound_policy":"DROP"`)
	walls = append(walls, jso{"id": 7, "status": "enabled", "entities": []jso{{"id": 42}}, "rules": jso{"inbound_policy": "DROP", "outbound_policy": "ACCEPT", "inbound": []jso{
		{"action": "ACCEPT", "protocol": "TCP", "ports": "22", "addresses": jso{"ipv4": []string{"0.0.0.0/0", "198.51.100.0/24"}}}, {"action": "DROP", "protocol": "TCP", "addresses": jso{"ipv4": []string{"0.0.0.0/0"}}}}}})
	d := must(p.Machine(ctx, "42"))
	if len(d.Firewall.Rules) != 2 {
		t.Fatalf("%+v", d.Firewall)
	}
	ok(t, p.Revoke(ctx, "42", d.Firewall.Rules[0].ID))
	f.changed(t, `rules {"inbound":[{"action":"ACCEPT" … ["198.51.100.0/24"] … "DROP"`)
}

func TestScaleway(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	srv := jso{"id": id, "name": "web", "commercial_type": "DEV1-S", "state": "stopped", "zone": "fr-par-1", "public_ips": []jso{{"id": "ip1", "address": "203.0.113.5", "dynamic": true}},
		"volumes": jso{"0": jso{"id": "v1", "volume_type": "sbs_volume", "boot": true}}, "security_group": jso{"id": "def"}}
	const h = "api.scaleway.com"
	in, blk := h+"/instance/v1/zones/fr-par-1", h+"/block/v1/zones/fr-par-1"
	routes := map[string]any{
		"GET " + in + "/servers":                                         jso{"servers": []jso{srv}},
		"GET " + in + "/servers/" + id:                                   jso{"server": srv},
		"GET " + in + "/products/servers":                                jso{"servers": jso{"DEV1-S": jso{"ncpus": 2, "ram": 2 << 30, "arch": "x86_64", "sku": "/dev1s"}}},
		"GET " + h + "/product-catalog/v2alpha1/public-catalog/products": jso{"total_count": 1, "products": []jso{{"sku": "/dev1s", "price": jso{"retail_price": jso{"units": 0, "nanos": 10000000}}}}},
		"GET " + blk + "/volumes/v1":                                     jso{"name": "root", "size": 20000000000},
		"GET " + blk + "/snapshots":                                      jso{"snapshots": []jso{{"id": "s1", "name": "before", "status": "available"}}},
		"GET " + in + "/security_groups/def":                             jso{"security_group": jso{"id": "def", "project_default": true, "inbound_default_policy": "accept"}},
		"GET " + in + "/security_groups/def/rules":                       jso{"rules": []jso{}},
		"POST " + in + "/security_groups":                                jso{"security_group": jso{"id": "own"}},
		"POST " + in + "/security_groups/own/rules":                      "{}",
		"PATCH " + in + "/servers/" + id:                                 "{}",
		"POST " + blk + "/volumes":                                       jso{"id": "v2", "status": "creating"},
		"GET " + blk + "/volumes/v2":                                     jso{"id": "v2", "status": "available"},
		"DELETE " + blk + "/volumes/v1":                                  "",
	}
	for _, z := range swZones[1:] {
		routes["GET "+h+"/instance/v1/zones/"+z.ID+"/servers"] = jso{"servers": []jso{}}
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Scaleway, Project: "p-1"}, routes)
	ctx := t.Context()
	ms := must(p.Machines(ctx))
	if len(ms) != 1 || ms[0].Monthly != 7.3 || ms[0].ID != "fr-par-1~"+id || ms[0].MemoryMiB != 2048 {
		t.Errorf("%+v", ms)
	}
	d := must(p.Machine(ctx, ms[0].ID))
	if d.Disks[0].GiB != 20 || d.Fixed || d.Firewall.On {
		t.Errorf("%+v", d)
	}
	ok(t, p.Snapshot(ctx, ms[0].ID, "restore", "before"))
	f.changed(t, `{"volumes":{"0":{"boot":true,"id":"v2","volume_type":"sbs_volume"}}}`, "DELETE "+blk+"/volumes/v1")
	ok(t, p.Allow(ctx, ms[0].ID, Rule{Protocol: "tcp", Ports: "80", Source: "0.0.0.0/0"}))
	f.changed(t, `"dest_port_from":22`, `"dest_port_from":80`, `{"security_group":{"id":"own"`)
}

func TestAWS(t *testing.T) {
	state := "running"
	groups := `<item><groupId>sg-shared</groupId><groupName>all</groupName></item>`
	inst := func() string {
		return `<r><reservationSet><item><instancesSet><item><instanceId>i-1</instanceId><instanceType>t3.micro</instanceType><instanceState><name>` + state + `</name></instanceState>
<launchTime>2026-01-02T03:04:05.000Z</launchTime><ipAddress>203.0.113.5</ipAddress><privateIpAddress>10.0.0.2</privateIpAddress><vpcId>vpc-1</vpcId><rootDeviceName>/dev/xvda</rootDeviceName><platformDetails>Linux/UNIX</platformDetails>
<cpuOptions><coreCount>1</coreCount><threadsPerCore>2</threadsPerCore></cpuOptions><tagSet><item><key>Name</key><value>web</value></item></tagSet>
<blockDeviceMapping><item><deviceName>/dev/xvda</deviceName><ebs><volumeId>vol-1</volumeId></ebs></item></blockDeviceMapping>
<networkInterfaceSet><item><networkInterfaceId>eni-1</networkInterfaceId><macAddress>02:00:00:00:00:01</macAddress><subnetId>subnet-1</subnetId><association><ipOwnerId>amazon</ipOwnerId></association><groupSet>` + groups + `</groupSet></item></networkInterfaceSet>
</item></instancesSet></item></reservationSet></r>`
	}
	product := func(attr, value, usd string) string {
		b, _ := json.Marshal(jso{"product": jso{"attributes": jso{attr: value}}, "terms": jso{"OnDemand": jso{"a": jso{"priceDimensions": jso{"b": jso{"pricePerUnit": jso{"USD": usd}}}}}}})
		return string(b)
	}
	const r = "EC2 eu-central-1 "
	routes := map[string]any{
		r + "DescribeRegions":                 `<r><regionInfo><item><regionName>eu-central-1</regionName></item><item><regionName>eu-west-1</regionName></item></regionInfo></r>`,
		r + "DescribeInstances":               func(url.Values, string) any { return inst() },
		"EC2 eu-west-1 DescribeInstances":     `<r/>`,
		r + "DescribeInstanceTypes":           `<r><instanceTypeSet><item><instanceType>t3.micro</instanceType><vCpuInfo><defaultVCpus>2</defaultVCpus></vCpuInfo><memoryInfo><sizeInMiB>1024</sizeInMiB></memoryInfo><processorInfo><supportedArchitectures><item>x86_64</item></supportedArchitectures></processorInfo></item></instanceTypeSet></r>`,
		r + "DescribeVolumes":                 `<r><volumeSet><item><volumeId>vol-1</volumeId><size>10</size><volumeType>gp3</volumeType><attachmentSet><item><instanceId>i-1</instanceId></item></attachmentSet></item></volumeSet></r>`,
		r + "DescribeSnapshots":               `<r><snapshotSet><item><snapshotId>snap-1</snapshotId><tagSet><item><key>Name</key><value>before</value></item></tagSet></item></snapshotSet></r>`,
		r + "DescribeSecurityGroupRules":      `<r><securityGroupRuleSet><item><securityGroupRuleId>sgr-1</securityGroupRuleId><groupId>sg-shared</groupId><isEgress>false</isEgress><ipProtocol>tcp</ipProtocol><fromPort>22</fromPort><toPort>22</toPort><cidrIpv4>0.0.0.0/0</cidrIpv4></item></securityGroupRuleSet></r>`,
		r + "DescribeNetworkInterfaces":       `<r><networkInterfaceSet><item><groupSet><item><groupId>sg-shared</groupId></item></groupSet></item><item><groupSet><item><groupId>sg-shared</groupId></item></groupSet></item></networkInterfaceSet></r>`,
		r + "CreateSecurityGroup":             `<r><groupId>sg-own</groupId></r>`,
		r + "AuthorizeSecurityGroupIngress":   `<r/>`,
		r + "ModifyNetworkInterfaceAttribute": `<r/>`,
		r + "CreateReplaceRootVolumeTask":     `<r><replaceRootVolumeTask><replaceRootVolumeTaskId>rt-1</replaceRootVolumeTaskId><taskState>pending</taskState></replaceRootVolumeTask></r>`,
		r + "DescribeReplaceRootVolumeTasks":  `<r><replaceRootVolumeTaskSet><item><taskState>succeeded</taskState></item></replaceRootVolumeTaskSet></r>`,
		r + "DescribeSubnets":                 `<r><subnetSet><item><subnetId>subnet-1</subnetId><vpcId>vpc-1</vpcId><cidrBlock>10.0.0.0/24</cidrBlock><availabilityZone>eu-central-1a</availabilityZone><defaultForAz>true</defaultForAz></item></subnetSet></r>`,
		r + "DescribeImages":                  `<r><imagesSet><item><imageId>ami-old</imageId><name>debian-13-amd64-20260101-1</name><imageOwnerId>136693071363</imageOwnerId><creationDate>2026-01-01</creationDate><imageState>available</imageState><rootDeviceName>/dev/xvda</rootDeviceName></item><item><imageId>ami-new</imageId><name>debian-13-amd64-20260901-1</name><imageOwnerId>136693071363</imageOwnerId><creationDate>2026-09-01</creationDate><rootDeviceName>/dev/xvda</rootDeviceName></item></imagesSet></r>`,
		r + "RunInstances":                    `<r><instancesSet><item><instanceId>i-1</instanceId></item></instancesSet></r>`,
		r + "TerminateInstances":              `<r/>`,
		r + "DeleteSecurityGroup":             `<r/>`,
		r + "AllocateAddress":                 `<r><allocationId>eip-1</allocationId></r>`,
		r + "AssociateAddress":                `<r/>`,
		"POST api.pricing.us-east-1.amazonaws.com/": func(_ url.Values, b string) any {
			if strings.Contains(b, "volumeApiName") || strings.Contains(b, "Storage") {
				return jso{"PriceList": []string{product("volumeApiName", "gp3", "0.0952")}}
			}
			return jso{"PriceList": []string{product("instanceType", "t3.micro", "0.0120000000")}}
		},
	}
	p, f := dial(t, imports.Cloud{Kind: imports.AWS, Region: "eu-central-1", ID: "AKIA"}, routes)
	ctx := t.Context()
	ms := must(p.Machines(ctx))
	if len(ms) != 1 || ms[0].ID != "eu-central-1~i-1" || ms[0].Name != "web" || ms[0].VCPUs != 2 || ms[0].MemoryMiB != 1024 {
		t.Fatalf("%+v", ms)
	}
	if want := round(0.012*730 + 0.005*730 + 0.952); ms[0].Monthly != want {
		t.Errorf("costs %v, not %v", ms[0].Monthly, want)
	}
	d := must(p.Machine(ctx, ms[0].ID))
	if d.Fixed || d.Snapshots[0].Name != "before" || !d.Firewall.Rules[0].Shared || d.Disks[0].GiB != 10 {
		t.Errorf("%+v %+v", d, d.Firewall)
	}
	id := ms[0].ID
	if err := p.Revoke(ctx, id, "sgr-1"); !errors.Is(err, imports.ErrInvalid) {
		t.Error("a shared rule was removed", err)
	}
	ok(t, p.Allow(ctx, id, Rule{Protocol: "tcp", Ports: "443", Source: "0.0.0.0/0"}))
	f.changed(t, "GroupName=virtomir-i-1", "FromPort=443 … IpProtocol=tcp … CidrIp=0.0.0.0%2F0", "NetworkInterfaceId=eni-1 SecurityGroupId.1=sg-own SecurityGroupId.2=sg-shared")
	ok(t, p.Snapshot(ctx, id, "restore", "before"))
	ok(t, p.(Fixer).Fix(ctx, id, true))
	f.changed(t, "DeleteReplacedRootVolume=true InstanceId=i-1 SnapshotId=snap-1", "AllocationId=eip-1 InstanceId=i-1")
	o := must(p.Offer(ctx, "eu-central-1"))
	if len(o.Sizes) != 1 || o.Images[0].ID != "ami-new" || o.Networks[0].ID != "subnet-1" || o.Sizes[0].Monthly != 8.76 {
		t.Errorf("%+v", o)
	}
	must(p.Create(ctx, New{Name: "web", Region: "eu-central-1", Size: "t3.micro", Image: "ami-new", Network: "subnet-1", DiskGiB: 20, SSHKey: testKey, Start: true}, quiet))
	f.changed(t, "RunInstances … Ebs.VolumeSize=20 … HttpTokens=required … AssociatePublicIpAddress=true … SecurityGroupId.1=sg-own")
	groups = `<item><groupId>sg-own</groupId><groupName>virtomir-new-web-1</groupName></item>`
	ok(t, p.Delete(ctx, id))
	f.changed(t, "TerminateInstances", "DeleteSecurityGroup … GroupId=sg-own")
	c, name, err := p.(Copier).CopyFrom(ctx, "eu-west-1~i-9")
	if err != nil || c.Region != "eu-west-1" || name != "i-9" {
		t.Error(c.Region, name, err)
	}
}

func TestAzure(t *testing.T) {
	const h = "management.azure.com/subscriptions/s-1"
	const id = "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Compute/virtualMachines/web"
	rg := h + "/resourceGroups/RG/providers/"
	nic := "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Network/networkInterfaces/web-nic"
	view := jso{"statuses": []jso{{"code": "ProvisioningState/succeeded"}, {"code": "PowerState/deallocated"}}}
	vm := jso{"id": id, "name": "web", "location": "westeurope", "properties": jso{"hardwareProfile": jso{"vmSize": "Standard_B2s"}, "instanceView": view, "networkProfile": jso{"networkInterfaces": []jso{{"id": nic}}},
		"storageProfile": jso{"imageReference": jso{"offer": "debian-13", "sku": "13-gen2"}, "osDisk": jso{"name": "os", "osType": "Linux", "diskSizeGB": 30, "managedDisk": jso{"id": "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Compute/disks/os", "storageAccountType": "StandardSSD_LRS"}}}}}
	card := jso{"id": nic, "name": "web-nic", "location": "westeurope", "properties": jso{"macAddress": "00-0D-3A", "ipConfigurations": []jso{{"properties": jso{"privateIPAddress": "10.0.0.4", "publicIPAddress": jso{"id": "/subscriptions/s-1/ip"}}}}}}
	routes := map[string]any{
		"POST login.microsoftonline.com/t-1/oauth2/v2.0/token":        jso{"access_token": "x", "expires_in": 3600},
		"GET " + h + "/providers/Microsoft.Compute/virtualMachines":   jso{"value": []jso{vm}},
		"GET " + rg + "Microsoft.Compute/virtualMachines/web":         vm,
		"GET " + h + "/providers/Microsoft.Network/networkInterfaces": jso{"value": []jso{card}},
		"GET " + rg + "Microsoft.Network/networkInterfaces/web-nic":   card,
		"GET " + h + "/providers/Microsoft.Network/publicIPAddresses": jso{"value": []jso{{"id": "/subscriptions/s-1/ip", "properties": jso{"ipAddress": "203.0.113.5"}}}},
		"GET " + h + "/ip": jso{"id": "/subscriptions/s-1/ip", "properties": jso{"ipAddress": "203.0.113.5", "publicIPAllocationMethod": "Dynamic"}},
		"PUT " + h + "/ip": "{}",
		"GET " + h + "/providers/Microsoft.Compute/locations/westeurope/vmSizes": jso{"value": []jso{{"name": "Standard_B2s", "numberOfCores": 2, "memoryInMB": 4096}, {"name": "Standard_D2ps_v5", "numberOfCores": 2, "memoryInMB": 8192}}},
		"GET prices.azure.com/api/retail/prices": func(q url.Values, _ string) any {
			if strings.Contains(q.Get("$filter"), "Storage") {
				return jso{"Items": []jso{{"meterName": "E4 LRS Disk", "productName": "Standard SSD Managed Disks", "unitOfMeasure": "1/Month", "retailPrice": 2.4}}}
			}
			return jso{"Items": []jso{{"armSkuName": "Standard_B2s", "productName": "Virtual Machines BS Series", "skuName": "B2s", "unitOfMeasure": "1 Hour", "retailPrice": 0.048},
				{"armSkuName": "Standard_B2s", "productName": "Virtual Machines BS Series Windows", "skuName": "B2s", "unitOfMeasure": "1 Hour", "retailPrice": 0.9}, {"armSkuName": "Standard_B2s", "productName": "Virtual Machines BS Series", "skuName": "B2s Spot", "unitOfMeasure": "1 Hour", "retailPrice": 0.001}}}
		},
		"GET " + rg + "Microsoft.Compute/disks":                              jso{"value": []jso{}},
		"GET " + rg + "Microsoft.Compute/snapshots":                          jso{"value": []jso{{"id": "/subscriptions/s-1/snap", "tags": jso{mark: "web", "name": "before"}}}},
		"PUT " + rg + "Microsoft.Network/networkSecurityGroups/virtomir-web": "{}",
		"PUT " + rg + "Microsoft.Network/networkInterfaces/web-nic":          "{}",
		"GET " + h + "/providers/Microsoft.Network/virtualNetworks":          jso{"value": []jso{}},
		"PATCH " + rg + "Microsoft.Compute/virtualMachines/web":              "{}",
		"DELETE " + rg + "Microsoft.Compute/disks/os":                        "",
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Azure, Region: "westeurope", Tenant: "t-1", ID: "c-1", Project: "s-1", Group: "RG"}, routes)
	ctx := t.Context()
	m := must(p.Machines(ctx))[0]
	if m.ID != "RG~web" || m.State != "stopped" || m.VCPUs != 2 || m.Monthly != round(0.048*730+2.4) || m.Addresses[0] != "203.0.113.5" {
		t.Errorf("%+v", m)
	}
	o := must(p.Offer(ctx, "westeurope"))
	if len(o.Sizes) != 2 || o.Sizes[1].Arch != "arm64" || o.Networks[0].ID != "new" {
		t.Errorf("%+v", o)
	}
	ok(t, p.Allow(ctx, m.ID, Rule{Protocol: "tcp", Ports: "443", Source: "0.0.0.0/0"}))
	f.changed(t, `networkSecurityGroups/virtomir-web … "destinationPortRange":"443" … "priority":1000`, `networkInterfaces/web-nic … "networkSecurityGroup"`)
	ok(t, p.(Fixer).Fix(ctx, m.ID, true))
	f.changed(t, `"publicIPAllocationMethod":"Static"`)
	f.mu.Lock() // the new disk has a name of its own
	routes["PUT "+rg+"Microsoft.Compute/disks/any"] = "{}"
	f.mu.Unlock()
	p2, err := open(imports.Cloud{Kind: imports.Azure, Region: "westeurope", Tenant: "t-1", ID: "c-1", Project: "s-1", Group: "RG", Secret: "s"}, rename{f, "/disks/web-", "/disks/any"})
	ok(t, err)
	ok(t, p2.Snapshot(ctx, m.ID, "restore", "before"))
	f.changed(t, `"sourceResourceId":"/subscriptions/s-1/snap"`, `virtualMachines/web {"properties":{"storageProfile":{"osDisk"`, "DELETE "+rg+"Microsoft.Compute/disks/os")
	if azTier("Premium_LRS", 100) != "P10" || azTier("Standard_LRS", 8) != "S4" || azTier("UltraSSD_LRS", 8) != "" {
		t.Error("disk prices")
	}
}

// rename makes one path of all that contain part.
type rename struct {
	f        *fake
	part, to string
}

func (n rename) RoundTrip(r *http.Request) (*http.Response, error) {
	if i := strings.Index(r.URL.Path, n.part); i >= 0 {
		r = r.Clone(r.Context())
		r.URL.Path = r.URL.Path[:i] + n.to
	}
	return n.f.RoundTrip(r)
}

func TestGoogle(t *testing.T) {
	key, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "p-1", "client_email": "a@b", "private_key": rsaKey(t)})
	const g = "https://www.googleapis.com/compute/v1/projects/p-1"
	const h = "compute.googleapis.com/compute/v1/projects/p-1"
	inst := jso{"id": "777", "name": "web", "status": "TERMINATED", "machineType": g + "/zones/europe-west3-a/machineTypes/e2-micro", "zone": g + "/zones/europe-west3-a", "tags": jso{"fingerprint": "fp"},
		"disks":             []jso{{"deviceName": "boot", "source": g + "/zones/europe-west3-a/disks/web", "boot": true, "diskSizeGb": "10", "licenses": []string{"x/debian-13"}}},
		"networkInterfaces": []jso{{"name": "nic0", "network": g + "/global/networks/default", "subnetwork": g + "/regions/europe-west3/subnetworks/default", "networkIP": "10.0.0.2", "accessConfigs": []jso{{"name": "External NAT", "natIP": "203.0.113.5"}}}}}
	z := h + "/zones/europe-west3-a"
	op := jso{"status": "RUNNING", "selfLink": g + "/global/operations/o1"}
	sku := func(d string, nanos int) jso {
		return jso{"description": d, "category": jso{"usageType": "OnDemand"}, "serviceRegions": []string{"europe-west3"}, "pricingInfo": []jso{{"pricingExpression": jso{"tieredRates": []jso{{"unitPrice": jso{"units": "0", "nanos": nanos}}}}}}}
	}
	routes := map[string]any{
		"POST oauth2.googleapis.com/token":                                jso{"access_token": "x", "expires_in": 3600},
		"GET " + h + "/aggregated/instances":                              jso{"items": jso{"zones/europe-west3-a": jso{"instances": []jso{inst}}}},
		"GET " + z + "/instances/web":                                     inst,
		"GET " + z + "/machineTypes":                                      jso{"items": []jso{{"name": "e2-micro", "guestCpus": 2, "memoryMb": 1024}}},
		"GET " + z + "/disks/web":                                         jso{"type": g + "/zones/europe-west3-a/diskTypes/pd-balanced"},
		"GET " + h + "/global/snapshots":                                  jso{"items": []jso{{"name": "web-1", "description": "before", "status": "READY"}}},
		"GET " + h + "/global/firewalls":                                  jso{"items": []jso{{"name": "default-allow-ssh", "network": g + "/global/networks/default", "direction": "INGRESS", "allowed": []jso{{"IPProtocol": "tcp", "ports": []string{"22"}}}, "sourceRanges": []string{"0.0.0.0/0"}}, {"name": "virtomir-web-1", "network": g + "/global/networks/default", "allowed": []jso{{"IPProtocol": "tcp", "ports": []string{"80"}}}, "sourceRanges": []string{"0.0.0.0/0"}, "targetTags": []string{"virtomir-web"}}}},
		"GET " + h + "/regions/europe-west3/addresses":                    jso{"items": []jso{}},
		"POST " + h + "/regions/europe-west3/addresses":                   op,
		"GET " + h + "/global/operations/o1":                              jso{"status": "DONE"},
		"GET cloudbilling.googleapis.com/v1/services/6F81-5844-456A/skus": jso{"skus": []jso{sku("E2 Instance Core running in Frankfurt", 28000000), sku("E2 Instance Ram running in Frankfurt", 4000000), sku("N2D AMD Instance Core running in Frankfurt", 1)}},
		"POST " + z + "/disks":                                            op,
		"POST " + z + "/instances/web/detachDisk":                         op,
		"POST " + z + "/instances/web/attachDisk":                         op,
		"DELETE " + z + "/disks/web":                                      op,
		"DELETE " + h + "/global/firewalls/virtomir-web-1":                op,
		"POST " + h + "/global/firewalls":                                 op,
		"POST " + z + "/instances/web/setTags":                            op,
		"POST " + z + "/instances":                                        op,
		"POST " + z + "/instances/web/stop":                               op,
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Google, Secret: string(key)}, routes)
	ctx := t.Context()
	m := must(p.Machines(ctx))[0]
	if m.ID != "europe-west3-a~web" || m.State != "stopped" || m.Image != "debian-13" || m.Monthly != month(0.25*0.028+0.004) {
		t.Errorf("%+v", m)
	}
	ok(t, p.Snapshot(ctx, m.ID, "restore", "before"))
	f.changed(t, `"sourceSnapshot":"global/snapshots/web-1"`, "detachDisk", `attachDisk {"autoDelete":true,"boot":true,"deviceName":"boot"`, "DELETE "+z+"/disks/web")
	ok(t, p.Allow(ctx, m.ID, Rule{Protocol: "tcp", Ports: "443", Source: "0.0.0.0/0"}))
	f.changed(t, `"targetTags":["virtomir-web"]`, `setTags {"fingerprint":"fp","items":["virtomir-web"]}`)
	inst["tags"] = jso{"items": []string{"virtomir-web"}}
	d := must(p.Machine(ctx, m.ID))
	if len(d.Firewall.Rules) != 2 || !d.Firewall.Rules[0].Shared || d.Firewall.Rules[1].Shared {
		t.Fatalf("%+v", d.Firewall)
	}
	ok(t, p.Revoke(ctx, m.ID, "virtomir-web-1"))
	ok(t, p.(Fixer).Fix(ctx, m.ID, true))
	f.changed(t, "firewalls/virtomir-web-1", `/addresses {"address":"203.0.113.5"`)
	must(p.Create(ctx, New{Name: "web", Region: "europe-west3-a", Size: "e2-micro", Image: "debian-cloud/debian-13", Network: "default", DiskGiB: 20, SSHKey: testKey}, quiet))
	f.changed(t, `"sourceImage":"projects/debian-cloud/global/images/family/debian-13" … "value":"virtomir:ssh-ed25519`, "instances/web/stop")
}

func TestOracle(t *testing.T) {
	const h = "iaas.eu-frankfurt-1.oraclecloud.com/20160918"
	const id = "ocid1.instance.oc1.x"
	state := "STOPPED"
	inst := func() jso {
		return jso{"id": id, "displayName": "web", "lifecycleState": state, "shape": "VM.Standard.E5.Flex", "availabilityDomain": "x:AD-1", "shapeConfig": jso{"ocpus": 1, "memoryInGBs": 8}}
	}
	vnic := jso{"id": "vnic1", "subnetId": "ocid1.subnet.oc1.s", "publicIp": "203.0.113.5", "privateIp": "10.0.0.2", "nsgIds": []string{}}
	price := func(n string, v float64) jso {
		return jso{"displayName": n, "metricName": "OCPU Per Hour", "currencyCodeLocalizations": []jso{{"prices": []jso{{"value": 0}, {"value": v}}}}}
	}
	routes := map[string]any{
		"GET " + h + "/instances":                                            func(url.Values, string) any { return []jso{inst()} },
		"GET " + h + "/instances/" + id:                                      func(url.Values, string) any { return inst() },
		"GET " + h + "/vnicAttachments":                                      []jso{{"instanceId": id, "vnicId": "vnic1", "lifecycleState": "ATTACHED"}},
		"GET " + h + "/vnics/vnic1":                                          vnic,
		"PUT " + h + "/vnics/vnic1":                                          "{}",
		"GET " + h + "/bootVolumeAttachments":                                []jso{{"bootVolumeId": "bv1", "lifecycleState": "ATTACHED"}},
		"GET " + h + "/bootVolumes/bv1":                                      jso{"sizeInGBs": 50},
		"GET " + h + "/bootVolumeBackups":                                    []jso{{"id": "bk1", "lifecycleState": "AVAILABLE", "freeformTags": jso{mark: id, "name": "before"}}},
		"POST " + h + "/bootVolumes":                                         jso{"id": "bv2", "lifecycleState": "PROVISIONING"},
		"GET " + h + "/bootVolumes/bv2":                                      jso{"id": "bv2", "lifecycleState": "AVAILABLE"},
		"PUT " + h + "/instances/" + id:                                      "{}",
		"GET " + h + "/volumeAttachments":                                    []jso{},
		"GET " + h + "/privateIps":                                           []jso{{"id": "pip1", "isPrimary": true}},
		"POST " + h + "/publicIps/actions/getByPrivateIpId":                  jso{"id": "pub1", "lifetime": "EPHEMERAL"},
		"GET " + h + "/subnets/ocid1.subnet.oc1.s":                           jso{"vcnId": "vcn1", "securityListIds": []string{"sl1"}},
		"GET " + h + "/securityLists/sl1":                                    jso{"ingressSecurityRules": []jso{{"protocol": "6", "source": "0.0.0.0/0", "tcpOptions": jso{"destinationPortRange": jso{"min": 22, "max": 22}}}}},
		"POST " + h + "/networkSecurityGroups":                               jso{"id": "nsg1"},
		"POST " + h + "/networkSecurityGroups/nsg1/actions/addSecurityRules": "{}",
		"GET apexapps.oracle.com/pls/apex/cetools/api/v1/products/":          jso{"items": []jso{price("Compute - Standard - E5 - OCPU", 0.03), price("Compute - Standard - E5 - Memory", 0.002)}},
		"GET " + h + "/shapes":                                               []jso{{"shape": "VM.Standard.E5.Flex", "isFlexible": true, "ocpuOptions": jso{"min": 1, "max": 2}, "memoryOptions": jso{"minInGBs": 1, "maxInGBs": 16, "maxPerOcpuInGBs": 64}}},
		"GET " + h + "/images/new":                                           jso{"id": "new", "freeformTags": jso{"uefi": "true"}},
		"GET " + h + "/images":                                               []jso{{"id": "new", "operatingSystem": "Oracle Linux", "operatingSystemVersion": "9", "displayName": "a"}, {"id": "old", "operatingSystem": "Oracle Linux", "operatingSystemVersion": "9", "displayName": "b"}},
		"GET " + h + "/subnets":                                              []jso{{"id": "sub1", "displayName": "main", "cidrBlock": "10.0.0.0/24"}},
		"POST " + h + "/instances":                                           jso{"id": id},
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Oracle, Region: "eu-frankfurt-1", Tenant: "t", ID: "u", Project: "c", Fingerprint: strings.Repeat("aa:", 15) + "aa", Secret: rsaKey(t)}, routes)
	ctx := t.Context()
	m := must(p.Machines(ctx))[0]
	if m.VCPUs != 2 || m.Size != "VM.Standard.E5.Flex:1:8" || m.Monthly != month(0.03+0.016) || m.Addresses[0] != "203.0.113.5" {
		t.Errorf("%+v", m)
	}
	d := must(p.Machine(ctx, id))
	if d.Fixed || !d.Firewall.Rules[0].Shared || d.Snapshots[0].Name != "before" || d.Disks[0].GiB != 50 {
		t.Errorf("%+v", d)
	}
	ok(t, p.Snapshot(ctx, id, "restore", "before"))
	f.changed(t, `{"sourceDetails":{"bootVolumeId":"bv2","isPreserveBootVolumeEnabled":false`)
	ok(t, p.Allow(ctx, id, Rule{Protocol: "udp", Ports: "53", Source: "0.0.0.0/0"}))
	f.changed(t, `"protocol":"17" … "udpOptions":{"destinationPortRange":{"min":53,"max":53}}`, `{"nsgIds":["nsg1"]}`)
	o := must(p.Offer(ctx, "x:AD-1"))
	if len(o.Images) != 1 || o.Images[0].ID != "new" || len(o.Sizes) != 7 {
		t.Errorf("%d sizes, %+v", len(o.Sizes), o)
	}
	state = "RUNNING"
	must(p.Create(ctx, New{Name: "web", Region: "x:AD-1", Size: "VM.Standard.E5.Flex:2:16", Image: "new", Network: "sub1", SSHKey: testKey, Start: true}, quiet))
	f.changed(t, `"shapeConfig":{"memoryInGBs":16,"ocpus":2} … "imageId":"new"`)
}
