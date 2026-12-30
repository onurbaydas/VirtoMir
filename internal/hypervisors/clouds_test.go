package hypervisors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const vmID, otherID = "11111111-2222-3333-4444-555555555555", "99999999-2222-3333-4444-555555555555"

// service is an HTTPS server that notes every call that changes something.
type service struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
}

func serve(t *testing.T, h func(s *service, w http.ResponseWriter, r *http.Request, body string)) *service {
	t.Helper()
	old := pollEvery
	pollEvery = 5 * time.Millisecond
	s := &service{}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		h(s, w, r, string(b))
	}))
	t.Cleanup(func() { s.Close(); pollEvery = old })
	return s
}

func (s *service) note(r *http.Request, body string) {
	s.calls = append(s.calls, r.Method+" "+r.URL.Path+" "+body)
}

// did reports whether a call has all of parts, and forgets the calls.
func (s *service) did(t *testing.T, parts ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(c, p) }) {
			s.calls = nil
			return
		}
	}
	t.Errorf("no call with %q: %q", parts, s.calls)
	s.calls = nil
}

func give(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func remoteOf(s *service, kind string) Remote {
	return Remote{Kind: kind, Name: "x", Address: strings.TrimPrefix(s.URL, "https://"), Username: "admin", Password: "pw", Fingerprint: Fingerprinted(s.Server)}
}

func TestOVirt(t *testing.T) {
	status, host := "down", ""
	s := serve(t, func(s *service, w http.ResponseWriter, r *http.Request, body string) {
		p := strings.TrimPrefix(r.URL.Path, "/ovirt-engine")
		if p == "/sso/oauth/token" {
			give(w, map[string]string{"access_token": "tok"})
			return
		}
		if r.Method != http.MethodGet {
			s.note(r, body)
		}
		vm := fmt.Sprintf(`{"id":%q,"name":"web","status":%q,"memory":"2147483648","creation_time":1700000000000,"host":{"id":%q},"cpu":{"topology":{"cores":"2","sockets":"1","threads":"1"}},
			"statistics":{"statistic":[{"name":"memory.used","values":{"value":[{"datum":1073741824}]}},{"name":"cpu.current.total","values":{"value":[{"datum":50}]}}]},
			"reported_devices":{"reported_device":[{"ips":{"ip":[{"address":"10.0.0.7"},{"address":"fe80::1"}]}}]},
			"disk_attachments":{"disk_attachment":[{"id":"d1","disk":{"alias":"root","provisioned_size":"10737418240"}}]},
			"nics":{"nic":[{"name":"nic1","mac":{"address":"56:6F:00:00:00:01"},"vnic_profile":{"name":"ovirtmgmt"}}]},
			"snapshots":{"snapshot":[{"description":"Active VM","snapshot_type":"active"},{"description":"s1","snapshot_type":"regular","date":1700000000000}]}}`, vmID, status, host)
		switch {
		case p == "/api":
			_, _ = io.WriteString(w, `{"product_info":{"name":"oVirt Engine","version":{"full_version":"4.5.6"}}}`)
		case p == "/api/hosts":
			_, _ = io.WriteString(w, `{"host":[{"id":"h1","name":"node1","status":"up","memory":"17179869184","cpu":{"topology":{"cores":"4","sockets":"2","threads":"1"}},"summary":{"total":"1"}},{"id":"h2","name":"node2","status":"maintenance"}]}`)
		case p == "/api/vms" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"vm":[`+vm+`]}`)
		case p == "/api/vms/"+vmID && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, vm)
		case strings.HasSuffix(p, "/start"):
			status, host = "up", "h1"
			_, _ = io.WriteString(w, `{}`)
		case strings.HasSuffix(p, "/stop"):
			status, host = "down", ""
			_, _ = io.WriteString(w, `{}`)
		case strings.HasSuffix(p, "/migrate"):
			host = "h2"
			_, _ = io.WriteString(w, `{}`)
		case strings.HasSuffix(p, "/snapshots") && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"snapshot":[{"id":"sn1","description":"s1"}]}`)
		case p == "/api/storagedomains":
			_, _ = io.WriteString(w, `{"storage_domain":[{"name":"data1","type":"data","available":"60","used":"40","storage":{"type":"nfs"}},{"name":"isos","type":"iso"}]}`)
		case p == "/api/vnicprofiles":
			_, _ = io.WriteString(w, `{"vnic_profile":[{"id":"p","name":"ovirtmgmt"}]}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	})
	m, _ := manager(t)
	ctx := t.Context()
	info, err := m.AddRemote(ctx, remoteOf(s, OVirt))
	must(t, err)
	if info.Version != "4.5.6" {
		t.Errorf("info %+v", info)
	}
	h, err := m.Get("ovirt@x")
	must(t, err)
	must(t, h.Action(ctx, vmID, "start"))
	s.did(t, "/vms/"+vmID+"/start")
	ms, err := h.Machines(ctx)
	must(t, err)
	if len(ms) != 1 || ms[0].State != "running" || ms[0].Node != "node1" || ms[0].VCPUs != 2 || ms[0].MemoryMiB != 2048 || ms[0].Usage.MemoryUsedMiB != 1024 ||
		ms[0].Usage.CPUPercent != 25 || len(ms[0].Addresses) != 1 {
		t.Errorf("machines %+v %+v", ms, ms[0].Usage)
	}
	d, err := h.Machine(ctx, vmID)
	must(t, err)
	if d.Disks[0].SizeBytes != 10<<30 || d.NICs[0].MAC != "56:6f:00:00:00:01" || len(d.Snapshots) != 1 {
		t.Errorf("detail %+v", d)
	}
	inv, err := h.(Inventorier).Inventory(ctx)
	must(t, err)
	if len(inv.Nodes) != 2 || inv.Nodes[0].CPUs != 8 || inv.Nodes[1].State != "maintenance" || len(inv.Stores) != 1 || inv.Stores[0].TotalBytes != 100 {
		t.Errorf("inventory %+v", inv)
	}
	must(t, h.(Migrator).Migrate(ctx, vmID, "node2", func(string) {}))
	s.did(t, "/migrate", `"h2"`)
	must(t, Revert(ctx, h, vmID, "s1"))
	s.did(t, "/snapshots/sn1/restore")
	if err := h.Snapshot(ctx, vmID, "take", "s1"); !errors.Is(err, ErrBusy) {
		t.Errorf("a second s1: %v", err)
	}
	if err := h.Snapshot(ctx, vmID, "delete", "none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such snapshot: %v", err)
	}
	must(t, h.Action(ctx, vmID, "poweroff"))
	must(t, h.(Changer).Change(ctx, vmID, Change{VCPUs: 4, MemoryMiB: 4096, GrowDisk: "root", GrowToGiB: 20}))
	s.did(t, "PUT", "/diskattachments/d1", "21474836480")
	if err := h.Action(ctx, "../vms", "start"); err == nil {
		t.Error("a path as an ID")
	}
}

func TestNutanix(t *testing.T) {
	power := "OFF"
	s := serve(t, func(s *service, w http.ResponseWriter, r *http.Request, body string) {
		if u, p, _ := r.BasicAuth(); u != "admin" || p != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/api/nutanix/v3")
		vm := map[string]any{"metadata": map[string]any{"uuid": vmID, "spec_version": 3}, "spec": map[string]any{"name": "web", "resources": map[string]any{"power_state": power, "guest_tools": "kept"}},
			"status": map[string]any{"state": "COMPLETE", "name": "web", "resources": map[string]any{"num_sockets": 2, "num_vcpus_per_socket": 2, "memory_size_mib": 4096, "power_state": power,
				"host_reference": map[string]string{"name": "ahv1"},
				"disk_list":      []any{map[string]any{"uuid": "d", "disk_size_mib": 1024, "device_properties": map[string]any{"device_type": "DISK", "disk_address": map[string]any{"adapter_type": "SCSI", "device_index": 0}}}},
				"nic_list":       []any{map[string]any{"mac_address": "50:6b:8d:00:00:01", "ip_endpoint_list": []any{map[string]string{"ip": "10.0.0.8"}}}}}}}
		switch {
		case p == "/vms/list":
			give(w, map[string]any{"metadata": map[string]int{"total_matches": 1}, "entities": []any{vm}})
		case p == "/clusters/list":
			_, _ = io.WriteString(w, `{"entities":[{"status":{"resources":{"config":{"build":{"version":"6.10"}}}}}]}`)
		case strings.HasSuffix(p, "/list"):
			_, _ = io.WriteString(w, `{"entities":[{"status":{"name":"one","resources":{"num_cpu_cores":8,"memory_capacity_mib":1024}}}]}`)
		case r.Method == http.MethodGet && p == "/vms/"+vmID:
			give(w, vm)
		default:
			s.note(r, body)
			if r.Method == http.MethodPut {
				power = "OFF"
				if strings.Contains(body, `"power_state":"ON"`) {
					power = "ON"
				}
			}
			_, _ = io.WriteString(w, `{}`)
		}
	})
	m, _ := manager(t)
	ctx := t.Context()
	bad := remoteOf(s, Nutanix)
	bad.Password = "no"
	if _, err := m.AddRemote(ctx, bad); err == nil {
		t.Error("a wrong password was taken")
	}
	info, err := m.AddRemote(ctx, remoteOf(s, Nutanix))
	must(t, err)
	if info.Version != "6.10" {
		t.Errorf("info %+v", info)
	}
	h, err := m.Get("nutanix@x")
	must(t, err)
	must(t, h.Action(ctx, vmID, "start"))
	s.did(t, "PUT", `"power_state":"ON"`, `"guest_tools":"kept"`, `"spec_version":3`)
	d, err := h.Machine(ctx, vmID)
	must(t, err)
	if d.State != "running" || d.VCPUs != 4 || d.Disks[0].SizeBytes != 1<<30 || d.Node != "ahv1" || d.Addresses[0] != "10.0.0.8" {
		t.Errorf("detail %+v", d)
	}
	if err := h.Delete(ctx, vmID); !errors.Is(err, ErrBusy) {
		t.Errorf("a running machine was deleted: %v", err)
	}
	must(t, h.Action(ctx, vmID, "shutdown"))
	s.did(t, "PUT", `"mechanism":"ACPI"`)
	must(t, h.(Changer).Change(ctx, vmID, Change{VCPUs: 2, MemoryMiB: 1024}))
	s.did(t, `"num_sockets":2`, `"memory_size_mib":1024`)
	must(t, h.Delete(ctx, vmID))
	s.did(t, "DELETE")
	inv, err := h.(Inventorier).Inventory(ctx)
	must(t, err)
	if len(inv.Nodes) != 1 || inv.Nodes[0].CPUs != 8 || len(inv.Networks) != 1 {
		t.Errorf("inventory %+v", inv)
	}
}

func TestOpenStack(t *testing.T) {
	status := "SHUTOFF"
	s := serve(t, func(s *service, w http.ResponseWriter, r *http.Request, body string) {
		p := r.URL.Path
		if p == "/identity/v3/auth/tokens" {
			w.Header().Set("X-Subject-Token", "tok")
			w.WriteHeader(http.StatusCreated)
			var cat []any
			for _, x := range [][2]string{{"compute", "/compute/v2.1"}, {"image", "/image"}, {"network", "/network"}, {"volumev3", "/volume/v3/p"}} {
				cat = append(cat, map[string]any{"type": x[0], "endpoints": []any{map[string]string{"interface": "public", "region": "one", "url": "https://" + r.Host + x[1]}}})
			}
			give(w, map[string]any{"token": map[string]any{"expires_at": time.Now().Add(time.Hour), "catalog": cat}})
			return
		}
		list := func(key, items string) {
			if r.URL.Query().Get("marker") != "" {
				items = ""
			}
			_, _ = fmt.Fprintf(w, `{"%s":[%s]}`, key, items)
		}
		server := fmt.Sprintf(`{"id":%q,"name":"web","status":%q,"created":"2026-01-01T00:00:00Z","OS-EXT-AZ:availability_zone":"nova","flavor":{"original_name":"m1","vcpus":1,"ram":1024},
			"addresses":{"front":[{"addr":"10.0.0.9","OS-EXT-IPS-MAC:mac_addr":"fa:16:3e:00:00:01"}]},"os-extended-volumes:volumes_attached":[{"id":"v1"}]}`, vmID, status)
		switch {
		case p == "/compute/v2.1/servers/detail":
			list("servers", server)
		case p == "/compute/v2.1/servers/"+vmID && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"server":`+server+`}`)
		case p == "/compute/v2.1/flavors/detail":
			list("flavors", `{"id":"big","name":"big","vcpus":8,"ram":16384,"disk":80},{"id":"mid","name":"mid","vcpus":2,"ram":4096,"disk":40},{"id":"small","name":"small","vcpus":1,"ram":1024,"disk":10}`)
		case p == "/image/v2/images":
			list("images", `{"id":"img","name":"debian"}`)
		case p == "/network/v2.0/networks":
			list("networks", `{"id":"n1","name":"front"}`)
		case p == "/volume/v3/p/volumes/v1":
			_, _ = io.WriteString(w, `{"volume":{"name":"data","size":5}}`)
		case strings.HasSuffix(p, "/remote-consoles"):
			_, _ = io.WriteString(w, `{"remote_console":{"url":"https://cloud/vnc?token=1"}}`)
		case p == "/compute/v2.1/servers":
			s.note(r, body)
			status = "ACTIVE"
			_, _ = fmt.Fprintf(w, `{"server":{"id":%q}}`, vmID)
		default:
			s.note(r, body)
			for part, st := range map[string]string{"os-start": "ACTIVE", "os-stop": "SHUTOFF", "resize": "VERIFY_RESIZE", "confirmResize": "ACTIVE", "suspend": "SUSPENDED", "resume": "ACTIVE"} {
				if strings.Contains(body, `"`+part+`"`) {
					status = st
				}
			}
			w.WriteHeader(http.StatusAccepted)
		}
	})
	m, _ := manager(t)
	ctx := t.Context()
	r := remoteOf(s, OpenStack)
	r.Address = s.URL + "/identity/v3"
	_, err := m.AddRemote(ctx, r)
	must(t, err)
	h, err := m.Get("openstack@x")
	must(t, err)
	d, err := h.Machine(ctx, vmID)
	must(t, err)
	if d.State != "stopped" || d.MemoryMiB != 1024 || d.Node != "nova" || d.Disks[0].SizeBytes != 5<<30 || d.NICs[0].MAC != "fa:16:3e:00:00:01" {
		t.Errorf("detail %+v", d)
	}
	must(t, h.Action(ctx, vmID, "start"))
	if err := h.Delete(ctx, vmID); !errors.Is(err, ErrBusy) {
		t.Errorf("a running machine was deleted: %v", err)
	}
	must(t, h.(Changer).Change(ctx, vmID, Change{VCPUs: 2, MemoryMiB: 2048}))
	s.did(t, `"flavorRef":"mid"`)
	if err := h.(Changer).Change(ctx, vmID, Change{VCPUs: 64}); !errors.Is(err, ErrBusy) {
		t.Errorf("no flavour is that big: %v", err)
	}
	if u, err := h.(Linker).ConsoleLink(ctx, vmID); err != nil || u != "https://cloud/vnc?token=1" {
		t.Errorf("console %q %v", u, err)
	}
	o, err := h.Options(ctx)
	must(t, err)
	id, err := h.Create(ctx, Spec{Name: "new", Type: "vm", VCPUs: 1, MemoryMiB: 1024, Image: o.Images[0].Value, Network: o.Networks[0].Value}, func(string) {})
	if err != nil || id != vmID {
		t.Fatalf("create %q %v", id, err)
	}
	s.did(t, "/servers", `"imageRef":"img"`, `"flavorRef":"small"`)
	must(t, h.Action(ctx, vmID, "poweroff"))
	must(t, h.Delete(ctx, vmID))
	s.did(t, "DELETE /compute/v2.1/servers/"+vmID)
}

func TestWithinAndTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	hang := make(chan struct{})
	defer close(hang)
	if _, err := within(ctx, func() (int, error) { <-hang; return 1, nil }); err == nil {
		t.Error("waited for a server that hangs")
	}
	if v, err := within(t.Context(), func() (int, error) { return 7, nil }); v != 7 || err != nil {
		t.Error(v, err)
	}
	m, _ := manager(t)
	done, err := m.turn(t.Context(), "a:1")
	must(t, err)
	other, err := m.turn(t.Context(), "a:2") // another machine does not wait
	must(t, err)
	other()
	short, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer stop()
	if _, err := m.turn(short, "a:1"); err == nil {
		t.Error("two backups of one machine at once")
	}
	done()
	again, err := m.turn(t.Context(), "a:1")
	must(t, err)
	again()
}

// reverted loses its power with every restore, as on XCP-ng.
type reverted struct {
	Hypervisor
	state string
}

func (r *reverted) Machine(context.Context, string) (Detail, error) {
	return Detail{Machine: Machine{State: r.state}}, nil
}
func (r *reverted) Snapshot(context.Context, string, string, string) error {
	r.state = "stopped"
	return nil
}
func (r *reverted) Action(context.Context, string, string) error { r.state = "running"; return nil }

func TestRevert(t *testing.T) {
	for _, was := range []string{"running", "stopped"} {
		r := &reverted{state: was}
		must(t, Revert(t.Context(), r, "x", "s"))
		if r.state != was {
			t.Errorf("a %s machine is %s after the snapshot", was, r.state)
		}
	}
}

func TestRefusals(t *testing.T) {
	if s := xapiSays([]string{"VM_BAD_POWER_STATE", "OpaqueRef:1", "running", "Halted"}); s != "the machine is switched off" {
		t.Error(s)
	}
	err := vzdumpError(refusedf("INFO: starting new backup job\nERROR: Backup of VM 100 failed - VM is locked (snapshot)\njob errors"))
	if !errors.Is(err, ErrBusy) || err.Error() != "Proxmox VE: Backup of VM 100 failed - VM is locked (snapshot)" {
		t.Errorf("%v", err)
	}
	if err := invalidf("no %s", "name"); !errors.Is(err, ErrInvalid) || err.Error() != "no name" {
		t.Errorf("%v", err)
	}
	if err := refusedf("x: %w", io.EOF); !errors.Is(err, io.EOF) {
		t.Errorf("%v", err)
	}
}
