package away

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

type accounts []imports.Cloud

func (a accounts) List() []imports.Cloud { return a }
func (a accounts) Get(name string) (imports.Cloud, bool) {
	for _, c := range a {
		if c.Name == name {
			return c, true
		}
	}
	return imports.Cloud{}, false
}

func open(t *testing.T, a accounts) *Service {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "away.bin"), a)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// pki makes an authority and a certificate of it.
func pki(t *testing.T) (ca, cert, key string, pool *x509.CertPool) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(der)
	ck, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	c2 := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "client"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	cder, _ := x509.CreateCertificate(rand.Reader, c2, root, &ck.PublicKey, k)
	kder, _ := x509.MarshalPKCS8PrivateKey(ck)
	p := func(kind string, b []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}))
	}
	pool = x509.NewCertPool()
	pool.AddCert(root)
	return p("CERTIFICATE", der), p("CERTIFICATE", cder), p("PRIVATE KEY", kder), pool
}

func TestEngineOverTLS(t *testing.T) {
	_, cert, key, pool := pki(t)
	var auth string
	podman := false
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			if podman {
				fmt.Fprint(w, `{"Version":"5.8","Components":[{"Name":"Podman Engine"}]}`)
				return
			}
			fmt.Fprint(w, `{"Version":"29.1","Components":[{"Name":"Engine"}]}`)
		case "/images/create":
			auth = r.Header.Get("X-Registry-Auth")
			fmt.Fprint(w, `{}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	defer srv.Close()
	serverCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	addr := strings.TrimPrefix(srv.URL, "https://")
	s := open(t, nil)
	good := Place{Name: "far", Kind: "docker", Address: "tcp://" + addr, CA: serverCA, Cert: cert, Key: key}
	for what, bad := range map[string]func(p *Place){
		"no certificate": func(p *Place) { p.Cert, p.Key = "", "" },
		"no authority":   func(p *Place) { p.CA = "" },
		"broken":         func(p *Place) { p.CA = "x" },
		"half":           func(p *Place) { p.Key = "" },
		"unencrypted":    func(p *Place) { p.Address = "tcp://10.0.0.1:2375" },
		"ssh":            func(p *Place) { p.Address = "ssh://10.0.0.1" },
		"path":           func(p *Place) { p.Address = "a/b:2376" },
	} {
		p := good
		bad(&p)
		if _, err := s.Put(t.Context(), p); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrBusy) {
			t.Errorf("%s: %v", what, err)
		}
	}
	in, err := s.Put(t.Context(), good)
	if err != nil || in.Kind != engines.Docker || in.Until.IsZero() {
		t.Fatal(in, err)
	}
	if raw, _ := json.Marshal(s.Places()); bytes.Contains(raw, []byte("PRIVATE")) {
		t.Error("the key is handed out")
	}
	m, err := s.Engines(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if infos := m.Infos(t.Context()); len(infos) != 1 || infos[0].State != "running" {
		t.Error(infos)
	}
	if _, errs := engines.Collect(t.Context(), m, func(ctx context.Context, e engines.Engine) ([]engines.Container, error) { return e.Containers(ctx) }); len(errs) > 0 {
		t.Error(errs)
	}
	// A saved sign-in goes along with a download, to its own registry only.
	s.k.Registries = []Registry{{"ghcr.io", "me", "pw"}}
	e, _ := m.Engine("docker")
	if err := e.Pull(t.Context(), "nginx", func(string) {}); err != nil || auth != "" {
		t.Error(err, auth)
	}
	_ = e.Pull(t.Context(), "ghcr.io/me/app", func(string) {})
	if raw, _ := base64.URLEncoding.DecodeString(auth); !strings.Contains(string(raw), `"password":"pw"`) {
		t.Error(string(raw))
	}
	// Changing the name keeps the secrets; another address does not get them.
	if _, err := s.Put(t.Context(), Place{ID: in.ID, Name: "near", Kind: "docker", Address: addr}); err != nil {
		t.Error(err)
	}
	if _, err := s.Put(t.Context(), Place{ID: in.ID, Name: "near", Kind: "docker", Address: "127.0.0.1:1"}); !errors.Is(err, ErrInvalid) {
		t.Error("the key went to another address", err)
	}
	podman = true
	if in, err := s.Put(t.Context(), Place{Name: "pod", Address: addr, CA: serverCA, Cert: cert, Key: key}); err != nil || in.Kind != engines.Podman {
		t.Error(in, err)
	}
	again, err := Open(s.at, nil)
	if err != nil || len(again.Places()) != 2 {
		t.Error(again.Places(), err)
	}
	if err := s.Delete(in.ID); err != nil {
		t.Error(err)
	}
	if _, err := s.Engines(in.ID); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

// cluster is a small Kubernetes API.
func cluster(t *testing.T) (kubeconfig string, sent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	gone := map[string]bool{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodGet {
			mu.Lock()
			got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(body))
			mu.Unlock()
			fmt.Fprint(w, `{}`)
			return
		}
		switch p := r.URL.Path; {
		case p == "/version":
			fmt.Fprint(w, `{"gitVersion":"v1.34.1"}`)
		case p == "/api/v1/namespaces":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"default"}},{"metadata":{"name":"kube-system"}}]}`)
		case p == "/api/v1/nodes":
			w.WriteHeader(403)
			fmt.Fprint(w, `{"message":"nodes is forbidden"}`)
		case p == "/apis/apps/v1/deployments":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"web","namespace":"default"},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"a","image":"nginx"}]}}},"status":{"readyReplicas":1}}]}`)
		case p == "/api/v1/pods":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"web-1","namespace":"default"},"spec":{"containers":[{"name":"a","image":"nginx"}]},"status":{"phase":"Pending","containerStatuses":[{"ready":false,"restartCount":3,"state":{"waiting":{"reason":"ImagePullBackOff","message":"no such image"}}}]}}]}`)
		case p == "/api/v1":
			fmt.Fprint(w, `{"resources":[{"name":"namespaces","kind":"Namespace"},{"name":"configmaps","kind":"ConfigMap","namespaced":true},{"name":"secrets","kind":"Secret","namespaced":true},{"name":"services","kind":"Service","namespaced":true},{"name":"pods/log","kind":"Pod","namespaced":true}]}`)
		case p == "/apis/apps/v1":
			fmt.Fprint(w, `{"resources":[{"name":"deployments","kind":"Deployment","namespaced":true},{"name":"deployments/scale","kind":"Scale","namespaced":true}]}`)
		case p == "/apis/apps/v1/namespaces/default/deployments/web":
			fmt.Fprint(w, `{"spec":{"template":{"spec":{"containers":[{"name":"a","image":"nginx"},{"name":"b","image":"x"}]}}}}`)
		case strings.HasSuffix(p, "/log"):
			fmt.Fprint(w, "line of "+r.URL.Query().Get("container"))
		case gone[p], strings.Contains(p, "/namespaces/"), strings.HasPrefix(p, "/apis/none"):
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"not found"}`)
		default:
			fmt.Fprint(w, `{"items":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	return fmt.Sprintf("current-context: c\ncontexts: [{name: c, context: {cluster: c, user: u}}]\nclusters: [{name: c, cluster: {server: %q, certificate-authority-data: %s}}]\nusers: [{name: u, user: {token: tok}}]\n", srv.URL, ca),
		func() []string { mu.Lock(); defer mu.Unlock(); x := got; got = nil; return x }
}

func TestCluster(t *testing.T) {
	conf, sent := cluster(t)
	s := open(t, nil)
	if _, err := s.Put(t.Context(), Place{Name: "k", Kind: Kubernetes, Kubeconfig: strings.Replace(conf, "token: tok", "token: no", 1)}); !errors.Is(err, ErrBusy) {
		t.Error("a wrong token was kept", err)
	}
	in, err := s.Put(t.Context(), Place{Name: "k", Kind: Kubernetes, Kubeconfig: conf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, id := t.Context(), in.ID
	o, err := s.Overview(ctx, id)
	if err != nil || o.Version != "1.34.1" || len(o.Namespaces) != 2 || !slices.Equal(o.Hidden, []string{"nodes"}) {
		t.Error(o, err)
	}
	th, err := s.Things(ctx, id, "")
	if err != nil || len(th.Workloads) != 1 || th.Workloads[0].Want != 2 || th.Workloads[0].Ready != 1 {
		t.Fatal(th, err)
	}
	if p := th.Pods[0]; p.OK || p.State != "ImagePullBackOff" || p.Why != "no such image" || p.Restarts != 3 {
		t.Error(p)
	}
	three := 3
	for _, c := range []struct {
		ns, kind string
		c        Change
		want     string // "" refused
	}{
		{"default", "deployments", Change{Replicas: &three}, `/scale {"spec":{"replicas":3}}`},
		{"default", "deployments", Change{Restart: true}, `restartedAt`},
		{"default", "deployments", Change{Image: "nginx:2"}, ""}, // two containers
		{"default", "deployments", Change{Image: "nginx:2", Container: "b"}, `[{"image":"nginx:2","name":"b"}]`},
		{"default", "deployments", Change{}, ""},
		{"default", "daemonsets", Change{Replicas: &three}, ""},
		{"default", "pods", Change{Restart: true}, ""},
		{"kube-system", "deployments", Change{Replicas: &three}, ""},
		{"../x", "deployments", Change{Restart: true}, ""},
	} {
		err := s.Change(ctx, id, c.ns, c.kind, "web", c.c)
		got := strings.Join(sent(), "\n")
		if (err == nil) != (c.want != "") || !strings.Contains(got, c.want) || c.want == "" && got != "" {
			t.Errorf("%+v: %v %s", c, err, got)
		}
	}
	if err := s.Remove(ctx, id, "kube-system", "deployments", "coredns"); !errors.Is(err, ErrBusy) {
		t.Error(err)
	}
	if err := s.Remove(ctx, id, "default", "services", "kubernetes"); !errors.Is(err, ErrBusy) {
		t.Error(err)
	}
	if err := s.Remove(ctx, id, "default", "secrets", "x"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if err := s.Remove(ctx, id, "default", "deployments", "web"); err != nil || !strings.Contains(sent()[0], "propagationPolicy=Background") {
		t.Error(err)
	}
	var b bytes.Buffer
	if err := s.Logs(ctx, id, "default", "web-1", "a", engines.LogOptions{Tail: 5}, &b); err != nil || b.String() != "line of a" {
		t.Error(err, b.String())
	}

	// A new application, with the sign-in of its registry next to it.
	s.k.Registries = []Registry{{"ghcr.io", "me", "pw"}}
	d := Deploy{Namespace: "default", Name: "shop", Image: "ghcr.io/me/shop:1", Replicas: 2, Port: 80, Env: []string{"A=b=c"}, Reach: "public"}
	if err := s.Deploy(ctx, id, d); err != nil {
		t.Fatal(err)
	}
	got := sent()
	if len(got) != 3 || !strings.Contains(got[0], "dockerconfigjson") || !strings.Contains(got[1], `"imagePullSecrets":[{"name":"shop-registry"}]`) || !strings.Contains(got[2], "LoadBalancer") {
		t.Error(got)
	}
	d.Name = "web"
	if err := s.Deploy(ctx, id, d); !errors.Is(err, ErrBusy) {
		t.Error("an application was overwritten", err)
	}
	for _, f := range []func(*Deploy){func(d *Deploy) { d.Name = "9x" }, func(d *Deploy) { d.Namespace = "kube-system" }, func(d *Deploy) { d.Port = 0 }, func(d *Deploy) { d.Env = []string{"x"} }, func(d *Deploy) { d.Image = "-" }, func(d *Deploy) { d.Replicas = 0 }, func(d *Deploy) { d.Reach = "x" }} {
		x := d
		x.Name = "ok"
		f(&x)
		if err := s.Deploy(ctx, id, x); err == nil || len(sent()) > 0 {
			t.Errorf("%+v: %v", x, err)
		}
	}

	text := "apiVersion: v1\nkind: Namespace\nmetadata: {name: team}\n---\n\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: c, namespace: team}\ndata: {a: b}\n---\napiVersion: none/v1\nkind: X\nmetadata: {name: x}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: after}\n"
	done, err := s.ApplyYAML(ctx, id, text, "default", false)
	got = sent()
	if err != nil || len(done) != 3 || done[1].Error != "" || done[2].Error == "" || len(got) != 2 || !strings.HasPrefix(got[1], "PATCH /api/v1/namespaces/team/configmaps/c?") {
		t.Error(done, err, got)
	}
	if done, err = s.ApplyYAML(ctx, id, text, "default", true); err != nil || len(done) != 4 || !strings.Contains(strings.Join(sent(), ""), "dryRun=All") {
		t.Error(done, err)
	}
	if _, err := s.ApplyYAML(ctx, id, "a: [", "", false); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

// stand answers for clouds: "METHOD host/path [action]" to JSON.
type stand struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]string
	sent   []string
	token  string // of the last call to a cluster
}

func (f *stand) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	key := r.Method + " " + r.URL.Host + r.URL.Path
	if a := r.Header.Get("X-Amz-Target"); a != "" {
		key += " " + a[strings.LastIndex(a, ".")+1:]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, key+"?"+r.URL.RawQuery+" "+string(body))
	res := &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Request: r}
	out, ok := f.routes[key]
	if strings.HasPrefix(r.URL.Host, "ec2.") {
		out, ok = `<R><regionInfo><item><regionName>eu-central-1</regionName></item><item><regionName>eu-west-1</regionName></item></regionInfo></R>`, true
	}
	if !ok {
		if !strings.Contains(r.URL.Host, "eu-west-1") {
			f.t.Errorf("nothing was expected of %s", key)
		}
		res.StatusCode, res.Status, out = 400, "400 Bad Request", `{"message":"no"}`
	}
	res.Body = io.NopCloser(strings.NewReader(out))
	return res, nil
}

func googleKey(t *testing.T) string {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "proj", "client_email": "a@b.c", "token_uri": "https://oauth2.googleapis.com/token", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	return string(raw)
}

func TestClouds(t *testing.T) {
	ca, _, _, _ := pki(t)
	ca = base64.StdEncoding.EncodeToString([]byte(ca))
	conf, _ := cluster(t)
	aks := "/subscriptions/sub/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c3"
	f := &stand{t: t, routes: map[string]string{
		"POST oauth2.googleapis.com/token":                                                                `{"access_token":"gtok","expires_in":3600}`,
		"POST login.microsoftonline.com/ten/oauth2/v2.0/token":                                            `{"access_token":"atok","expires_in":3600}`,
		"GET eks.eu-central-1.amazonaws.com/clusters":                                                     `{"clusters":["c1"]}`,
		"GET eks.eu-central-1.amazonaws.com/clusters/c1":                                                  `{"cluster":{"endpoint":"https://x.eks.amazonaws.com","version":"1.34","status":"ACTIVE","certificateAuthority":{"data":"` + ca + `"}}}`,
		"GET container.googleapis.com/v1/projects/proj/locations/-/clusters":                              `{"clusters":[{"name":"c2","location":"europe-west3","endpoint":"1.2.3.4","status":"RUNNING","currentMasterVersion":"1.34.1-gke.1","masterAuth":{"clusterCaCertificate":"` + ca + `"}}]}`,
		"GET management.azure.com/subscriptions/sub/providers/Microsoft.ContainerService/managedClusters": `{"value":[{"id":"` + aks + `","name":"c3","location":"westeurope","properties":{"fqdn":"c3.azmk8s.io","kubernetesVersion":"1.34.0","provisioningState":"Succeeded","powerState":{"code":"Running"}}}]}`,
		"POST management.azure.com" + aks + "/listClusterUserCredential":                                  `{"kubeconfigs":[{"value":"` + base64.StdEncoding.EncodeToString([]byte(strings.Replace(conf, "{token: tok}", "{exec: {command: kubelogin}}", 1))) + `"}]}`,
		"POST management.azure.com" + aks + "/listClusterAdminCredential":                                 `{"kubeconfigs":[{"value":"` + base64.StdEncoding.EncodeToString([]byte(conf)) + `"}]}`,
		"GET run.googleapis.com/apis/serving.knative.dev/v1/namespaces/proj/services":                     `{"items":[{"metadata":{"name":"api","labels":{"cloud.googleapis.com/location":"europe-west3"}},"spec":{"template":{"metadata":{"annotations":{"autoscaling.knative.dev/maxScale":"5"}},"spec":{"containers":[{"image":"img:1"}]}}},"status":{"url":"https://api.run.app","conditions":[{"type":"Ready","status":"True"}]}}]}`,
		"GET run.googleapis.com/v2/projects/proj/locations/europe-west3/services/api":                     `{"etag":"e1","template":{"revision":"api-1","containers":[{"image":"img:1"}],"scaling":{"maxInstanceCount":5}}}`,
		"PATCH run.googleapis.com/v2/projects/proj/locations/europe-west3/services/api":                   `{}`,
		"DELETE run.googleapis.com/v2/projects/proj/locations/europe-west3/services/api":                  `{}`,
		"POST run.googleapis.com/v2/projects/proj/locations/europe-west3/services":                        `{}`,
		"POST ecs.eu-central-1.amazonaws.com/ ListClusters":                                               `{"clusterArns":["arn:aws:ecs:eu-central-1:1:cluster/main"]}`,
		"POST ecs.eu-central-1.amazonaws.com/ ListServices":                                               `{"serviceArns":["arn:x/shop"]}`,
		"POST ecs.eu-central-1.amazonaws.com/ DescribeServices":                                           `{"services":[{"serviceName":"shop","status":"ACTIVE","taskDefinition":"shop:7","desiredCount":2,"runningCount":1,"events":[{"message":"starting"}]}]}`,
		"POST ecs.eu-central-1.amazonaws.com/ DescribeTaskDefinition":                                     `{"taskDefinition":{"family":"shop","revision":7,"status":"ACTIVE","cpu":"256","containerDefinitions":[{"name":"web","image":"shop:1","essential":true}]}}`,
		"POST ecs.eu-central-1.amazonaws.com/ RegisterTaskDefinition":                                     `{"taskDefinition":{"taskDefinitionArn":"shop:8"}}`,
		"POST ecs.eu-central-1.amazonaws.com/ UpdateService":                                              `{}`,
		"POST ecs.eu-central-1.amazonaws.com/ DeleteService":                                              `{}`,
		"POST api.ecr.eu-central-1.amazonaws.com/ GetAuthorizationToken":                                  `{"authorizationData":[{"authorizationToken":"` + base64.StdEncoding.EncodeToString([]byte("AWS:pw")) + `","proxyEndpoint":"https://123456789012.dkr.ecr.eu-central-1.amazonaws.com"}]}`,
	}}
	s := open(t, accounts{{Name: "a", Kind: imports.AWS, Region: "eu-central-1", ID: "AKIA", Secret: "s"}, {Name: "g", Kind: imports.Google, Secret: googleKey(t)}, {Name: "z", Kind: imports.Azure, ID: "cid", Tenant: "ten", Project: "sub", Secret: "s"}})
	s.Transport = f
	sent := func(what string) string {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := ""
		for _, x := range f.sent {
			if strings.Contains(x, what) {
				out += x + "\n"
			}
		}
		f.sent = nil
		return out
	}
	cs, errs := s.Clusters(t.Context(), false)
	if len(cs) != 3 || len(errs) != 0 {
		t.Fatal(cs, errs)
	}
	for i, want := range []string{"EKS", "GKE", "AKS"} {
		k, err := s.Cluster(t.Context(), cs[i].ID)
		if cs[i].Cloud != want || err != nil || k == nil {
			t.Error(cs[i], err)
		}
	}
	if _, err := s.Overview(t.Context(), cs[2].ID); err != nil {
		t.Error(err)
	}
	if _, err := s.Cluster(t.Context(), "cloud-x"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}

	apps, errs := s.Apps(t.Context(), false)
	if len(apps) != 2 || len(errs) != 0 {
		t.Fatal(apps, errs)
	}
	run, ecs := apps[0], apps[1]
	if run.Max != 5 || run.State != "ready" || run.URL == "" || ecs.State != "changing" || ecs.Why != "starting" || ecs.Containers[0].Image != "shop:1" {
		t.Error(run, ecs)
	}
	sent("")
	one, nine := 1, 9
	if err := s.ChangeApp(t.Context(), run.ID, AppChange{Min: &one, Image: "img:2"}); err != nil {
		t.Error(err)
	}
	if got := sent("PATCH"); !strings.Contains(got, `"image":"img:2"`) || !strings.Contains(got, `"minInstanceCount":1`) || !strings.Contains(got, `"maxInstanceCount":5`) || strings.Contains(got, "api-1") || !strings.Contains(got, `"etag":"e1"`) {
		t.Error(got)
	}
	if err := s.ChangeApp(t.Context(), run.ID, AppChange{Min: &nine}); !errors.Is(err, imports.ErrInvalid) && !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	sent("")
	if err := s.ChangeApp(t.Context(), ecs.ID, AppChange{Want: &nine, Image: "shop:2"}); err != nil {
		t.Error(err)
	}
	f.mu.Lock()
	all := strings.Join(f.sent, "\n")
	f.mu.Unlock()
	if !strings.Contains(all, `"image":"shop:2"`) || strings.Contains(all, `"revision":7`) || !strings.Contains(all, `"desiredCount":9`) || !strings.Contains(all, `"taskDefinition":"shop:8"`) {
		t.Error(all)
	}
	if err := s.CreateApp(t.Context(), NewApp{Account: "g", Region: "europe-west3", Name: "new", Image: "nginx", Port: 80, Max: 3, Public: true}); err != nil || !strings.Contains(sent("serviceId=new"), `"invokerIamDisabled":true`) {
		t.Error(err)
	}
	if err := s.CreateApp(t.Context(), NewApp{Account: "a", Region: "europe-west3", Name: "new", Image: "nginx", Port: 80, Max: 3}); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	for _, a := range []App{run, ecs} {
		if err := s.DeleteApp(t.Context(), a.ID); err != nil {
			t.Error(err)
		}
	}
	if got := sent("Delete"); !strings.Contains(got, `"force":true`) {
		t.Error(got)
	}

	if u, p := s.Login(t.Context(), "123456789012.dkr.ecr.eu-central-1.amazonaws.com/x:1"); u != "AWS" || p != "pw" {
		t.Error(u, p)
	}
	if u, p := s.Login(t.Context(), "europe-docker.pkg.dev/proj/x:1"); u != "oauth2accesstoken" || p != "gtok" {
		t.Error(u, p)
	}
	if u, _ := s.Login(t.Context(), "docker.io/library/nginx"); u != "" {
		t.Error(u)
	}
}

func TestRegistrySignIn(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg"`)
			w.WriteHeader(401)
		}
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "me" || p != "pw" || r.URL.Query().Get("service") != "reg" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `{"token":"good"}`)
	})
	s := open(t, nil)
	s.Transport = srv.Client().Transport
	if err := s.PutRegistry(t.Context(), Registry{host, "me", "no"}); !errors.Is(err, ErrBusy) {
		t.Error(err)
	}
	if err := s.PutRegistry(t.Context(), Registry{"https://" + host + "/", "me", "pw"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Registries(); len(got) != 1 || got[0] != (Registry{Host: host, User: "me"}) {
		t.Error(got)
	}
	if u, p := s.Login(t.Context(), host+"/app:1"); u != "me" || p != "pw" {
		t.Error(u, p)
	}
	if raw, err := os.ReadFile(s.at); err != nil || bytes.Contains(raw, []byte("pw")) {
		t.Error("the secret is readable", err)
	}
	if registry("") != hub || registry("https://index.docker.io/v1/") != hub {
		t.Error("Docker Hub")
	}
	if err := s.DeleteRegistry(host); err != nil || len(s.Registries()) != 0 {
		t.Error(err)
	}
}
