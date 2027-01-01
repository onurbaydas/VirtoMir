package hypervisors

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"gopkg.in/yaml.v3"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// KubeVirt: virtual machines that are objects of a Kubernetes cluster. VirtoMir talks to the
// cluster's API with a kubeconfig: the one of this host's own Kubernetes (k3s, RKE2, kubeadm), or
// one an admin pasted. A machine's ID is "namespace:name".

type kubeVirt struct {
	noSnapshots
	pasted string
	sys    system

	mu  sync.Mutex
	c   *kubeClient
	src string // the file c was made from
	mod time.Time
}

func newKubeVirt(kubeconfig string, sys system) *kubeVirt {
	return &kubeVirt{pasted: kubeconfig, sys: sys}
}

type kubeClient struct {
	server, token string
	http          *http.Client
	ws            *http.Client // without a timeout
}

type kubeError struct {
	code int
	msg  string
}

func (e kubeError) Error() string { return "Kubernetes: " + e.msg }
func (e kubeError) Is(target error) bool {
	switch e.code {
	case http.StatusNotFound:
		return target == ErrNotFound
	case http.StatusConflict:
		return target == ErrBusy
	case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusForbidden:
		return target == ErrBusy
	}
	return false
}

// parseKubeconfig reads the current context. read opens the files it names, which only one that
// lies on this host may do; one that came through the API could read any file as root: nil.
func parseKubeconfig(raw []byte, read func(string) ([]byte, error)) (*kubeClient, error) {
	var k struct {
		Current  string `yaml:"current-context"`
		Contexts []struct {
			Name    string
			Context struct{ Cluster, User string }
		}
		Clusters []struct {
			Name    string
			Cluster struct {
				Server   string
				CA       string `yaml:"certificate-authority"`
				CAData   string `yaml:"certificate-authority-data"`
				Insecure bool   `yaml:"insecure-skip-tls-verify"`
				TLSName  string `yaml:"tls-server-name"`
			}
		}
		Users []struct {
			Name string
			User struct {
				Cert     string `yaml:"client-certificate"`
				CertData string `yaml:"client-certificate-data"`
				Key      string `yaml:"client-key"`
				KeyData  string `yaml:"client-key-data"`
				Token    string
				Exec     any
			}
		}
	}
	if err := yaml.Unmarshal(raw, &k); err != nil {
		return nil, invalidf("this is not a kubeconfig")
	}
	cluster, user := "", ""
	for _, c := range k.Contexts {
		if c.Name == k.Current || len(k.Contexts) == 1 {
			cluster, user = c.Context.Cluster, c.Context.User
		}
	}
	data := func(inline, file string) ([]byte, error) {
		if inline != "" {
			return base64.StdEncoding.DecodeString(inline)
		}
		if file == "" {
			return nil, nil
		}
		if read == nil {
			return nil, invalidf("the kubeconfig names files (%s): use one with the certificates inside (kubectl config view --raw --flatten)", file)
		}
		return read(file)
	}
	server := ""
	c := &kubeClient{}
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	for _, cl := range k.Clusters {
		if cl.Name != cluster {
			continue
		}
		server = strings.TrimRight(cl.Cluster.Server, "/")
		conf.InsecureSkipVerify, conf.ServerName = cl.Cluster.Insecure, cl.Cluster.TLSName //nolint:gosec // what the kubeconfig says
		ca, err := data(cl.Cluster.CAData, cl.Cluster.CA)
		if err != nil {
			return nil, err
		}
		if ca != nil {
			conf.RootCAs = x509.NewCertPool()
			if !conf.RootCAs.AppendCertsFromPEM(ca) {
				return nil, invalidf("the kubeconfig's certificate authority is not readable")
			}
		}
	}
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || webaddr.Base(server) != nil {
		return nil, invalidf("the kubeconfig has no current cluster with an https address")
	}
	c.server = server
	for _, us := range k.Users {
		if us.Name != user {
			continue
		}
		if us.User.Exec != nil {
			return nil, invalidf("the kubeconfig signs in with a program (exec); use one with a token or a certificate")
		}
		c.token = us.User.Token
		cert, err := data(us.User.CertData, us.User.Cert)
		if err != nil {
			return nil, err
		}
		key, err := data(us.User.KeyData, us.User.Key)
		if err != nil {
			return nil, err
		}
		if cert != nil {
			pair, err := tls.X509KeyPair(cert, key)
			if err != nil {
				return nil, invalidf("the kubeconfig's client certificate is not usable")
			}
			conf.Certificates = []tls.Certificate{pair}
		}
	}
	c.dialWith(conf)
	return c, nil
}

func (c *kubeClient) dialWith(conf *tls.Config) {
	same := func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &http.Client{Timeout: 30 * time.Second, CheckRedirect: same, Transport: &http.Transport{TLSClientConfig: conf, Proxy: nil, TLSHandshakeTimeout: 5 * time.Second,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}}
	c.ws = &http.Client{CheckRedirect: same, Transport: &http.Transport{TLSClientConfig: conf.Clone(), Proxy: nil, TLSHandshakeTimeout: 5 * time.Second}}
}

func (h *kubeVirt) client() (*kubeClient, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pasted != "" {
		if h.c == nil {
			c, err := parseKubeconfig([]byte(h.pasted), nil)
			if err != nil {
				return nil, err
			}
			h.c = c
		}
		return h.c, nil
	}
	for _, p := range h.sys.kubeconfigs {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if h.c != nil && h.src == p && fi.ModTime().Equal(h.mod) {
			return h.c, nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		c, err := parseKubeconfig(raw, os.ReadFile)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		h.c, h.src, h.mod = c, p, fi.ModTime()
		return c, nil
	}
	return nil, fs404
}

var fs404 = refusedf("no Kubernetes cluster is set up")

func (c *kubeClient) call(ctx context.Context, method, path string, in, out any) error {
	return c.callAs(ctx, method, path, "application/json", in, out)
}

func (c *kubeClient) callAs(ctx context.Context, method, path, kind string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", kind)
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("the Kubernetes cluster does not answer: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var s struct{ Message string }
		_ = json.Unmarshal(raw, &s)
		if s.Message == "" {
			s.Message = strings.TrimSpace(string(raw[:min(len(raw), 200)]))
		}
		if s.Message == "" {
			s.Message = res.Status
		}
		return kubeError{res.StatusCode, s.Message}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (h *kubeVirt) Info(ctx context.Context) Info {
	in := Info{ID: KubeVirt, Kind: KubeVirt, Name: kindNames[KubeVirt], State: "missing", Message: "No Kubernetes cluster on this host. Paste the kubeconfig of the one that runs KubeVirt."}
	c, err := h.client()
	if errors.Is(err, fs404) && err == fs404 {
		return in
	}
	in.State = "stopped"
	if err != nil {
		in.Message = err.Error()
		return in
	}
	in.Address = strings.TrimPrefix(c.server, "https://")
	var list struct {
		Items []struct {
			Status struct {
				Phase   string `json:"phase"`
				Version string `json:"observedKubeVirtVersion"`
			} `json:"status"`
		} `json:"items"`
	}
	err = c.call(ctx, http.MethodGet, "/apis/kubevirt.io/v1/kubevirts", nil, &list)
	var ke kubeError
	switch {
	case errors.As(err, &ke) && ke.code == http.StatusForbidden:
		in.State, in.Message = "running", "" // it may see machines without seeing how KubeVirt is installed
	case errors.Is(err, ErrNotFound) || err == nil && len(list.Items) == 0:
		in.State, in.Message = "missing", "KubeVirt is not installed in this cluster (kubevirt.io/user-guide/cluster_admin/installation)."
	case err != nil:
		in.Message = err.Error()
	default:
		in.State, in.Message, in.Version = "running", "", strings.TrimPrefix(list.Items[0].Status.Version, "v")
	}
	return in
}

type kubeVM struct {
	Metadata struct {
		Name, Namespace string
		Created         time.Time         `json:"creationTimestamp"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		RunStrategy string `json:"runStrategy"`
		Running     *bool  `json:"running"`
		Template    struct {
			Spec kubeVMISpec `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Printable string `json:"printableStatus"`
	} `json:"status"`
}

type kubeVMISpec struct {
	Domain struct {
		CPU struct {
			Cores, Sockets, Threads int
		} `json:"cpu"`
		Memory struct {
			Guest string `json:"guest"`
		} `json:"memory"`
		Resources struct {
			Requests map[string]string `json:"requests"`
		} `json:"resources"`
		Devices struct {
			Disks []struct{ Name string } `json:"disks"`
		} `json:"devices"`
	} `json:"domain"`
	Networks []struct {
		Name   string         `json:"name"`
		Multus map[string]any `json:"multus"`
	} `json:"networks"`
	Volumes []map[string]json.RawMessage `json:"volumes"`
}

type kubeVMI struct {
	Metadata struct{ Name, Namespace string } `json:"metadata"`
	Status   struct {
		Interfaces []struct {
			Name        string   `json:"name"`
			MAC         string   `json:"mac"`
			IP          string   `json:"ipAddress"`
			IPAddresses []string `json:"ipAddresses"`
		} `json:"interfaces"`
	} `json:"status"`
}

func (v kubeVM) machine(i kubeVMI) Machine {
	m := Machine{Hypervisor: KubeVirt, ID: v.Metadata.Namespace + ":" + v.Metadata.Name, Name: v.Metadata.Name, Type: "vm", Group: v.Metadata.Namespace,
		Created: v.Metadata.Created, State: "unknown", Addresses: []string{}, Image: v.Metadata.Annotations["virtomir.io/image"]}
	switch v.Status.Printable {
	case "Running", "Migrating":
		m.State = "running"
	case "Paused":
		m.State = "paused"
	case "Stopped", "":
		m.State = "stopped"
	case "Starting", "Provisioning", "WaitingForVolumeBinding", "Stopping", "Terminating":
		m.State = "starting"
	case "CrashLoopBackOff", "ErrorUnschedulable", "ErrImagePull", "ImagePullBackOff", "ErrorPvcNotFound", "DataVolumeError":
		m.State = "failed"
	}
	d := v.Spec.Template.Spec.Domain
	m.VCPUs = max(d.CPU.Cores, 1) * max(d.CPU.Sockets, 1) * max(d.CPU.Threads, 1)
	mem := d.Memory.Guest
	if mem == "" {
		mem = d.Resources.Requests["memory"]
	}
	m.MemoryMiB = kubeQuantity(mem) >> 20
	m.Autostart = v.Spec.RunStrategy == "Always" || v.Spec.Running != nil && *v.Spec.Running
	for _, n := range i.Status.Interfaces {
		if len(n.IPAddresses) > 0 {
			m.Addresses = append(m.Addresses, n.IPAddresses...)
		} else if n.IP != "" {
			m.Addresses = append(m.Addresses, n.IP)
		}
	}
	return m
}

// kubeQuantity reads "2Gi", "512M", "1073741824".
func kubeQuantity(s string) int64 {
	i := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	unit := ""
	if i >= 0 {
		s, unit = s[:i], s[i:]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	mult, ok := map[string]int64{"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40}[unit]
	if err != nil || !ok {
		return 0
	}
	return n * mult
}

func (h *kubeVirt) Machines(ctx context.Context) ([]Machine, error) {
	c, err := h.client()
	if err != nil {
		return nil, err
	}
	var vms struct{ Items []kubeVM }
	if err := c.call(ctx, http.MethodGet, "/apis/kubevirt.io/v1/virtualmachines", nil, &vms); err != nil {
		return nil, err
	}
	var is struct{ Items []kubeVMI }
	if err := c.call(ctx, http.MethodGet, "/apis/kubevirt.io/v1/virtualmachineinstances", nil, &is); err != nil {
		return nil, err
	}
	live := map[string]kubeVMI{}
	for _, i := range is.Items {
		live[i.Metadata.Namespace+":"+i.Metadata.Name] = i
	}
	out := make([]Machine, len(vms.Items))
	for i, v := range vms.Items {
		out[i] = v.machine(live[v.Metadata.Namespace+":"+v.Metadata.Name])
	}
	return out, nil
}

func kubePath(api, kind, id, more string) (string, error) {
	ns, name, ok := strings.Cut(id, ":")
	if !ok || ns == "" || name == "" {
		return "", fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	return "/apis/" + api + "/v1/namespaces/" + url.PathEscape(ns) + "/" + kind + "/" + url.PathEscape(name) + more, nil
}

func (h *kubeVirt) Machine(ctx context.Context, id string) (Detail, error) {
	c, err := h.client()
	if err != nil {
		return Detail{}, err
	}
	p, err := kubePath("kubevirt.io", "virtualmachines", id, "")
	if err != nil {
		return Detail{}, err
	}
	var raw map[string]any
	if err := c.call(ctx, http.MethodGet, p, nil, &raw); err != nil {
		return Detail{}, err
	}
	var v kubeVM
	b, _ := json.Marshal(raw)
	if err := json.Unmarshal(b, &v); err != nil {
		return Detail{}, err
	}
	var i kubeVMI
	pi, _ := kubePath("kubevirt.io", "virtualmachineinstances", id, "")
	if err := c.call(ctx, http.MethodGet, pi, nil, &i); err != nil && !errors.Is(err, ErrNotFound) {
		return Detail{}, err
	}
	m := v.machine(i)
	d := Detail{Machine: m, Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, Actions: actionsFor(m.State, true), Console: m.State == "running"}
	for _, vol := range v.Spec.Template.Spec.Volumes {
		var name string
		_ = json.Unmarshal(vol["name"], &name)
		for kind, val := range vol {
			var src struct{ Name, ClaimName, Image string }
			if kind != "name" {
				_ = json.Unmarshal(val, &src)
				d.Disks = append(d.Disks, Disk{Name: name, Source: strings.TrimSpace(kind + " " + src.Name + src.ClaimName + src.Image)})
			}
		}
	}
	macs := map[string]string{}
	for _, n := range i.Status.Interfaces {
		macs[n.Name] = n.MAC
	}
	for _, n := range v.Spec.Template.Spec.Networks {
		nic := NIC{Name: n.Name, Network: "pod network", MAC: macs[n.Name]}
		if s, ok := n.Multus["networkName"].(string); ok {
			nic.Network = s
		}
		d.NICs = append(d.NICs, nic)
	}
	if md, ok := raw["metadata"].(map[string]any); ok {
		delete(md, "managedFields")
	}
	y, err := yaml.Marshal(raw)
	d.Definition = string(y)
	return d, err
}

// kubeImages are the container disks the KubeVirt project publishes.
var kubeImages = []Choice{
	{Value: "quay.io/containerdisks/debian:13", Label: "Debian 13"}, {Value: "quay.io/containerdisks/ubuntu:24.04", Label: "Ubuntu 24.04 LTS"},
	{Value: "quay.io/containerdisks/fedora:43", Label: "Fedora 43"}, {Value: "quay.io/containerdisks/centos-stream:10", Label: "CentOS Stream 10"},
	{Value: "quay.io/containerdisks/opensuse-tumbleweed:1.0.0", Label: "openSUSE Tumbleweed"},
}

func (h *kubeVirt) Options(ctx context.Context) (Options, error) {
	c, err := h.client()
	if err != nil {
		return Options{}, err
	}
	o := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}, Images: kubeImages, SSHKey: true, Autostart: true}
	var ns struct {
		Items []struct {
			Metadata struct{ Name string } `json:"metadata"`
		}
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/namespaces", nil, &ns); err != nil {
		return o, err
	}
	for _, n := range ns.Items {
		if n := n.Metadata.Name; !strings.HasPrefix(n, "kube-") && n != "kubevirt" && n != "cdi" {
			o.Groups = append(o.Groups, Choice{Value: n, Label: n})
		}
	}
	var sc struct {
		Items []struct {
			Metadata struct {
				Name        string
				Annotations map[string]string
			} `json:"metadata"`
		}
	}
	if err := c.call(ctx, http.MethodGet, "/apis/storage.k8s.io/v1/storageclasses", nil, &sc); err != nil {
		return o, err
	}
	for _, s := range sc.Items {
		ch := Choice{Value: s.Metadata.Name, Label: s.Metadata.Name}
		if s.Metadata.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" {
			o.Storages = append([]Choice{ch}, o.Storages...)
		} else {
			o.Storages = append(o.Storages, ch)
		}
	}
	err = c.call(ctx, http.MethodGet, "/apis/cdi.kubevirt.io/v1beta1", nil, nil)
	switch {
	case errors.Is(err, ErrNotFound):
		// Without it a machine could only run from the image itself and forget everything.
		o.Missing = "the cluster has no Containerized Data Importer (CDI), which gives machines their disks"
	case err != nil:
		return o, err
	case len(o.Storages) == 0:
		o.Missing = "the cluster has no storage class for the disks"
	}
	return o, nil
}

func (h *kubeVirt) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(o, 0, 0); err != nil {
		return "", err
	}
	c, err := h.client()
	if err != nil {
		return "", err
	}
	run := "Halted"
	if s.Start {
		run = "Manual"
	}
	if s.Autostart {
		run = "Always"
		if !s.Start {
			return "", invalidf("KubeVirt starts a machine that is always to run at once; choose to start it, or not to start it by itself")
		}
	}
	disk := s.Name + "-root"
	volumes := []any{map[string]any{"name": "root", "dataVolume": map[string]any{"name": disk}}}
	disks := []any{map[string]any{"name": "root", "disk": map[string]any{"bus": "virtio"}}}
	if s.SSHKey != "" {
		key, _ := json.Marshal(s.SSHKey)
		volumes = append(volumes, map[string]any{"name": "cloudinit", "cloudInitNoCloud": map[string]any{"userData": "#cloud-config\nssh_authorized_keys:\n  - " + string(key) + "\n"}})
		disks = append(disks, map[string]any{"name": "cloudinit", "disk": map[string]any{"bus": "virtio"}})
	}
	vm := map[string]any{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine",
		"metadata": map[string]any{"name": s.Name, "namespace": s.Group, "annotations": map[string]string{"virtomir.io/image": s.Image}},
		"spec": map[string]any{
			"runStrategy": run,
			"dataVolumeTemplates": []any{map[string]any{"metadata": map[string]any{"name": disk}, "spec": map[string]any{
				"source": map[string]any{"registry": map[string]any{"url": "docker://" + s.Image}},
				"storage": map[string]any{"storageClassName": s.Storage, "resources": map[string]any{"requests": map[string]any{
					"storage": fmt.Sprintf("%dGi", max(s.DiskGiB, 10))}}}}}},
			"template": map[string]any{"metadata": map[string]any{"labels": map[string]string{"kubevirt.io/domain": s.Name}}, "spec": map[string]any{
				"domain": map[string]any{"cpu": map[string]any{"cores": s.VCPUs}, "memory": map[string]any{"guest": fmt.Sprintf("%dMi", s.MemoryMiB)},
					"devices": map[string]any{"disks": disks, "interfaces": []any{map[string]any{"name": "default", "masquerade": map[string]any{}}}, "rng": map[string]any{}}},
				"networks": []any{map[string]any{"name": "default", "pod": map[string]any{}}},
				"volumes":  volumes}},
		},
	}
	report("Creating " + s.Name + "…")
	if err := c.call(ctx, http.MethodPost, "/apis/kubevirt.io/v1/namespaces/"+url.PathEscape(s.Group)+"/virtualmachines", vm, nil); err != nil {
		return "", err
	}
	id := s.Group + ":" + s.Name
	if run == "Manual" {
		report("Starting it…")
		if err := h.Action(ctx, id, "start"); err != nil {
			return id, fmt.Errorf("the machine was created but does not start: %w", err)
		}
	}
	return id, nil
}

func (h *kubeVirt) Action(ctx context.Context, id, action string) error {
	c, err := h.client()
	if err != nil {
		return err
	}
	kind, verb, body := "virtualmachines", "", map[string]any{}
	switch action {
	case "start":
		verb = "start"
	case "shutdown":
		verb = "stop"
	case "poweroff":
		verb, body["gracePeriod"] = "stop", 0
	case "reboot":
		verb = "restart"
	case "pause":
		kind, verb = "virtualmachineinstances", "pause"
	case "resume":
		kind, verb = "virtualmachineinstances", "unpause"
	default:
		return invalidf("no such action")
	}
	p, err := kubePath("subresources.kubevirt.io", kind, id, "/"+verb)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPut, p, body, nil)
}

// Delete removes the machine; its disk was made from its template and goes with it.
func (h *kubeVirt) Delete(ctx context.Context, id string) error {
	d, err := h.Machine(ctx, id)
	if err != nil {
		return err
	}
	if d.State == "running" || d.State == "paused" {
		return refusedf("%s is running; stop it first", d.Name)
	}
	c, err := h.client()
	if err != nil {
		return err
	}
	p, err := kubePath("kubevirt.io", "virtualmachines", id, "")
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, p, nil, nil)
}

func (h *kubeVirt) Console(ctx context.Context, id string) (engines.Terminal, error) {
	c, err := h.client()
	if err != nil {
		return nil, err
	}
	p, err := kubePath("subresources.kubevirt.io", "virtualmachineinstances", id, "/console")
	if err != nil {
		return nil, err
	}
	hdr := http.Header{}
	if c.token != "" {
		hdr.Set("Authorization", "Bearer "+c.token)
	}
	ws, _, err := websocket.Dial(ctx, c.server+p, &websocket.DialOptions{HTTPClient: c.ws, HTTPHeader: hdr, Subprotocols: []string{"plain.kubevirt.io"}})
	if err != nil {
		return nil, fmt.Errorf("open the console: %w", err)
	}
	ws.SetReadLimit(-1)
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	return &pipeTerminal{Reader: conn, Writer: conn, close: func() { _ = conn.Close() }}, nil
}
