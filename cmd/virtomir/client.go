package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Remote is one VirtoMir this client knows.
type Remote struct {
	URL         string `json:"url"`
	Token       string `json:"token"`
	Fingerprint string `json:"fingerprint,omitempty"` // SHA-256 of its certificate; "" = trusted by this computer
}

// Config is ~/.config/virtomir/config.json.
type Config struct {
	Current string            `json:"current"`
	Remotes map[string]Remote `json:"remotes"`
}

func configPath() (string, error) {
	if p := os.Getenv("VIRTOMIR_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "virtomir", "config.json"), err
}

func loadConfig() (Config, error) {
	c := Config{Remotes: map[string]Remote{}}
	p, err := configPath()
	if err != nil {
		return c, err
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("%s: %w", p, err)
	}
	if c.Remotes == nil {
		c.Remotes = map[string]Remote{}
	}
	return c, nil
}

// save keeps the file, which holds API tokens, readable by its owner only.
func (c Config) save() error {
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".config-*") // made with mode 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(raw, '\n'))
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// pick finds the remote to talk to: VIRTOMIR_URL and VIRTOMIR_TOKEN, --remote, or the current one.
func (c Config) pick(name string) (Remote, error) {
	if u := os.Getenv("VIRTOMIR_URL"); u != "" && name == "" {
		return Remote{URL: strings.TrimRight(u, "/"), Token: os.Getenv("VIRTOMIR_TOKEN"), Fingerprint: os.Getenv("VIRTOMIR_FINGERPRINT")}, nil
	}
	if name == "" {
		name = c.Current
	}
	if name == "" {
		return Remote{}, usagef("No VirtoMir is set up yet: virtomir remote add NAME https://HOST:8420")
	}
	r, ok := c.Remotes[name]
	if !ok {
		return Remote{}, usagef("There is no remote %q; see: virtomir remote list", name)
	}
	return r, nil
}

func normalFingerprint(s string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(s))
}

func fingerprintOf(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

// tlsConfig trusts exactly the pinned certificate, or what this computer trusts.
func (r Remote) tlsConfig() *tls.Config {
	want := normalFingerprint(r.Fingerprint)
	pinned := want != ""
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: pinned, // VerifyConnection compares the fingerprint instead
		VerifyConnection: func(s tls.ConnectionState) error {
			if !pinned {
				return nil // checked already
			}
			if got := fingerprintOf(s.PeerCertificates[0]); got != want {
				return fmt.Errorf("the certificate changed: its fingerprint is %s, not the %s saved for this remote; if you replaced it, add the remote again", got, want)
			}
			return nil
		},
	}
}

// Client calls one VirtoMir.
type Client struct {
	remote Remote
	http   *http.Client
	// patience is how long wait follows a job before it leaves it alone; 0: to its end.
	patience time.Duration
}

func newClient(r Remote) *Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = r.tlsConfig()
	return &Client{remote: r, http: &http.Client{
		Transport: t,
		// The token must not follow a redirect to somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// APIError is a refusal by VirtoMir, in its own words.
type APIError struct {
	Status  int
	Message string
	// Code and Fingerprint come with a server whose SSH identity nobody confirmed yet.
	Code, Fingerprint string
}

func (e *APIError) Error() string { return e.Message }

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.remote.URL+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.remote.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.remote.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) {
			return fmt.Errorf("%s uses a certificate this computer does not trust: add the remote with virtomir remote add, which pins it", c.remote.URL)
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error       string `json:"error"`
			Code        string `json:"code"`
			Fingerprint string `json:"fingerprint"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = fmt.Sprintf("%s answered %s; is this a VirtoMir address?", c.remote.URL, resp.Status)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			e.Error = "VirtoMir does not accept this API token (revoked or expired?)"
		}
		return &APIError{Status: resp.StatusCode, Message: e.Error, Code: e.Code, Fingerprint: e.Fingerprint}
	}
	if text, ok := out.(*string); ok { // plain text, like a log
		*text = string(raw)
		return nil
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s gave an answer that is not VirtoMir's: %w", c.remote.URL, err)
		}
	}
	return nil
}

// Member is one host of the cluster.
type Member struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Address   string `json:"address"`
	Self      bool   `json:"self"`
	Reachable bool   `json:"reachable"`
	Version   string `json:"version"`
	Error     string `json:"error,omitempty"`
}

// members lists the hosts; a VirtoMir that is not in a cluster is one host with an empty ID.
func (c *Client) members(ctx context.Context) ([]Member, error) {
	var a struct {
		Members []Member `json:"members"`
	}
	if err := c.call(ctx, http.MethodGet, "/cluster", nil, &a); err != nil {
		return nil, err
	}
	if len(a.Members) == 0 {
		return []Member{{Self: true, Reachable: true}}, nil
	}
	return a.Members, nil
}

func (m Member) path(p string) string {
	if m.ID == "" || m.Self {
		return p
	}
	return "/hosts/" + url.PathEscape(m.ID) + p
}

// Machine is one machine in the list.
type Machine struct {
	Host      string `json:"host,omitempty" yaml:"host,omitempty"`
	UUID      string `json:"uuid" yaml:"uuid"`
	Name      string `json:"name" yaml:"name"`
	State     string `json:"state" yaml:"state"`
	VCPUs     int    `json:"vcpus" yaml:"vcpus"`
	MemoryKiB uint64 `json:"memoryKiB" yaml:"memoryKiB"`
	Autostart bool   `json:"autostart" yaml:"autostart"`
	Kind      string `json:"kind,omitempty" yaml:"kind,omitempty"`
	Template  bool   `json:"template,omitempty" yaml:"template,omitempty"`
	// Platform is the added server or hypervisor the machine is on, like proxmox@pve-01; empty:
	// a KVM machine of VirtoMir's own hosts. Its UUID is then PLATFORM:ID.
	Platform string `json:"platform,omitempty" yaml:"platform,omitempty"`

	member Member
	id     string // on its platform
}

func (m Machine) path(p string) string {
	if m.Platform != "" {
		return m.member.path("/hypervisors/" + url.PathEscape(m.Platform) + "/machines/" + url.PathEscape(m.id) + p)
	}
	return m.member.path("/domains/" + url.PathEscape(m.UUID) + p)
}

// machines lists every member's machines; unreachable members are named in missing.
func (c *Client) machines(ctx context.Context) (all []Machine, missing []string, err error) {
	members, err := c.members(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range members {
		if !m.Reachable {
			missing = append(missing, m.Name)
			continue
		}
		var a struct {
			Domains []Machine `json:"domains"`
		}
		if err := c.call(ctx, http.MethodGet, m.path("/domains"), nil, &a); err != nil {
			if len(members) == 1 {
				return nil, nil, err
			}
			missing = append(missing, m.Name)
			continue
		}
		for _, d := range a.Domains {
			d.Host, d.member = m.Name, m
			all = append(all, d)
		}
		others, silent := c.platformMachines(ctx, m)
		all, missing = append(all, others...), append(missing, silent...)
	}
	return all, missing, nil
}

// platformMachines are those of the servers and hypervisors added on m. An older VirtoMir has
// no such list, and not everyone may read it: neither is an error.
func (c *Client) platformMachines(ctx context.Context, m Member) (all []Machine, silent []string) {
	var a struct {
		Machines []struct {
			Hypervisor string `json:"hypervisor"`
			ID         string `json:"id"`
			Name       string `json:"name"`
			State      string `json:"state"`
			VCPUs      int    `json:"vcpus"`
			MemoryMiB  uint64 `json:"memoryMiB"`
			Autostart  bool   `json:"autostart"`
			Node       string `json:"node"`
			Template   bool   `json:"template"`
		} `json:"machines"`
		Errors map[string]string `json:"errors"`
	}
	if c.call(ctx, http.MethodGet, m.path("/hypervisors/machines"), nil, &a) != nil {
		return nil, nil
	}
	for _, x := range a.Machines {
		host := x.Node
		if host == "" {
			if _, host, _ = strings.Cut(x.Hypervisor, "@"); host == "" {
				host = m.Name
			}
		}
		all = append(all, Machine{Host: host, UUID: x.Hypervisor + ":" + x.ID, Name: x.Name, State: x.State, VCPUs: x.VCPUs, MemoryKiB: x.MemoryMiB << 10,
			Autostart: x.Autostart, Template: x.Template, Platform: x.Hypervisor, member: m, id: x.ID})
	}
	return all, slices.Sorted(maps.Keys(a.Errors))
}

// here refuses what only machines of VirtoMir's own hosts can do.
func (m Machine) here(what string) error {
	if m.Platform == "" {
		return nil
	}
	return usagef("%s is on %s: %s", m.Name, m.Platform, what)
}

// find looks a machine up by name, HOST/NAME or UUID.
func (c *Client) find(ctx context.Context, name string) (Machine, error) {
	all, missing, err := c.machines(ctx)
	if err != nil {
		return Machine{}, err
	}
	var hits []Machine
	for _, m := range all {
		if m.Name == name || m.UUID == name || m.Host+"/"+m.Name == name {
			hits = append(hits, m)
		}
	}
	switch {
	case len(hits) == 1:
		return hits[0], nil
	case len(hits) > 1:
		var where []string
		for _, h := range hits {
			at := h.Host + "/" + h.Name
			if slices.Contains(where, at) || h.Host == "" {
				at = h.UUID
			}
			where = append(where, at)
		}
		return Machine{}, usagef("There are several machines named %s: use one of %s", name, strings.Join(where, ", "))
	case len(missing) > 0:
		return Machine{}, &notFoundError{fmt.Sprintf("No machine named %s was found, but %s did not answer", name, strings.Join(missing, ", "))}
	}
	return Machine{}, &notFoundError{"There is no machine named " + name}
}

// Job is a task VirtoMir works on in the background.
type Job struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Message string `json:"message"`
	Result  string `json:"result"`
}

// jobPoll is how often a running job is asked for (a var for tests).
var jobPoll = time.Second

// wait follows a job on member m to its end.
func (c *Client) wait(ctx context.Context, m Member, j Job, progress func(string)) (Job, error) {
	last, start := "", time.Now()
	for j.State == "running" || j.State == "queued" {
		if j.Message != "" && j.Message != last {
			last = j.Message
			progress(last)
		}
		if c.patience > 0 && time.Since(start) > c.patience {
			return j, &stillRunning{job: j, host: m.Name}
		}
		select {
		case <-ctx.Done():
			return j, fmt.Errorf("stopped waiting; %s goes on in VirtoMir", j.Title)
		case <-time.After(jobPoll):
		}
		if err := c.call(ctx, http.MethodGet, m.path("/jobs/"+url.PathEscape(j.ID)), nil, &j); err != nil {
			return j, err
		}
	}
	if j.State != "succeeded" {
		return j, fmt.Errorf("%s: %s", j.Title, j.Message)
	}
	return j, nil
}
