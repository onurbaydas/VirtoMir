// Package hypervisors manages machines that do not run on this host's QEMU driver: other
// libvirt drivers (Cloud Hypervisor, Xen, bhyve), Incus, Firecracker and crosvm microVMs, and
// KubeVirt. QEMU/KVM stays the main road with everything VirtoMir offers (internal/virt);
// these get what they all share: a list, create, power, console, snapshots where the
// hypervisor has them, and delete. ADR-0084.
//
// Xen and bhyve need a host of their own, so a libvirt driver can also be reached over SSH.
package hypervisors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/sealed"
)

// The errors are the container engines' own, so the API answers both alike.
var (
	ErrNotFound = engines.ErrNotFound
	ErrInvalid  = engines.ErrInvalid
	ErrBusy     = engines.ErrBusy
)

func invalidf(format string, a ...any) error {
	return &refusal{ErrInvalid, fmt.Errorf(format, a...)}
}

func refusedf(format string, a ...any) error {
	return &refusal{ErrBusy, fmt.Errorf(format, a...)}
}

// refusal is of a kind the API gives a status to, and says only what a person can use.
type refusal struct{ kind, why error }

func (r *refusal) Error() string   { return r.why.Error() }
func (r *refusal) Unwrap() []error { return []error{r.kind, r.why} }

// The kinds of hypervisor. The names are the API's; a remote one is called kind@name.
const (
	CloudHypervisor = "ch"
	Xen             = "xen"
	Bhyve           = "bhyve"
	Incus           = "incus"
	Firecracker     = "firecracker"
	Crosvm          = "crosvm"
	KubeVirt        = "kubevirt"
)

// Kinds in the order they are shown.
var Kinds = []string{Incus, CloudHypervisor, Firecracker, Crosvm, KubeVirt, Xen, Bhyve}

var kindNames = map[string]string{CloudHypervisor: "Cloud Hypervisor", Xen: "Xen", Bhyve: "bhyve", Incus: "Incus",
	Firecracker: "Firecracker", Crosvm: "crosvm", KubeVirt: "KubeVirt", Proxmox: "Proxmox VE", VMware: "VMware vSphere", HyperV: "Hyper-V",
	XCPng: "XCP-ng and XenServer", KVM: "KVM", OVirt: "oVirt", Nutanix: "Nutanix AHV", OpenStack: "OpenStack"}

// remoteKinds can be reached on another host: the platforms, libvirt drivers over SSH, Incus
// over HTTPS.
var remoteKinds = append(slices.Clone(Platforms), Incus, Xen, Bhyve, CloudHypervisor)

// Info is one hypervisor.
type Info struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Address is the user@host of a remote one.
	Address string `json:"address,omitempty"`
	// State: running, stopped (installed, not answering) or missing.
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Message string `json:"message,omitempty"`
	// Product is what it calls itself, like "VMware ESXi".
	Product string `json:"product,omitempty"`
	// Cloud: it is an account of a public cloud.
	Cloud bool `json:"cloud,omitempty"`
}

// Machine is one row of the list.
type Machine struct {
	Hypervisor string `json:"hypervisor"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	// Type: vm, container or microvm.
	Type string `json:"type"`
	// State: running, paused, stopped, starting, failed or unknown.
	State     string   `json:"state"`
	VCPUs     int      `json:"vcpus"`
	MemoryMiB int64    `json:"memoryMiB"`
	Image     string   `json:"image,omitempty"`
	Addresses []string `json:"addresses"`
	Autostart bool     `json:"autostart"`
	// Group is the Incus project or Kubernetes namespace.
	Group   string    `json:"group,omitempty"`
	Created time.Time `json:"created,omitzero"`
	// Node is the host of the platform it is on; Template says that it is one.
	Node     string `json:"node,omitempty"`
	Template bool   `json:"template,omitempty"`
	// Project and Owner are VirtoMir's own notes about it (tags.go).
	Project string `json:"project,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Usage   *Usage `json:"usage,omitempty"`
	// Size is the cloud's name for its CPUs and memory; Monthly what it costs a month at list
	// prices when it runs all the time, 0 when nobody knows.
	Size     string  `json:"size,omitempty"`
	Monthly  float64 `json:"monthly,omitempty"`
	Currency string  `json:"currency,omitempty"`

	raw counters // what Usage's rates are made of
}

// Disk of a machine.
type Disk struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	SizeBytes uint64 `json:"sizeBytes,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

// NIC of a machine.
type NIC struct {
	Name    string `json:"name"`
	Network string `json:"network"`
	MAC     string `json:"mac,omitempty"`
}

// Snapshot of a machine.
type Snapshot struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created,omitzero"`
}

// Detail is everything a machine's page shows.
type Detail struct {
	Machine
	Disks []Disk `json:"disks"`
	NICs  []NIC  `json:"nics"`
	// Actions that make sense now, of Actions.
	Actions []string `json:"actions"`
	// Console: it has one, and it can be opened now.
	Console bool `json:"console"`
	// CanSnapshot: the hypervisor has snapshots for it.
	CanSnapshot bool       `json:"canSnapshot"`
	Snapshots   []Snapshot `json:"snapshots"`
	// Definition is the hypervisor's own (XML, YAML or JSON), read-only.
	Definition string `json:"definition"`
	// Can is what else this machine allows: change, clone, migrate, screen, link, backup,
	// import, delete.
	Can []string `json:"can"`
	// Nodes it could move to.
	Nodes []string `json:"nodes,omitempty"`
	// Firewall of the cloud in front of it; FixedAddress: its public address stays its own.
	Firewall     *clouds.Firewall `json:"firewall,omitempty"`
	FixedAddress bool             `json:"fixedAddress,omitempty"`
}

// Choice is an entry of a list the user picks from.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
	// Types it fits; none: all.
	Types []string `json:"types,omitempty"`
	// Arch of an image: it starts on sizes with the same.
	Arch string `json:"arch,omitempty"`
}

// Size is a set of CPUs and memory a cloud sells; Monthly 0: nobody knows the price.
type Size struct {
	Name      string  `json:"name"`
	VCPUs     int     `json:"vcpus"`
	MemoryMiB int64   `json:"memoryMiB"`
	DiskGiB   int64   `json:"diskGiB,omitempty"` // comes with it
	Arch      string  `json:"arch,omitempty"`
	Monthly   float64 `json:"monthly,omitempty"`
}

// Options are what a new machine can be made of. An empty list means that the question does
// not exist for this hypervisor.
type Options struct {
	Types    []Choice `json:"types"`
	Images   []Choice `json:"images"`
	Kernels  []Choice `json:"kernels"`
	Networks []Choice `json:"networks"`
	Storages []Choice `json:"storages"`
	Groups   []Choice `json:"groups"`
	// SSHKey: a key can be put into the machine. Otherwise the image decides who may sign in.
	SSHKey bool `json:"sshKey"`
	// Autostart: it can be started with the host.
	Autostart bool `json:"autostart"`
	// Missing says what has to happen first, when a machine cannot be created yet.
	Missing string `json:"missing,omitempty"`
	// Download offers a ready-made image and kernel (Prepare).
	Download string `json:"download,omitempty"`
	// SSHKeyNeeded: nobody could sign in without one.
	SSHKeyNeeded bool `json:"sshKeyNeeded,omitempty"`
	// Regional: the groups are regions, each with its own options; these are the ones of Region.
	Regional bool   `json:"regional,omitempty"`
	Region   string `json:"region,omitempty"`
	// Sizes replace the choice of CPUs and memory; prices are in Currency.
	Sizes    []Size `json:"sizes,omitempty"`
	Currency string `json:"currency,omitempty"`
	// ChooseDisk: the disk is not part of the size; it has at least MinDiskGiB.
	ChooseDisk bool  `json:"chooseDisk,omitempty"`
	MinDiskGiB int64 `json:"minDiskGiB,omitempty"`
}

// Spec is a new machine.
type Spec struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Image     string `json:"image"`
	Kernel    string `json:"kernel"`
	VCPUs     int    `json:"vcpus"`
	MemoryMiB int64  `json:"memoryMiB"`
	DiskGiB   int64  `json:"diskGiB"`
	Network   string `json:"network"`
	Storage   string `json:"storage"`
	Group     string `json:"group"`
	SSHKey    string `json:"sshKey"`
	Autostart bool   `json:"autostart"`
	Start     bool   `json:"start"`
	// Size is one of Options.Sizes; it says how many CPUs and how much memory.
	Size string `json:"size"`
}

// Actions a machine may know.
var Actions = []string{"start", "shutdown", "reboot", "poweroff", "pause", "resume"}

// Hypervisor is one of them.
type Hypervisor interface {
	Info(ctx context.Context) Info
	Machines(ctx context.Context) ([]Machine, error)
	Machine(ctx context.Context, id string) (Detail, error)
	Options(ctx context.Context) (Options, error)
	Create(ctx context.Context, s Spec, report func(string)) (id string, err error)
	Action(ctx context.Context, id, action string) error
	// Delete removes the machine and its own disks.
	Delete(ctx context.Context, id string) error
	Console(ctx context.Context, id string) (engines.Terminal, error)
	// Snapshot takes, restores or deletes ("take", "restore", "delete") the snapshot name.
	Snapshot(ctx context.Context, id, do, name string) error
}

// Preparer can fetch what its machines need (Options.Download).
type Preparer interface {
	Prepare(ctx context.Context, report func(string)) error
}

// noSnapshots is embedded by hypervisors without them.
type noSnapshots struct{}

func (noSnapshots) Snapshot(context.Context, string, string, string) error {
	return refusedf("this hypervisor has no snapshots")
}

// Remote is a hypervisor on another host.
type Remote struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Address string `json:"address"` // user@host[:port] over SSH, host[:port] over HTTPS
	// Username and Password sign in to a platform's API. The password is kept encrypted, apart
	// from the rest, and never given out.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Region   string `json:"region,omitempty"` // OpenStack
	// SSH is root@host where this host's key also opens a Proxmox VE host, for its disks.
	SSH string `json:"ssh,omitempty"`
	// Token is what "incus config trust add" prints; it is used once and not kept.
	Token string `json:"token,omitempty"`
	// Fingerprint is the SHA-256 of the certificate somebody recognised, or, with Incus, of the
	// one its token names.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// ID is how the API calls it.
func (r Remote) ID() string { return r.Kind + "@" + r.Name }

type config struct {
	Remotes []Remote `json:"remotes"`
	// Kubeconfig reaches the cluster with KubeVirt; empty: the one of this host's own
	// Kubernetes, if it has one.
	Kubeconfig string `json:"kubeconfig,omitempty"`
	// ClientCert and ClientKey (PEM) are what remote Incus servers know this host by.
	ClientCert string `json:"clientCert,omitempty"`
	ClientKey  string `json:"clientKey,omitempty"`
	// Tags: Key → the project and the owner of a machine.
	Tags map[string]Tag `json:"tags,omitempty"`
}

// Manager reaches every hypervisor of this host.
type Manager struct {
	log  *slog.Logger
	path string
	mu   sync.Mutex
	cfg  config
	all  map[string]Hypervisor
	sys  system

	accounts *imports.Accounts // of public clouds, may be nil

	secrets map[string]string // Remote.ID → password
	sealed  *sealed.File
	watch   watcher
	turns   sync.Map // machine key → chan struct{}: one scheduled run at a time
}

// system is what the hypervisors use of the host; tests replace it.
type system struct {
	run         engines.Runner
	look        func(string) (string, error)
	incusSocket string
	dir         string // the microVMs, next to -state-dir
	exists      func(string) bool
	kubeconfigs []string
	libvirt     func(kind string) string // the local socket of a libvirt driver
}

func hostSystem(stateDir string) system {
	if stateDir == "" {
		stateDir = "/var/lib/virtomir"
	}
	return system{run: engines.Exec{}, look: exec.LookPath, incusSocket: "/var/lib/incus/unix.socket",
		// Not inside it: removing VirtoMir deletes its state, and machines have to survive that.
		dir: filepath.Clean(stateDir) + "-microvm", exists: func(p string) bool { _, err := os.Stat(p); return err == nil },
		kubeconfigs: []string{"/etc/rancher/k3s/k3s.yaml", "/etc/rancher/rke2/rke2.yaml", "/etc/kubernetes/admin.conf"},
		libvirt:     localSocket}
}

// Open reads -state-dir/hypervisors.json (0600: it can hold a kubeconfig).
func Open(stateDir string, log *slog.Logger) (*Manager, error) {
	return open(stateDir, hostSystem(stateDir), log)
}

func open(stateDir string, sys system, log *slog.Logger) (*Manager, error) {
	m := &Manager{log: log, path: filepath.Join(stateDir, "hypervisors.json"), sys: sys, secrets: map[string]string{}}
	m.watch.open(stateDir, log)
	if stateDir == "" { // kept in memory
		m.path = ""
		m.build()
		return m, nil
	}
	raw, err := os.ReadFile(m.path)
	if err == nil {
		err = json.Unmarshal(raw, &m.cfg)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", m.path, err)
	}
	if m.sealed, err = sealed.Open(filepath.Join(stateDir, "hypervisors.secrets"), &m.secrets); err != nil {
		log.Error("the passwords of other hosts cannot be read; add those hosts again", "err", err)
		m.secrets = map[string]string{}
	}
	m.build()
	return m, nil
}

// build makes the hypervisors from the settings; the ones that stay keep their connection.
func (m *Manager) build() {
	old := m.all
	m.all = map[string]Hypervisor{}
	keep := func(id string, make func() Hypervisor) {
		if h, ok := old[id]; ok {
			m.all[id] = h
			return
		}
		m.all[id] = make()
	}
	for _, k := range []string{CloudHypervisor, Xen, Bhyve} {
		keep(k, func() Hypervisor { return newLibvirt(k, k, "", m.sys, m.log) })
	}
	keep(Incus, func() Hypervisor { return newIncus(m.sys.incusSocket, m.sys.look) })
	keep(Firecracker, func() Hypervisor { return newMicroVM(Firecracker, m.sys, m.log) })
	keep(Crosvm, func() Hypervisor { return newMicroVM(Crosvm, m.sys, m.log) })
	m.all[KubeVirt] = newKubeVirt(m.cfg.Kubeconfig, m.sys)
	for _, r := range m.cfg.Remotes {
		r.Password = m.secrets[r.ID()]
		keep(r.ID(), func() Hypervisor { return m.remote(r) })
	}
	for _, c := range m.cloudAccounts() {
		if h, ok := old[CloudID(c)]; ok {
			m.all[CloudID(c)] = h
			continue
		}
		h, err := newCloud(c)
		if err != nil {
			m.log.Warn("a cloud account cannot be used", "account", c.Name, "err", err)
			continue
		}
		m.all[h.id] = h
	}
	for id, h := range old {
		if m.all[id] == nil {
			if c, ok := h.(interface{ close() }); ok {
				go c.close()
			}
		}
	}
}

func (m *Manager) save() error {
	if m.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(m.path, raw, 0o600)
}

func (m *Manager) list() (ids []string, all map[string]Hypervisor) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids = slices.Clone(Kinds)
	for _, r := range m.cfg.Remotes {
		ids = append(ids, r.ID())
	}
	for _, c := range m.cloudAccounts() {
		if id := CloudID(c); m.all[id] != nil && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	all = make(map[string]Hypervisor, len(m.all))
	for k, v := range m.all {
		all[k] = v
	}
	return ids, all
}

// Get is the hypervisor called id.
func (m *Manager) Get(id string) (Hypervisor, error) {
	_, all := m.list()
	h, ok := all[id]
	if !ok {
		return nil, fmt.Errorf("%w: VirtoMir does not know the hypervisor %q", ErrNotFound, id)
	}
	return h, nil
}

// Infos describes every hypervisor, installed or not.
func (m *Manager) Infos(ctx context.Context) []Info {
	ids, all := m.list()
	out := make([]Info, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			out[i] = m.info(c, id, all[id])
		})
	}
	wg.Wait()
	return out
}

// Machines are those of every hypervisor that answers; one that fails is named in errs.
func (m *Manager) Machines(ctx context.Context) (out []Machine, errs map[string]string) {
	_, all := m.list()
	infos := m.Infos(ctx)
	errs = map[string]string{}
	parts := make([][]Machine, len(infos))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, info := range infos {
		if info.State != "running" {
			if info.Address != "" { // somebody added it: silence would look like "no machines"
				mu.Lock()
				errs[info.ID] = info.Message
				mu.Unlock()
				parts[i], _ = m.Before(info.ID)
			}
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			ms, err := within(c, func() ([]Machine, error) { return all[info.ID].Machines(c) })
			if err != nil {
				mu.Lock()
				errs[info.ID] = err.Error()
				mu.Unlock()
				if len(ms) == 0 {
					ms, _ = m.Before(info.ID)
				}
			}
			parts[i] = ms
		})
	}
	wg.Wait()
	out = []Machine{}
	for _, p := range parts {
		out = append(out, p...)
	}
	m.watch.rates(out)
	m.tagged(out)
	return out, errs
}

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$`)
	remoteRE = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,63}@([a-zA-Z0-9]([a-zA-Z0-9.-]{0,252})|\[[0-9a-fA-F:.]+\])(:[0-9]{1,5})?$`)
	sshKeyRE = regexp.MustCompile(`^(ssh-(ed25519|rsa)|ecdsa-sha2-nistp(256|384|521)|sk-(ssh-ed25519|ecdsa-sha2-nistp256)@openssh\.com) [A-Za-z0-9+/=]+( [^\n\r]*)?$`)
)

func (m *Manager) keepRemote(r Remote) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.ContainsFunc(m.cfg.Remotes, func(o Remote) bool { return o.ID() == r.ID() }) {
		return refusedf("there is already a host called %s", r.Name)
	}
	if err := m.keepSecret(r.ID(), r.Password); err != nil {
		return err
	}
	r.Password, r.Token = "", ""
	m.cfg.Remotes = append(m.cfg.Remotes, r)
	if err := m.save(); err != nil {
		m.cfg.Remotes = m.cfg.Remotes[:len(m.cfg.Remotes)-1]
		_ = m.keepSecret(r.ID(), "")
		return err
	}
	m.build()
	return nil
}

// RemoveRemote forgets a host; its machines stay as they are.
func (m *Manager) RemoveRemote(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.cfg.Remotes, func(r Remote) bool { return r.ID() == id })
	if i < 0 {
		return fmt.Errorf("%w: no such host", ErrNotFound)
	}
	old := slices.Clone(m.cfg.Remotes)
	m.cfg.Remotes = slices.Delete(m.cfg.Remotes, i, i+1)
	if err := m.save(); err != nil {
		m.cfg.Remotes = old
		return err
	}
	if err := m.keepSecret(id, ""); err != nil {
		m.log.Warn("the password of a removed host stays in its file", "host", id, "err", err)
	}
	m.watch.forget(id)
	m.untag(id + ":")
	m.build()
	return nil
}

// SetKubeconfig uses another cluster for KubeVirt after reaching it once; "" goes back to
// this host's own.
func (m *Manager) SetKubeconfig(ctx context.Context, kc string) (Info, error) {
	kv := newKubeVirt(kc, m.sys)
	if kc != "" {
		if _, err := parseKubeconfig([]byte(kc), nil); err != nil {
			return Info{}, err
		}
	}
	info := kv.Info(ctx)
	if kc != "" && info.State != "running" {
		return Info{}, refusedf("%s", info.Message)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.cfg.Kubeconfig
	m.cfg.Kubeconfig = kc
	if err := m.save(); err != nil {
		m.cfg.Kubeconfig = old
		return Info{}, err
	}
	m.build()
	return info, nil
}

// Run keeps the microVMs that start with the host running and their logs small, until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	_, all := m.list()
	for _, h := range all {
		if v, ok := h.(*microVM); ok {
			v.autostart(ctx)
		}
	}
	go m.watchRemotes(ctx)
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, h := range all {
				if v, ok := h.(*microVM); ok {
					v.trimLogs()
				}
			}
		}
	}
}

// check refuses what no hypervisor takes. hostMiB and hostCPUs are 0 where the machine runs
// on another host.
func (s *Spec) check(o Options, hostCPUs int, hostMiB int64) error {
	s.Name, s.SSHKey = strings.TrimSpace(s.Name), strings.TrimSpace(s.SSHKey)
	if !nameRE.MatchString(s.Name) {
		return invalidf("the name takes small letters, digits and dashes (at most 42)")
	}
	if o.Missing != "" {
		return refusedf("%s", o.Missing)
	}
	if s.VCPUs < 1 || s.VCPUs > 512 || hostCPUs > 0 && s.VCPUs > hostCPUs {
		return invalidf("choose between 1 and %d CPUs", max(hostCPUs, 1))
	}
	if s.MemoryMiB < 64 || hostMiB > 0 && s.MemoryMiB > hostMiB {
		return invalidf("the memory must be between 64 MiB and what the host has (%d MiB)", hostMiB)
	}
	if s.DiskGiB < 0 || s.DiskGiB > 64<<10 {
		return invalidf("the disk size is not usable")
	}
	if s.SSHKey != "" && !sshKeyRE.MatchString(s.SSHKey) {
		return invalidf("this is not a public SSH key (a line like: ssh-ed25519 AAAA… name)")
	}
	for _, c := range []struct {
		what  string
		value *string
		from  []Choice
	}{{"type", &s.Type, o.Types}, {"image", &s.Image, o.Images}, {"kernel", &s.Kernel, o.Kernels}, {"network", &s.Network, o.Networks},
		{"storage", &s.Storage, o.Storages}, {"group", &s.Group, o.Groups}} {
		if *c.value == "" && len(c.from) == 1 {
			*c.value = c.from[0].Value
		}
		if len(c.from) == 0 {
			if *c.value != "" {
				return invalidf("this hypervisor has no choice of %s", c.what)
			}
			continue
		}
		i := slices.IndexFunc(c.from, func(x Choice) bool { return x.Value == *c.value })
		if i < 0 {
			return invalidf("choose the %s from the list", c.what)
		}
		if ts := c.from[i].Types; len(ts) > 0 && !slices.Contains(ts, s.Type) {
			return invalidf("this %s does not fit the type of machine", c.what)
		}
	}
	return nil
}

// actionsFor are the usual ones for a state.
func actionsFor(state string, pause bool) []string {
	switch state {
	case "running":
		a := []string{"shutdown", "reboot", "poweroff"}
		if pause {
			a = append(a, "pause")
		}
		return a
	case "paused":
		return []string{"resume", "poweroff"}
	case "starting":
		return []string{"poweroff"}
	}
	return []string{"start"}
}
