package imports

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A cloud that lives in this process: what the code sends is checked and kept, so a machine
// can go there and come back.
type handler func(w http.ResponseWriter, r *http.Request, body []byte)

func (h handler) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
	}
	w := httptest.NewRecorder()
	h(w, r, body)
	res := w.Result()
	res.Request = r
	if r.Method != http.MethodHead {
		res.ContentLength = int64(w.Body.Len())
	}
	return res, nil
}

func fakeCloud(t *testing.T, h handler) {
	t.Helper()
	oldT, oldP := cloudTransport, pollEvery
	var mu sync.Mutex
	cloudTransport = handler(func(w http.ResponseWriter, r *http.Request, b []byte) { mu.Lock(); defer mu.Unlock(); h(w, r, b) })
	pollEvery = 4 * time.Millisecond
	t.Cleanup(func() { cloudTransport, pollEvery = oldT, oldP })
}

func jsonTo(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// outgoing is a machine with one disk of an odd size that is mostly empty.
func outgoing(t *testing.T) (Outgoing, []byte) {
	t.Helper()
	disk := sample(9<<20 + 1536)
	var runs []Run
	for at := 0; at < len(disk); at += 4096 { // what a disk with holes reports
		if n := min(4096, len(disk)-at); !allZero(disk[at : at+n]) {
			runs = append(runs, Run{int64(at), int64(n)})
		}
	}
	return Outgoing{Name: "Web Şop", OS: "linux", UEFI: true, Arch: "x86_64", VCPUs: 2, MemoryMiB: 2048, Disks: []OutgoingDisk{{
		Name: "vda", Size: int64(len(disk)), Bus: "virtio", Data: runs, R: bytes.NewReader(disk),
		Qcow2: func(context.Context, func(string)) (string, func(), error) {
			p := filepath.Join(t.TempDir(), "d.qcow2")
			return p, func() {}, os.WriteFile(p, disk, 0o600)
		}}}}, disk
}

func hush(string) {}

// sameDisk compares a fetched copy with the disk, and expects zeros behind its end.
func sameDisk(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || len(got) < len(want) || !bytes.Equal(got[:len(want)], want) || !allZero(got[len(want):]) {
		t.Errorf("the disk came back different (%d of %d bytes, %v)", len(got), len(want), err)
	}
}

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

func TestAWS(t *testing.T) {
	m, disk := outgoing(t)
	blocksOf := map[string]map[int64][]byte{} // snapshot → blocks
	done, dropped, busy, registered := map[string]bool{}, 0, 2, ""
	fakeCloud(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if a := r.Header.Get("Authorization"); !strings.Contains(a, "Credential=AKID/") || !strings.Contains(a, "/eu-central-1/"+strings.Split(r.URL.Host, ".")[0]+"/aws4_request") {
			t.Errorf("signed %q", a)
		}
		if busy > 0 { // the first answers of a busy cloud
			busy--
			w.WriteHeader(503)
			return
		}
		if r.URL.Host == "ec2.eu-central-1.amazonaws.com" {
			q, _ := url.ParseQuery(string(body))
			switch q.Get("Action") {
			case "DescribeInstances":
				if q.Get("NextToken") == "" {
					fmt.Fprint(w, `<R><nextToken>more</nextToken><reservationSet><item><instancesSet><item><instanceId>i-1</instanceId><instanceState><name>stopped</name></instanceState><instanceType>t3.small</instanceType><architecture>x86_64</architecture><currentInstanceBootMode>uefi</currentInstanceBootMode><rootDeviceName>/dev/xvda</rootDeviceName><cpuOptions><coreCount>1</coreCount><threadsPerCore>2</threadsPerCore></cpuOptions><blockDeviceMapping><item><deviceName>/dev/sdb</deviceName><ebs><volumeId>vol-2</volumeId></ebs></item><item><deviceName>/dev/xvda</deviceName><ebs><volumeId>vol-1</volumeId></ebs></item></blockDeviceMapping><networkInterfaceSet><item><macAddress>06:00:00:00:00:01</macAddress><subnetId>subnet-1</subnetId></item></networkInterfaceSet><tagSet><item><key>Name</key><value>web</value></item></tagSet></item></instancesSet></item></reservationSet></R>`)
					return
				}
				fmt.Fprint(w, `<R><reservationSet><item><instancesSet><item><instanceId>i-9</instanceId><instanceState><name>terminated</name></instanceState></item></instancesSet></item></reservationSet></R>`)
			case "DescribeVolumes":
				fmt.Fprint(w, `<R><volumeSet><item><volumeId>vol-1</volumeId><size>1</size></item><item><volumeId>vol-2</volumeId><size>2</size></item></volumeSet></R>`)
			case "DescribeInstanceTypes":
				fmt.Fprintf(w, `<R><instanceTypeSet><item><instanceType>%s</instanceType><memoryInfo><sizeInMiB>2048</sizeInMiB></memoryInfo></item></instanceTypeSet></R>`, q.Get("InstanceType.1"))
			case "CreateSnapshot":
				if q.Get("VolumeId") != "vol-1" {
					t.Error("a snapshot of", q.Get("VolumeId"))
				}
				blocksOf["snap-copy"], done["snap-copy"] = blocksOf["snap-up"], true
				fmt.Fprint(w, `<R><snapshotId>snap-copy</snapshotId></R>`)
			case "DescribeSnapshots":
				fmt.Fprintf(w, `<R><snapshotSet><item><status>%s</status></item></snapshotSet></R>`, map[bool]string{true: "completed", false: "pending"}[done[q.Get("SnapshotId.1")]])
			case "DeleteSnapshot":
				dropped++
				fmt.Fprint(w, `<R/>`)
			case "RegisterImage":
				registered = q.Encode()
				fmt.Fprint(w, `<R><imageId>ami-1</imageId></R>`)
			default:
				w.WriteHeader(400)
				fmt.Fprint(w, `<Response><Errors><Error><Code>InvalidAction</Code><Message>no</Message></Error></Errors></Response>`)
			}
			return
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // snapshots[/id/blocks[/n]] or snapshots/completion/id
		switch {
		case r.Method == http.MethodPost && len(p) == 1:
			blocksOf["snap-up"] = map[int64][]byte{}
			jsonTo(w, map[string]any{"SnapshotId": "snap-up", "BlockSize": ebsBlock})
		case r.Method == http.MethodPost && p[1] == "completion":
			if n, _ := strconv.Atoi(r.Header.Get("x-amz-ChangedBlocksCount")); n != len(blocksOf[p[2]]) {
				t.Errorf("completed with %d blocks of %d", n, len(blocksOf[p[2]]))
			}
			done[p[2]] = true
		case r.Method == http.MethodPut:
			sum := sha256.Sum256(body)
			if len(body) != ebsBlock || r.Header.Get("x-amz-Checksum") != base64.StdEncoding.EncodeToString(sum[:]) {
				t.Error("a damaged block")
			}
			n, _ := strconv.ParseInt(p[3], 10, 64)
			blocksOf[p[1]][n] = body
		case len(p) == 3: // one block a page
			at, _ := strconv.ParseInt(r.URL.Query().Get("pageToken"), 10, 64)
			var list []map[string]any
			next := ""
			for ; at < 5000; at++ {
				if blocksOf[p[1]][at] != nil {
					if list != nil {
						next = fmt.Sprint(at)
						break
					}
					list = append(list, map[string]any{"BlockIndex": at, "BlockToken": "t" + fmt.Sprint(at)})
				}
			}
			jsonTo(w, map[string]any{"Blocks": list, "NextToken": next, "BlockSize": ebsBlock})
		default:
			n, _ := strconv.ParseInt(p[3], 10, 64)
			b := blocksOf[p[1]][n]
			sum := sha256.Sum256(b)
			w.Header().Set("x-amz-Checksum", base64.StdEncoding.EncodeToString(sum[:]))
			_, _ = w.Write(b)
		}
	})
	acc := Cloud{Name: "a", Kind: AWS, Region: "eu-central-1", ID: "AKID", Secret: "S"}
	made, err := Export(t.Context(), acc, m, hush)
	if err != nil || !strings.Contains(made, "ami-1") {
		t.Fatal(made, err)
	}
	if q, _ := url.ParseQuery(registered); q.Get("BootMode") != "uefi" || q.Get("Architecture") != "x86_64" || q.Get("BlockDeviceMapping.1.Ebs.SnapshotId") != "snap-up" || q.Get("RootDeviceName") != q.Get("BlockDeviceMapping.1.DeviceName") {
		t.Error(registered)
	}
	a := newAWS(acc)
	ms, err := a.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	if x := ms[0]; x.Name != "web" || x.State != "off" || x.VCPUs != 2 || x.MemoryMiB != 2048 || !x.UEFI || x.Disks[0].ref != "vol-1" || x.Disks[0].CapacityBytes != 1<<30 || x.NICs[0].Network != "subnet-1" {
		t.Errorf("%+v", x)
	}
	src, err := a.fetch(t.Context(), "vol-1", t.TempDir(), hush)
	if err != nil {
		t.Fatal(err)
	}
	sameDisk(t, src.Path, disk)
	if dropped != 1 {
		t.Errorf("%d snapshots deleted, the one for the copy should be", dropped)
	}
}

func TestAzure(t *testing.T) {
	m, disk := outgoing(t)
	const sub = "/subscriptions/sub/providers/"
	var page []byte // the blob of the disk
	open, wrote, made := 0, 0, ""
	polls := 0
	fakeCloud(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		q := r.URL.Query()
		switch r.URL.Host {
		case "login.microsoftonline.com":
			f, _ := url.ParseQuery(string(body))
			if r.URL.Path != "/ten/oauth2/v2.0/token" || f.Get("client_secret") != "S" {
				w.WriteHeader(401)
			}
			jsonTo(w, map[string]any{"access_token": "tok", "expires_in": 3600})
			return
		case "blob.example":
			if q.Get("sig") != "secret" {
				w.WriteHeader(403)
				return
			}
			var a, b int
			_, _ = fmt.Sscanf(r.Header.Get("x-ms-Range"), "bytes=%d-%d", &a, &b)
			switch {
			case r.Method == http.MethodPut:
				if a%512 != 0 || (b+1)%512 != 0 || len(body) != b-a+1 || q.Get("comp") != "page" || b >= len(page) {
					t.Errorf("a bad page %d-%d of %d", a, b, len(page))
					w.WriteHeader(400)
					return
				}
				copy(page[a:], body)
				wrote += len(body)
				w.WriteHeader(201)
			case r.Method == http.MethodHead:
				w.Header().Set("Content-Length", fmt.Sprint(len(page)))
			case q.Get("comp") == "pagelist":
				fmt.Fprint(w, `<PageList>`)
				for at := 0; at < len(page); at += 512 {
					if !allZero(page[at : at+512]) {
						fmt.Fprintf(w, `<PageRange><Start>%d</Start><End>%d</End></PageRange>`, at, at+511)
					}
				}
				fmt.Fprint(w, `</PageList>`)
			default:
				w.WriteHeader(206)
				_, _ = w.Write(page[a : b+1])
			}
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Error("not signed in")
		}
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/beginGetAccess"):
			open++
			w.Header().Set("Location", "https://management.azure.com/op/access")
			w.WriteHeader(202)
		case p == "/op/access":
			if polls++; polls%2 == 1 {
				w.WriteHeader(202)
				return
			}
			jsonTo(w, map[string]any{"accessSAS": "https://blob.example/d?sig=secret"})
		case strings.HasSuffix(p, "/endGetAccess"):
			open--
		case r.Method == http.MethodPut:
			made = string(body)
			var d struct {
				Properties struct {
					Creation struct {
						Bytes int `json:"uploadSizeBytes"`
					} `json:"creationData"`
				} `json:"properties"`
			}
			_ = json.Unmarshal(body, &d)
			page = make([]byte, d.Properties.Creation.Bytes)
			w.WriteHeader(201)
			jsonTo(w, map[string]any{})
		case p == sub+"Microsoft.Compute/virtualMachines":
			if q.Get("page") == "" {
				jsonTo(w, map[string]any{"nextLink": "https://management.azure.com" + p + "?page=2", "value": []any{}})
				return
			}
			_, _ = io.WriteString(w, `{"value":[{"id":"/vm/web","name":"web","location":"westeurope","properties":{"hardwareProfile":{"vmSize":"Standard_B2s"},"storageProfile":{"osDisk":{"name":"os","osType":"Linux","managedDisk":{"id":"/DISKS/os"}},"dataDisks":[{"name":"d1","lun":1,"managedDisk":{"id":"/disks/d1"}}]},"networkProfile":{"networkInterfaces":[{"id":"/nics/1"}]}}}]}`)
		case p == sub+"Microsoft.Compute/disks":
			_, _ = io.WriteString(w, `{"value":[{"id":"/disks/os","properties":{"hyperVGeneration":"V2","diskSizeBytes":10485760}}]}`)
		case p == sub+"Microsoft.Network/networkInterfaces":
			_, _ = io.WriteString(w, `{"value":[{"id":"/nics/1","properties":{"macAddress":"00-0D-3A-00-00-01","ipConfigurations":[{"properties":{"subnet":{"id":"/x/virtualNetworks/net/subnets/front"}}}]}}]}`)
		case strings.HasSuffix(p, "/vmSizes"):
			_, _ = io.WriteString(w, `{"value":[{"name":"standard_b2s","numberOfCores":2,"memoryInMB":4096}]}`)
		case p == "/vm/web/instanceView":
			_, _ = io.WriteString(w, `{"statuses":[{"code":"ProvisioningState/succeeded"},{"code":"PowerState/deallocated"}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	acc := Cloud{Name: "a", Kind: Azure, Region: "westeurope", ID: "cl", Tenant: "ten", Project: "sub", Group: "rg", Secret: "S"}
	if _, err := Export(t.Context(), acc, m, hush); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(made, `"hyperVGeneration":"V2"`) || open != 0 {
		t.Errorf("%s; %d accesses left open", made, open)
	}
	if size := len(page) - 512; size%(1<<20) != 0 || string(page[size:size+8]) != "conectix" || int(binary.BigEndian.Uint64(page[size+48:])) != size {
		t.Errorf("no fixed VHD of %d bytes", size)
	}
	if wrote >= len(page) {
		t.Error("the empty parts were sent, too")
	}
	a := newAzure(acc)
	ms, err := a.list(t.Context())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%+v %v", ms, err)
	}
	if x := ms[0]; x.State != "off" || !x.UEFI || x.VCPUs != 2 || x.MemoryMiB != 4096 || len(x.Disks) != 2 || x.NICs[0].Network != "net / front" || x.NICs[0].MAC != "00:0d:3a:00:00:01" {
		t.Errorf("%+v", x)
	}
	src, err := a.fetch(t.Context(), "/disks/os", t.TempDir(), hush)
	if err != nil {
		t.Fatal(err)
	}
	sameDisk(t, src.Path, disk)
	if open != 0 {
		t.Error("the disk's address stays open")
	}
}

func TestGoogle(t *testing.T) {
	m, disk := outgoing(t)
	key, text := testKey(t)
	objects, images := map[string][]byte{}, map[string]string{}
	polls := 0
	fakeCloud(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		p := r.URL.Path
		if r.URL.Host == "oauth2.googleapis.com" {
			f, _ := url.ParseQuery(string(body))
			jwt := strings.Split(f.Get("assertion"), ".")
			sum := sha256.Sum256([]byte(jwt[0] + "." + jwt[1]))
			sig, _ := base64.RawURLEncoding.DecodeString(jwt[2])
			if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
				t.Error("a bad signature")
			}
			jsonTo(w, map[string]any{"access_token": "tok", "expires_in": 3600})
			return
		}
		switch {
		case strings.HasPrefix(p, "/upload/"):
			objects[r.URL.Query().Get("name")] = nil
			w.Header().Set("Location", "https://storage.googleapis.com/session?name="+r.URL.Query().Get("name"))
		case p == "/session":
			n := r.URL.Query().Get("name")
			objects[n] = append(objects[n], body...)
			if strings.HasSuffix(r.Header.Get("Content-Range"), "/*") {
				w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(objects[n])-1))
				w.WriteHeader(308)
				return
			}
			if want := fmt.Sprintf("/%d", len(objects[n])); !strings.HasSuffix(r.Header.Get("Content-Range"), want) {
				t.Errorf("the last part says %s, there are %s", r.Header.Get("Content-Range"), want)
			}
		case strings.HasSuffix(p, "/global/images") && r.Method == http.MethodPost:
			var i struct {
				Name    string
				RawDisk struct{ Source string }
			}
			_ = json.Unmarshal(body, &i)
			if s := i.RawDisk.Source; s != "" {
				z, err := gzip.NewReader(bytes.NewReader(objects[base(s)]))
				if err != nil {
					t.Error(err)
					return
				}
				tr := tar.NewReader(z)
				h, err := tr.Next()
				if err != nil || h.Name != "disk.raw" || h.Size != 1<<30 {
					t.Errorf("%+v %v", h, err)
				}
				got := make([]byte, len(disk))
				if _, err := io.ReadFull(tr, got); err != nil || !bytes.Equal(got, disk) {
					t.Errorf("the disk arrived different: %v", err)
				}
				if n, err := io.Copy(io.Discard, tr); err != nil || n != 1<<30-int64(len(disk)) {
					t.Errorf("%d bytes behind it, %v", n, err)
				}
			}
			images[i.Name] = string(body)
			jsonTo(w, map[string]any{"name": "op", "status": "RUNNING"})
		case strings.HasSuffix(p, "/global/operations/op"):
			jsonTo(w, map[string]any{"name": "op", "status": "DONE"})
		case strings.Contains(p, "/global/images/") && r.Method == http.MethodDelete:
			delete(images, base(p))
			jsonTo(w, map[string]any{})
		case strings.HasSuffix(p, "/builds"):
			_, uri, _ := strings.Cut(string(body), "gs://bkt/")
			n, _, _ := strings.Cut(uri, `"`)
			objects[n] = disk
			jsonTo(w, map[string]any{"metadata": map[string]any{"build": map[string]any{"id": "b1"}}})
		case strings.HasSuffix(p, "/builds/b1"):
			polls++
			jsonTo(w, map[string]any{"status": map[bool]string{true: "SUCCESS", false: "WORKING"}[polls > 1]})
		case strings.HasPrefix(p, "/storage/v1/b/bkt/o/"):
			n := strings.TrimPrefix(p, "/storage/v1/b/bkt/o/")
			if r.Method == http.MethodDelete {
				delete(objects, n)
				w.WriteHeader(204)
				return
			}
			_, _ = w.Write(objects[n])
		case strings.HasSuffix(p, "/aggregated/instances"):
			_, _ = io.WriteString(w, `{"items":{"zones/z":{"instances":[{"id":"1","name":"web","status":"TERMINATED","machineType":"https://x/machineTypes/e2-small","zone":"https://x/zones/z","disks":[{"deviceName":"ssd","type":"SCRATCH"},{"boot":true,"deviceName":"web","source":"https://x/disks/web","diskSizeGb":"10","guestOsFeatures":[{"type":"UEFI_COMPATIBLE"}]}],"networkInterfaces":[{"network":"https://x/default"}]}]}}}`)
		case strings.HasSuffix(p, "/machineTypes/e2-small"):
			_, _ = io.WriteString(w, `{"guestCpus":2,"memoryMb":2048}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	secret, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "prj", "client_email": "a@b", "private_key": text})
	acc := Cloud{Name: "g", Kind: Google, Bucket: "bkt", Secret: string(secret)}
	if err := acc.Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(t.Context(), acc, m, hush); err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || len(objects) != 0 {
		t.Errorf("%d images, %d files left in the bucket", len(images), len(objects))
	}
	g, err := newGoogle(acc)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := g.list(t.Context())
	if err != nil || len(ms) != 1 || len(ms[0].Disks) != 1 || !ms[0].UEFI || ms[0].State != "off" || ms[0].Disks[0].CapacityBytes != 10<<30 {
		t.Fatalf("%+v %v", ms, err)
	}
	src, err := g.fetch(t.Context(), ms[0].Disks[0].ref, t.TempDir(), hush)
	if err != nil {
		t.Fatal(err)
	}
	sameDisk(t, src.Path, disk)
	if len(images) != 1 || len(objects) != 0 {
		t.Errorf("the copy leaves %d images and %d files", len(images)-1, len(objects))
	}
}

func TestOracle(t *testing.T) {
	m, disk := outgoing(t)
	key, text := testKey(t)
	objects, parts, images, state := map[string][]byte{}, map[string][]byte{}, map[string]string{}, map[string]string{}
	fakeCloud(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		// The signature is over the headers it lists.
		a := r.Header.Get("Authorization")
		field := func(n string) string {
			_, v, _ := strings.Cut(a, n+`="`)
			v, _, _ = strings.Cut(v, `"`)
			return v
		}
		var lines []string
		for n := range strings.FieldsSeq(field("headers")) {
			v := r.Header.Get(n)
			switch n {
			case "(request-target)":
				v = strings.ToLower(r.Method) + " " + r.URL.RequestURI()
			case "host":
				v = r.URL.Host
			case "content-length":
				v = fmt.Sprint(len(body))
			}
			lines = append(lines, n+": "+v)
		}
		sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
		sig, _ := base64.StdEncoding.DecodeString(field("signature"))
		if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil || !strings.HasPrefix(field("keyId"), "ten/usr/aa:") {
			t.Errorf("a bad signature: %s", a)
		}
		p := strings.TrimPrefix(r.URL.Path, "/20160918")
		q := r.URL.Query()
		switch {
		case p == "/n":
			jsonTo(w, "space")
		case p == "/n/space/b/bkt/u" && r.Method == http.MethodPost:
			jsonTo(w, map[string]string{"uploadId": "up"})
		case strings.HasPrefix(p, "/n/space/b/bkt/u/"):
			n := base(p)
			if r.Method == http.MethodPut {
				parts[n] = append(parts[n], body...)
				w.Header().Set("Etag", "e"+q.Get("uploadPartNum"))
				return
			}
			if !strings.Contains(string(body), `"etag":"e1"`) {
				t.Error(string(body))
			}
			objects[n] = parts[n]
		case strings.HasPrefix(p, "/n/space/b/bkt/o/"):
			if r.Method == http.MethodDelete {
				delete(objects, base(p))
				w.WriteHeader(204)
				return
			}
			_, _ = w.Write(objects[base(p)])
		case p == "/images" && r.Method == http.MethodPost:
			id := fmt.Sprintf("img%d", len(state))
			images[id], state[id] = string(body), "IMPORTING"
			jsonTo(w, map[string]string{"id": id})
		case strings.HasSuffix(p, "/actions/export"):
			var o struct{ ObjectName, ExportFormat string }
			_ = json.Unmarshal(body, &o)
			if o.ExportFormat != "QCOW2" {
				t.Error(string(body))
			}
			objects[o.ObjectName], state[strings.Split(p, "/")[2]] = disk, "EXPORTING"
		case strings.HasPrefix(p, "/images/"):
			id := base(p)
			if r.Method == http.MethodDelete {
				delete(images, id)
				return
			}
			jsonTo(w, map[string]string{"lifecycleState": state[id]})
			state[id] = "AVAILABLE"
		case p == "/instances":
			if q.Get("page") == "" {
				w.Header().Set("Opc-Next-Page", "2")
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[{"id":"i1","displayName":"web","lifecycleState":"STOPPED","shape":"VM.Standard.E4.Flex","shapeConfig":{"ocpus":1,"memoryInGBs":8},"launchOptions":{"firmware":"UEFI_64","bootVolumeType":"PARAVIRTUALIZED"}}]`)
		case p == "/vnicAttachments":
			_, _ = io.WriteString(w, `[{"instanceId":"i1","vnicId":"v1","lifecycleState":"ATTACHED"}]`)
		case p == "/volumeAttachments":
			_, _ = io.WriteString(w, `[{"instanceId":"i1","displayName":"data","lifecycleState":"ATTACHED"}]`)
		case p == "/subnets":
			_, _ = io.WriteString(w, `[{"id":"s1","displayName":"front"}]`)
		case p == "/vnics/v1":
			_, _ = io.WriteString(w, `{"macAddress":"02:00:17:00:00:01","subnetId":"s1"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	acc := Cloud{Name: "o", Kind: Oracle, Region: "eu-frankfurt-1", Tenant: "ten", ID: "usr", Project: "cmp", Bucket: "bkt", Fingerprint: "AA:" + strings.Repeat("00:", 14) + "01", Secret: text}
	if err := acc.Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(t.Context(), acc, m, hush); err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || len(objects) != 0 || !bytes.Equal(parts[firstKey(parts)], disk) {
		t.Errorf("%d images, %d files left", len(images), len(objects))
	}
	o, err := newOracle(acc)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := o.list(t.Context())
	if err != nil || len(ms) != 1 || ms[0].VCPUs != 2 || ms[0].MemoryMiB != 8192 || ms[0].NICs[0].Network != "front" || !strings.Contains(strings.Join(ms[0].Notes, " "), "data") {
		t.Fatalf("%+v %v", ms, err)
	}
	src, err := o.fetch(t.Context(), "i1", t.TempDir(), hush)
	if err != nil {
		t.Fatal(err)
	}
	sameDisk(t, src.Path, disk)
	if len(images) != 1 || len(objects) != 0 {
		t.Errorf("the copy leaves %d images and %d files", len(images)-1, len(objects))
	}
	m.Disks = append(m.Disks, m.Disks[0])
	if _, err := Export(t.Context(), acc, m, hush); err == nil {
		t.Error("two disks in one image")
	}
}

func firstKey[V any](m map[string]V) string {
	for k := range m {
		return k
	}
	return ""
}

func TestAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clouds")
	a, err := OpenAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.Complete(Cloud{Name: " prod ", Kind: AWS, Region: "eu-central-1", ID: "AKID", Secret: "topsecret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Put(c); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 || bytes.Contains(raw, []byte("topsecret")) || bytes.Contains(raw, []byte("AKID")) {
		t.Error("the file can be read by others, or as it is")
	}
	if l := a.List(); l[0].Secret != SecretMask || l[0].Name != "prod" {
		t.Errorf("%+v", l)
	}
	if a, err = OpenAccounts(path); err != nil {
		t.Fatal(err)
	}
	c.Secret, c.Region = SecretMask, "eu-west-1"
	if c, err = a.Complete(c); err != nil || c.Secret != "topsecret" {
		t.Errorf("%v %q", err, c.Secret)
	}
	c.Secret, c.ID = SecretMask, "OTHER"
	if _, err := a.Complete(c); err == nil {
		t.Error("the stored secret went to another key ID")
	}
	for _, bad := range []Cloud{{Name: "../x", Kind: AWS}, {Name: "x", Kind: "ibm", Secret: "s"}, {Name: "x", Kind: AWS, Region: "eu/../", ID: "a", Secret: "s"}, {Name: "x", Kind: Google, Bucket: "bkt", Secret: "{}"}} {
		if _, err := a.Complete(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if ok, err := a.Delete("prod"); !ok || err != nil || len(a.List()) != 0 {
		t.Error(ok, err)
	}
	if err := os.WriteFile(path, []byte("damaged but long enough"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccounts(path); err == nil {
		t.Error("a damaged file was taken")
	}
}
