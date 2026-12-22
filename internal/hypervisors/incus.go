package hypervisors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"gopkg.in/yaml.v3"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// Incus through its REST API on the local socket: its containers and its virtual machines, in
// every project. An instance's ID is "project:name".

const incusImages = "https://images.linuxcontainers.org"

// incusCatalogue are aliases of the public image server; every one exists as a container and,
// as "…/cloud" too, with cloud-init, which puts the SSH key in.
var incusCatalogue = []Choice{
	{Value: "debian/13/cloud", Label: "Debian 13"}, {Value: "debian/12/cloud", Label: "Debian 12"},
	{Value: "ubuntu/24.04/cloud", Label: "Ubuntu 24.04 LTS"}, {Value: "ubuntu/22.04/cloud", Label: "Ubuntu 22.04 LTS"},
	{Value: "fedora/43/cloud", Label: "Fedora 43"}, {Value: "rockylinux/9/cloud", Label: "Rocky Linux 9"},
	{Value: "almalinux/9/cloud", Label: "AlmaLinux 9"}, {Value: "alpine/3.22/cloud", Label: "Alpine Linux 3.22"},
	{Value: "archlinux/current/cloud", Label: "Arch Linux"}, {Value: "opensuse/tumbleweed/cloud", Label: "openSUSE Tumbleweed"},
}

type incus struct {
	id, name string // Incus, or incus@<name>
	address  string // host:port of a remote one
	base     string
	look     func(string) (string, error)
	http     *http.Client
}

func newIncus(socket string, look func(string) (string, error)) *incus {
	return &incus{id: Incus, name: kindNames[Incus], base: "http://incus", look: look, http: &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost: 4,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
		},
	}}}
}

type incusReply struct {
	Type       string          `json:"type"`
	StatusCode int             `json:"status_code"`
	ErrorCode  int             `json:"error_code"`
	Error      string          `json:"error"`
	Operation  string          `json:"operation"`
	Metadata   json.RawMessage `json:"metadata"`
}

func (h *incus) call(ctx context.Context, method, path string, in, out any) (incusReply, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return incusReply{}, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return incusReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := h.http.Do(req)
	if err != nil {
		return incusReply{}, fmt.Errorf("incus does not answer: %w", err)
	}
	defer res.Body.Close()
	var r incusReply
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&r); err != nil {
		return r, fmt.Errorf("incus answered %s with something else than JSON", res.Status)
	}
	if r.Type == "error" {
		switch r.ErrorCode {
		case http.StatusNotFound:
			return r, fmt.Errorf("%w: %s", ErrNotFound, r.Error)
		case http.StatusBadRequest:
			return r, refusedf("%s", r.Error) // also "The instance is already running"
		case http.StatusConflict, http.StatusPreconditionFailed:
			return r, refusedf("%s", r.Error)
		}
		return r, errors.New("incus: " + r.Error)
	}
	if out != nil {
		if err := json.Unmarshal(r.Metadata, out); err != nil {
			return r, fmt.Errorf("incus answer: %w", err)
		}
	}
	return r, nil
}

// operation is the answer of a long call.
type incusOperation struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Err      string `json:"err"`
	Metadata struct {
		Fds      map[string]string `json:"fds"`
		Download string            `json:"download_progress"`
	} `json:"metadata"`
}

// change makes a call and waits for the operation it started, reporting a download.
func (h *incus) change(ctx context.Context, method, path string, in any, report func(string)) error {
	r, err := h.call(ctx, method, path, in, nil)
	if err != nil || r.Type != "async" {
		return err
	}
	for {
		var op incusOperation
		_, err := h.call(ctx, http.MethodGet, r.Operation+"/wait?timeout=2", nil, &op)
		if err != nil {
			if ctx.Err() != nil { // given up: Incus should not go on alone
				stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_, _ = h.call(stop, http.MethodDelete, r.Operation, nil, nil)
				cancel()
			}
			return err
		}
		switch op.Status {
		case "Success":
			return nil
		case "Failure", "Cancelled":
			return refusedf("%s", op.Err)
		}
		if report != nil && op.Metadata.Download != "" {
			report("Downloading the image: " + op.Metadata.Download)
		}
	}
}

func (h *incus) Info(ctx context.Context) Info {
	in := Info{ID: h.id, Kind: Incus, Name: h.name, Address: h.address, State: "missing", Message: "Incus is not installed (Debian 13, Ubuntu 24.04: apt install incus; Fedora: dnf install incus), or not set up yet."}
	var s struct {
		Environment struct {
			Version string `json:"server_version"`
		} `json:"environment"`
	}
	if _, err := h.call(ctx, http.MethodGet, "/1.0", nil, &s); err != nil {
		if h.address != "" {
			in.State, in.Message = "stopped", err.Error()
		} else if _, lerr := h.look("incus"); lerr == nil {
			in.State, in.Message = "stopped", "Incus is installed but does not answer (systemctl status incus)."
		}
		return in
	}
	in.State, in.Version, in.Message = "running", s.Environment.Version, ""
	return in
}

type incusInstance struct {
	Name           string                       `json:"name"`
	Project        string                       `json:"project"`
	Type           string                       `json:"type"`
	Status         string                       `json:"status"`
	Created        time.Time                    `json:"created_at"`
	Config         map[string]string            `json:"config"`
	ExpandedConfig map[string]string            `json:"expanded_config"`
	Devices        map[string]map[string]string `json:"expanded_devices"`
	State          *struct {
		Memory struct {
			Total int64 `json:"total"`
		} `json:"memory"`
		Network map[string]struct {
			Hwaddr    string `json:"hwaddr"`
			Addresses []struct {
				Address, Scope string
			} `json:"addresses"`
		} `json:"network"`
	} `json:"state"`
	Snapshots []struct {
		Name    string    `json:"name"`
		Created time.Time `json:"created_at"`
	} `json:"snapshots"`
}

func (h *incus) machine(i incusInstance) Machine {
	m := Machine{Hypervisor: h.id, ID: i.Project + ":" + i.Name, Name: i.Name, Type: "container", State: "unknown", Group: i.Project, Created: i.Created, Addresses: []string{}}
	if i.Type == "virtual-machine" {
		m.Type = "vm"
	}
	switch i.Status {
	case "Running", "Ready":
		m.State = "running"
	case "Stopped":
		m.State = "stopped"
	case "Frozen":
		m.State = "paused"
	case "Starting", "Stopping":
		m.State = "starting"
	case "Error":
		m.State = "failed"
	}
	cfg := i.ExpandedConfig
	m.VCPUs = cpuCount(cfg["limits.cpu"])
	m.MemoryMiB = parseSize(cfg["limits.memory"]) >> 20
	if m.Type == "vm" { // Incus' defaults for virtual machines
		m.VCPUs = max(m.VCPUs, 1)
		if m.MemoryMiB == 0 {
			m.MemoryMiB = 1024
		}
	}
	m.Autostart = cfg["boot.autostart"] == "true"
	m.Image = cfg["image.description"]
	if i.State != nil {
		for _, name := range sortedKeys(i.State.Network) {
			for _, a := range i.State.Network[name].Addresses {
				if a.Scope == "global" {
					m.Addresses = append(m.Addresses, a.Address)
				}
			}
		}
	}
	return m
}

// cpuCount reads limits.cpu: a number, or a set to pin to ("0-3,8").
func cpuCount(s string) int {
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	n := 0
	for _, p := range strings.Split(s, ",") {
		a, b, isRange := strings.Cut(p, "-")
		if !isRange {
			b = a
		}
		lo, err1 := strconv.Atoi(a)
		hi, err2 := strconv.Atoi(b)
		if err1 != nil || err2 != nil || hi < lo {
			return 0
		}
		n += hi - lo + 1
	}
	return n
}

// parseSize reads Incus' sizes ("2GiB", "512MB", "1073741824"); 0 for a percentage.
func parseSize(s string) int64 {
	i := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	unit := ""
	if i >= 0 {
		s, unit = s[:i], strings.TrimSpace(s[i:])
	}
	n, err := strconv.ParseInt(s, 10, 64)
	mult, ok := map[string]int64{"": 1, "B": 1, "kB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40}[unit]
	if err != nil || !ok {
		return 0
	}
	return n * mult
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func (h *incus) Machines(ctx context.Context) ([]Machine, error) {
	var is []incusInstance
	if _, err := h.call(ctx, http.MethodGet, "/1.0/instances?recursion=2&all-projects=true", nil, &is); err != nil {
		return nil, err
	}
	out := make([]Machine, len(is))
	for i, in := range is {
		out[i] = h.machine(in)
	}
	return out, nil
}

// instancePath is /1.0/instances/<name><more>?project=<project>.
func instancePath(id, more string) (string, error) {
	project, name, ok := strings.Cut(id, ":")
	if !ok || project == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("%w: no such Incus instance", ErrNotFound)
	}
	return "/1.0/instances/" + url.PathEscape(name) + more + "?project=" + url.QueryEscape(project), nil
}

func (h *incus) get(ctx context.Context, id string) (incusInstance, error) {
	p, err := instancePath(id, "")
	if err != nil {
		return incusInstance{}, err
	}
	var in incusInstance
	_, err = h.call(ctx, http.MethodGet, p+"&recursion=1", nil, &in)
	return in, err
}

func (h *incus) Machine(ctx context.Context, id string) (Detail, error) {
	in, err := h.get(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	m := h.machine(in)
	d := Detail{Machine: m, Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, Actions: actionsFor(m.State, true),
		Console: m.State == "running", CanSnapshot: true}
	for _, name := range sortedKeys(in.Devices) {
		dev := in.Devices[name]
		switch dev["type"] {
		case "disk":
			src := dev["source"]
			if src == "" {
				src = dev["pool"]
			}
			d.Disks = append(d.Disks, Disk{Name: name + " (" + dev["path"] + ")", Source: src, SizeBytes: uint64(parseSize(dev["size"])), ReadOnly: dev["readonly"] == "true"})
		case "nic":
			net := dev["network"]
			if net == "" {
				net = dev["parent"]
			}
			d.NICs = append(d.NICs, NIC{Name: name, Network: net, MAC: in.ExpandedConfig["volatile."+name+".hwaddr"]})
		}
	}
	for _, s := range in.Snapshots {
		d.Snapshots = append(d.Snapshots, Snapshot{Name: s.Name, Created: s.Created})
	}
	// What "incus config show --expanded" prints, without the keys Incus keeps for itself.
	cfg := map[string]string{}
	for k, v := range in.ExpandedConfig {
		if !strings.HasPrefix(k, "volatile.") {
			cfg[k] = v
		}
	}
	raw, err := yaml.Marshal(map[string]any{"name": in.Name, "type": in.Type, "config": cfg, "devices": in.Devices})
	if err != nil {
		return Detail{}, err
	}
	d.Definition = string(raw)
	return d, nil
}

func (h *incus) Options(ctx context.Context) (Options, error) {
	o := Options{Types: []Choice{{Value: "container", Label: "System container"}, {Value: "vm", Label: "Virtual machine"}},
		SSHKey: true, Autostart: true}
	var images []struct {
		Fingerprint, Type string
		Properties        map[string]string
		Aliases           []struct{ Name string }
	}
	if _, err := h.call(ctx, http.MethodGet, "/1.0/images?recursion=1", nil, &images); err != nil {
		return o, err
	}
	for _, im := range images {
		label := im.Properties["description"]
		if len(im.Aliases) > 0 {
			label = im.Aliases[0].Name
		}
		if label == "" {
			label = im.Fingerprint[:min(12, len(im.Fingerprint))]
		}
		t := "container"
		if im.Type == "virtual-machine" {
			t = "vm"
		}
		o.Images = append(o.Images, Choice{Value: "local:" + im.Fingerprint, Label: label + " (already here)", Types: []string{t}})
	}
	o.Images = append(o.Images, incusCatalogue...)
	var nets []struct {
		Name, Type string
		Managed    bool
	}
	if _, err := h.call(ctx, http.MethodGet, "/1.0/networks?recursion=1", nil, &nets); err != nil {
		return o, err
	}
	for _, n := range nets {
		if n.Managed || n.Type == "bridge" {
			o.Networks = append(o.Networks, Choice{Value: n.Name, Label: n.Name})
		}
	}
	var pools []struct{ Name, Driver string }
	if _, err := h.call(ctx, http.MethodGet, "/1.0/storage-pools?recursion=1", nil, &pools); err != nil {
		return o, err
	}
	for _, p := range pools {
		o.Storages = append(o.Storages, Choice{Value: p.Name, Label: p.Name + " (" + p.Driver + ")"})
	}
	var projects []struct{ Name string }
	if _, err := h.call(ctx, http.MethodGet, "/1.0/projects?recursion=1", nil, &projects); err != nil {
		return o, err
	}
	for _, p := range projects {
		o.Groups = append(o.Groups, Choice{Value: p.Name, Label: p.Name})
	}
	slices.SortStableFunc(o.Groups, func(a, b Choice) int { // the default one first
		if (a.Value == "default") != (b.Value == "default") {
			if a.Value == "default" {
				return -1
			}
			return 1
		}
		return 0
	})
	if len(o.Storages) == 0 || len(o.Networks) == 0 {
		o.Missing = "Incus has no storage pool or network yet"
		o.Download = "Set Incus up with its defaults (a storage pool and a NAT network)"
	}
	return o, nil
}

// Prepare does what "incus admin init --auto" does.
func (h *incus) Prepare(ctx context.Context, report func(string)) error {
	o, err := h.Options(ctx)
	if err != nil {
		return err
	}
	if len(o.Storages) == 0 {
		report("Creating a storage pool…")
		if err := h.change(ctx, http.MethodPost, "/1.0/storage-pools", map[string]any{"name": "default", "driver": "dir"}, nil); err != nil {
			return err
		}
	}
	if len(o.Networks) == 0 {
		report("Creating a network…")
		return h.change(ctx, http.MethodPost, "/1.0/networks", map[string]any{"name": "incusbr0", "type": "bridge"}, nil)
	}
	return nil
}

func (h *incus) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	var res struct {
		CPU    struct{ Total int }
		Memory struct{ Total int64 }
	}
	if _, err := h.call(ctx, http.MethodGet, "/1.0/resources", nil, &res); err != nil {
		return "", err
	}
	if s.Group == "" {
		s.Group = "default"
	}
	if err := s.check(o, res.CPU.Total, res.Memory.Total>>20); err != nil {
		return "", err
	}
	root := map[string]string{"type": "disk", "path": "/", "pool": s.Storage}
	if s.DiskGiB > 0 {
		root["size"] = fmt.Sprintf("%dGiB", s.DiskGiB)
	}
	config := map[string]string{"limits.cpu": strconv.Itoa(s.VCPUs), "limits.memory": fmt.Sprintf("%dMiB", s.MemoryMiB), "boot.autostart": strconv.FormatBool(s.Autostart)}
	if s.SSHKey != "" {
		if strings.HasPrefix(s.Image, "local:") {
			return "", invalidf("an SSH key needs one of the images from the catalogue (they have cloud-init)")
		}
		key, _ := json.Marshal(s.SSHKey) // JSON is YAML
		config["cloud-init.user-data"] = "#cloud-config\ndisable_root: false\nssh_authorized_keys:\n  - " + string(key) + "\n"
	}
	source := map[string]string{"type": "image"}
	if fp, ok := strings.CutPrefix(s.Image, "local:"); ok {
		source["fingerprint"] = fp
	} else {
		source["mode"], source["server"], source["protocol"], source["alias"] = "pull", incusImages, "simplestreams", s.Image
	}
	typ := "container"
	if s.Type == "vm" {
		typ = "virtual-machine"
		if s.SSHKey != "" || !strings.HasPrefix(s.Image, "local:") {
			config["security.secureboot"] = "false" // most images of the public server are not signed
		}
	}
	report("Creating " + s.Name + "…")
	body := map[string]any{"name": s.Name, "type": typ, "source": source, "profiles": []string{}, "config": config,
		"devices": map[string]any{"root": root, "eth0": map[string]string{"type": "nic", "network": s.Network}}}
	if err := h.change(ctx, http.MethodPost, "/1.0/instances?project="+url.QueryEscape(s.Group), body, report); err != nil {
		return "", err
	}
	id := s.Group + ":" + s.Name
	if s.Start {
		report("Starting it…")
		if err := h.Action(ctx, id, "start"); err != nil {
			return id, fmt.Errorf("the machine was created but does not start: %w", err)
		}
	}
	return id, nil
}

func (h *incus) Action(ctx context.Context, id, action string) error {
	body := map[string]any{"timeout": 30}
	switch action {
	case "start":
		body["action"] = "start"
	case "shutdown":
		body["action"] = "stop"
	case "reboot":
		body["action"] = "restart"
	case "poweroff":
		body["action"], body["force"] = "stop", true
	case "pause":
		body["action"] = "freeze"
	case "resume":
		body["action"] = "unfreeze"
	default:
		return invalidf("no such action")
	}
	p, err := instancePath(id, "/state")
	if err != nil {
		return err
	}
	return h.change(ctx, http.MethodPut, p, body, nil)
}

func (h *incus) Delete(ctx context.Context, id string) error {
	p, err := instancePath(id, "")
	if err != nil {
		return err
	}
	return h.change(ctx, http.MethodDelete, p, nil, nil)
}

func (h *incus) Snapshot(ctx context.Context, id, do, name string) error {
	if !nameRE.MatchString(name) {
		return invalidf("the name takes small letters, digits and dashes")
	}
	more, method, body := "/snapshots/"+name, http.MethodDelete, any(nil)
	switch do {
	case "take":
		more, method, body = "/snapshots", http.MethodPost, map[string]any{"name": name}
	case "restore":
		more, method, body = "", http.MethodPut, map[string]any{"restore": name}
	case "delete":
	default:
		return invalidf("no such action")
	}
	p, err := instancePath(id, more)
	if err != nil {
		return err
	}
	return h.change(ctx, method, p, body, nil)
}

// Console is a shell in a container and the serial console of a virtual machine (its agent may
// not run yet).
func (h *incus) Console(ctx context.Context, id string) (engines.Terminal, error) {
	in, err := h.get(ctx, id)
	if err != nil {
		return nil, err
	}
	more, body := "/exec", map[string]any{"command": []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash -l; exec sh -l"},
		"interactive": true, "wait-for-websocket": true, "width": 80, "height": 24,
		"environment": map[string]string{"TERM": "xterm-256color", "HOME": "/root", "USER": "root"}}
	if in.Type == "virtual-machine" {
		more, body = "/console", map[string]any{"type": "console", "width": 80, "height": 24}
	}
	p, err := instancePath(id, more)
	if err != nil {
		return nil, err
	}
	var op incusOperation
	r, err := h.call(ctx, http.MethodPost, p, body, &op)
	if err != nil {
		return nil, err
	}
	dial := func(fd string) (*websocket.Conn, error) {
		ws, _, err := websocket.Dial(ctx, h.base+r.Operation+"/websocket?secret="+url.QueryEscape(op.Metadata.Fds[fd]), &websocket.DialOptions{HTTPClient: h.http})
		if err != nil {
			return nil, fmt.Errorf("open the console: %w", err)
		}
		ws.SetReadLimit(-1)
		return ws, nil
	}
	data, err := dial("0")
	if err != nil {
		return nil, err
	}
	control, err := dial("control")
	if err != nil {
		_ = data.CloseNow()
		return nil, err
	}
	go func() { // answers pings; nothing else comes
		for {
			if _, _, err := control.Read(ctx); err != nil {
				return
			}
		}
	}()
	return &incusTerminal{Conn: websocket.NetConn(ctx, data, websocket.MessageBinary), control: control, ctx: ctx}, nil
}

type incusTerminal struct {
	net.Conn
	control *websocket.Conn
	ctx     context.Context
	once    sync.Once
}

func (t *incusTerminal) Resize(cols, rows int) error {
	raw, _ := json.Marshal(map[string]any{"command": "window-resize", "args": map[string]string{"width": strconv.Itoa(cols), "height": strconv.Itoa(rows)}})
	return t.control.Write(t.ctx, websocket.MessageText, raw)
}

func (t *incusTerminal) Close() error {
	t.once.Do(func() {
		_ = t.control.CloseNow()
		_ = t.Conn.Close()
	})
	return nil
}

// hostArch is the machine's own architecture as Linux names it.
func hostArch() string {
	if runtime.GOARCH == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}
