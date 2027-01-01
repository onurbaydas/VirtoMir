// Package away reaches containers that do not run on servers VirtoMir signs in to: Docker and
// Podman of another host through their API over TLS, Kubernetes clusters by a kubeconfig or
// found in a cloud account (EKS, GKE, AKS), services of Cloud Run and ECS, and the registries
// images come from. Only how to get there is kept, encrypted; the other side is the truth.
package away

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/sealed"
)

// The errors are the container engines' own, so the API answers both alike.
var (
	ErrNotFound = engines.ErrNotFound
	ErrInvalid  = engines.ErrInvalid
	ErrBusy     = engines.ErrBusy
)

// refusal is of a kind the API gives a status to, and says only what a person can use.
type refusal struct {
	kind error
	why  string
}

func (r *refusal) Error() string { return r.why }
func (r *refusal) Unwrap() error { return r.kind }

func invalidf(f string, a ...any) error { return &refusal{ErrInvalid, fmt.Sprintf(f, a...)} }
func refusedf(f string, a ...any) error { return &refusal{ErrBusy, fmt.Sprintf(f, a...)} }
func missingf(f string, a ...any) error { return &refusal{ErrNotFound, fmt.Sprintf(f, a...)} }

// Kubernetes is the kind of a cluster; the others are engines.Docker and engines.Podman.
const Kubernetes = "kubernetes"

// Place is a host with an engine, or a cluster.
type Place struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind: docker, podman or kubernetes.
	Kind string `json:"kind"`
	// Address is host:port of an engine, or the cluster's.
	Address string `json:"address"`
	// CA, Cert and Key are PEM. Without a CA the engine needs a publicly trusted certificate.
	CA   string `json:"ca,omitempty"`
	Cert string `json:"cert,omitempty"`
	Key  string `json:"key,omitempty"`
	// Kubeconfig of a cluster.
	Kubeconfig string `json:"kubeconfig,omitempty"`
}

// PlaceInfo is a place without its secrets.
type PlaceInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Address string `json:"address"`
	// Account and Cloud: a cluster found in a cloud account, which is not kept here.
	Account string `json:"account,omitempty"`
	Cloud   string `json:"cloud,omitempty"`
	Region  string `json:"region,omitempty"`
	Version string `json:"version,omitempty"`
	State   string `json:"state,omitempty"`
	// Until the client certificate ends.
	Until time.Time `json:"until,omitzero"`
}

// Registry is a sign-in to one registry.
type Registry struct {
	Host   string `json:"host"`
	User   string `json:"user"`
	Secret string `json:"secret,omitempty"`
}

type kept struct {
	Places     []Place    `json:"places"`
	Registries []Registry `json:"registries"`
}

// Accounts are the saved cloud accounts.
type Accounts interface {
	List() []imports.Cloud
	Get(name string) (imports.Cloud, bool)
}

// Service reaches the places.
type Service struct {
	accounts Accounts
	// Transport is set by tests.
	Transport http.RoundTripper

	mu       sync.Mutex
	file     *sealed.File
	at       string
	k        kept
	managers map[string]*engines.Manager
	kubes    map[string]kubeAt // clusters signed in to
	found    cache[cloudCluster]
	services cache[App]
	logins   map[string]login // of registries of cloud accounts
}

type kubeAt struct {
	k     *hypervisors.Kube
	until time.Time
}

// Open reads what was kept in path. Even with an error the service can be used.
func Open(path string, accounts Accounts) (*Service, error) {
	s := &Service{at: path, accounts: accounts, managers: map[string]*engines.Manager{}, kubes: map[string]kubeAt{}, logins: map[string]login{}}
	f, err := sealed.Open(path, &s.k)
	s.file = f
	return s, err
}

// change saves what f makes of a copy; without an error it is what counts from then on.
func (s *Service) change(f func(*kept) error) error {
	next := kept{slices.Clone(s.k.Places), slices.Clone(s.k.Registries)}
	if err := f(&next); err != nil {
		return err
	}
	if err := s.file.Save(next); err != nil {
		return err
	}
	s.k = next
	return nil
}

// Places that were added, by name.
func (s *Service) Places() []PlaceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []PlaceInfo{}
	for _, p := range s.k.Places {
		out = append(out, PlaceInfo{ID: p.ID, Name: p.Name, Kind: p.Kind, Address: p.Address, Until: until(p.Cert)})
	}
	slices.SortFunc(out, func(a, b PlaceInfo) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

func until(cert string) time.Time {
	b, _ := pem.Decode([]byte(cert))
	if b == nil {
		return time.Time{}
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return time.Time{}
	}
	return c.NotAfter
}

// Put adds a place, or changes the one with its ID, after it was reached. Secrets left empty
// stay as they are, unless it is another address: those of one host are not sent to the next.
func (s *Service) Put(ctx context.Context, p Place) (PlaceInfo, error) {
	p.Name = strings.TrimSpace(p.Name)
	s.mu.Lock()
	i := slices.IndexFunc(s.k.Places, func(o Place) bool { return o.ID == p.ID })
	var old Place
	if i >= 0 {
		old = s.k.Places[i]
	}
	s.mu.Unlock()
	switch {
	case p.ID != "" && old.ID == "":
		return PlaceInfo{}, missingf("there is no such place")
	case old.ID != "" && (old.Kind == Kubernetes) != (p.Kind == Kubernetes):
		return PlaceInfo{}, invalidf("a host cannot become a cluster; add a new one")
	}
	if p.Kind == Kubernetes {
		if p.Kubeconfig == "" {
			p.Kubeconfig = old.Kubeconfig
		}
		if strings.TrimSpace(p.Kubeconfig) == "" {
			return PlaceInfo{}, invalidf("paste the cluster's kubeconfig")
		}
		k, err := hypervisors.ParseKube(p.Kubeconfig)
		if err != nil {
			return PlaceInfo{}, err
		}
		defer k.Close()
		p.Address, p.CA, p.Cert, p.Key = k.Address(), "", "", ""
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		// Who may look at no namespace at all has nothing to do here.
		if err := k.Call(c, http.MethodGet, "/api/v1/namespaces?limit=1", nil, nil); err != nil {
			return PlaceInfo{}, kubeWhy(err)
		}
	} else {
		p.Kubeconfig = ""
		address, err := engineAddress(p.Address)
		if err != nil {
			return PlaceInfo{}, err
		}
		p.Address = address
		if old.Address == address {
			p.CA = cmp.Or(strings.TrimSpace(p.CA), old.CA)
			if strings.TrimSpace(p.Cert+p.Key) == "" {
				p.Cert, p.Key = old.Cert, old.Key
			}
		}
		if p.Kind, err = recognise(ctx, p); err != nil {
			return PlaceInfo{}, err
		}
	}
	p.Name = cmp.Or(p.Name, hostOf(p.Address))
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.change(func(k *kept) error {
		if slices.ContainsFunc(k.Places, func(o Place) bool { return o.ID != p.ID && strings.EqualFold(o.Name, p.Name) }) {
			return refusedf("another place is already called %s", p.Name)
		}
		if p.ID == "" {
			b := make([]byte, 6)
			_, _ = rand.Read(b)
			p.ID = "away-" + hex.EncodeToString(b)
			k.Places = append(k.Places, p)
			return nil
		}
		i := slices.IndexFunc(k.Places, func(o Place) bool { return o.ID == p.ID })
		if i < 0 {
			return missingf("there is no such place")
		}
		k.Places[i] = p
		return nil
	})
	if err != nil {
		return PlaceInfo{}, err
	}
	s.forget(p.ID)
	return PlaceInfo{ID: p.ID, Name: p.Name, Kind: p.Kind, Address: p.Address, Until: until(p.Cert)}, nil
}

// Delete forgets a place; nothing changes there.
func (s *Service) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.change(func(k *kept) error {
		n := len(k.Places)
		if k.Places = slices.DeleteFunc(k.Places, func(o Place) bool { return o.ID == id }); len(k.Places) == n {
			return missingf("there is no such place")
		}
		return nil
	})
	if err == nil {
		s.forget(id)
	}
	return err
}

func (s *Service) forget(id string) { delete(s.managers, id); delete(s.kubes, id) }

func (s *Service) place(id string) (Place, bool) {
	i := slices.IndexFunc(s.k.Places, func(o Place) bool { return o.ID == id })
	if i < 0 {
		return Place{}, false
	}
	return s.k.Places[i], true
}

// IsPlace tells IDs of hosts here from those of servers.
func IsPlace(id string) bool { return strings.HasPrefix(id, "away-") }

// Name of a place, for the activity log.
func (s *Service) Name(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.place(id); ok {
		return p.Name
	}
	for _, c := range s.found.items {
		if c.ID == id {
			return c.Name
		}
	}
	return id
}

// Engines of a host.
func (s *Service) Engines(id string) (*engines.Manager, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.place(id)
	if !ok || p.Kind == Kubernetes {
		return nil, missingf("there is no such place")
	}
	m := s.managers[id]
	if m == nil {
		var err error
		if m, err = manager(p); err != nil {
			return nil, err
		}
		m.Login = s.Login
		s.managers[id] = m
	}
	return m, nil
}

// engineAddress is host:port of what was entered, like DOCKER_HOST has it.
func engineAddress(a string) (string, error) {
	a = strings.TrimSpace(a)
	if scheme, rest, ok := strings.Cut(a, "://"); ok {
		if scheme != "tcp" && scheme != "https" {
			return "", invalidf("an address looks like docker.example.com:2376; for a host you can sign in to over SSH, add it under Operating systems")
		}
		a = strings.TrimRight(rest, "/")
	}
	if _, _, err := net.SplitHostPort(a); err != nil {
		a = net.JoinHostPort(strings.Trim(a, "[]"), "2376")
	}
	host, port, err := net.SplitHostPort(a)
	if u, uerr := url.Parse("https://" + a); err != nil || uerr != nil || host == "" || u.Host != a || port == "" {
		return "", invalidf("an address looks like docker.example.com:2376")
	}
	if port == "2375" {
		return "", invalidf("port 2375 is Docker without encryption: whoever reaches it is root on that host. Set up TLS there (port 2376)")
	}
	return a, nil
}

func hostOf(address string) string {
	u, err := url.Parse("https://" + address)
	if err != nil {
		return address
	}
	return u.Hostname()
}

// manager speaks to the one engine at a place.
func manager(p Place) (*engines.Manager, error) {
	conf := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: hostOf(p.Address)}
	if strings.TrimSpace(p.CA) != "" {
		conf.RootCAs = x509.NewCertPool()
		if !conf.RootCAs.AppendCertsFromPEM([]byte(p.CA)) {
			return nil, invalidf("the certificate authority (ca.pem) is not a certificate")
		}
	}
	if strings.TrimSpace(p.Cert+p.Key) != "" {
		pair, err := tls.X509KeyPair([]byte(p.Cert), []byte(p.Key))
		if err != nil {
			return nil, invalidf("the client certificate (cert.pem) and its key (key.pem) do not belong together")
		}
		conf.Certificates = []tls.Certificate{pair}
	}
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: conf}
	return &engines.Manager{Run: engines.Exec{}, Look: func(string) (string, error) { return "", exec.ErrNotFound }, Only: cmp.Or(p.Kind, engines.Docker),
		Dial: func(ctx context.Context, _ string) (net.Conn, error) { return d.DialContext(ctx, "tcp", p.Address) }}, nil
}

// recognise asks which engine answers.
func recognise(ctx context.Context, p Place) (string, error) {
	// A host that does not ask for a certificate lets everybody in.
	if strings.TrimSpace(p.Cert) == "" {
		return "", invalidf("paste the client certificate and its key too: an engine that lets everybody in who reaches it gives away its host")
	}
	p.Kind = engines.Podman // takes either
	m, err := manager(p)
	if err != nil {
		return "", err
	}
	in := m.Infos(ctx)[0]
	if in.State != "running" {
		return "", refusedf("%s does not answer as a container engine: %s", p.Address, strings.TrimPrefix(in.Message, "Podman cannot be reached: "))
	}
	p.Kind = engines.Docker // lists Docker only
	if m, err = manager(p); err != nil {
		return "", err
	}
	if m.Infos(ctx)[0].State == "running" {
		return engines.Docker, nil
	}
	return engines.Podman, nil
}

// kubeWhy says what to do about a cluster that does not know who asks.
func kubeWhy(err error) error {
	if hypervisors.Unauthorized(err) {
		return refusedf("the cluster does not accept this sign-in (401)")
	}
	return err
}

// cache keeps a list for a while; asking clouds takes seconds.
type cache[T any] struct {
	mu    sync.Mutex // held while asking
	items []T
	errs  map[string]string
	at    time.Time
}
