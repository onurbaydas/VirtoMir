// Package engines manages application containers on the container engines a host already has:
// Docker and Podman through their HTTP API on the local UNIX socket, containerd through
// nerdctl (read-only through ctr when nerdctl is not installed). Nothing is kept by VirtoMir:
// the engine is the only source of truth, so its own tools can be used next to it.
package engines

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	// ErrNotFound: no such engine, container, image, volume or network.
	ErrNotFound = errors.New("not found")
	// ErrInvalid: a request VirtoMir or the engine refuses as malformed.
	ErrInvalid = errors.New("invalid")
	// ErrBusy: refused in the current state (in use, name taken, engine not running).
	ErrBusy = errors.New("refused")
)

// The engines VirtoMir knows. The names are the API's.
const (
	Docker     = "docker"
	Podman     = "podman"
	Containerd = "containerd"
)

// IDs in the order they are shown.
var IDs = []string{Docker, Podman, Containerd}

// Info is one engine on this host.
type Info struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// State: running, stopped (installed, not answering) or missing (not installed).
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	// ReadOnly: containers can be listed but not changed; Message says what is missing.
	ReadOnly bool   `json:"readOnly,omitempty"`
	Message  string `json:"message,omitempty"`
}

// Port is a container port, published on the host when HostPort is set.
type Port struct {
	HostIP        string `json:"hostIp,omitempty"`
	HostPort      int    `json:"hostPort,omitempty"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol"`
}

// Mount is a host folder or a volume inside a container.
type Mount struct {
	// Type: bind or volume (engines also report tmpfs and others).
	Type string `json:"type"`
	// Source is the host folder, or the volume's name.
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// Container is one row of the list.
type Container struct {
	Engine string `json:"engine"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	// State: created, running, paused, restarting, exited, dead or unknown.
	State string `json:"state"`
	// Health is the image's own health check: healthy, unhealthy, starting or "".
	Health   string    `json:"health,omitempty"`
	ExitCode int       `json:"exitCode,omitempty"`
	Created  time.Time `json:"created,omitzero"`
	Ports    []Port    `json:"ports"`
	// Stack is the Compose project it belongs to, Service its name there.
	Stack   string `json:"stack,omitempty"`
	Service string `json:"service,omitempty"`
	// ManagedBy names who owns the container when it is not the user: kubernetes and ceph
	// containers are not changed from here, systemd ones (Quadlet) belong to a unit.
	ManagedBy string `json:"managedBy,omitempty"`
}

// Detail is everything the container's page shows.
type Detail struct {
	Container
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	Command  []string  `json:"command"`
	// Arguments are what the image's entry point is given: the command of a Spec. Empty for
	// containerd, which does not tell them apart from the entry point.
	Arguments []string          `json:"arguments"`
	Env       []string          `json:"env"`
	Labels    map[string]string `json:"labels"`
	Mounts    []Mount           `json:"mounts"`
	Networks  []Attachment      `json:"networks"`
	Settings
	Hostname   string `json:"hostname,omitempty"`
	User       string `json:"user,omitempty"`
	Privileged bool   `json:"privileged,omitempty"`
	// HostNetwork: it shares the host's network, so every port it opens is open on the host.
	HostNetwork bool `json:"hostNetwork,omitempty"`
}

// Attachment is a container's adapter on a network.
type Attachment struct {
	Name    string `json:"name"`
	Address string `json:"address,omitempty"`
}

// Settings are what can be changed on an existing container.
type Settings struct {
	// Restart: no, on-failure, always or unless-stopped.
	Restart   string  `json:"restart"`
	MemoryMiB int64   `json:"memoryMiB"` // 0: no limit
	CPUs      float64 `json:"cpus"`      // 0: no limit
}

// Spec is a new container.
type Spec struct {
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	Command []string `json:"command"`
	Env     []string `json:"env"`
	Ports   []Port   `json:"ports"`
	Mounts  []Mount  `json:"mounts"`
	Network string   `json:"network"`
	Settings
	// Set by VirtoMir only, never by a request: device nodes of the host (GPUs), and a
	// container that gains no rights, with a limit on its processes.
	Devices  []string          `json:"-"`
	Labels   map[string]string `json:"-"`
	Confined bool              `json:"-"`
}

// Limits of a confined container.
const confinedPIDs = 4096

// deviceLabel lets a container use device nodes on hosts with SELinux; others ignore it. The
// type made for devices (container_device_t) has no network, and the switch that allows them
// (container_use_devices) would be for every container of the host.
const deviceLabel = "label=disable"

// securityOpts of a new container.
func (s Spec) securityOpts() []string {
	var out []string
	if s.Confined {
		out = append(out, "no-new-privileges")
	}
	if len(s.Devices) > 0 {
		out = append(out, deviceLabel)
	}
	return out
}

// Stats is a running container's use of the host.
type Stats struct {
	Engine string `json:"engine"`
	ID     string `json:"id"`
	// CPUPercent: 100 is one whole CPU; nil until two samples were taken.
	CPUPercent  *float64 `json:"cpuPercent"`
	MemoryBytes uint64   `json:"memoryBytes"`
	MemoryLimit uint64   `json:"memoryLimit,omitempty"`
	RxBytes     uint64   `json:"rxBytes"`
	TxBytes     uint64   `json:"txBytes"`
	PIDs        uint64   `json:"pids"`
}

// Image is a pulled image.
type Image struct {
	Engine    string    `json:"engine"`
	ID        string    `json:"id"`
	Tags      []string  `json:"tags"`
	SizeBytes int64     `json:"sizeBytes"`
	Created   time.Time `json:"created,omitzero"`
	// UsedBy are the containers made from it.
	UsedBy []string `json:"usedBy"`
}

// Volume is a named volume.
type Volume struct {
	Engine string   `json:"engine"`
	Name   string   `json:"name"`
	Driver string   `json:"driver"`
	Path   string   `json:"path"`
	UsedBy []string `json:"usedBy"`
}

// Network is a container network (not a libvirt one).
type Network struct {
	Engine  string `json:"engine"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Driver  string `json:"driver"`
	Subnet  string `json:"subnet,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	// Internal: no way out to the LAN.
	Internal bool `json:"internal,omitempty"`
	// BuiltIn networks come with the engine and stay.
	BuiltIn bool `json:"builtIn,omitempty"`
}

// LogOptions choose what part of a container's log to read.
type LogOptions struct {
	Tail       int
	Follow     bool
	Timestamps bool
}

// Terminal is an interactive shell in a container.
type Terminal interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
}

// Engine is one container engine.
type Engine interface {
	Info(ctx context.Context) Info
	Containers(ctx context.Context) ([]Container, error)
	Container(ctx context.Context, id string) (Detail, error)
	Create(ctx context.Context, s Spec) (id string, err error)
	Action(ctx context.Context, id, action string) error
	Update(ctx context.Context, id string, s Settings) error
	Remove(ctx context.Context, id string, force, volumes bool) error
	Logs(ctx context.Context, id string, o LogOptions, w io.Writer) error
	Shell(ctx context.Context, id string) (Terminal, error)
	Stats(ctx context.Context) ([]Stats, error)

	Images(ctx context.Context) ([]Image, error)
	Pull(ctx context.Context, ref string, report func(string)) error
	RemoveImage(ctx context.Context, ref string) error
	Volumes(ctx context.Context) ([]Volume, error)
	CreateVolume(ctx context.Context, name string) error
	RemoveVolume(ctx context.Context, name string) error
	Networks(ctx context.Context) ([]Network, error)
	CreateNetwork(ctx context.Context, n Network) error
	RemoveNetwork(ctx context.Context, name string) error
	// Prune removes what no container uses; it returns the bytes freed (0 when unknown).
	Prune(ctx context.Context, what string) (int64, error)
}

// Runner runs a command and returns its standard output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Exec runs commands on this host.
type Exec struct{}

// Run runs name with args; an error carries what the command printed on standard error.
func (Exec) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, errors.New(msg)
	}
	return out, nil
}

// Manager reaches the engines of one host.
type Manager struct {
	Run  Runner
	Look func(string) (string, error)
	// Sockets (tests point them elsewhere).
	DockerSocket, PodmanSocket, ContainerdSocket string

	// For the engines of another server; nil: this host's sockets, terminals and programs.
	Dial   func(ctx context.Context, socket string) (net.Conn, error)
	Term   func(ctx context.Context, argv []string) (Terminal, error)
	Stream func(ctx context.Context, argv []string, w io.Writer) error
	// OneCall: a connection of Dial carries one call to its end, and no terminal.
	OneCall bool
	// Only: this one engine, at the other end of Dial; "": whatever the host has.
	Only string
	// Login is the saved sign-in of an image's registry; nil or an empty user: none.
	Login func(ctx context.Context, ref string) (user, secret string)

	once sync.Once
	all  map[string]Engine
}

// Host is the real host.
func Host() *Manager {
	return &Manager{Run: Exec{}, Look: exec.LookPath,
		DockerSocket: "/run/docker.sock", PodmanSocket: "/run/podman/podman.sock", ContainerdSocket: "/run/containerd/containerd.sock"}
}

func (m *Manager) has(cmd string) bool { _, err := m.Look(cmd); return err == nil }

// ids of the engines there may be.
func (m *Manager) ids() []string {
	if m.Only != "" {
		return []string{m.Only}
	}
	return IDs
}

func (m *Manager) engines() map[string]Engine {
	m.once.Do(func() {
		if m.Only != "" {
			name := map[string]string{Docker: "Docker", Podman: "Podman"}[m.Only]
			m.all = map[string]Engine{m.Only: newSocketEngine(m, m.Only, name, "", func() bool { return true })}
			return
		}
		m.all = map[string]Engine{
			Docker:     newSocketEngine(m, Docker, "Docker", m.DockerSocket, func() bool { return m.has("dockerd") }),
			Podman:     newSocketEngine(m, Podman, "Podman", m.PodmanSocket, func() bool { return m.has("podman") }),
			Containerd: &nerdctl{m: m, run: m.Run, has: m.has, socket: m.ContainerdSocket},
		}
	})
	return m.all
}

func (m *Manager) dial(ctx context.Context, socket string) (net.Conn, error) {
	if m != nil && m.Dial != nil {
		return m.Dial(ctx, socket)
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", socket)
}

func (m *Manager) term(ctx context.Context, argv []string) (Terminal, error) {
	if m != nil && m.Term != nil {
		return m.Term(ctx, argv)
	}
	return StartPTY(exec.CommandContext(ctx, argv[0], argv[1:]...))
}

func (m *Manager) stream(ctx context.Context, argv []string, w io.Writer) error {
	if m != nil && m.Stream != nil {
		return m.Stream(ctx, argv, w)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

// Engine is the engine called id.
func (m *Manager) Engine(id string) (Engine, error) {
	e, ok := m.engines()[id]
	if !ok {
		return nil, fmt.Errorf("%w: VirtoMir does not know the container engine %q", ErrNotFound, id)
	}
	return e, nil
}

// Infos describes every engine, installed or not.
func (m *Manager) Infos(ctx context.Context) []Info {
	ids := m.ids()
	out := make([]Info, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			out[i] = m.engines()[id].Info(c)
		})
	}
	wg.Wait()
	return out
}

// Collect asks every running engine at once; an engine that fails is named in errs and does
// not hide the others.
func Collect[T any](ctx context.Context, m *Manager, ask func(context.Context, Engine) ([]T, error)) (all []T, errs map[string]string) {
	errs = map[string]string{}
	parts := make([][]T, len(m.ids()))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i, info := range m.Infos(ctx) {
		if info.State != "running" {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			part, err := ask(c, m.engines()[info.ID])
			if err != nil {
				mu.Lock()
				errs[info.ID] = err.Error()
				mu.Unlock()
				return
			}
			parts[i] = part
		})
	}
	wg.Wait()
	all = []T{}
	for _, p := range parts {
		all = append(all, p...)
	}
	return all, errs
}

// Start starts an installed engine, now and at every boot.
func (m *Manager) Start(ctx context.Context, id string) error {
	if m.Only != "" {
		return fmt.Errorf("%w: only its API can be reached from here; start it on that host", ErrBusy)
	}
	units := map[string][]string{
		Docker: {"docker.service"},
		Podman: {"podman.socket"},
		// The CRI/nerdctl socket belongs to the service itself.
		Containerd: {"containerd.service"},
	}[id]
	if units == nil {
		return fmt.Errorf("%w: VirtoMir does not know the container engine %q", ErrNotFound, id)
	}
	for _, u := range units {
		if _, err := m.Run.Run(ctx, "systemctl", "enable", "--now", u); err != nil {
			return fmt.Errorf("start %s: %w", u, err)
		}
	}
	if id == Podman {
		// Podman has no daemon: this unit starts its "always" containers after a reboot. Old
		// packages do not have it.
		_, _ = m.Run.Run(ctx, "systemctl", "enable", "podman-restart.service")
	}
	return nil
}

// ---- Checks shared by the engines -----------------------------------------------------------

// Actions a container knows.
var Actions = []string{"start", "stop", "restart", "pause", "unpause", "kill"}

// RestartPolicies a container can have.
var RestartPolicies = []string{"no", "on-failure", "always", "unless-stopped"}

// PruneKinds are the things that can be cleaned up.
var PruneKinds = []string{"containers", "images", "volumes", "networks"}

var (
	nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	// idRE also takes containerd's "<namespace>:<id>".
	idRE     = regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9_.-]{0,75}:)?[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	refRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]{0,511}$`)
	envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
)

func checkID(id string) error {
	if !idRE.MatchString(id) {
		return fmt.Errorf("%w: %q is not a container name or ID", ErrInvalid, id)
	}
	return nil
}

func checkName(what, name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%w: the %s name takes letters, digits, dots, dashes and underscores, and starts with a letter or digit", ErrInvalid, what)
	}
	return nil
}

// NormalizeRef writes an image name out in full, so every engine means the same image:
// nginx is docker.io/library/nginx:latest.
func NormalizeRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if !refRE.MatchString(ref) || strings.Contains(ref, "//") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ":") {
		return "", fmt.Errorf("%w: %q is not an image name (like nginx or ghcr.io/owner/app:1.2)", ErrInvalid, ref)
	}
	first, rest, slash := strings.Cut(ref, "/")
	switch {
	case !slash:
		ref = "docker.io/library/" + ref
	case !strings.ContainsAny(first, ".:") && first != "localhost":
		ref = "docker.io/" + ref
	case first == "docker.io" && !strings.Contains(rest, "/"):
		ref = "docker.io/library/" + rest
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	if !strings.ContainsAny(last, ":@") {
		ref += ":latest"
	}
	return ref, nil
}

// ShortRef leaves out what NormalizeRef adds, for display.
func ShortRef(ref string) string {
	ref = strings.TrimPrefix(ref, "docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

// Check validates settings against the host's size (0: unknown).
func (s Settings) Check(hostMemoryMiB int64, hostCPUs int) error {
	switch {
	case !slices.Contains(RestartPolicies, s.Restart):
		return fmt.Errorf("%w: the restart policy is one of %s", ErrInvalid, strings.Join(RestartPolicies, ", "))
	case s.MemoryMiB < 0 || s.CPUs < 0:
		return fmt.Errorf("%w: limits cannot be negative (0 means no limit)", ErrInvalid)
	case s.MemoryMiB > 0 && s.MemoryMiB < 6:
		return fmt.Errorf("%w: the smallest memory limit is 6 MiB", ErrInvalid)
	case hostMemoryMiB > 0 && s.MemoryMiB > hostMemoryMiB:
		return fmt.Errorf("%w: %d MiB is more memory than this host has (%d MiB)", ErrInvalid, s.MemoryMiB, hostMemoryMiB)
	case hostCPUs > 0 && s.CPUs > float64(hostCPUs):
		return fmt.Errorf("%w: %g CPUs is more than this host has (%d)", ErrInvalid, s.CPUs, hostCPUs)
	case s.CPUs > 0 && s.CPUs < 0.01:
		return fmt.Errorf("%w: the smallest CPU limit is 0.01", ErrInvalid)
	}
	return nil
}

// Check validates a new container and fills in what was left out.
func (s *Spec) Check(hostMemoryMiB int64, hostCPUs int) error {
	if s.Restart == "" {
		s.Restart = "no"
	}
	if err := checkName("container", s.Name); err != nil {
		return err
	}
	ref, err := NormalizeRef(s.Image)
	if err != nil {
		return err
	}
	s.Image = ref
	if err := s.Settings.Check(hostMemoryMiB, hostCPUs); err != nil {
		return err
	}
	for _, e := range s.Env {
		if k, _, ok := strings.Cut(e, "="); !ok || !envKeyRE.MatchString(k) {
			return fmt.Errorf("%w: environment variables look like NAME=value (got %q)", ErrInvalid, k)
		}
	}
	seen := map[string]bool{}
	for i := range s.Ports {
		p := &s.Ports[i]
		if p.Protocol == "" {
			p.Protocol = "tcp"
		}
		if p.Protocol != "tcp" && p.Protocol != "udp" {
			return fmt.Errorf("%w: a port is tcp or udp", ErrInvalid)
		}
		if p.ContainerPort < 1 || p.ContainerPort > 65535 || p.HostPort < 1 || p.HostPort > 65535 {
			return fmt.Errorf("%w: ports are 1 to 65535", ErrInvalid)
		}
		if p.HostIP != "" && !validIP(p.HostIP) {
			return fmt.Errorf("%w: %q is not an IP address of this host", ErrInvalid, p.HostIP)
		}
		k := fmt.Sprintf("%s:%d/%s", p.HostIP, p.HostPort, p.Protocol)
		if seen[k] {
			return fmt.Errorf("%w: host port %d/%s is listed twice", ErrInvalid, p.HostPort, p.Protocol)
		}
		seen[k] = true
	}
	for i := range s.Mounts {
		m := &s.Mounts[i]
		if !path.IsAbs(m.Target) || path.Clean(m.Target) == "/" || strings.ContainsAny(m.Target, ",\n") {
			return fmt.Errorf("%w: the path inside the container is a full path like /data", ErrInvalid)
		}
		switch m.Type {
		case "volume":
			if err := checkName("volume", m.Source); err != nil {
				return err
			}
		case "bind":
			if !path.IsAbs(m.Source) || strings.ContainsAny(m.Source, ",\n") {
				return fmt.Errorf("%w: a host folder is a full path like /srv/data", ErrInvalid)
			}
		default:
			return fmt.Errorf("%w: a mount is a volume or a bind (host folder)", ErrInvalid)
		}
	}
	if s.Network != "" {
		return checkName("network", s.Network)
	}
	return nil
}

// managedBy tells who owns a container from its labels and name.
func managedBy(labels map[string]string, name string) string {
	switch {
	case labels["io.kubernetes.pod.name"] != "" || labels["io.cri-containerd.kind"] != "":
		return "kubernetes"
	case strings.EqualFold(labels["ceph"], "true") || cephName.MatchString(name):
		return "ceph"
	case labels["PODMAN_SYSTEMD_UNIT"] != "":
		return "systemd"
	}
	return ""
}

// cephName matches what cephadm calls its daemons: ceph-<fsid>-osd-0.
var cephName = regexp.MustCompile(`^ceph-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-`)

// Changeable refuses changes to containers another system would fight over: removing a Ceph
// OSD's container or a Kubernetes pod's here loses data or is undone at once.
func Changeable(c Container) error {
	switch c.ManagedBy {
	case "kubernetes":
		return fmt.Errorf("%w: %s belongs to Kubernetes, which would undo the change; use kubectl or the Kubernetes page", ErrBusy, c.Name)
	case "ceph":
		return fmt.Errorf("%w: %s is a Ceph daemon; manage it on the Ceph page, or data may be lost", ErrBusy, c.Name)
	}
	return nil
}
