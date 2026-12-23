package hypervisors

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/engines"
)

// Firecracker and crosvm microVMs: a Linux kernel and a root file system, running a moment
// after the start. Neither has a daemon that remembers machines, so VirtoMir keeps them itself in
// /var/lib/virtomir-microvm/<hypervisor>/<name>/ (removing the VirtoMir package leaves it):
//
//	machine.json  what it is
//	config.json   Firecracker's own configuration, written at every start
//	rootfs.ext4   its disk
//	console.log   what it printed; console.in, a FIFO, is its keyboard
//
// Each runs in a systemd unit of its own, so it outlives a restart of virtomird.

const (
	maxConsoleLog = 4 << 20
)

type microVM struct {
	noSnapshots
	kind string
	sys  system
	log  *slog.Logger
	mu   sync.Mutex // creating, starting and deleting
	http *http.Client
	from map[string]download // what Prepare fetches (tests: a local server)
}

func newMicroVM(kind string, sys system, log *slog.Logger) *microVM {
	return &microVM{kind: kind, sys: sys, log: log, http: &http.Client{Timeout: time.Hour}, from: microDownloads[hostArch()]}
}

type microSpec struct {
	Name      string    `json:"name"`
	Image     string    `json:"image"`
	Kernel    string    `json:"kernel"`
	VCPUs     int       `json:"vcpus"`
	MemoryMiB int64     `json:"memoryMiB"`
	Network   string    `json:"network"`
	Bridge    string    `json:"bridge"`
	MAC       string    `json:"mac"`
	Tap       string    `json:"tap"`
	Autostart bool      `json:"autostart"`
	Created   time.Time `json:"created"`
}

func (h *microVM) dir(name string) string  { return filepath.Join(h.sys.dir, h.kind, name) }
func (h *microVM) images() string          { return filepath.Join(h.sys.dir, "images") }
func (h *microVM) unit(name string) string { return "virtomir-" + h.kind + "-" + name + ".service" }

// binary is the installed one, or the Firecracker VirtoMir fetched.
func (h *microVM) binary() (string, error) {
	if p, err := h.sys.look(h.kind); err == nil {
		return p, nil
	}
	if own := filepath.Join(h.sys.dir, "bin", h.kind); h.sys.exists(own) {
		return own, nil
	}
	return "", fs.ErrNotExist
}

func (h *microVM) Info(ctx context.Context) Info {
	in := Info{ID: h.kind, Kind: h.kind, Name: kindNames[h.kind], State: "missing"}
	bin, err := h.binary()
	switch {
	case !h.sys.exists("/dev/kvm"):
		in.Message = "Needs KVM: /dev/kvm is missing on this host."
	case err != nil && h.kind == Firecracker:
		in.Message = "Not installed. VirtoMir can download it."
	case err != nil:
		in.Message = "crosvm is not installed and has no official packages: build it from source and put it into /usr/local/bin."
	default:
		in.State = "running" // there is no daemon that could be stopped
	}
	if err == nil {
		if out, err := h.sys.run.Run(ctx, bin, map[string]string{Firecracker: "--version", Crosvm: "version"}[h.kind]); err == nil {
			first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
			in.Version = strings.TrimPrefix(strings.TrimPrefix(first, h.kind+" "), "Firecracker v")
		}
	}
	return in
}

func (h *microVM) load(name string) (microSpec, error) {
	var s microSpec
	if !nameRE.MatchString(name) {
		return s, fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	raw, err := os.ReadFile(filepath.Join(h.dir(name), "machine.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	return s, err
}

func (h *microVM) specs() ([]microSpec, error) {
	ds, err := os.ReadDir(filepath.Join(h.sys.dir, h.kind))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []microSpec
	for _, d := range ds {
		if s, err := h.load(d.Name()); err == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

func (h *microVM) state(ctx context.Context, name string) string {
	out, _ := h.sys.run.Run(ctx, "systemctl", "show", "--property=ActiveState", "--value", h.unit(name))
	switch strings.TrimSpace(string(out)) {
	case "active", "deactivating":
		if h.kind == Firecracker {
			var i struct {
				State string `json:"state"`
			}
			if h.fc(ctx, name, http.MethodGet, "/", nil, &i) == nil && i.State == "Paused" {
				return "paused"
			}
		}
		return "running"
	case "activating":
		return "starting"
	case "failed":
		return "failed"
	}
	return "stopped"
}

func (h *microVM) machine(ctx context.Context, s microSpec) Machine {
	m := Machine{Hypervisor: h.kind, ID: s.Name, Name: s.Name, Type: "microvm", State: h.state(ctx, s.Name), VCPUs: s.VCPUs, MemoryMiB: s.MemoryMiB,
		Image: s.Image, Autostart: s.Autostart, Created: s.Created, Addresses: []string{}}
	if m.State == "running" {
		if out, err := h.sys.run.Run(ctx, "ip", "-j", "neigh", "show", "dev", s.Bridge); err == nil {
			var ns []struct{ Dst, Lladdr string }
			_ = json.Unmarshal(out, &ns)
			for _, n := range ns {
				if strings.EqualFold(n.Lladdr, s.MAC) {
					m.Addresses = append(m.Addresses, n.Dst)
				}
			}
		}
	}
	return m
}

func (h *microVM) Machines(ctx context.Context) ([]Machine, error) {
	ss, err := h.specs()
	if err != nil {
		return nil, err
	}
	out := make([]Machine, len(ss))
	for i, s := range ss {
		out[i] = h.machine(ctx, s)
	}
	return out, nil
}

func (h *microVM) Machine(ctx context.Context, id string) (Detail, error) {
	s, err := h.load(id)
	if err != nil {
		return Detail{}, err
	}
	m := h.machine(ctx, s)
	d := Detail{Machine: m, Snapshots: []Snapshot{}, NICs: []NIC{{Name: s.Tap, Network: s.Network, MAC: s.MAC}}, Actions: actionsFor(m.State, true), Console: m.State == "running"}
	disk := Disk{Name: "/dev/vda", Source: filepath.Join(h.dir(id), "rootfs.ext4")}
	if fi, err := os.Stat(disk.Source); err == nil {
		disk.SizeBytes = uint64(fi.Size())
	}
	d.Disks = []Disk{disk}
	raw, err := json.MarshalIndent(h.config(s), "", "  ")
	if h.kind == Crosvm {
		raw = []byte("crosvm " + strings.Join(h.crosvmArgs(s), " "))
	}
	d.Definition = string(raw)
	return d, err
}

func (h *microVM) Options(ctx context.Context) (Options, error) {
	o := Options{Types: []Choice{{Value: "microvm", Label: "MicroVM (Linux)"}}, SSHKey: true, Autostart: true}
	fs, _ := os.ReadDir(h.images())
	for _, f := range fs {
		switch {
		case strings.HasPrefix(f.Name(), "vmlinux"):
			o.Kernels = append(o.Kernels, Choice{Value: f.Name(), Label: f.Name()})
		case strings.HasSuffix(f.Name(), ".ext4"):
			o.Images = append(o.Images, Choice{Value: f.Name(), Label: strings.TrimSuffix(f.Name(), ".ext4")})
		}
	}
	nets, err := h.bridges(ctx)
	if err != nil {
		return o, err
	}
	for _, n := range sortedKeys(nets) {
		o.Networks = append(o.Networks, Choice{Value: n, Label: n})
	}
	_, binErr := h.binary()
	if len(h.from) > 0 && (len(o.Kernels) == 0 || len(o.Images) == 0 || binErr != nil && h.kind == Firecracker) {
		o.Download = "Download Firecracker's Ubuntu 24.04 image and kernel (about 170 MB)"
	}
	switch {
	case !h.sys.exists("/dev/kvm"):
		o.Missing = "this host has no KVM (/dev/kvm)"
	case binErr != nil:
		o.Missing = kindNames[h.kind] + " is not installed"
	case len(o.Kernels) == 0 || len(o.Images) == 0:
		o.Missing = "there is no kernel (vmlinux…) or root file system (….ext4) in " + h.images()
	case len(o.Networks) == 0:
		o.Missing = "there is no active libvirt network to connect it to"
	}
	return o, nil
}

// bridges are the active libvirt networks with the bridge of each.
func (h *microVM) bridges(ctx context.Context) (map[string]string, error) {
	out, err := h.sys.run.Run(ctx, "virsh", "-q", "-c", "qemu:///system", "net-list", "--name")
	if err != nil {
		return nil, fmt.Errorf("list the networks: %w", err)
	}
	nets := map[string]string{}
	for _, n := range strings.Fields(string(out)) {
		info, err := h.sys.run.Run(ctx, "virsh", "-q", "-c", "qemu:///system", "net-info", "--network", n)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(info), "\n") {
			if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "Bridge" {
				nets[n] = strings.TrimSpace(v)
			}
		}
	}
	return nets, nil
}

func (h *microVM) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	cpus, mib := hostSize()
	if err := s.check(o, min(cpus, 32), mib); err != nil { // Firecracker takes at most 32
		return "", err
	}
	if len(s.Name) > 30 {
		return "", invalidf("the name of a microVM has at most 30 characters")
	}
	if _, err := h.load(s.Name); err == nil {
		return "", refusedf("there is already a machine called %s", s.Name)
	}
	nets, err := h.bridges(ctx)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(s.Image) || !filepath.IsLocal(s.Kernel) {
		return "", invalidf("choose the image and the kernel from the list")
	}
	src := filepath.Join(h.images(), s.Image)
	fi, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	size := max(s.DiskGiB<<30, 0)
	if size == 0 {
		size = fi.Size()
	}
	if size < fi.Size() {
		return "", invalidf("the image needs a disk of at least %d GiB", (fi.Size()+1<<30-1)>>30)
	}
	id := make([]byte, 5)
	_, _ = rand.Read(id)
	m := microSpec{Name: s.Name, Image: s.Image, Kernel: s.Kernel, VCPUs: s.VCPUs, MemoryMiB: s.MemoryMiB, Network: s.Network, Bridge: nets[s.Network],
		MAC: fmt.Sprintf("52:54:00:%02x:%02x:%02x", id[0], id[1], id[2]), Tap: "vmt" + hex.EncodeToString(id), Autostart: s.Autostart, Created: time.Now().UTC()}

	dir := h.dir(s.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	created := false
	defer func() {
		if !created {
			_ = os.RemoveAll(dir)
		}
	}()
	report("Copying the root file system…")
	disk := filepath.Join(dir, "rootfs.ext4")
	if _, err := h.sys.run.Run(ctx, "cp", "--sparse=always", "--reflink=auto", "--", src, disk); err != nil {
		return "", fmt.Errorf("copy the image: %w", err)
	}
	if size > fi.Size() {
		if err := os.Truncate(disk, size); err != nil {
			return "", err
		}
		// resize2fs wants a check first; it exits with 1 when it repaired something.
		_, _ = h.sys.run.Run(ctx, "e2fsck", "-f", "-y", disk)
		if _, err := h.sys.run.Run(ctx, "resize2fs", disk); err != nil {
			return "", fmt.Errorf("grow the disk: %w", err)
		}
	}
	if s.SSHKey != "" {
		if err := h.putKey(ctx, disk, s.SSHKey); err != nil {
			return "", err
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	if err := atomicfile.Write(filepath.Join(dir, "machine.json"), raw, 0o600); err != nil {
		return "", err
	}
	created = true
	if s.Start {
		report("Starting it…")
		if err := h.start(ctx, m); err != nil {
			return s.Name, fmt.Errorf("the machine was created but does not start: %w", err)
		}
	}
	return s.Name, nil
}

// putKey writes root's authorized_keys into an ext4 image without mounting it: a mount would
// let a crafted file system at the host's kernel.
func (h *microVM) putKey(ctx context.Context, disk, key string) error {
	f, err := os.CreateTemp("", "virtomir-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, werr := f.WriteString(key + "\n")
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	const file = "/root/.ssh/authorized_keys"
	for _, cmd := range []string{"mkdir /root/.ssh", "rm " + file, "write " + f.Name() + " " + file,
		"set_inode_field /root/.ssh mode 040700", "set_inode_field " + file + " mode 0100600", "set_inode_field " + file + " uid 0", "set_inode_field " + file + " gid 0"} {
		if _, err := h.sys.run.Run(ctx, "debugfs", "-w", "-R", cmd, disk); err != nil {
			return fmt.Errorf("put the SSH key in: %w", err)
		}
	}
	// debugfs exits with 0 whatever happens: look.
	out, err := h.sys.run.Run(ctx, "debugfs", "-R", "cat "+file, disk)
	if err != nil || strings.TrimSpace(string(out)) != key {
		return errors.New("the SSH key could not be written into the image")
	}
	return nil
}

func hostSize() (cpus int, mib int64) {
	raw, _ := os.ReadFile("/proc/cpuinfo")
	cpus = max(bytes.Count(raw, []byte("\nprocessor"))+1, 1)
	raw, _ = os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(l, "MemTotal:"); ok {
			kib, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "kB")), 10, 64)
			mib = kib / 1024
		}
	}
	return cpus, mib
}

const bootArgs = "console=ttyS0 reboot=k panic=1 root=/dev/vda rw ip=dhcp"

// config is Firecracker's own configuration file.
func (h *microVM) config(s microSpec) map[string]any {
	dir := h.dir(s.Name)
	return map[string]any{
		"boot-source":        map[string]any{"kernel_image_path": filepath.Join(h.images(), s.Kernel), "boot_args": bootArgs},
		"drives":             []any{map[string]any{"drive_id": "rootfs", "path_on_host": filepath.Join(dir, "rootfs.ext4"), "is_root_device": true, "is_read_only": false}},
		"machine-config":     map[string]any{"vcpu_count": s.VCPUs, "mem_size_mib": s.MemoryMiB},
		"network-interfaces": []any{map[string]any{"iface_id": "eth0", "guest_mac": s.MAC, "host_dev_name": s.Tap}},
	}
}

func (h *microVM) crosvmArgs(s microSpec) []string {
	dir := h.dir(s.Name)
	return []string{"run", "--cpus", strconv.Itoa(s.VCPUs), "--mem", strconv.FormatInt(s.MemoryMiB, 10),
		"--block", "path=" + filepath.Join(dir, "rootfs.ext4") + ",root", "--net", "tap-name=" + s.Tap + ",mac=" + s.MAC,
		"--serial", "type=stdout,hardware=serial,num=1,console=true,stdin=true", "--socket", filepath.Join(dir, "api.sock"),
		"-p", bootArgs, filepath.Join(h.images(), s.Kernel)}
}

func (h *microVM) start(ctx context.Context, s microSpec) error {
	if st := h.state(ctx, s.Name); st == "running" || st == "paused" || st == "starting" {
		return refusedf("%s is already running", s.Name)
	}
	bin, err := h.binary()
	if err != nil {
		return refusedf("%s is not installed", kindNames[h.kind])
	}
	dir := h.dir(s.Name)
	raw, err := json.MarshalIndent(h.config(s), "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(dir, "config.json"), raw, 0o600); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(dir, "api.sock")) // a crash leaves it, and Firecracker then refuses to start
	in := filepath.Join(dir, "console.in")
	_ = os.Remove(in)
	if err := mkfifo(in); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "console.log"), nil, 0o600); err != nil {
		return err
	}
	if err := h.tapUp(ctx, s); err != nil {
		return err
	}
	args := []string{bin, "--api-sock", filepath.Join(dir, "api.sock"), "--config-file", filepath.Join(dir, "config.json")}
	if h.kind == Crosvm {
		args = append([]string{bin}, h.crosvmArgs(s)...)
	}
	// "<>" keeps the FIFO open for reading and writing, so the machine never sees its end when
	// a console is closed. $0 and "$@" carry the paths past the shell.
	unit := []string{"--unit=" + h.unit(s.Name), "--description=VirtoMir " + kindNames[h.kind] + " machine " + s.Name, "--collect", "--quiet",
		"--property=KillMode=mixed", "--property=TimeoutStopSec=10", "--property=ExecStopPost=-+ip link delete " + s.Tap}
	if h.kind == Firecracker {
		// It needs its files, KVM and the tap device and nothing else of the host. crosvm puts
		// its devices into a sandbox itself and needs its rights for that.
		unit = append(unit, "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=ProtectSystem=strict", "--property=ProtectHome=yes",
			"--property=PrivateTmp=yes", "--property=ReadWritePaths="+dir, "--property=DevicePolicy=closed", "--property=DeviceAllow=/dev/kvm rw", "--property=DeviceAllow=/dev/net/tun rw")
	}
	unit = append(unit, "--", "/bin/sh", "-c", `exec "$@" <>"$0/console.in" >>"$0/console.log" 2>&1`, dir)
	unit = append(unit, args...)
	_, _ = h.sys.run.Run(ctx, "systemctl", "reset-failed", h.unit(s.Name))
	if _, err := h.sys.run.Run(ctx, "systemd-run", unit...); err != nil {
		h.tapDown(ctx, s)
		return err
	}
	// One that cannot start (no KVM, a broken kernel) ends at once.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(700 * time.Millisecond):
	}
	if st := h.state(ctx, s.Name); st != "running" {
		log, _ := os.ReadFile(filepath.Join(dir, "console.log"))
		h.tapDown(ctx, s)
		return refusedf("%s ended at once: %s", kindNames[h.kind], lastLine(string(log)))
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndexByte(s, '\n')+1:]
}

func (h *microVM) tapUp(ctx context.Context, s microSpec) error {
	h.tapDown(ctx, s)
	for _, a := range [][]string{{"tuntap", "add", "dev", s.Tap, "mode", "tap"}, {"link", "set", s.Tap, "master", s.Bridge}, {"link", "set", s.Tap, "up"}} {
		if _, err := h.sys.run.Run(ctx, "ip", a...); err != nil {
			h.tapDown(ctx, s)
			return fmt.Errorf("connect it to %s: %w", s.Network, err)
		}
	}
	return nil
}

func (h *microVM) tapDown(ctx context.Context, s microSpec) {
	_, _ = h.sys.run.Run(ctx, "ip", "link", "delete", s.Tap)
}

// fc calls Firecracker's API on the machine's socket.
func (h *microVM) fc(ctx context.Context, name, method, path string, in, out any) error {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(h.dir(name), "api.sock"))
	}}}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://fc"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		var f struct {
			Fault string `json:"fault_message"`
		}
		_ = json.Unmarshal(raw, &f)
		return refusedf("Firecracker: %s", f.Fault)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (h *microVM) Action(ctx context.Context, id, action string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, err := h.load(id)
	if err != nil {
		return err
	}
	if action == "start" {
		return h.start(ctx, s)
	}
	if h.state(ctx, id) == "stopped" {
		return refusedf("%s is not running", id)
	}
	stop := func() error { _, err := h.sys.run.Run(ctx, "systemctl", "stop", h.unit(id)); return err }
	control := func(do string) error {
		_, err := h.sys.run.Run(ctx, h.kind, do, filepath.Join(h.dir(id), "api.sock"))
		return err
	}
	switch action {
	case "poweroff":
		return stop()
	case "shutdown", "reboot":
		if h.kind == Crosvm {
			err = control("powerbtn")
		} else {
			// The key combination makes systemd in the guest reboot, and a reboot ends Firecracker.
			err = h.fc(ctx, id, http.MethodPut, "/actions", map[string]string{"action_type": "SendCtrlAltDel"}, nil)
		}
		if err != nil {
			return err
		}
		if action == "shutdown" {
			return nil
		}
		for range 40 {
			if st := h.state(ctx, id); st == "stopped" || st == "failed" {
				return h.start(ctx, s)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		return refusedf("%s does not shut down by itself; force it off and start it", id)
	case "pause", "resume":
		if h.kind == Crosvm {
			return control(map[string]string{"pause": "suspend", "resume": "resume"}[action])
		}
		return h.fc(ctx, id, http.MethodPatch, "/vm", map[string]string{"state": map[string]string{"pause": "Paused", "resume": "Resumed"}[action]}, nil)
	}
	return invalidf("no such action")
}

func (h *microVM) Delete(ctx context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, err := h.load(id)
	if err != nil {
		return err
	}
	if st := h.state(ctx, id); st != "stopped" && st != "failed" {
		return refusedf("%s is running; stop it first", id)
	}
	h.tapDown(ctx, s)
	return os.RemoveAll(h.dir(id))
}

func (h *microVM) autostart(ctx context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ss, _ := h.specs()
	for _, s := range ss {
		if !s.Autostart || h.booted() == h.lastStart(s.Name) {
			continue
		}
		if st := h.state(ctx, s.Name); st == "stopped" || st == "failed" {
			if err := h.start(ctx, s); err != nil {
				h.log.Warn("start a microVM with the host", "name", s.Name, "err", err)
			}
		}
		_ = os.WriteFile(filepath.Join(h.dir(s.Name), "boot"), []byte(h.booted()), 0o600)
	}
}

// booted names this boot of the host: a machine somebody stopped must not come back just
// because virtomird was restarted.
func (*microVM) booted() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

func (h *microVM) lastStart(name string) string {
	b, _ := os.ReadFile(filepath.Join(h.dir(name), "boot"))
	return string(b)
}

// trimLogs cuts the logs of chatty machines; they are open in append mode, so the machine
// writes on at the new end.
func (h *microVM) trimLogs() {
	ss, _ := h.specs()
	for _, s := range ss {
		p := filepath.Join(h.dir(s.Name), "console.log")
		if fi, err := os.Stat(p); err == nil && fi.Size() > maxConsoleLog {
			_ = os.Truncate(p, 0)
		}
	}
}

// Console shows the end of what the machine printed and then follows it.
func (h *microVM) Console(ctx context.Context, id string) (engines.Terminal, error) {
	if _, err := h.load(id); err != nil {
		return nil, err
	}
	if h.state(ctx, id) != "running" {
		return nil, refusedf("%s is not running", id)
	}
	out, err := os.Open(filepath.Join(h.dir(id), "console.log"))
	if err != nil {
		return nil, err
	}
	// Non-blocking: a machine that just ended has nobody reading its keyboard.
	in, err := openFIFO(filepath.Join(h.dir(id), "console.in"))
	if err != nil {
		out.Close()
		return nil, err
	}
	if fi, err := out.Stat(); err == nil && fi.Size() > 16<<10 {
		_, _ = out.Seek(-16<<10, io.SeekEnd)
	}
	c, cancel := context.WithCancel(ctx)
	return &pipeTerminal{Reader: &follower{ctx: c, f: out}, Writer: in, close: func() { cancel(); _ = in.Close() }}, nil
}

// follower reads a growing file; it starts again when the file was cut.
type follower struct {
	ctx context.Context
	f   *os.File
}

func (r *follower) Read(b []byte) (int, error) {
	for {
		n, err := r.f.Read(b)
		if n > 0 || err != nil && !errors.Is(err, io.EOF) {
			return n, err
		}
		if pos, err := r.f.Seek(0, io.SeekCurrent); err == nil {
			if fi, err := r.f.Stat(); err == nil && fi.Size() < pos {
				_, _ = r.f.Seek(0, io.SeekStart)
			}
		}
		select {
		case <-r.ctx.Done():
			_ = r.f.Close()
			return 0, io.EOF
		case <-time.After(60 * time.Millisecond):
		}
	}
}

// ---- What Firecracker's project offers for trying it ------------------------------------

type download struct{ url, sha256 string }

// The files of Firecracker's own tests for v1.14, pinned: the binary is the one of its release.
const fcFiles = "https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.15/"

var microDownloads = map[string]map[string]download{
	"x86_64": {
		"firecracker": {fcFiles + "x86_64/firecracker/firecracker-v1.14.0", "34237ad1a6fcec150a85786488a64acc3b8f419057136113a9858c8bea68bf88"},
		"kernel":      {fcFiles + "x86_64/vmlinux-6.1.155", "e20e46d0c36c55c0d1014eb20576171b3f3d922260d9f792017aeff53af3d4f2"},
		"rootfs":      {fcFiles + "x86_64/ubuntu-24.04.squashfs", "68321e0482baeb3844dafe8a6b08a6902401a7afc41fbfd8c3d9ea08aadd244f"},
	},
	"aarch64": {
		"firecracker": {fcFiles + "aarch64/firecracker/firecracker-v1.14.0", "275c6d7a2568fb77dc6873a87ac3605313fb506907dccf1b804475bf0a187187"},
		"kernel":      {fcFiles + "aarch64/vmlinux-6.1.155", "e3544b10603acbf3db492cb52e000d22ba202cb4b63b9add027565683e11c591"},
		"rootfs":      {fcFiles + "aarch64/ubuntu-24.04.squashfs", "0efb6a3ff2982baa6ca7e3d940966516ba7ddd2df5deb3e6c2161d369a15d608"},
	},
}

// Prepare fetches the kernel, the root file system and, for Firecracker, the binary.
func (h *microVM) Prepare(ctx context.Context, report func(string)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.from) == 0 {
		return refusedf("there are no ready-made images for this architecture")
	}
	if err := os.MkdirAll(h.images(), 0o755); err != nil {
		return err
	}
	if _, err := h.binary(); err != nil && h.kind == Firecracker {
		if err := os.MkdirAll(filepath.Join(h.sys.dir, "bin"), 0o755); err != nil {
			return err
		}
		report("Downloading Firecracker…")
		if err := h.fetch(ctx, h.from["firecracker"], filepath.Join(h.sys.dir, "bin", "firecracker"), 0o755); err != nil {
			return err
		}
	}
	kernel := filepath.Join(h.images(), filepath.Base(h.from["kernel"].url))
	if !h.sys.exists(kernel) {
		report("Downloading the kernel…")
		if err := h.fetch(ctx, h.from["kernel"], kernel, 0o644); err != nil {
			return err
		}
	}
	rootfs := filepath.Join(h.images(), "ubuntu-24.04.ext4")
	if h.sys.exists(rootfs) {
		return nil
	}
	if _, err := h.sys.look("unsquashfs"); err != nil {
		return refusedf("squashfs-tools is not installed (apt install squashfs-tools, dnf install squashfs-tools)")
	}
	tmp, err := os.MkdirTemp(h.images(), ".rootfs-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	report("Downloading Ubuntu 24.04…")
	if err := h.fetch(ctx, h.from["rootfs"], filepath.Join(tmp, "fs.squashfs"), 0o600); err != nil {
		return err
	}
	report("Preparing the root file system…")
	tree, img := filepath.Join(tmp, "tree"), filepath.Join(tmp, "fs.ext4")
	if _, err := h.sys.run.Run(ctx, "unsquashfs", "-no-progress", "-d", tree, filepath.Join(tmp, "fs.squashfs")); err != nil {
		return fmt.Errorf("unpack the image: %w", err)
	}
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		return err
	}
	if err := os.Truncate(img, 1<<30); err != nil {
		return err
	}
	if _, err := h.sys.run.Run(ctx, "mkfs.ext4", "-q", "-F", "-d", tree, img); err != nil {
		return fmt.Errorf("make the file system: %w", err)
	}
	return os.Rename(img, rootfs)
}

// fetch downloads d to path; a file with another checksum never gets there.
func (h *microVM) fetch(ctx context.Context, d download, path string, perm os.FileMode) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return err
	}
	res, err := h.http.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", d.url, res.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), res.Body)
	if err := errors.Join(err, f.Chmod(perm), f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != d.sha256 {
		return fmt.Errorf("%s has the checksum %s instead of %s: not used", d.url, got, d.sha256)
	}
	return os.Rename(f.Name(), path)
}
