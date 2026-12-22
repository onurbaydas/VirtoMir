package imports

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// platform is an HTTPS server with a certificate nobody signed, as such systems have.
func platform(t *testing.T, h handler) (*httptest.Server, string) {
	t.Helper()
	old := pollEvery
	pollEvery = 5 * time.Millisecond
	var mu sync.Mutex
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		h(w, r, b)
	}))
	t.Cleanup(func() { s.Close(); pollEvery = old })
	return s, fingerprintOf(s.Certificate())
}

func TestOVirt(t *testing.T) {
	disk := sample(3 << 20)
	var srv *httptest.Server
	phase, ended, cut := "initializing", "", true
	srv, fp := platform(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		p := strings.TrimPrefix(r.URL.Path, "/ovirt-engine")
		if p == "/sso/oauth/token" {
			if !strings.Contains(string(body), "username=admin%40internal") || !strings.Contains(string(body), "password=pw") {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"error":"access_denied"}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"tok"}`)
			return
		}
		if !strings.HasPrefix(p, "/images/") && r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch {
		case p == "/api/clusters":
			_, _ = io.WriteString(w, `{"cluster":[{"id":"c","name":"main","bios_type":"q35_ovmf"}]}`)
		case p == "/api/vnicprofiles":
			_, _ = io.WriteString(w, `{"vnic_profile":[{"id":"p","name":"ovirtmgmt","network":{"name":"ovirtmgmt"}}]}`)
		case p == "/api/vms":
			_, _ = io.WriteString(w, `{"vm":[{"id":"h","name":"HostedEngine"},{"id":"v","name":"web","status":"down","memory":"2147483648","cpu":{"topology":{"cores":"2","sockets":"2","threads":"1"}},"bios":{"type":"cluster_default"},"os":{"type":"rhel_9x64"},"cluster":{"id":"c"},"disk_attachments":{"disk_attachment":[{"id":"d2","bootable":"false","interface":"virtio_scsi","disk":{"id":"d2","alias":"a-data","provisioned_size":"1024","storage_type":"image"}},{"id":"d1","bootable":"true","interface":"virtio","disk":{"id":"d1","alias":"web-root","provisioned_size":"`+fmt.Sprint(len(disk))+`","storage_type":"image"}}]},"nics":{"nic":[{"name":"nic1","interface":"virtio","mac":{"address":"56:6f:00:00:00:01"},"vnic_profile":{"id":"p"}}]}}]}`)
		case p == "/services/pki-resource":
			_ = pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		case p == "/api/imagetransfers":
			jsonTo(w, map[string]string{"id": "t", "phase": phase})
			phase = "transferring"
		case p == "/api/imagetransfers/t":
			jsonTo(w, map[string]string{"id": "t", "phase": phase, "transfer_url": "https://127.0.0.1:1/images/x", "proxy_url": srv.URL + "/ovirt-engine/images/x"})
		case strings.HasPrefix(p, "/api/imagetransfers/t/"):
			ended += base(p)
			_, _ = io.WriteString(w, `{}`)
		case p == "/images/x/extents":
			_, _ = fmt.Fprintf(w, `[{"start":0,"length":%d,"zero":false},{"start":%d,"length":%d,"zero":true},{"start":%d,"length":%d,"zero":false}]`, 1<<20+65536, 1<<20+65536, 1<<20, 2<<20+65536, len(disk)-(2<<20+65536))
		case p == "/images/x":
			var a, b int
			_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b)
			part := disk[a : b+1]
			w.Header().Set("Content-Length", fmt.Sprint(len(part)))
			w.WriteHeader(206)
			if cut { // once the line breaks in the middle
				cut = false
				part = part[:len(part)/2]
			}
			_, _ = w.Write(part)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	c := Connection{Kind: OVirt, Address: srv.URL, Username: "admin", Password: "pw"}
	if _, err := dialOVirt(t.Context(), c); err == nil || !strings.Contains(err.Error(), fp) {
		t.Errorf("a certificate nobody trusts: %v", err)
	}
	c.Fingerprint, c.Password = fp, "wrong"
	if _, err := dialOVirt(t.Context(), c); err == nil || !strings.Contains(err.Error(), "refuses the user") {
		t.Errorf("a wrong password: %v", err)
	}
	c.Password = "pw"
	o, err := dialOVirt(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer o.close()
	ms, err := o.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	if m := ms[0]; m.VCPUs != 4 || m.MemoryMiB != 2048 || !m.UEFI || m.SecureBoot || m.OS != "linux" || m.Host != "main" || m.Disks[0].ref != "d1" || m.Disks[1].bus != "scsi" || m.NICs[0].Network != "ovirtmgmt" {
		t.Errorf("%+v", m)
	}
	src, err := o.fetch(t.Context(), "d1", t.TempDir(), hush)
	if err != nil {
		t.Fatal(err)
	}
	sameDisk(t, src.Path, disk)
	if ended != "finalize" {
		t.Errorf("the transfer ended with %q", ended)
	}
}

func TestNutanix(t *testing.T) {
	disk := sample(2 << 20)
	state, gone, busy := "PENDING", false, true
	srv, fp := platform(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if u, p, _ := r.BasicAuth(); u != "admin" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		switch p := strings.TrimPrefix(r.URL.Path, "/api/nutanix/v3"); {
		case p == "/vms/list":
			_, _ = io.WriteString(w, `{"metadata":{"total_matches":1},"entities":[{"metadata":{"uuid":"v"},"status":{"name":"web","cluster_reference":{"name":"c1"},"resources":{"num_sockets":2,"num_vcpus_per_socket":2,"num_threads_per_core":1,"memory_size_mib":4096,"power_state":"OFF","hypervisor_type":"AHV","boot_config":{"boot_type":"SECURE_BOOT","boot_device":{"disk_address":{"adapter_type":"SCSI","device_index":1}}},"disk_list":[{"uuid":"d0","disk_size_mib":1,"device_properties":{"device_type":"DISK","disk_address":{"adapter_type":"SCSI","device_index":0}}},{"uuid":"cd","device_properties":{"device_type":"CDROM","disk_address":{"adapter_type":"IDE","device_index":0}}},{"uuid":"d1","disk_size_bytes":2097152,"device_properties":{"device_type":"DISK","disk_address":{"adapter_type":"SCSI","device_index":1}}}],"nic_list":[{"mac_address":"50:6b:8d:00:00:01","subnet_reference":{"name":"vlan10"}}]}}}]}`)
		case p == "/images" && r.Method == http.MethodPost:
			if !strings.Contains(string(body), `"uuid":"d1"`) {
				t.Error(string(body))
			}
			_, _ = io.WriteString(w, `{"metadata":{"uuid":"img"},"status":{"state":"PENDING"}}`)
		case p == "/images/img" && r.Method == http.MethodDelete:
			if busy {
				busy = false
				w.WriteHeader(422)
				return
			}
			gone = true
			w.WriteHeader(202)
		case p == "/images/img":
			jsonTo(w, map[string]any{"metadata": map[string]string{"uuid": "img"}, "status": map[string]string{"state": state}})
			state = "COMPLETE"
		case p == "/images/img/file":
			_, _ = w.Write(disk)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	c := Connection{Kind: Nutanix, Address: strings.TrimPrefix(srv.URL, "https://"), Username: "admin", Password: "no", Fingerprint: fp}
	if _, err := dialNutanix(t.Context(), c); err == nil || !strings.Contains(err.Error(), "refuses the user") {
		t.Errorf("a wrong password: %v", err)
	}
	c.Password = "pw"
	n, err := dialNutanix(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close()
	ms, err := n.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	if m := ms[0]; m.VCPUs != 4 || !m.SecureBoot || m.State != "off" || len(m.Disks) != 2 || m.Disks[0].ref != "d1" || m.Disks[1].CapacityBytes != 1<<20 || m.NICs[0].Network != "vlan10" {
		t.Errorf("%+v", m)
	}
	src, err := n.fetch(t.Context(), "d1", t.TempDir(), hush)
	if err != nil {
		t.Fatal(err)
	}
	sameDisk(t, src.Path, disk)
	if !gone {
		t.Error("the image made for the copy stays")
	}
}

func TestOpenStack(t *testing.T) {
	disk := sample(2 << 20)
	left := map[string]bool{}
	signIns := 0
	var srv *httptest.Server
	srv, fp := platform(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		p := r.URL.Path
		if p == "/identity/v3/auth/tokens" {
			if !strings.Contains(string(body), `"secret":"pw"`) {
				w.WriteHeader(401)
				return
			}
			signIns++
			w.Header().Set("X-Subject-Token", fmt.Sprint("tok", signIns))
			w.WriteHeader(201)
			var cat []any
			for _, s := range [][2]string{{"compute", "/compute/v2.1"}, {"image", "/image"}, {"network", "/network"}, {"volumev3", "/volume/v3/p"}} {
				var ends []any
				for _, region := range []string{"one", "two"} {
					ends = append(ends, map[string]string{"interface": "public", "region": region, "url": srv.URL + s[1]})
				}
				cat = append(cat, map[string]any{"type": s[0], "endpoints": ends})
			}
			// The first token is about to end, so the next call has to sign in again.
			life := time.Minute
			if signIns > 1 {
				life = time.Hour
			}
			jsonTo(w, map[string]any{"token": map[string]any{"expires_at": time.Now().Add(life), "catalog": cat}})
			return
		}
		if r.Header.Get("X-Auth-Token") != fmt.Sprint("tok", signIns) {
			w.WriteHeader(401)
			return
		}
		marker := r.URL.Query().Get("marker") != ""
		list := func(key, items string) {
			if marker {
				items = ""
			}
			_, _ = fmt.Fprintf(w, `{"%s":[%s]}`, key, items)
		}
		if r.Method == http.MethodDelete {
			if !left[p] {
				t.Errorf("deletes %s, which it did not make", p)
			}
			delete(left, p)
			w.WriteHeader(204)
			return
		}
		switch {
		case p == "/compute/v2.1/servers/detail":
			list("servers", `{"id":"s1","name":"web","status":"SHUTOFF","image":{"id":"base"},"flavor":{"vcpus":2,"ram":2048,"disk":1},"os-extended-volumes:volumes_attached":[{"id":"v1"}]}`)
		case p == "/volume/v3/p/volumes/detail":
			list("volumes", `{"id":"v1","name":"data","size":1,"bootable":"false","attachments":[{"server_id":"s1","device":"/dev/vdb"}]}`)
		case p == "/network/v2.0/ports":
			list("ports", `{"id":"p1","device_id":"s1","network_id":"n1","mac_address":"fa:16:3e:00:00:01"}`)
		case p == "/network/v2.0/networks":
			list("networks", `{"id":"n1","name":"front"}`)
		case p == "/image/v2/images/base":
			_, _ = io.WriteString(w, `{"hw_firmware_type":"uefi","os_distro":"ubuntu","min_disk":0}`)
		case p == "/compute/v2.1/servers/s1/action":
			left["/image/v2/images/made"] = true
			w.WriteHeader(202)
			_, _ = io.WriteString(w, `{"image_id":"made"}`)
		case p == "/volume/v3/p/snapshots":
			left["/volume/v3/p/snapshots/sn"] = true
			_, _ = io.WriteString(w, `{"snapshot":{"id":"sn"}}`)
		case p == "/volume/v3/p/volumes":
			left["/volume/v3/p/volumes/cl"] = true
			_, _ = io.WriteString(w, `{"volume":{"id":"cl"}}`)
		case p == "/volume/v3/p/snapshots/sn", p == "/volume/v3/p/volumes/cl":
			key := map[bool]string{true: "snapshot", false: "volume"}[strings.Contains(p, "snapshots")]
			jsonTo(w, map[string]any{key: map[string]string{"status": "available"}})
		case p == "/volume/v3/p/volumes/cl/action":
			left["/image/v2/images/made"] = true
			_, _ = io.WriteString(w, `{"os-volume_upload_image":{"image_id":"made"}}`)
		case p == "/image/v2/images/made":
			_, _ = io.WriteString(w, `{"status":"active","disk_format":"raw"}`)
		case p == "/image/v2/images/made/file":
			_, _ = w.Write(disk)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	c := Connection{Kind: OpenStack, Address: srv.URL + "/identity", Username: "id", Password: "pw", Fingerprint: fp}
	if _, err := dialOpenStack(t.Context(), c); err == nil || !strings.Contains(err.Error(), "one, two") {
		t.Errorf("no region chosen: %v", err)
	}
	c.Region, signIns = "two", 0
	o, err := dialOpenStack(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer o.close()
	ms, err := o.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	if m := ms[0]; !m.UEFI || m.OS != "linux" || len(m.Disks) != 2 || m.Disks[0].ref != "server:s1" || m.Disks[1].Name != "data" || m.NICs[0].Network != "front" {
		b, _ := json.Marshal(m)
		t.Errorf("%s", b)
	}
	for _, d := range ms[0].Disks {
		src, err := o.fetch(t.Context(), d.ref, t.TempDir(), hush)
		if err != nil {
			t.Fatal(d.ref, err)
		}
		sameDisk(t, src.Path, disk)
		if len(left) != 0 {
			t.Errorf("%s leaves %v in the cloud", d.ref, left)
		}
	}
	if signIns != 2 {
		t.Errorf("signed in %d times", signIns)
	}
}
