package engines

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// nerdctl drives containerd through its Docker-like command line, which knows what containerd
// itself does not: names, ports, networks, volumes and logs. Container IDs are
// "<namespace>:<id>". Without nerdctl the containers are only listed, through ctr.
type nerdctl struct {
	m      *Manager
	run    Runner
	has    func(string) bool
	socket string
}

// ns is where nerdctl puts what is made from here.
const ns = "default"

// foreign namespaces hold what other tools show or rebuild themselves: Docker's containers
// are listed by Docker, BuildKit's are build steps.
var foreign = []string{"moby", "moby-plugins", "plugins.moby", "buildkit"}

func (n *nerdctl) args(namespace string, args ...string) []string {
	return append([]string{"--address", n.socket, "--namespace", namespace}, args...)
}

func (n *nerdctl) nerd(ctx context.Context, namespace string, args ...string) ([]byte, error) {
	if !n.has("nerdctl") {
		return nil, fmt.Errorf("%w: containerd needs nerdctl on this host for that", ErrBusy)
	}
	out, err := n.run.Run(ctx, "nerdctl", n.args(namespace, args...)...)
	return out, cliError(err)
}

// ctrArgs: ctr writes the same options its own way.
func (n *nerdctl) ctr(ctx context.Context, namespace string, args ...string) ([]byte, error) {
	out, err := n.run.Run(ctx, "ctr", append([]string{"--address", n.socket, "--namespace", namespace}, args...)...)
	return out, cliError(err)
}

// cliError maps a command's complaint to the package's errors: its last line, without the
// logger's prefix.
func cliError(err error) error {
	if err == nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(err.Error()), "\n")
	msg := lines[len(lines)-1]
	if _, m, ok := strings.Cut(msg, "msg="); ok {
		if u, uerr := strconv.Unquote(strings.TrimSpace(m)); uerr == nil {
			msg = u
		} else {
			msg = strings.TrimSpace(m)
		}
	}
	low := strings.ToLower(msg)
	if strings.Contains(low, "no such") || strings.Contains(low, "not found") {
		return fmt.Errorf("%w: %s", ErrNotFound, msg)
	}
	return fmt.Errorf("%w: %s", ErrBusy, msg)
}

func (n *nerdctl) Info(ctx context.Context) Info {
	info := Info{ID: Containerd, Name: "containerd", State: "missing"}
	if !n.has("containerd") || !n.has("ctr") {
		return info
	}
	info.State = "stopped"
	out, err := n.ctr(ctx, ns, "version")
	if err != nil {
		return info
	}
	info.State = "running"
	// Client: … Server:\n  Version:  v2.2.1
	if _, server, ok := strings.Cut(string(out), "Server:"); ok {
		for l := range strings.Lines(server) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Version:"); ok {
				info.Version = strings.TrimPrefix(strings.TrimSpace(v), "v")
				break
			}
		}
	}
	if !n.has("nerdctl") {
		info.ReadOnly = true
		info.Message = "nerdctl is not installed: containers are listed, but starting, stopping and creating them needs it."
	}
	return info
}

func (n *nerdctl) namespaces(ctx context.Context) ([]string, error) {
	out, err := n.ctr(ctx, ns, "namespaces", "ls", "-q")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(strings.Fields(string(out)), func(s string) bool { return slices.Contains(foreign, s) }), nil
}

func (n *nerdctl) Containers(ctx context.Context) ([]Container, error) {
	spaces, err := n.namespaces(ctx)
	if err != nil {
		return nil, err
	}
	all := []Container{}
	for _, space := range spaces {
		var cs []Container
		if n.has("nerdctl") {
			cs, err = n.listNerdctl(ctx, space)
		} else {
			cs, err = n.listCtr(ctx, space)
		}
		if err != nil {
			return nil, err
		}
		all = append(all, cs...)
	}
	return all, nil
}

func (n *nerdctl) listNerdctl(ctx context.Context, space string) ([]Container, error) {
	out, err := n.nerd(ctx, space, "ps", "--all", "--quiet", "--no-trunc")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil, nil
	}
	is, err := n.inspectAll(ctx, space, ids)
	if err != nil {
		return nil, err
	}
	cs := make([]Container, 0, len(is))
	for _, i := range is {
		cs = append(cs, scopeID(i.container(Containerd), space))
	}
	return cs, nil
}

func scopeID(c Container, space string) Container {
	c.ID = space + ":" + c.ID
	if space == "k8s.io" {
		c.ManagedBy = "kubernetes"
	}
	return c
}

func (n *nerdctl) inspectAll(ctx context.Context, space string, ids []string) ([]inspect, error) {
	out, err := n.nerd(ctx, space, append([]string{"container", "inspect", "--mode=dockercompat"}, ids...)...)
	if err != nil && len(out) == 0 { // one gone since the list still leaves the others
		return nil, err
	}
	var is []inspect
	if err := json.Unmarshal(out, &is); err != nil {
		return nil, fmt.Errorf("nerdctl answered something unexpected: %w", err)
	}
	return is, nil
}

// listCtr reads ctr's two tables: CONTAINER IMAGE RUNTIME and TASK PID STATUS.
func (n *nerdctl) listCtr(ctx context.Context, space string) ([]Container, error) {
	out, err := n.ctr(ctx, space, "containers", "ls")
	if err != nil {
		return nil, err
	}
	tasks, err := n.ctr(ctx, space, "tasks", "ls")
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	for _, f := range table(tasks) {
		if len(f) >= 3 {
			states[f[0]] = state(f[2])
		}
	}
	var cs []Container
	for _, f := range table(out) {
		if len(f) < 2 {
			continue
		}
		c := Container{Engine: Containerd, ID: f[0], Name: f[0], Image: ShortRef(f[1]), State: cmp.Or(states[f[0]], "exited"), Ports: []Port{}}
		if len(f[0]) == 64 {
			c.Name = f[0][:12]
		}
		cs = append(cs, scopeID(c, space))
	}
	return cs, nil
}

// table splits a command's columns, without the heading.
func table(out []byte) [][]string {
	var rows [][]string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for first := true; sc.Scan(); first = false {
		if f := strings.Fields(sc.Text()); !first && len(f) > 0 {
			rows = append(rows, f)
		}
	}
	return rows
}

func splitID(id string) (space, bare string, err error) {
	if err := checkID(id); err != nil {
		return "", "", err
	}
	if s, b, ok := strings.Cut(id, ":"); ok {
		return s, b, nil
	}
	return ns, id, nil
}

func (n *nerdctl) Container(ctx context.Context, id string) (Detail, error) {
	space, bare, err := splitID(id)
	if err != nil {
		return Detail{}, err
	}
	is, err := n.inspectAll(ctx, space, []string{bare})
	if err != nil {
		return Detail{}, err
	}
	if len(is) == 0 {
		return Detail{}, fmt.Errorf("%w: no such container", ErrNotFound)
	}
	d := is[0].detail(Containerd)
	d.Container = scopeID(d.Container, space)
	if p := d.Labels["containerd.io/restart.policy"]; p != "" {
		d.Restart, _, _ = strings.Cut(p, ":")
	}
	return d, nil
}

// createArgs is nerdctl create's command line for s.
func createArgs(s Spec) []string {
	a := []string{"create", "--pull=never", "--name=" + s.Name, "--restart=" + s.Restart}
	if s.MemoryMiB > 0 {
		a = append(a, fmt.Sprintf("--memory=%dm", s.MemoryMiB))
	}
	if s.CPUs > 0 {
		a = append(a, "--cpus="+strconv.FormatFloat(s.CPUs, 'f', -1, 64))
	}
	if s.Network != "" {
		a = append(a, "--network="+s.Network)
	}
	for _, e := range s.Env {
		a = append(a, "--env="+e)
	}
	for _, p := range s.Ports {
		host := strconv.Itoa(p.HostPort)
		if p.HostIP != "" {
			ip := p.HostIP
			if strings.Contains(ip, ":") {
				ip = "[" + ip + "]"
			}
			host = ip + ":" + host
		}
		a = append(a, fmt.Sprintf("--publish=%s:%d/%s", host, p.ContainerPort, p.Protocol))
	}
	for _, m := range s.Mounts {
		opt := fmt.Sprintf("--mount=type=%s,source=%s,target=%s", m.Type, m.Source, m.Target)
		if m.ReadOnly {
			opt += ",readonly"
		}
		a = append(a, opt)
	}
	for _, d := range s.Devices {
		a = append(a, "--device="+d+":"+d+":rw")
	}
	for _, o := range s.securityOpts() {
		a = append(a, "--security-opt="+o)
	}
	if s.Confined {
		a = append(a, "--pids-limit="+strconv.Itoa(confinedPIDs))
	}
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		a = append(a, "--label="+k+"="+s.Labels[k])
	}
	return append(append(a, s.Image), s.Command...)
}

func (n *nerdctl) Create(ctx context.Context, s Spec) (string, error) {
	out, err := n.nerd(ctx, ns, createArgs(s)...)
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", errors.New("nerdctl created the container but did not name it")
	}
	return ns + ":" + f[len(f)-1], nil
}

func (n *nerdctl) Action(ctx context.Context, id, action string) error {
	space, bare, err := splitID(id)
	if err != nil {
		return err
	}
	if !slices.Contains(Actions, action) {
		return fmt.Errorf("%w: unknown action %q", ErrInvalid, action)
	}
	_, err = n.nerd(ctx, space, action, bare)
	return err
}

func (n *nerdctl) Update(ctx context.Context, id string, s Settings) error {
	space, bare, err := splitID(id)
	if err != nil {
		return err
	}
	d, err := n.Container(ctx, id)
	if err != nil {
		return err
	}
	if err := liftsLimit(d.Settings, s); err != nil {
		return err
	}
	a := []string{"update", "--restart=" + s.Restart}
	if s.MemoryMiB > 0 {
		a = append(a, fmt.Sprintf("--memory=%dm", s.MemoryMiB))
	}
	if s.CPUs > 0 {
		a = append(a, "--cpus="+strconv.FormatFloat(s.CPUs, 'f', -1, 64))
	}
	_, err = n.nerd(ctx, space, append(a, bare)...)
	return err
}

func (n *nerdctl) Remove(ctx context.Context, id string, force, volumes bool) error {
	space, bare, err := splitID(id)
	if err != nil {
		return err
	}
	a := []string{"rm"}
	if force {
		a = append(a, "--force")
	}
	if volumes {
		a = append(a, "--volumes")
	}
	_, err = n.nerd(ctx, space, append(a, bare)...)
	return err
}

func (n *nerdctl) Logs(ctx context.Context, id string, o LogOptions, w io.Writer) error {
	d, err := n.Container(ctx, id) // a clear error before anything is written
	if err != nil {
		return err
	}
	space, bare, _ := splitID(d.ID)
	a := []string{"logs", "--tail=" + strconv.Itoa(o.Tail)}
	if o.Follow {
		a = append(a, "--follow")
	}
	if o.Timestamps {
		a = append(a, "--timestamps")
	}
	if err := n.m.stream(ctx, append([]string{"nerdctl"}, n.args(space, append(a, bare)...)...), w); err != nil && ctx.Err() == nil {
		return cliError(err)
	}
	return nil
}

func (n *nerdctl) Shell(ctx context.Context, id string) (Terminal, error) {
	d, err := n.Container(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.State != "running" {
		return nil, fmt.Errorf("%w: %s is not running", ErrBusy, d.Name)
	}
	space, bare, _ := splitID(d.ID)
	a := append([]string{"exec", "--interactive", "--tty", "--env=TERM=xterm-256color", bare}, shellCmd...)
	return n.m.term(ctx, append([]string{"nerdctl"}, n.args(space, a...)...))
}

// jsonLines decodes one JSON object per line.
func jsonLines[T any](out []byte) ([]T, error) {
	var rows []T
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var r T
		if err := dec.Decode(&r); err != nil {
			if errors.Is(err, io.EOF) {
				return rows, nil
			}
			return nil, fmt.Errorf("nerdctl answered something unexpected: %w", err)
		}
		rows = append(rows, r)
	}
}

func (n *nerdctl) Stats(ctx context.Context) ([]Stats, error) {
	if !n.has("nerdctl") {
		return []Stats{}, nil
	}
	spaces, err := n.namespaces(ctx)
	if err != nil {
		return nil, err
	}
	all := []Stats{}
	for _, space := range spaces {
		out, err := n.nerd(ctx, space, "stats", "--no-stream", "--no-trunc", "--format={{json .}}")
		if err != nil {
			return nil, err
		}
		rows, err := jsonLines[struct{ ID, CPUPerc, MemUsage, NetIO, PIDs string }](out)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			s := Stats{Engine: Containerd, ID: space + ":" + r.ID}
			if p, err := strconv.ParseFloat(strings.TrimSuffix(r.CPUPerc, "%"), 64); err == nil {
				s.CPUPercent = &p
			}
			s.MemoryBytes, s.MemoryLimit = pair(r.MemUsage)
			s.RxBytes, s.TxBytes = pair(r.NetIO)
			s.PIDs, _ = strconv.ParseUint(r.PIDs, 10, 64)
			all = append(all, s)
		}
	}
	return all, nil
}

func pair(s string) (a, b uint64) {
	l, r, _ := strings.Cut(s, "/")
	return parseSize(l), parseSize(r)
}

// parseSize reads "1.5MiB", "866 kB" or "12B"; 0 when it is none of these.
func parseSize(s string) uint64 {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	if i < 0 {
		i = len(s)
	}
	v, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0
	}
	unit := strings.ToLower(strings.TrimSpace(s[i:]))
	base := 1000.0
	if strings.Contains(unit, "i") {
		base = 1024
	}
	for _, u := range "kmgt" {
		if unit == "" || unit[0] == 'b' {
			break
		}
		v *= base
		if rune(unit[0]) == u {
			break
		}
	}
	return uint64(v)
}

func (n *nerdctl) Images(ctx context.Context) ([]Image, error) {
	if !n.has("nerdctl") {
		return []Image{}, nil
	}
	out, err := n.nerd(ctx, ns, "images", "--no-trunc", "--format={{json .}}")
	if err != nil {
		return nil, err
	}
	rows, err := jsonLines[struct{ ID, Repository, Tag, Name, Size, CreatedAt string }](out)
	if err != nil {
		return nil, err
	}
	cs, err := n.listNerdctl(ctx, ns)
	if err != nil {
		return nil, err
	}
	res := []Image{}
	for _, r := range rows {
		id := strings.TrimPrefix(r.ID, "sha256:")
		tag := ""
		if r.Repository != "<none>" && r.Repository != "" && r.Tag != "<none>" {
			tag = ShortRef(r.Repository + ":" + r.Tag)
		}
		k := slices.IndexFunc(res, func(i Image) bool { return i.ID == id })
		if k < 0 {
			i := Image{Engine: Containerd, ID: id, Tags: []string{}, SizeBytes: int64(parseSize(r.Size)), UsedBy: []string{}}
			if t, err := time.Parse("2006-01-02 15:04:05 -0700 MST", r.CreatedAt); err == nil {
				i.Created = t.UTC()
			}
			res = append(res, i)
			k = len(res) - 1
		}
		if tag == "" {
			continue
		}
		res[k].Tags = append(res[k].Tags, tag)
		for _, c := range cs {
			if c.Image == tag {
				res[k].UsedBy = append(res[k].UsedBy, c.Name)
			}
		}
	}
	return res, nil
}

func (n *nerdctl) Pull(ctx context.Context, ref string, _ func(string)) error {
	ref, err := NormalizeRef(ref)
	if err != nil {
		return err
	}
	_, err = n.nerd(ctx, ns, "pull", "--quiet", ref)
	return err
}

func (n *nerdctl) RemoveImage(ctx context.Context, ref string) error {
	if !refRE.MatchString(ref) {
		return fmt.Errorf("%w: %q is not an image", ErrInvalid, ref)
	}
	_, err := n.nerd(ctx, ns, "rmi", ref)
	return err
}

func (n *nerdctl) Volumes(ctx context.Context) ([]Volume, error) {
	if !n.has("nerdctl") {
		return []Volume{}, nil
	}
	out, err := n.nerd(ctx, ns, "volume", "ls", "--format={{json .}}")
	if err != nil {
		return nil, err
	}
	rows, err := jsonLines[struct{ Name, Driver, Mountpoint string }](out)
	if err != nil {
		return nil, err
	}
	used, err := n.volumeUsers(ctx)
	if err != nil {
		return nil, err
	}
	res := []Volume{}
	for _, r := range rows {
		res = append(res, Volume{Engine: Containerd, Name: r.Name, Driver: cmp.Or(r.Driver, "local"), Path: r.Mountpoint, UsedBy: append([]string{}, used[r.Name]...)})
	}
	return res, nil
}

func (n *nerdctl) volumeUsers(ctx context.Context) (map[string][]string, error) {
	out, err := n.nerd(ctx, ns, "ps", "--all", "--quiet", "--no-trunc")
	if err != nil {
		return nil, err
	}
	used := map[string][]string{}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return used, nil
	}
	is, err := n.inspectAll(ctx, ns, ids)
	if err != nil {
		return nil, err
	}
	for _, i := range is {
		d := i.detail(Containerd)
		for _, m := range d.Mounts {
			if m.Type == "volume" {
				used[m.Source] = append(used[m.Source], d.Name)
			}
		}
	}
	return used, nil
}

func (n *nerdctl) CreateVolume(ctx context.Context, name string) error {
	if err := checkName("volume", name); err != nil {
		return err
	}
	_, err := n.nerd(ctx, ns, "volume", "create", name)
	return err
}

func (n *nerdctl) RemoveVolume(ctx context.Context, name string) error {
	if err := checkName("volume", name); err != nil {
		return err
	}
	_, err := n.nerd(ctx, ns, "volume", "rm", name)
	return err
}

func (n *nerdctl) Networks(ctx context.Context) ([]Network, error) {
	if !n.has("nerdctl") {
		return []Network{}, nil
	}
	out, err := n.nerd(ctx, ns, "network", "ls", "--format={{.Name}}")
	if err != nil {
		return nil, err
	}
	res := []Network{}
	for _, name := range strings.Fields(string(out)) {
		net := Network{Engine: Containerd, ID: name, Name: name, BuiltIn: slices.Contains(builtIn[Containerd], name), Driver: name}
		if name != "host" && name != "none" {
			net.Driver = "bridge"
			raw, err := n.nerd(ctx, ns, "network", "inspect", name)
			if err != nil {
				return nil, err
			}
			var is []struct {
				IPAM struct {
					Config []struct{ Subnet, Gateway string }
				}
			}
			if json.Unmarshal(raw, &is) == nil && len(is) > 0 && len(is[0].IPAM.Config) > 0 {
				net.Subnet, net.Gateway = is[0].IPAM.Config[0].Subnet, is[0].IPAM.Config[0].Gateway
			}
		}
		res = append(res, net)
	}
	return res, nil
}

func (n *nerdctl) CreateNetwork(ctx context.Context, net Network) error {
	if err := checkNetwork(net); err != nil {
		return err
	}
	if net.Internal {
		return fmt.Errorf("%w: VirtoMir makes internal networks with Docker and Podman only", ErrInvalid)
	}
	a := []string{"network", "create"}
	if net.Subnet != "" {
		a = append(a, "--subnet="+net.Subnet)
	}
	_, err := n.nerd(ctx, ns, append(a, net.Name)...)
	return err
}

func (n *nerdctl) RemoveNetwork(ctx context.Context, name string) error {
	if err := checkRemovableNetwork(Containerd, name); err != nil {
		return err
	}
	_, err := n.nerd(ctx, ns, "network", "rm", name)
	return err
}

func (n *nerdctl) Prune(ctx context.Context, what string) (int64, error) {
	kind := map[string][]string{"containers": {"container"}, "images": {"image"}, "volumes": {"volume"}, "networks": {"network"}}[what]
	if kind == nil {
		return 0, fmt.Errorf("%w: clean up one of %s", ErrInvalid, strings.Join(PruneKinds, ", "))
	}
	a := append(kind, "prune", "--force")
	if what == "images" || what == "volumes" {
		a = append(a, "--all")
	}
	_, err := n.nerd(ctx, ns, a...)
	return 0, err
}

func checkNetwork(n Network) error {
	if err := checkName("network", n.Name); err != nil {
		return err
	}
	if n.Subnet != "" {
		p, err := netip.ParsePrefix(n.Subnet)
		if err != nil || p != p.Masked() {
			return fmt.Errorf("%w: a subnet looks like 10.89.0.0/24", ErrInvalid)
		}
	}
	return nil
}

func checkRemovableNetwork(engine, name string) error {
	if err := checkName("network", name); err != nil {
		return err
	}
	if slices.Contains(builtIn[engine], name) {
		return fmt.Errorf("%w: %s comes with the engine and stays", ErrBusy, name)
	}
	return nil
}
