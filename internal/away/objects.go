package away

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
)

// Node of a cluster.
type Node struct {
	Name    string `json:"name"`
	Ready   bool   `json:"ready"`
	Version string `json:"version"`
	CPUs    string `json:"cpus"`
	Memory  string `json:"memory"`
	System  string `json:"system"`
	// Closed: no new pods are put there.
	Closed bool `json:"closed,omitempty"`
}

// Overview of a cluster.
type Overview struct {
	Name       string   `json:"name"`
	Address    string   `json:"address"`
	Version    string   `json:"version"`
	Nodes      []Node   `json:"nodes"`
	Namespaces []string `json:"namespaces"`
	// Hidden: what this sign-in may not see.
	Hidden []string `json:"hidden"`
}

// ContainerOf a workload or pod.
type ContainerOf struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

// Workload is a deployment, stateful set or daemon set.
type Workload struct {
	Kind       string        `json:"kind"` // deployments, statefulsets, daemonsets
	Namespace  string        `json:"namespace"`
	Name       string        `json:"name"`
	Want       int           `json:"want"`
	Ready      int           `json:"ready"`
	Containers []ContainerOf `json:"containers"`
	Created    time.Time     `json:"created"`
	// System: it belongs to the cluster itself.
	System bool `json:"system,omitempty"`
}

// Pod is where containers run.
type Pod struct {
	Namespace  string        `json:"namespace"`
	Name       string        `json:"name"`
	State      string        `json:"state"` // as kubectl shows it
	OK         bool          `json:"ok"`
	Ready      int           `json:"ready"`
	Restarts   int           `json:"restarts"`
	Node       string        `json:"node"`
	Address    string        `json:"address"`
	Containers []ContainerOf `json:"containers"`
	Created    time.Time     `json:"created"`
	System     bool          `json:"system,omitempty"`
	// Why it does not run, when the cluster says.
	Why string `json:"why,omitempty"`
}

// Entry is a service or ingress: how something is reached.
type Entry struct {
	Kind      string   `json:"kind"` // services, ingresses
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Addresses []string `json:"addresses"`
	Ports     []string `json:"ports"`
	System    bool     `json:"system,omitempty"`
}

// Event is something the cluster warns of.
type Event struct {
	Namespace string    `json:"namespace"`
	About     string    `json:"about"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
	Count     int       `json:"count"`
	At        time.Time `json:"at"`
}

// Things are what runs in a cluster.
type Things struct {
	Workloads []Workload `json:"workloads"`
	Pods      []Pod      `json:"pods"`
	Entries   []Entry    `json:"entries"`
	Warnings  []Event    `json:"warnings"`
	Hidden    []string   `json:"hidden"`
}

var kubeName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

func checkNames(names ...string) error {
	for _, n := range names {
		if !kubeName.MatchString(n) {
			return invalidf("%q is not a name: small letters, digits and dashes", n)
		}
	}
	return nil
}

// system namespaces belong to the cluster or its cloud.
func system(ns string) bool {
	return strings.HasPrefix(ns, "kube-") || strings.HasPrefix(ns, "gke-") || strings.HasPrefix(ns, "gmp-") || slices.Contains([]string{"aks-command", "amazon-cloudwatch", "calico-system", "tigera-operator"}, ns)
}

type meta struct {
	Name, Namespace   string
	CreationTimestamp time.Time
}

// ask reads several lists at once. What the sign-in may not see is named, not an error.
func (s *Service) ask(ctx context.Context, id string, k *hypervisors.Kube, want map[string]struct {
	path string
	into any
}) ([]string, error) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	hidden, errs := []string{}, []error{}
	for name, w := range want {
		wg.Go(func() {
			err := k.Call(ctx, http.MethodGet, w.path, nil, w.into)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
			case hypervisors.Unauthorized(err):
				errs = append(errs, err)
			case errors.Is(err, ErrBusy), errors.Is(err, ErrNotFound):
				hidden = append(hidden, name)
			default:
				errs = append(errs, err)
			}
		})
	}
	wg.Wait()
	slices.Sort(hidden)
	if len(errs) > 0 {
		return hidden, s.signInHint(id, errs[0])
	}
	return hidden, nil
}

type wants = map[string]struct {
	path string
	into any
}

// Overview of a cluster.
func (s *Service) Overview(ctx context.Context, id string) (Overview, error) {
	o := Overview{Name: s.Name(id), Nodes: []Node{}, Namespaces: []string{}}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return o, err
	}
	o.Address = k.Address()
	var version struct{ GitVersion string }
	var spaces struct{ Items []struct{ Metadata meta } }
	var nodes struct {
		Items []struct {
			Metadata meta
			Spec     struct{ Unschedulable bool }
			Status   struct {
				Conditions []struct{ Type, Status string }
				Capacity   map[string]string
				NodeInfo   struct{ KubeletVersion, OsImage string }
			}
		}
	}
	o.Hidden, err = s.ask(ctx, id, k, wants{"version": {"/version", &version}, "namespaces": {"/api/v1/namespaces", &spaces}, "nodes": {"/api/v1/nodes", &nodes}})
	if err != nil {
		return o, err
	}
	o.Version = strings.TrimPrefix(version.GitVersion, "v")
	for _, n := range spaces.Items {
		o.Namespaces = append(o.Namespaces, n.Metadata.Name)
	}
	for _, n := range nodes.Items {
		x := Node{Name: n.Metadata.Name, Version: strings.TrimPrefix(n.Status.NodeInfo.KubeletVersion, "v"), CPUs: n.Status.Capacity["cpu"], Memory: n.Status.Capacity["memory"], System: n.Status.NodeInfo.OsImage, Closed: n.Spec.Unschedulable}
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" {
				x.Ready = c.Status == "True"
			}
		}
		o.Nodes = append(o.Nodes, x)
	}
	return o, nil
}

type podSpec struct {
	Containers []struct{ Name, Image string }
	NodeName   string
}

func (p podSpec) containers() []ContainerOf {
	out := []ContainerOf{}
	for _, c := range p.Containers {
		out = append(out, ContainerOf{c.Name, c.Image})
	}
	return out
}

// Things of a namespace, or of all of them (ns "").
func (s *Service) Things(ctx context.Context, id, ns string) (Things, error) {
	t := Things{Workloads: []Workload{}, Pods: []Pod{}, Entries: []Entry{}, Warnings: []Event{}}
	in := ""
	if ns != "" {
		if err := checkNames(ns); err != nil {
			return t, err
		}
		in = "namespaces/" + ns + "/"
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return t, err
	}
	type workloads struct {
		Items []struct {
			Metadata meta
			Spec     struct {
				Replicas *int
				Template struct{ Spec podSpec }
			}
			Status struct{ ReadyReplicas, DesiredNumberScheduled, NumberReady int }
		}
	}
	var dep, sts, ds workloads
	var pods struct {
		Items []struct {
			Metadata struct {
				meta
				DeletionTimestamp *time.Time
			}
			Spec   podSpec
			Status struct {
				Phase, Reason, Message, PodIP string
				Conditions                    []struct{ Type, Status, Message string }
				ContainerStatuses             []struct {
					Ready        bool
					RestartCount int
					State        struct {
						Waiting    *struct{ Reason, Message string }
						Terminated *struct {
							Reason, Message string
							ExitCode        int
						}
					}
				}
			}
		}
	}
	var svcs struct {
		Items []struct {
			Metadata meta
			Spec     struct {
				Type, ClusterIP string
				Ports           []struct {
					Port, NodePort int
					Protocol       string
				}
			}
			Status struct {
				LoadBalancer struct {
					Ingress []struct{ IP, Hostname string }
				}
			}
		}
	}
	var ings struct {
		Items []struct {
			Metadata meta
			Spec     struct {
				Rules []struct{ Host string }
				TLS   []struct{ Hosts []string }
			}
		}
	}
	var events struct {
		Items []struct {
			Metadata                 meta
			InvolvedObject           struct{ Kind, Name string }
			Reason, Message          string
			Count                    int
			LastTimestamp, EventTime *time.Time
		}
	}
	t.Hidden, err = s.ask(ctx, id, k, wants{
		"deployments": {"/apis/apps/v1/" + in + "deployments", &dep}, "statefulsets": {"/apis/apps/v1/" + in + "statefulsets", &sts}, "daemonsets": {"/apis/apps/v1/" + in + "daemonsets", &ds},
		"pods": {"/api/v1/" + in + "pods", &pods}, "services": {"/api/v1/" + in + "services", &svcs}, "ingresses": {"/apis/networking.k8s.io/v1/" + in + "ingresses", &ings},
		"events": {"/api/v1/" + in + "events?fieldSelector=type%3DWarning&limit=500", &events},
	})
	if err != nil {
		return t, err
	}
	for kind, l := range map[string]workloads{"deployments": dep, "statefulsets": sts, "daemonsets": ds} {
		for _, w := range l.Items {
			x := Workload{Kind: kind, Namespace: w.Metadata.Namespace, Name: w.Metadata.Name, Want: 1, Ready: w.Status.ReadyReplicas, Containers: w.Spec.Template.Spec.containers(), Created: w.Metadata.CreationTimestamp, System: system(w.Metadata.Namespace)}
			if w.Spec.Replicas != nil {
				x.Want = *w.Spec.Replicas
			}
			if kind == "daemonsets" {
				x.Want, x.Ready = w.Status.DesiredNumberScheduled, w.Status.NumberReady
			}
			t.Workloads = append(t.Workloads, x)
		}
	}
	slices.SortFunc(t.Workloads, func(a, b Workload) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	for _, p := range pods.Items {
		x := Pod{Namespace: p.Metadata.Namespace, Name: p.Metadata.Name, State: cmp.Or(p.Status.Reason, p.Status.Phase), Node: p.Spec.NodeName, Address: p.Status.PodIP, Containers: p.Spec.containers(), Created: p.Metadata.CreationTimestamp, System: system(p.Metadata.Namespace), Why: p.Status.Message}
		for _, c := range p.Status.ContainerStatuses {
			x.Restarts += c.RestartCount
			if c.Ready {
				x.Ready++
			}
			switch {
			case c.State.Waiting != nil && c.State.Waiting.Reason != "":
				x.State, x.Why = c.State.Waiting.Reason, cmp.Or(c.State.Waiting.Message, x.Why)
			case c.State.Terminated != nil && c.State.Terminated.ExitCode != 0:
				x.State = cmp.Or(c.State.Terminated.Reason, "Error")
				x.Why = cmp.Or(c.State.Terminated.Message, fmt.Sprintf("exit code %d", c.State.Terminated.ExitCode))
			}
		}
		for _, c := range p.Status.Conditions {
			if c.Type == "PodScheduled" && c.Status == "False" {
				x.Why = cmp.Or(x.Why, c.Message)
			}
		}
		x.OK = x.State == "Running" && x.Ready == len(x.Containers) || x.State == "Succeeded"
		if p.Metadata.DeletionTimestamp != nil {
			x.State, x.OK = "Terminating", true
		}
		t.Pods = append(t.Pods, x)
	}
	for _, v := range svcs.Items {
		e := Entry{Kind: "services", Namespace: v.Metadata.Namespace, Name: v.Metadata.Name, Type: v.Spec.Type, Addresses: []string{}, Ports: []string{}, System: system(v.Metadata.Namespace) || v.Metadata.Name == "kubernetes" && v.Metadata.Namespace == "default"}
		for _, i := range v.Status.LoadBalancer.Ingress {
			e.Addresses = append(e.Addresses, cmp.Or(i.Hostname, i.IP))
		}
		if len(e.Addresses) == 0 && v.Spec.ClusterIP != "" && v.Spec.ClusterIP != "None" {
			e.Addresses = append(e.Addresses, v.Spec.ClusterIP)
		}
		for _, p := range v.Spec.Ports {
			port := strconv.Itoa(p.Port)
			if p.NodePort != 0 {
				port += ":" + strconv.Itoa(p.NodePort)
			}
			if p.Protocol != "TCP" {
				port += "/" + strings.ToLower(p.Protocol)
			}
			e.Ports = append(e.Ports, port)
		}
		t.Entries = append(t.Entries, e)
	}
	for _, v := range ings.Items {
		e := Entry{Kind: "ingresses", Namespace: v.Metadata.Namespace, Name: v.Metadata.Name, Type: "Ingress", Addresses: []string{}, Ports: []string{"80"}, System: system(v.Metadata.Namespace)}
		for _, r := range v.Spec.Rules {
			e.Addresses = append(e.Addresses, cmp.Or(r.Host, "*"))
		}
		if len(v.Spec.TLS) > 0 {
			e.Ports = []string{"443"}
		}
		t.Entries = append(t.Entries, e)
	}
	for _, v := range events.Items {
		at := v.Metadata.CreationTimestamp
		for _, x := range []*time.Time{v.EventTime, v.LastTimestamp} {
			if x != nil && !x.IsZero() {
				at = *x
			}
		}
		t.Warnings = append(t.Warnings, Event{v.Metadata.Namespace, v.InvolvedObject.Kind + " " + v.InvolvedObject.Name, v.Reason, v.Message, max(v.Count, 1), at})
	}
	slices.SortFunc(t.Warnings, func(a, b Event) int { return b.At.Compare(a.At) })
	t.Warnings = t.Warnings[:min(len(t.Warnings), 50)]
	return t, nil
}

// paths of what can be changed from here.
func objectPath(ns, kind, name string) (string, error) {
	if err := checkNames(ns, name); err != nil {
		return "", err
	}
	base := map[string]string{"deployments": "/apis/apps/v1", "statefulsets": "/apis/apps/v1", "daemonsets": "/apis/apps/v1", "pods": "/api/v1", "services": "/api/v1", "ingresses": "/apis/networking.k8s.io/v1"}[kind]
	if base == "" {
		return "", missingf("VirtoMir does not change %q of a cluster", kind)
	}
	return base + "/namespaces/" + ns + "/" + kind + "/" + name, nil
}

// Change of a workload: what is nil stays.
type Change struct {
	Replicas *int   `json:"replicas,omitempty"`
	Restart  bool   `json:"restart,omitempty"`
	Image    string `json:"image,omitempty"`
	// Container that gets the image; "" when there is one only.
	Container string `json:"container,omitempty"`
}

const mostReplicas = 1000

// Apply a change to a workload.
func (s *Service) Change(ctx context.Context, id, ns, kind, name string, c Change) error {
	path, err := objectPath(ns, kind, name)
	if err != nil {
		return err
	}
	if kind != "deployments" && kind != "statefulsets" && kind != "daemonsets" {
		return invalidf("only deployments, stateful sets and daemon sets are changed like this")
	}
	if system(ns) && !c.Restart {
		return refusedf("%s belongs to the cluster itself", ns)
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case c.Replicas != nil:
		if kind == "daemonsets" {
			return invalidf("a daemon set runs once on every node")
		}
		if *c.Replicas < 0 || *c.Replicas > mostReplicas {
			return invalidf("between 0 and %d copies", mostReplicas)
		}
		err = k.Patch(ctx, path+"/scale", "merge", map[string]any{"spec": map[string]any{"replicas": *c.Replicas}}, nil)
	case c.Restart:
		err = k.Patch(ctx, path, "merge", map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]string{
			"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339)}}}}}, nil)
	case c.Image != "":
		if _, err := engines.NormalizeRef(c.Image); err != nil {
			return err
		}
		var now struct {
			Spec struct {
				Template struct{ Spec podSpec }
			}
		}
		if err := k.Call(ctx, http.MethodGet, path, nil, &now); err != nil {
			return s.signInHint(id, err)
		}
		cs := now.Spec.Template.Spec.Containers
		if c.Container == "" && len(cs) == 1 {
			c.Container = cs[0].Name
		}
		if !slices.ContainsFunc(cs, func(x struct{ Name, Image string }) bool { return x.Name == c.Container }) {
			return invalidf("choose which container gets the new image")
		}
		err = k.Patch(ctx, path, "strategic-merge", map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]string{{"name": c.Container, "image": c.Image}}}}}}, nil)
	default:
		return invalidf("nothing to change")
	}
	return s.signInHint(id, err)
}

// Remove deletes a workload with its pods, a pod (its workload makes a new one), or an entry.
func (s *Service) Remove(ctx context.Context, id, ns, kind, name string) error {
	path, err := objectPath(ns, kind, name)
	if err != nil {
		return err
	}
	if kind != "pods" && (system(ns) || ns == "default" && kind == "services" && name == "kubernetes") {
		return refusedf("%s/%s belongs to the cluster itself", ns, name)
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return err
	}
	var q string
	if kind != "pods" {
		q = "?propagationPolicy=Background"
	}
	return s.signInHint(id, k.Call(ctx, http.MethodDelete, path+q, nil, nil))
}

// Logs of a pod.
func (s *Service) Logs(ctx context.Context, id, ns, pod, container string, o engines.LogOptions, w io.Writer) error {
	path, err := objectPath(ns, "pods", pod)
	if err != nil {
		return err
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return err
	}
	q := url.Values{"tailLines": {strconv.Itoa(o.Tail)}}
	if container != "" {
		q.Set("container", container)
	}
	if o.Follow {
		q.Set("follow", "true")
	}
	if o.Timestamps {
		q.Set("timestamps", "true")
	}
	return s.signInHint(id, k.Text(ctx, path+"/log?"+q.Encode(), w))
}

// Shell in a pod's container.
func (s *Service) Shell(ctx context.Context, id, ns, pod, container string) (engines.Terminal, error) {
	path, err := objectPath(ns, "pods", pod)
	if err != nil {
		return nil, err
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return nil, err
	}
	q := url.Values{"stdin": {"true"}, "stdout": {"true"}, "tty": {"true"}, "command": {"sh", "-c", "export TERM=xterm-256color; exec $(command -v bash || echo sh)"}}
	if container != "" {
		q.Set("container", container)
	}
	return k.Exec(ctx, path+"/exec?"+q.Encode())
}

// Deploy is a new application from an image.
type Deploy struct {
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	Image     string   `json:"image"`
	Replicas  int      `json:"replicas"`
	Port      int      `json:"port"` // it listens on; 0: none
	Env       []string `json:"env"`
	// Reach: "" inside the cluster, node (a port of every node) or public (a load balancer).
	Reach string `json:"reach"`
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// objects a deployment consists of; login is the saved sign-in of the image's registry.
func (d Deploy) objects(l login) ([]map[string]any, error) {
	if err := checkNames(d.Namespace, d.Name); err != nil {
		return nil, err
	}
	if strings.Contains(d.Name, ".") || len(d.Name) > 50 || d.Name[0] >= '0' && d.Name[0] <= '9' {
		return nil, invalidf("the name starts with a letter and takes up to 50 small letters, digits and dashes")
	}
	if system(d.Namespace) {
		return nil, refusedf("%s belongs to the cluster itself", d.Namespace)
	}
	if _, err := engines.NormalizeRef(d.Image); err != nil {
		return nil, err
	}
	if d.Replicas < 1 || d.Replicas > mostReplicas {
		return nil, invalidf("between 1 and %d copies", mostReplicas)
	}
	if d.Port < 0 || d.Port > 65535 || d.Port == 0 && d.Reach != "" {
		return nil, invalidf("say which port the application listens on")
	}
	kind := map[string]string{"": "ClusterIP", "node": "NodePort", "public": "LoadBalancer"}[d.Reach]
	if kind == "" {
		return nil, invalidf("it is reached inside the cluster, on the nodes or publicly")
	}
	env := []map[string]string{}
	for _, e := range d.Env {
		n, v, ok := strings.Cut(e, "=")
		if !ok || !envName.MatchString(n) {
			return nil, invalidf("%q is not a variable like NAME=value", n)
		}
		env = append(env, map[string]string{"name": n, "value": v})
	}
	labels := map[string]string{"app.kubernetes.io/name": d.Name, "app.kubernetes.io/managed-by": "virtomir"}
	pick := map[string]string{"app.kubernetes.io/name": d.Name}
	md := func(name string) map[string]any {
		return map[string]any{"name": name, "namespace": d.Namespace, "labels": labels}
	}
	c := map[string]any{"name": d.Name, "image": d.Image, "env": env}
	if d.Port != 0 {
		c["ports"] = []map[string]any{{"containerPort": d.Port}}
	}
	spec := map[string]any{"containers": []any{c}}
	var out []map[string]any
	if l.user != "" {
		raw, _ := json.Marshal(map[string]any{"auths": map[string]any{dockerHost(l.host): map[string]string{"username": l.user, "password": l.secret, "auth": base64.StdEncoding.EncodeToString([]byte(l.user + ":" + l.secret))}}})
		out = append(out, map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/dockerconfigjson", "metadata": md(d.Name + "-registry"), "data": map[string]string{".dockerconfigjson": base64.StdEncoding.EncodeToString(raw)}})
		spec["imagePullSecrets"] = []map[string]string{{"name": d.Name + "-registry"}}
	}
	out = append(out, map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": md(d.Name), "spec": map[string]any{"replicas": d.Replicas, "selector": map[string]any{"matchLabels": pick},
		"template": map[string]any{"metadata": map[string]any{"labels": labels}, "spec": spec}}})
	if d.Port != 0 {
		out = append(out, map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": md(d.Name), "spec": map[string]any{"type": kind, "selector": pick, "ports": []map[string]any{{"port": d.Port, "targetPort": d.Port, "protocol": "TCP"}}}})
	}
	return out, nil
}

// Deploy makes an application; one of that name is not touched.
func (s *Service) Deploy(ctx context.Context, id string, d Deploy) error {
	d.Image = strings.TrimSpace(d.Image)
	if _, err := d.objects(login{}); err != nil {
		return err
	}
	ref, err := engines.NormalizeRef(d.Image)
	if err != nil {
		return err
	}
	host, _, _ := strings.Cut(ref, "/")
	l := s.loginOf(ctx, host)
	if l.short {
		l = login{} // it ends in hours, the nodes of a cloud have rights of their own
	}
	objects, err := d.objects(l)
	if err != nil {
		return err
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return err
	}
	for _, kind := range []string{"deployments", "services"} {
		path, err := objectPath(d.Namespace, kind, d.Name)
		if err != nil {
			return err
		}
		err = k.Call(ctx, http.MethodGet, path, nil, nil)
		if err == nil {
			return refusedf("%s already has %s", d.Namespace, d.Name)
		}
		if !errors.Is(err, ErrNotFound) {
			return s.signInHint(id, err)
		}
	}
	for _, o := range objects {
		if _, err := send(ctx, k, map[string]string{}, o, d.Namespace, false); err != nil {
			return s.signInHint(id, err)
		}
	}
	return nil
}

// resources maps "group/version Kind" to its path and whether it lives in a namespace ("*").
type resources map[string]string

func (r resources) path(ctx context.Context, k *hypervisors.Kube, o map[string]any, ns string) (string, error) {
	version, _ := o["apiVersion"].(string)
	kind, _ := o["kind"].(string)
	m, _ := o["metadata"].(map[string]any)
	name, _ := m["name"].(string)
	if version == "" || kind == "" || name == "" {
		return "", invalidf("every object needs apiVersion, kind and metadata.name")
	}
	if !regexp.MustCompile(`^([a-z0-9.-]+/)?[a-z0-9]+$`).MatchString(version) || strings.ContainsAny(name, "/?#%") {
		return "", invalidf("%s %s: the version or name looks wrong", kind, name)
	}
	base := "/apis/" + version
	if !strings.Contains(version, "/") {
		base = "/api/" + version
	}
	if _, asked := r[version]; !asked {
		var list struct {
			Resources []struct {
				Name, Kind string
				Namespaced bool
			}
		}
		if err := k.Call(ctx, http.MethodGet, base, nil, &list); errors.Is(err, ErrNotFound) {
			return "", invalidf("this cluster does not know %s", version)
		} else if err != nil {
			return "", err
		}
		r[version] = base
		for _, x := range list.Resources {
			if !strings.Contains(x.Name, "/") {
				in := ""
				if x.Namespaced {
					in = "*"
				}
				r[version+" "+x.Kind] = in + x.Name
			}
		}
	}
	plural, ok := r[version+" "+kind]
	if !ok {
		delete(r, version) // a definition applied just before may have brought it
		return "", invalidf("this cluster does not know %s in %s", kind, version)
	}
	if in, ok := strings.CutPrefix(plural, "*"); ok {
		if own, _ := m["namespace"].(string); own != "" {
			ns = own
		}
		ns = cmp.Or(ns, "default")
		if err := checkNames(ns); err != nil {
			return "", err
		}
		m["namespace"] = ns
		return base + "/namespaces/" + ns + "/" + in + "/" + name, nil
	}
	return base + "/" + plural + "/" + name, nil
}

func send(ctx context.Context, k *hypervisors.Kube, r resources, o map[string]any, ns string, try bool) (string, error) {
	path, err := r.path(ctx, k, o, ns)
	if err != nil {
		return "", err
	}
	q := "?fieldManager=virtomir&force=true"
	if try {
		q += "&dryRun=All"
	}
	return path, k.Patch(ctx, path+q, "apply", o, nil)
}

// Applied is what became of one object of a file.
type Applied struct {
	Object string `json:"object"`
	Error  string `json:"error,omitempty"`
}

// ApplyYAML makes or changes what a file describes, in its order; it stops at the first error.
// try only asks the cluster whether it would take it.
func (s *Service) ApplyYAML(ctx context.Context, id, text, ns string, try bool) ([]Applied, error) {
	var objects []map[string]any
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var o map[string]any
		err := dec.Decode(&o)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalidf("this is not YAML: %v", err)
		}
		if len(o) == 0 {
			continue
		}
		if items, ok := o["items"].([]any); ok && strings.HasSuffix(fmt.Sprint(o["kind"]), "List") {
			for _, i := range items {
				if x, ok := i.(map[string]any); ok {
					objects = append(objects, x)
				}
			}
			continue
		}
		objects = append(objects, o)
	}
	if len(objects) == 0 {
		return nil, invalidf("there is nothing in it")
	}
	k, err := s.Cluster(ctx, id)
	if err != nil {
		return nil, err
	}
	out := []Applied{}
	r := resources{}
	fresh := map[string]bool{} // namespaces this very file makes
	for _, o := range objects {
		m, _ := o["metadata"].(map[string]any)
		a := Applied{Object: fmt.Sprintf("%v %v", o["kind"], m["name"])}
		_, err := send(ctx, k, r, maps.Clone(o), ns, try)
		if in := fmt.Sprint(m["namespace"]); try && fresh[in] && errors.Is(err, ErrNotFound) {
			err = nil // a trial makes no namespace for the next object to go to
		}
		if o["kind"] == "Namespace" {
			fresh[fmt.Sprint(m["name"])] = true
		}
		if err != nil {
			a.Error = s.signInHint(id, err).Error()
		}
		out = append(out, a)
		if err != nil && !try {
			break
		}
	}
	return out, nil
}

// reader of a small JSON answer.
func decode(r io.Reader, into any) error {
	raw, err := io.ReadAll(io.LimitReader(r, 8<<20))
	if err != nil {
		return err
	}
	return json.NewDecoder(bytes.NewReader(raw)).Decode(into)
}
