package driver

// A small cloud controller: it tells Kubernetes which VirtoMir machine and host each node is,
// and gives Services of type LoadBalancer an address through VirtoMir's OVN load balancers.
// Every few seconds it compares what should be with what is; it keeps nothing itself.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	lbFinalizer = "virtomir.io/load-balancer"
	vipNote     = "virtomir.io/vip"
	lbClass     = "virtomir.io/ovn"
	newTaint    = "node.cloudprovider.kubernetes.io/uninitialized"
	// DefaultLBRange is where virtual IPs come from: inside the VPC every machine reaches them.
	DefaultLBRange = "100.64.200.1-100.64.200.254"
)

// Cloud is the controller.
type Cloud struct {
	API   *API
	Kube  *Kube
	Log   *slog.Logger
	Range string // first-last of the virtual IPs
	Every time.Duration
}

// Kube is the little of the Kubernetes API it needs.
type Kube struct {
	Base  string
	Token func() (string, error)
	HTTP  *http.Client
}

// InCluster is the API server of the cluster this runs in.
func InCluster() (*Kube, error) {
	const dir = "/var/run/secrets/kubernetes.io/serviceaccount/"
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" {
		return nil, errors.New("not running in a Kubernetes cluster")
	}
	ca, err := os.ReadFile(dir + "ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return &Kube{Base: "https://" + net.JoinHostPort(host, port), Token: func() (string, error) {
		b, err := os.ReadFile(dir + "token") // it is renewed
		return strings.TrimSpace(string(b)), err
	}, HTTP: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}}, nil
}

func (k *Kube) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.Base+path, rd)
	if err != nil {
		return err
	}
	token, err := k.Token()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	}
	res, err := k.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var s struct{ Message string }
		_ = json.Unmarshal(raw, &s)
		return fmt.Errorf("Kubernetes %s %s: %d %s", method, path, res.StatusCode, s.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type taint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

type address struct {
	Type    string `json:"type"`
	Address string `json:"address"`
}

type meta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	UID               string            `json:"uid"`
	ResourceVersion   string            `json:"resourceVersion"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
	Finalizers        []string          `json:"finalizers"`
	DeletionTimestamp *string           `json:"deletionTimestamp"`
}

type node struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		ProviderID string  `json:"providerID"`
		Taints     []taint `json:"taints"`
	} `json:"spec"`
	Status struct {
		Addresses []address `json:"addresses"`
		NodeInfo  struct {
			SystemUUID string `json:"systemUUID"`
		} `json:"nodeInfo"`
		Conditions []struct{ Type, Status string } `json:"conditions"`
	} `json:"status"`
}

type servicePort struct {
	Port     int    `json:"port"`
	NodePort int    `json:"nodePort"`
	Protocol string `json:"protocol"`
}

type service struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Type           string        `json:"type"`
		Class          *string       `json:"loadBalancerClass"`
		LoadBalancerIP string        `json:"loadBalancerIP"`
		Ports          []servicePort `json:"ports"`
	} `json:"spec"`
	Status struct {
		LoadBalancer struct {
			Ingress []struct {
				IP string `json:"ip"`
			} `json:"ingress"`
		} `json:"loadBalancer"`
	} `json:"status"`
}

func (s service) wanted() bool {
	return s.Spec.Type == "LoadBalancer" && s.Metadata.DeletionTimestamp == nil && (s.Spec.Class == nil || *s.Spec.Class == lbClass)
}

// Run works until ctx ends.
func (c *Cloud) Run(ctx context.Context) error {
	if _, _, err := parseRange(c.Range); err != nil {
		return err
	}
	for {
		if err := c.once(ctx); err != nil && ctx.Err() == nil {
			c.Log.Error("cloud controller", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(c.Every):
		}
	}
}

func (c *Cloud) once(ctx context.Context) error {
	var nodes struct{ Items []node }
	if err := c.Kube.do(ctx, http.MethodGet, "/api/v1/nodes", nil, &nodes); err != nil {
		return err
	}
	var errs []error
	for _, n := range nodes.Items {
		if err := c.node(ctx, n); err != nil {
			errs = append(errs, fmt.Errorf("node %s: %w", n.Metadata.Name, err))
		}
	}
	errs = append(errs, c.services(ctx, nodes.Items))
	return errors.Join(errs...)
}

// node names the machine and the host a node is on, and its address where it has none.
func (c *Cloud) node(ctx context.Context, n node) error {
	uuid := strings.ToLower(n.Status.NodeInfo.SystemUUID)
	if uuid == "" {
		return nil // it has not reported yet
	}
	host, err := c.API.findMachine(ctx, uuid)
	if err != nil {
		return err
	}
	zone := host
	if zone == "" {
		zone = "self"
	}
	spec, labels := map[string]any{}, map[string]string{}
	if n.Spec.ProviderID == "" {
		spec["providerID"] = "virtomir://" + uuid // it never changes, also when the machine moves
	}
	if i := slices.IndexFunc(n.Spec.Taints, func(t taint) bool { return t.Key == newTaint }); i >= 0 {
		spec["taints"] = slices.Delete(slices.Clone(n.Spec.Taints), i, i+1)
	}
	if n.Metadata.Labels["topology.kubernetes.io/zone"] != zone { // it follows a live migration
		labels["topology.kubernetes.io/zone"] = zone
	}
	path := "/api/v1/nodes/" + url.PathEscape(n.Metadata.Name)
	if !slices.ContainsFunc(n.Status.Addresses, func(a address) bool { return a.Type == "InternalIP" }) {
		ip, err := c.API.machineIP(ctx, host, uuid)
		if err != nil {
			return err
		}
		if ip != "" {
			patch := map[string]any{"status": map[string]any{"addresses": []address{{"InternalIP", ip}, {"Hostname", n.Metadata.Name}}}}
			if err := c.Kube.do(ctx, http.MethodPatch, path+"/status", patch, nil); err != nil {
				return err
			}
		}
	}
	if len(spec) == 0 && len(labels) == 0 {
		return nil
	}
	return c.Kube.do(ctx, http.MethodPatch, path, map[string]any{"metadata": map[string]any{"labels": labels, "resourceVersion": n.Metadata.ResourceVersion}, "spec": spec}, nil)
}

// machineIP is the first address the machine reports.
func (a *API) machineIP(ctx context.Context, host, uuid string) (string, error) {
	devs, err := a.devices(ctx, host, uuid)
	if err != nil {
		return "", err
	}
	for _, d := range devs {
		for _, s := range d.Addresses {
			s, _, _ = strings.Cut(s, "/")
			if ip, err := netip.ParseAddr(s); err == nil && ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return s, nil
			}
		}
	}
	return "", nil
}

// ---- Load balancers -------------------------------------------------------------------------

type loadBalancer struct {
	ID               string   `json:"id,omitempty"`
	VPCID            string   `json:"vpcId"`
	Name             string   `json:"name"`
	Description      string   `json:"description"`
	VIP              string   `json:"vip"`
	Port             int      `json:"port"`
	Protocol         string   `json:"protocol"`
	Members          []string `json:"members"`
	AttachedSwitches []string `json:"attachedSwitches"`
	AttachedRouters  []string `json:"attachedRouters"`
}

type subnet struct {
	VPCID         string `json:"vpcId"`
	CIDR          string `json:"cidr"`
	LogicalSwitch string `json:"logicalSwitch"`
}

func parseRange(s string) (first, last netip.Addr, err error) {
	a, b, ok := strings.Cut(s, "-")
	if ok {
		first, err = netip.ParseAddr(strings.TrimSpace(a))
		if err == nil {
			last, err = netip.ParseAddr(strings.TrimSpace(b))
		}
	}
	if !ok || err != nil || !first.Is4() || !last.Is4() || last.Less(first) {
		return first, last, fmt.Errorf("the range of virtual IPs is first-last, like %s, not %q", DefaultLBRange, s)
	}
	return first, last, nil
}

func lbPrefix(uid string) string { return "k8s-" + uid + "-" }

func (c *Cloud) services(ctx context.Context, nodes []node) error {
	var list struct{ Items []service }
	if err := c.Kube.do(ctx, http.MethodGet, "/api/v1/services", nil, &list); err != nil {
		return err
	}
	if !slices.ContainsFunc(list.Items, func(s service) bool { return s.wanted() || slices.Contains(s.Metadata.Finalizers, lbFinalizer) }) {
		return nil // the network may well have no SDN
	}
	var lbs struct {
		Items []loadBalancer `json:"loadBalancers"`
	}
	if err := c.API.do(ctx, http.MethodGet, "/api/v1/sdn/load-balancers", nil, &lbs); err != nil {
		return err
	}
	var subs struct {
		Items []subnet `json:"subnets"`
	}
	if err := c.API.do(ctx, http.MethodGet, "/api/v1/sdn/subnets", nil, &subs); err != nil {
		return err
	}
	vpc, ips := placeNodes(nodes, subs.Items)
	var errs []error
	for _, s := range list.Items {
		var mine []loadBalancer
		for _, lb := range lbs.Items {
			if strings.HasPrefix(lb.Name, lbPrefix(s.Metadata.UID)) {
				mine = append(mine, lb)
			}
		}
		var err error
		switch {
		case !s.wanted():
			err = c.drop(ctx, s, mine)
		case vpc == "":
			err = errors.New("the nodes are not in a subnet of VirtoMir's SDN; load balancers need them there")
		default:
			var made []loadBalancer
			made, err = c.balance(ctx, s, mine, lbs.Items, vpc, ips, subs.Items)
			lbs.Items = append(lbs.Items, made...) // their addresses are taken now
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("service %s/%s: %w", s.Metadata.Namespace, s.Metadata.Name, err))
		}
	}
	return errors.Join(errs...)
}

// placeNodes finds the VPC the nodes are in and the addresses of those that are ready.
func placeNodes(nodes []node, subs []subnet) (vpc string, ips []string) {
	for _, n := range nodes {
		ready := slices.ContainsFunc(n.Status.Conditions, func(c struct{ Type, Status string }) bool { return c.Type == "Ready" && c.Status == "True" })
		if _, out := n.Metadata.Labels["node.kubernetes.io/exclude-from-external-load-balancers"]; out && len(nodes) > 1 {
			continue
		}
		for _, a := range n.Status.Addresses {
			ip, err := netip.ParseAddr(a.Address)
			if a.Type != "InternalIP" || err != nil {
				continue
			}
			for _, s := range subs {
				if p, err := netip.ParsePrefix(s.CIDR); err == nil && p.Contains(ip) && (vpc == "" || vpc == s.VPCID) {
					vpc = s.VPCID
					if ready {
						ips = append(ips, a.Address)
					}
					break
				}
			}
		}
	}
	slices.Sort(ips)
	return vpc, slices.Compact(ips)
}

func servicePath(s service) string {
	return "/api/v1/namespaces/" + url.PathEscape(s.Metadata.Namespace) + "/services/" + url.PathEscape(s.Metadata.Name)
}

func (c *Cloud) finalizers(ctx context.Context, s service, list []string) error {
	return c.Kube.do(ctx, http.MethodPatch, servicePath(s), map[string]any{"metadata": map[string]any{"finalizers": list, "resourceVersion": s.Metadata.ResourceVersion}}, nil)
}

// drop deletes the load balancers of a service that is going, or is of another type now.
func (c *Cloud) drop(ctx context.Context, s service, mine []loadBalancer) error {
	i := slices.Index(s.Metadata.Finalizers, lbFinalizer)
	if i < 0 {
		return nil
	}
	for _, lb := range mine {
		if err := c.API.do(ctx, http.MethodDelete, "/api/v1/sdn/load-balancers/"+url.PathEscape(lb.ID), nil, nil); err != nil && !errors.Is(err, errNotFound) {
			return err
		}
	}
	if s.Metadata.DeletionTimestamp == nil {
		if err := c.Kube.do(ctx, http.MethodPatch, servicePath(s)+"/status", map[string]any{"status": map[string]any{"loadBalancer": nil}}, nil); err != nil {
			return err
		}
	}
	return c.finalizers(ctx, s, slices.Delete(slices.Clone(s.Metadata.Finalizers), i, i+1))
}

// vip is the address of a service: the one it has, the one it asks for, or the next free one.
func (c *Cloud) vip(s service, mine, all []loadBalancer) (string, error) {
	want := s.Metadata.Annotations[vipNote]
	if want == "" {
		want = s.Spec.LoadBalancerIP
	}
	taken := map[string]bool{}
	for _, lb := range all {
		if !slices.ContainsFunc(mine, func(m loadBalancer) bool { return m.ID == lb.ID }) {
			taken[lb.VIP] = true
		}
	}
	if want != "" {
		if ip, err := netip.ParseAddr(want); err != nil || !ip.Is4() {
			return "", fmt.Errorf("%q is not an IPv4 address", want)
		}
		if taken[want] {
			return "", fmt.Errorf("the address %s belongs to another load balancer", want)
		}
		return want, nil
	}
	if len(mine) > 0 {
		return mine[0].VIP, nil
	}
	first, last, err := parseRange(c.Range)
	if err != nil {
		return "", err
	}
	for ip := first; ip.Compare(last) <= 0; ip = ip.Next() {
		if !taken[ip.String()] {
			return ip.String(), nil
		}
	}
	return "", fmt.Errorf("every address of %s is in use", c.Range)
}

func (c *Cloud) balance(ctx context.Context, s service, mine, all []loadBalancer, vpc string, ips []string, subs []subnet) ([]loadBalancer, error) {
	if len(ips) == 0 {
		return nil, errors.New("no node is ready")
	}
	if !slices.Contains(s.Metadata.Finalizers, lbFinalizer) { // first, so nothing is left behind
		return nil, c.finalizers(ctx, s, append(slices.Clone(s.Metadata.Finalizers), lbFinalizer))
	}
	vip, err := c.vip(s, mine, all)
	if err != nil {
		return nil, err
	}
	var switches []string
	for _, x := range subs {
		if x.VPCID == vpc {
			switches = append(switches, x.LogicalSwitch)
		}
	}
	slices.Sort(switches)
	var made []loadBalancer
	keep := map[string]bool{}
	for _, p := range s.Spec.Ports {
		proto := strings.ToLower(p.Protocol)
		if proto == "" {
			proto = "tcp"
		}
		if proto != "tcp" && proto != "udp" {
			return made, fmt.Errorf("port %d: only TCP and UDP can be balanced", p.Port)
		}
		if p.NodePort == 0 {
			return made, errors.New("it has no node ports; leave allocateLoadBalancerNodePorts on")
		}
		want := loadBalancer{VPCID: vpc, Name: lbPrefix(s.Metadata.UID) + strconv.Itoa(p.Port) + "-" + proto, Description: "Kubernetes service " + s.Metadata.Namespace + "/" + s.Metadata.Name,
			VIP: vip, Port: p.Port, Protocol: proto, AttachedSwitches: switches, AttachedRouters: []string{"lr-" + vpc}}
		for _, ip := range ips {
			want.Members = append(want.Members, net.JoinHostPort(ip, strconv.Itoa(p.NodePort)))
		}
		keep[want.Name] = true
		i := slices.IndexFunc(mine, func(lb loadBalancer) bool { return lb.Name == want.Name })
		if i < 0 {
			if err := c.API.do(ctx, http.MethodPost, "/api/v1/sdn/load-balancers", want, nil); err != nil {
				return made, err
			}
			made = append(made, want)
			continue
		}
		have := mine[i]
		if have.VIP == want.VIP && same(have.Members, want.Members) && same(have.AttachedSwitches, want.AttachedSwitches) && same(have.AttachedRouters, want.AttachedRouters) {
			continue
		}
		if err := c.API.do(ctx, http.MethodPut, "/api/v1/sdn/load-balancers/"+url.PathEscape(have.ID), want, nil); err != nil {
			return made, err
		}
	}
	for _, lb := range mine {
		if !keep[lb.Name] {
			if err := c.API.do(ctx, http.MethodDelete, "/api/v1/sdn/load-balancers/"+url.PathEscape(lb.ID), nil, nil); err != nil && !errors.Is(err, errNotFound) {
				return made, err
			}
		}
	}
	if in := s.Status.LoadBalancer.Ingress; len(in) == 1 && in[0].IP == vip {
		return made, nil
	}
	return made, c.Kube.do(ctx, http.MethodPatch, servicePath(s)+"/status", map[string]any{"status": map[string]any{"loadBalancer": map[string]any{"ingress": []map[string]string{{"ip": vip}}}}}, nil)
}

func same(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
