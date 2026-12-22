package virt

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"github.com/onurbaydas/virtomir/internal/ctinit"
	"github.com/onurbaydas/virtomir/internal/oci"
	"libvirt.org/go/libvirtxml"
)

// Application containers (#65): an image of Docker Hub, GHCR or another registry runs as a
// libvirt container, next to the machines and without Docker. VirtoMir unpacks the image,
// gives the container a fixed address (images bring no DHCP client) and starts the image's
// program under its own small init (internal/ctinit), which keeps the output.

// AppSpec says how an application image runs.
type AppSpec struct {
	Env     map[string]string `json:"env,omitempty"`
	Command []string          `json:"command,omitempty"` // instead of the image's
	// Restart: no, on-failure or always (default).
	Restart string `json:"restart,omitempty"`
	// Address (10.0.0.5/24), Gateway and DNS are needed on a bridge; on a libvirt network
	// VirtoMir picks a free address itself.
	Address string   `json:"address,omitempty"`
	Gateway string   `json:"gateway,omitempty"`
	DNS     []string `json:"dns,omitempty"`
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

func (a *AppSpec) check(s *CreateSpec) error {
	if _, err := oci.ParseReference(s.Image); err != nil {
		return invalidf("%v", err)
	}
	a.Restart = orDefault(a.Restart, ctinit.RestartAlways)
	if !slices.Contains([]string{ctinit.RestartNo, ctinit.RestartOnFailure, ctinit.RestartAlways}, a.Restart) {
		return invalidf("Restart is no, on-failure or always.")
	}
	for k, v := range a.Env {
		if !envNameRE.MatchString(k) || strings.ContainsRune(v, 0) {
			return invalidf("%q is not the name of an environment variable.", k)
		}
	}
	if a.Address != "" {
		p, err := netip.ParsePrefix(a.Address)
		if err != nil {
			return invalidf("%q is not an address with its prefix, such as 10.0.0.5/24.", a.Address)
		}
		if a.Gateway != "" {
			if g, err := netip.ParseAddr(a.Gateway); err != nil || !p.Contains(g) {
				return invalidf("The gateway %s is not in %s.", a.Gateway, p.Masked())
			}
		}
	} else if s.Network != nil && s.Network.Bridge != "" {
		return invalidf("On bridge %s the container needs an address: application images have no DHCP client.", s.Network.Bridge)
	}
	for _, d := range a.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			return invalidf("%q is not the address of a DNS server.", d)
		}
	}
	return nil
}

// appInfo is kept with the container's files (app.json): what it was made from.
type appInfo struct {
	Image   string    `json:"image"`
	Digest  string    `json:"digest"`
	Ports   []string  `json:"ports,omitempty"`
	Volumes []string  `json:"volumes,omitempty"`
	App     AppSpec   `json:"app"`
	Created time.Time `json:"created"`
}

// initBinary finds the static command-line client that serves as init (a variable for tests).
var initBinary = func() (string, error) {
	self, _ := os.Executable()
	for _, p := range []string{filepath.Join(filepath.Dir(self), "virtomir"), "/usr/local/bin/virtomir", "/usr/bin/virtomir"} {
		if f, err := elf.Open(p); err == nil {
			static := !slices.ContainsFunc(f.Progs, func(p *elf.Prog) bool { return p.Type == elf.PT_INTERP })
			f.Close()
			if static { // the image has no libraries for a dynamic one
				return p, nil
			}
		}
	}
	return "", refusedf("The command-line client (virtomir, a static program) is not installed on this host; application containers need it as their first process. Install this version's package again.")
}

// RegistryAuth answers a registry's saved user name and password (set by the daemon).
type RegistryAuth func(registry string) (user, password string)

func (c *Client) createAppContainer(ctx context.Context, spec CreateSpec, report func(string)) (CreateResult, error) {
	l, err := c.lxc()
	if err != nil {
		return CreateResult{}, err
	}
	if q, err := c.conn(); err == nil && c.nameTaken(q, spec.Name) || c.nameTaken(l, spec.Name) {
		return CreateResult{}, refusedf("A machine named %s already exists.", spec.Name)
	}
	home, err := c.containerHome(spec.Name)
	if err != nil {
		return CreateResult{}, err
	}
	bin, err := initBinary()
	if err != nil {
		return CreateResult{}, err
	}
	ref, err := oci.ParseReference(spec.Image)
	if err != nil {
		return CreateResult{}, invalidf("%v", err)
	}
	if err := c.ensureContainerDir(); err != nil {
		return CreateResult{}, err
	}
	reg := oci.Client{HTTP: imageHTTP, Cache: filepath.Join(c.containerDir(), "images"), Auth: c.RegistryAuth}
	reg.Prune(30 * 24 * time.Hour)
	img, err := reg.Pull(ctx, ref, runtime.GOARCH, report)
	if err != nil {
		return CreateResult{}, refusedf("%v", err)
	}
	run, err := runOf(img.Config, spec.App)
	if err != nil {
		return CreateResult{}, err
	}
	report("Unpacking " + ref.Repository + "…")
	rootfs := filepath.Join(home, "rootfs")
	fail := func(err error) (CreateResult, error) {
		_ = removeRootfsHome(context.WithoutCancel(ctx), home)
		return CreateResult{}, err
	}
	if err := makeRootfs(ctx, rootfs); err != nil {
		return fail(err)
	}
	if err := os.Chown(rootfs, idBase, idBase); err != nil {
		return fail(err)
	}
	if err := img.Unpack(ctx, rootfs, idBase); err != nil {
		return fail(err)
	}
	x := containerXML(spec, rootfs)
	x.OS.Init = ctinit.Path
	adr, release, err := c.appAddress(spec, x)
	if err != nil {
		return fail(err)
	}
	undo := func(err error) (CreateResult, error) {
		release()
		return fail(err)
	}
	if err := writeAppFiles(rootfs, bin, spec.Name, run, img.Config.User, adr); err != nil {
		return undo(fmt.Errorf("prepare the container: %w", err))
	}
	info := appInfo{Image: ref.String(), Digest: img.Digest, App: *spec.App, Created: time.Now().UTC(), Ports: sortedKeys(img.Config.ExposedPorts), Volumes: sortedKeys(img.Config.Volumes)}
	raw, _ := json.MarshalIndent(info, "", "  ")
	if err := writeAppInfo(rootfs, raw); err != nil {
		return undo(err)
	}
	doc, err := x.Marshal()
	if err != nil {
		return undo(err)
	}
	d, err := l.DomainDefineXML(doc)
	if err != nil {
		return undo(classify(err))
	}
	res := CreateResult{UUID: formatUUID(d.UUID)}
	m := vmMeta{Kind: containerKind}
	_ = c.writeMeta(l, d, m)
	c.remember(res.UUID, m)
	c.log.Info("container created", "name", spec.Name, "image", info.Image, "digest", info.Digest)
	if spec.Start {
		report("Starting…")
		if err := c.startContainer(l, d); err != nil {
			res.StartError = classify(err).Error()
		}
	}
	return res, nil
}

// appFile is inside the root file system, so backups and moves take it along.
var appFile = strings.TrimPrefix(ctinit.Dir, "/") + "/app.json"

func writeAppInfo(rootfs string, raw []byte) error {
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(appFile, raw, 0o600) // its variables may hold passwords
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

var stopSignals = map[string]int{"HUP": 1, "INT": 2, "QUIT": 3, "KILL": 9, "USR1": 10, "USR2": 12, "TERM": 15, "WINCH": 28}

// runOf joins what the image says with what the user wants.
func runOf(cfg oci.Config, app *AppSpec) (ctinit.Run, error) {
	r := ctinit.Run{Dir: cfg.WorkingDir, Restart: app.Restart, Args: append(slices.Clone(cfg.Entrypoint), cfg.Cmd...)}
	if len(app.Command) > 0 { // like docker run: replaces the command, not the entrypoint
		r.Args = append(slices.Clone(cfg.Entrypoint), app.Command...)
	}
	if len(r.Args) == 0 {
		return r, refusedf("The image names no program to run; give a command.")
	}
	env := map[string]string{"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "container": "virtomir"}
	for _, e := range cfg.Env {
		k, v, _ := strings.Cut(e, "=")
		env[k] = v
	}
	for k, v := range app.Env {
		env[k] = v
	}
	for k, v := range env {
		r.Env = append(r.Env, k+"="+v)
	}
	slices.Sort(r.Env)
	if s := strings.TrimPrefix(cfg.StopSignal, "SIG"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 && n < 65 {
			r.Stop = n
		} else {
			r.Stop = stopSignals[s]
		}
	}
	return r, nil
}

// appNet is a container's fixed address.
type appNet struct {
	Address netip.Prefix
	Gateway string
	DNS     []string
}

// appAddress gives the container's adapter its fixed address: the user's own, or a free one
// of its libvirt network, reserved there when the network has a DHCP server.
func (c *Client) appAddress(spec CreateSpec, x *libvirtxml.Domain) (appNet, func(), error) {
	none := func() {}
	if len(x.Devices.Interfaces) == 0 {
		return appNet{}, none, nil
	}
	ifc := &x.Devices.Interfaces[0]
	mac, err := randomMAC()
	if err != nil {
		return appNet{}, none, err
	}
	ifc.MAC = &libvirtxml.DomainInterfaceMAC{Address: mac}
	a := appNet{Gateway: spec.App.Gateway, DNS: spec.App.DNS}
	release := none
	if spec.App.Address != "" {
		a.Address = netip.MustParsePrefix(spec.App.Address) // checked by AppSpec.check
	} else {
		var gw string
		if a.Address, gw, release, err = c.takeAddress(spec.Network.Network, mac, spec.Name, netip.Addr{}); err != nil {
			return a, none, err
		}
		a.Gateway = orDefault(a.Gateway, gw)
	}
	if len(a.DNS) == 0 && a.Gateway != "" {
		a.DNS = []string{a.Gateway}
	}
	setAddress(ifc, a)
	return a, release, nil
}

// setAddress makes libvirt configure the adapter when the container starts.
func setAddress(ifc *libvirtxml.DomainInterface, a appNet) {
	family := "ipv4"
	if a.Address.Addr().Is6() {
		family = "ipv6"
	}
	ifc.IP = []libvirtxml.DomainInterfaceIP{{Address: a.Address.Addr().String(), Family: family, Prefix: uint(a.Address.Bits())}}
	if a.Gateway != "" {
		route := libvirtxml.DomainInterfaceRoute{Family: family, Address: "0.0.0.0", Gateway: a.Gateway}
		if family == "ipv6" {
			route.Address = "::"
		}
		ifc.Route = []libvirtxml.DomainInterfaceRoute{route}
	}
	ifc.Link = &libvirtxml.DomainInterfaceLink{State: "up"}
}

// takeAddress finds an address of a libvirt network, want if that is free, and reserves it
// when the network has a DHCP server.
func (c *Client) takeAddress(network, mac, name string, want netip.Addr) (netip.Prefix, string, func(), error) {
	subnet, gw, dhcp, taken, err := c.networkAddresses(network)
	if err != nil {
		return netip.Prefix{}, "", nil, err
	}
	free, ok := want, want.IsValid() && subnet.Contains(want) && !taken[want]
	if !ok {
		free, ok = freeAddress(subnet, taken)
	}
	if !ok {
		return netip.Prefix{}, "", nil, refusedf("Network %s has no free address.", network)
	}
	release := func() {}
	if dhcp {
		err := c.AddDHCPHost(network, DHCPHost{MAC: mac, IP: free.String(), Name: name})
		if err != nil { // a machine removed by other means left the name behind; it is only a label
			if e := c.AddDHCPHost(network, DHCPHost{MAC: mac, IP: free.String()}); e != nil {
				return netip.Prefix{}, "", nil, err
			}
		}
		release = func() { _ = c.DeleteDHCPHost(network, mac) }
	}
	return netip.PrefixFrom(free, subnet.Bits()), gw.String(), release, nil
}

// readdress gives a restored or moved container with a fixed address one that is free here.
func (c *Client) readdress(x *libvirtxml.Domain, rootfs string) error {
	for i := range x.Devices.Interfaces {
		ifc := &x.Devices.Interfaces[i]
		if len(ifc.IP) == 0 || ifc.Source == nil {
			continue
		}
		if ifc.Source.Network == nil {
			if ifc.MAC == nil { // a copy on a bridge: two machines must not answer to one address
				ifc.Link = &libvirtxml.DomainInterfaceLink{State: "down"}
			}
			continue
		}
		if ifc.MAC == nil {
			mac, err := randomMAC()
			if err != nil {
				return err
			}
			ifc.MAC = &libvirtxml.DomainInterfaceMAC{Address: mac}
		}
		want, _ := netip.ParseAddr(ifc.IP[0].Address)
		p, gw, _, err := c.takeAddress(ifc.Source.Network.Network, ifc.MAC.Address, x.Name, want)
		if err != nil {
			return err
		}
		a := appNet{Address: p, Gateway: gw, DNS: []string{gw}}
		setAddress(ifc, a)
		root, err := os.OpenRoot(rootfs)
		if err != nil {
			return err
		}
		err = writeNetFiles(root, x.Name, a)
		root.Close()
		return err
	}
	return nil
}

// dropAddress gives a deleted container's reservations back.
func (c *Client) dropAddress(x *libvirtxml.Domain) {
	if x.Devices == nil {
		return
	}
	for _, i := range x.Devices.Interfaces {
		if len(i.IP) > 0 && i.MAC != nil && i.Source != nil && i.Source.Network != nil {
			_ = c.DeleteDHCPHost(i.Source.Network.Network, i.MAC.Address)
		}
	}
}

func randomMAC() (string, error) {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", b[0], b[1], b[2]), nil
}

// networkAddresses is a libvirt network's IPv4 subnet, its gateway and the addresses in use:
// reservations, leases and other containers' fixed addresses.
func (c *Client) networkAddresses(network string) (subnet netip.Prefix, gw netip.Addr, dhcp bool, taken map[netip.Addr]bool, err error) {
	l, err := c.conn()
	if err != nil {
		return
	}
	n, x, err := c.networkXML(l, network, false)
	if err != nil {
		return
	}
	for _, ip := range x.IPs {
		a, perr := netip.ParseAddr(ip.Address)
		if perr != nil || !a.Is4() {
			continue
		}
		bits := int(ip.Prefix)
		if bits == 0 && ip.Netmask != "" {
			bits = maskBits(ip.Netmask)
		}
		subnet, gw, dhcp = netip.PrefixFrom(a, bits).Masked(), a, ip.DHCP != nil
		break
	}
	if !subnet.IsValid() {
		err = refusedf("Network %s has no addresses of its own; give the container one.", network)
		return
	}
	taken = map[netip.Addr]bool{gw: true}
	add := func(s string) {
		if a, err := netip.ParseAddr(s); err == nil {
			taken[a] = true
		}
	}
	for _, h := range dhcpHostsFromXML(x) {
		add(h.IP)
	}
	if leases, _, err := l.NetworkGetDhcpLeases(n, nil, 1, 0); err == nil {
		for _, le := range leases {
			add(le.Ipaddr)
		}
	}
	if lx, lerr := c.lxc(); lerr == nil {
		doms, _, _ := lx.ConnectListAllDomains(1, libvirt.ConnectListDomainsActive|libvirt.ConnectListDomainsInactive)
		for _, d := range doms {
			if dx, err := c.parseDomain(lx, d, true); err == nil && dx.Devices != nil {
				for _, i := range dx.Devices.Interfaces {
					for _, ip := range i.IP {
						add(ip.Address)
					}
				}
			}
		}
	}
	return
}

// freeAddress is the highest free address of a subnet: DHCP servers hand out from the start.
func freeAddress(subnet netip.Prefix, taken map[netip.Addr]bool) (netip.Addr, bool) {
	for a := lastUsable(subnet); a.IsValid() && subnet.Contains(a) && a != subnet.Addr(); a = a.Prev() {
		if !taken[a] {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// writeAppFiles puts the init, what it runs, and the network's names into the container. The
// image is someone else's archive: os.Root keeps every write inside its folder.
func writeAppFiles(rootfs, bin, name string, run ctinit.Run, user string, net appNet) error {
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return err
	}
	defer root.Close()
	if run.UID, run.GID, run.Groups, err = imageUser(root, user); err != nil {
		return err
	}
	dir := strings.TrimPrefix(ctinit.Dir, "/")
	if err := root.RemoveAll(dir); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if err := putInit(root, bin); err != nil {
		return err
	}
	raw, _ := json.Marshal(run)
	if err := root.WriteFile(strings.TrimPrefix(ctinit.Spec, "/"), raw, 0o600); err != nil {
		return err
	}
	for _, d := range []string{"etc", "dev", "proc", "sys", "tmp", "run"} {
		if _, err := root.Stat(d); err != nil {
			if err := root.Mkdir(d, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			_ = root.Lchown(d, idBase, idBase)
		}
	}
	if run.Dir != "" {
		if d := strings.TrimPrefix(filepath.Clean("/"+run.Dir), "/"); d != "" {
			if _, err := root.Stat(d); err != nil {
				if err := root.MkdirAll(d, 0o755); err != nil {
					return err
				}
				_ = root.Lchown(d, idBase+run.UID, idBase+run.GID)
			}
		}
	}
	if err := writeNetFiles(root, name, net); err != nil {
		return err
	}
	for _, f := range []string{dir, strings.TrimPrefix(ctinit.Spec, "/")} {
		if err := root.Lchown(f, idBase, idBase); err != nil {
			return err
		}
	}
	return nil
}

// writeNetFiles names the container and its DNS servers in its /etc.
func writeNetFiles(root *os.Root, name string, net appNet) error {
	hosts := "127.0.0.1\tlocalhost\n::1\tlocalhost\n"
	if net.Address.IsValid() {
		hosts += net.Address.Addr().String() + "\t" + name + "\n"
	}
	resolv := ""
	for _, d := range net.DNS {
		resolv += "nameserver " + d + "\n"
	}
	for f, text := range map[string]string{"etc/hostname": name + "\n", "etc/hosts": hosts, "etc/resolv.conf": resolv} {
		_ = root.Remove(f) // may be a symlink the image brought
		if err := root.WriteFile(f, []byte(text), 0o644); err != nil {
			return err
		}
		if err := root.Lchown(f, idBase, idBase); err != nil {
			return err
		}
	}
	return nil
}

// putInit copies the init into the container when it is not this version's yet.
func putInit(root *os.Root, bin string) error {
	name := strings.TrimPrefix(ctinit.Path, "/")
	src, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer src.Close()
	have, herr := root.Stat(name)
	if want, err := src.Stat(); err != nil {
		return err
	} else if herr == nil && have.Size() == want.Size() && !have.ModTime().Before(want.ModTime()) {
		return nil
	}
	_ = root.Remove(name)
	dst, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Chown(idBase, idBase), dst.Chmod(0o500), dst.Close())
}

// imageUser finds the user an image names ("", "1000", "nginx", "app:app") in its own files.
func imageUser(root *os.Root, user string) (uid, gid int, groups []int, err error) {
	name, group, hasGroup := strings.Cut(user, ":")
	if name == "" {
		name = "0"
	}
	uid = -1
	login := name
	if n, err := strconv.Atoi(name); err == nil {
		uid = n
	}
	for _, f := range readColons(root, "etc/passwd", 4) {
		if f[0] != name && f[2] != name {
			continue
		}
		login = f[0]
		uid, _ = strconv.Atoi(f[2])
		gid, _ = strconv.Atoi(f[3])
		break
	}
	if uid < 0 {
		return 0, 0, nil, refusedf("The image wants to run as %q, a user it does not have.", name)
	}
	found := !hasGroup
	if n, err := strconv.Atoi(group); err == nil && hasGroup {
		gid, found = n, true
	}
	for _, f := range readColons(root, "etc/group", 4) {
		id, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		if hasGroup && f[0] == group {
			gid, found = id, true
		}
		if slices.Contains(strings.Split(f[3], ","), login) {
			groups = append(groups, id)
		}
	}
	if !found {
		return 0, 0, nil, refusedf("The image wants to run in the group %q, which it does not have.", group)
	}
	if uid >= idCount || gid >= idCount || gid < 0 {
		return 0, 0, nil, refusedf("The image wants to run as user %d:%d; containers have users up to %d.", uid, gid, idCount-1)
	}
	return uid, gid, groups, nil
}

func readColons(root *os.Root, name string, fields int) [][]string {
	raw, err := root.ReadFile(name)
	if err != nil {
		return nil
	}
	var out [][]string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		if f := strings.Split(sc.Text(), ":"); len(f) >= fields {
			out = append(out, f)
		}
	}
	return out
}

// ---- Settings, start, output ---------------------------------------------------------------

// cpuShare keeps a container to its number of CPUs: the LXC driver ignores the vCPU count.
func cpuShare(cpus int) *libvirtxml.DomainCPUTune {
	return &libvirtxml.DomainCPUTune{
		Period: &libvirtxml.DomainCPUTunePeriod{Value: cpuPeriod},
		Quota:  &libvirtxml.DomainCPUTuneQuota{Value: int64(cpus) * cpuPeriod},
	}
}

// nestedDevices are what programs that run containers need besides capabilities.
var nestedDevices = []string{"/dev/fuse", "/dev/net/tun"}

// setNesting gives a container every capability of its own user namespace and takes the
// host's security profile off, which is what Docker or Podman inside it need.
func setNesting(x *libvirtxml.Domain, on bool) {
	if x.Features == nil {
		x.Features = &libvirtxml.DomainFeatureList{}
	}
	x.Features.Capabilities, x.SecLabel = nil, nil
	for _, dev := range nestedDevices {
		setCharDevice(x, dev, on)
	}
	if on {
		x.Features.Capabilities = &libvirtxml.DomainFeatureCapabilities{Policy: "allow"}
		x.SecLabel = []libvirtxml.DomainSecLabel{{Type: "none"}}
	}
}

func nested(x *libvirtxml.Domain) bool {
	return x.Features != nil && x.Features.Capabilities != nil && x.Features.Capabilities.Policy == "allow"
}

func charDevice(h libvirtxml.DomainHostdev) string {
	if h.CapsMisc != nil && h.CapsMisc.Source != nil {
		return h.CapsMisc.Source.Char
	}
	return ""
}

// setCharDevice lets a container use a device node of the host, or takes it away.
func setCharDevice(x *libvirtxml.Domain, dev string, on bool) {
	x.Devices.Hostdevs = slices.DeleteFunc(x.Devices.Hostdevs, func(h libvirtxml.DomainHostdev) bool { return charDevice(h) == dev })
	if on {
		x.Devices.Hostdevs = append(x.Devices.Hostdevs, libvirtxml.DomainHostdev{CapsMisc: &libvirtxml.DomainHostdevCapsMisc{Source: &libvirtxml.DomainHostdevCapsMiscSource{Char: dev}}})
	}
}

// ContainerGPU is a graphics card of the host whose driver containers can share.
type ContainerGPU struct {
	ID      string   `json:"id"` // its PCI address
	Name    string   `json:"name"`
	Devices []string `json:"-"`
	Nvidia  bool     `json:"nvidia"`
}

// containerGPUs lists the host's cards that a driver serves (not those given to machines).
func containerGPUs() []ContainerGPU {
	out := []ContainerGPU{}
	nodes, _ := filepath.Glob("/sys/class/drm/renderD*")
	for _, n := range nodes {
		dev, err := filepath.EvalSymlinks(filepath.Join(n, "device"))
		if err != nil {
			continue
		}
		g := ContainerGPU{ID: filepath.Base(dev), Devices: []string{"/dev/dri/" + filepath.Base(n)}}
		drv, _ := os.Readlink(filepath.Join(dev, "driver"))
		cards, _ := filepath.Glob(filepath.Join(dev, "drm", "card*"))
		for _, card := range cards {
			g.Devices = append(g.Devices, "/dev/dri/"+filepath.Base(card))
		}
		g.Name = filepath.Base(drv) + " " + g.ID
		g.Nvidia = filepath.Base(drv) == "nvidia"
		if lspci, err := exec.Command("lspci", "-s", g.ID).Output(); err == nil {
			if _, name, ok := strings.Cut(strings.TrimSpace(string(lspci)), ": "); ok {
				g.Name = name
			}
		}
		if g.Nvidia {
			if info, err := os.ReadFile("/proc/driver/nvidia/gpus/" + g.ID + "/information"); err == nil {
				for line := range strings.Lines(string(info)) {
					if v, ok := strings.CutPrefix(line, "Device Minor:"); ok {
						g.Devices = append(g.Devices, "/dev/nvidia"+strings.TrimSpace(v))
					}
				}
			}
			for _, d := range []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia-uvm-tools", "/dev/nvidia-modeset"} {
				if _, err := os.Stat(d); err == nil {
					g.Devices = append(g.Devices, d)
				}
			}
		}
		out = append(out, g)
	}
	return out
}

// ContainerSettings are the limits and rights of a container. What the answer adds about the
// host and the image is ignored when it is sent back.
type ContainerSettings struct {
	CPUs      int    `json:"cpus"`
	MemoryMiB uint64 `json:"memoryMiB"`
	// CPUWeight (2 to 10000) and IOWeight (100 to 1000) count when the host is busy; 0 = normal.
	CPUWeight uint     `json:"cpuWeight,omitempty"`
	IOWeight  uint     `json:"ioWeight,omitempty"`
	Nesting   bool     `json:"nesting"`
	GPUs      []string `json:"gpus"`

	App      *AppSpec       `json:"app,omitempty"` // application containers only
	Image    string         `json:"image,omitempty"`
	Digest   string         `json:"digest,omitempty"`
	Ports    []string       `json:"ports,omitempty"`
	HostGPUs []ContainerGPU `json:"hostGpus"`
	HostCPUs int            `json:"hostCpus"`
	HostMiB  uint64         `json:"hostMemoryMiB"`
}

func (c *Client) container(uuid string) (*libvirt.Libvirt, libvirt.Domain, *libvirtxml.Domain, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return nil, d, nil, err
	}
	if !c.isLXC(l) {
		return nil, d, nil, refusedf("%s is a virtual machine, not a container.", d.Name)
	}
	x, err := c.parseDomain(l, d, true)
	return l, d, x, err
}

func (c *Client) appInfo(x *libvirtxml.Domain) (appInfo, string, bool) {
	var a appInfo
	root, err := c.containerRoot(x)
	if err != nil {
		return a, "", false
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return a, "", false
	}
	defer r.Close()
	raw, err := r.ReadFile(appFile)
	return a, root, err == nil && json.Unmarshal(raw, &a) == nil
}

// ContainerSettings reads a container's settings.
func (c *Client) ContainerSettings(uuid string) (ContainerSettings, error) {
	_, _, x, err := c.container(uuid)
	if err != nil {
		return ContainerSettings{}, err
	}
	s := ContainerSettings{CPUs: 1, GPUs: []string{}, HostGPUs: containerGPUs(), HostCPUs: runtime.NumCPU(), HostMiB: memTotalMiB(), Nesting: nested(x)}
	if x.VCPU != nil {
		s.CPUs = int(x.VCPU.Value)
	}
	if x.Memory != nil {
		s.MemoryMiB = memoryKiB(x.Memory.Value, x.Memory.Unit) / 1024
	}
	if t := x.CPUTune; t != nil {
		if t.Shares != nil {
			s.CPUWeight = t.Shares.Value
		}
		if t.Quota != nil && t.Quota.Value > 0 && t.Period != nil && t.Period.Value > 0 {
			s.CPUs = max(1, int(math.Round(float64(t.Quota.Value)/float64(t.Period.Value))))
		}
	}
	if x.BlockIOTune != nil {
		s.IOWeight = x.BlockIOTune.Weight
	}
	for _, g := range s.HostGPUs {
		if slices.ContainsFunc(x.Devices.Hostdevs, func(h libvirtxml.DomainHostdev) bool { return charDevice(h) == g.Devices[0] }) {
			s.GPUs = append(s.GPUs, g.ID)
		}
	}
	if a, _, ok := c.appInfo(x); ok {
		s.App, s.Image, s.Digest, s.Ports = &a.App, a.Image, a.Digest, a.Ports
	}
	return s, nil
}

// memoryKiB reads a libvirt memory size.
func memoryKiB(v uint, unit string) uint64 {
	switch strings.ToLower(unit) {
	case "b", "bytes":
		return uint64(v) / 1024
	case "m", "mib":
		return uint64(v) << 10
	case "g", "gib":
		return uint64(v) << 20
	case "t", "tib":
		return uint64(v) << 30
	}
	return uint64(v)
}

// SaveContainerSettings changes a container. CPU and memory limits count at once; nesting,
// GPUs and the program's variables from the next start (onNextBoot).
func (c *Client) SaveContainerSettings(uuid string, s ContainerSettings) (onNextBoot bool, err error) {
	l, d, x, err := c.container(uuid)
	if err != nil {
		return false, err
	}
	if s.CPUs < 1 || s.CPUs > runtime.NumCPU() {
		return false, invalidf("Choose between 1 and %d CPUs (what this host has).", runtime.NumCPU())
	}
	if host := memTotalMiB(); s.MemoryMiB < 64 || host > 0 && s.MemoryMiB > host {
		return false, invalidf("Memory must be between 64 MiB and what the host has (%d MiB).", host)
	}
	if s.CPUWeight != 0 && (s.CPUWeight < 2 || s.CPUWeight > 10000) {
		return false, invalidf("The CPU weight goes from 2 to 10000.")
	}
	if s.IOWeight != 0 && (s.IOWeight < 100 || s.IOWeight > 1000) {
		return false, invalidf("The disk weight goes from 100 to 1000.")
	}
	release, err := c.leases.take("change", false, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return false, err
	}
	defer release()
	active, err := l.DomainIsActive(d)
	if err != nil {
		return false, classify(err)
	}
	before, _ := x.Marshal()
	x.VCPU = &libvirtxml.DomainVCPU{Placement: "static", Value: uint(s.CPUs)}
	x.Memory = &libvirtxml.DomainMemory{Value: uint(s.MemoryMiB), Unit: "MiB"}
	x.CurrentMemory = &libvirtxml.DomainCurrentMemory{Value: uint(s.MemoryMiB), Unit: "MiB"}
	x.CPUTune = cpuShare(s.CPUs)
	if s.CPUWeight > 0 {
		x.CPUTune.Shares = &libvirtxml.DomainCPUTuneShares{Value: s.CPUWeight}
	}
	x.BlockIOTune = nil
	if s.IOWeight > 0 {
		x.BlockIOTune = &libvirtxml.DomainBlockIOTune{Weight: s.IOWeight}
	}
	if s.Nesting != nested(x) {
		setNesting(x, s.Nesting)
		onNextBoot = true
	}
	for _, id := range s.GPUs {
		if !slices.ContainsFunc(containerGPUs(), func(g ContainerGPU) bool { return g.ID == id }) {
			return false, invalidf("This host has no graphics card %s that containers can use.", id)
		}
	}
	devices := func() []string {
		var out []string
		for _, h := range x.Devices.Hostdevs {
			out = append(out, charDevice(h))
		}
		slices.Sort(out)
		return out
	}
	had := devices()
	for _, g := range containerGPUs() {
		for _, dev := range g.Devices {
			setCharDevice(x, dev, false)
		}
	}
	for _, g := range containerGPUs() {
		if slices.Contains(s.GPUs, g.ID) {
			for _, dev := range g.Devices {
				setCharDevice(x, dev, true)
			}
		}
	}
	onNextBoot = onNextBoot || !slices.Equal(had, devices())
	if s.App != nil {
		changed, err := c.saveApp(x, *s.App)
		if err != nil {
			return false, err
		}
		onNextBoot = onNextBoot || changed
	}
	doc, err := x.Marshal()
	if err != nil {
		return false, err
	}
	if _, err := l.DomainDefineXML(doc); err != nil {
		return false, classify(err)
	}
	if active == 1 {
		var errs []error
		if err := l.DomainSetMemoryFlags(d, s.MemoryMiB<<10, uint32(libvirt.DomainMemLive)); err != nil {
			errs = append(errs, classify(err))
		}
		weight := uint64(s.CPUWeight)
		if weight == 0 {
			weight = 1024
		}
		if err := l.DomainSetSchedulerParametersFlags(d, []libvirt.TypedParam{
			{Field: "cpu_shares", Value: *libvirt.NewTypedParamValueUllong(weight)},
			{Field: "vcpu_period", Value: *libvirt.NewTypedParamValueUllong(cpuPeriod)},
			{Field: "vcpu_quota", Value: *libvirt.NewTypedParamValueLlong(int64(s.CPUs) * cpuPeriod)},
		}, uint32(libvirt.DomainAffectLive)); err != nil {
			errs = append(errs, classify(err))
		}
		if err := errors.Join(errs...); err != nil {
			c.log.Warn("container limits not applied live", "container", d.Name, "err", err)
			onNextBoot = true
		}
	}
	c.log.Info("container changed", "container", d.Name, "changed", before != doc)
	return onNextBoot && active == 1, nil
}

// saveApp changes the variables, command and restart rule of an application container.
func (c *Client) saveApp(x *libvirtxml.Domain, app AppSpec) (changed bool, err error) {
	a, rootfs, ok := c.appInfo(x)
	if !ok {
		return false, invalidf("%s is a system container: it runs its own services.", x.Name)
	}
	app.Address, app.Gateway, app.DNS = a.App.Address, a.App.Gateway, a.App.DNS
	if err := app.check(&CreateSpec{Image: a.Image}); err != nil {
		return false, err
	}
	was, _ := json.Marshal(a.App)
	is, _ := json.Marshal(app)
	if bytes.Equal(was, is) {
		return false, nil
	}
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return false, err
	}
	defer root.Close()
	spec := strings.TrimPrefix(ctinit.Spec, "/")
	raw, err := root.ReadFile(spec)
	if err != nil {
		return false, err
	}
	var run ctinit.Run
	if err := json.Unmarshal(raw, &run); err != nil {
		return false, err
	}
	run.Restart = app.Restart
	run.Env = slices.DeleteFunc(run.Env, func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		_, now := app.Env[k]
		_, before := a.App.Env[k]
		return now || before
	})
	for k, v := range app.Env {
		run.Env = append(run.Env, k+"="+v)
	}
	slices.Sort(run.Env)
	if len(app.Command) > 0 && !slices.Equal(app.Command, a.App.Command) {
		if n := len(a.App.Command); n > 0 && len(run.Args) >= n {
			run.Args = append(run.Args[:len(run.Args)-n:len(run.Args)-n], app.Command...)
		} else {
			return false, refusedf("The command of a container that runs the image's own cannot be changed; make a new container with the command.")
		}
	}
	if raw, err = json.Marshal(run); err != nil {
		return false, err
	}
	if err := root.WriteFile(spec, raw, 0o600); err != nil {
		return false, err
	}
	a.App = app
	raw, _ = json.MarshalIndent(a, "", "  ")
	return true, writeAppInfo(rootfs, raw)
}

// startContainer starts a container with everything of the host's it depends on up to date:
// this version's init, the NVIDIA driver's files, and what nested containers need.
func (c *Client) startContainer(l *libvirt.Libvirt, d libvirt.Domain) error {
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return err
	}
	if rootfs, err := c.containerRoot(x); err == nil {
		if err := refreshContainer(x, rootfs); err != nil {
			return fmt.Errorf("prepare %s: %w", d.Name, err)
		}
	}
	if err := l.DomainCreate(d); err != nil {
		return err
	}
	if nested(x) {
		if now, err := l.DomainLookupByUUID(d.UUID); err == nil {
			allowForwarding(now.ID)
		}
	}
	return nil
}

func refreshContainer(x *libvirtxml.Domain, rootfs string) error {
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return err
	}
	defer root.Close()
	if x.OS != nil && x.OS.Init == ctinit.Path {
		bin, err := initBinary()
		if err != nil {
			return err
		}
		if err := putInit(root, bin); err != nil {
			return err
		}
	}
	if slices.ContainsFunc(x.Devices.Hostdevs, func(h libvirtxml.DomainHostdev) bool {
		return strings.HasPrefix(charDevice(h), "/dev/nvidia")
	}) {
		return copyNvidia(root)
	}
	return nil
}

// copyNvidia puts the host driver's libraries and tools into the container: they must be
// exactly the kernel module's version.
func copyNvidia(root *os.Root) error {
	out, err := exec.Command("nvidia-container-cli", "list", "--libraries", "--binaries").Output()
	if err != nil {
		return refusedf("NVIDIA cards in containers need nvidia-container-cli on the host (package libnvidia-container-tools).")
	}
	libs := "usr/lib/" + map[string]string{"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}[runtime.GOARCH]
	if _, err := root.Stat("usr/lib64"); err == nil {
		libs = "usr/lib64" // Fedora, RHEL
	}
	for p := range strings.FieldsSeq(string(out)) {
		dir := libs
		if !strings.Contains(filepath.Base(p), ".so") {
			dir = "usr/bin"
		}
		if err := copyInto(root, p, filepath.Join(dir, filepath.Base(p))); err != nil {
			return err
		}
		// libcuda.so.550.1 is asked for as libcuda.so.1.
		if name, _, ok := strings.Cut(filepath.Base(p), ".so."); ok {
			link := filepath.Join(dir, name+".so.1")
			_ = root.Remove(link)
			_ = root.Symlink(filepath.Base(p), link)
		}
	}
	return nil
}

func copyInto(root *os.Root, from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	want, err := src.Stat()
	if err != nil {
		return err
	}
	if have, err := root.Stat(to); err == nil && have.Size() == want.Size() {
		return nil
	}
	if err := root.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	_ = root.Remove(to)
	dst, err := root.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Chown(idBase, idBase), dst.Close())
}

// allowForwarding turns on IP forwarding in a container's own network, which programs that
// run containers need and cannot switch themselves (/proc/sys is read-only for them).
func allowForwarding(ctl int32) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", ctl, ctl))
	if err != nil {
		return
	}
	if f := strings.Fields(string(raw)); len(f) > 0 {
		_ = exec.Command("nsenter", "-t", f[0], "-n", "sysctl", "-qw", "net.ipv4.ip_forward=1").Run()
	}
}

// ContainerLog is the last output of an application container's program.
func (c *Client) ContainerLog(uuid string, tail int64) ([]byte, error) {
	_, _, x, err := c.container(uuid)
	if err != nil {
		return nil, err
	}
	_, rootfs, ok := c.appInfo(x)
	if !ok {
		return nil, refusedf("%s is a system container; its logs are inside (journalctl or /var/log).", x.Name)
	}
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := strings.TrimPrefix(ctinit.Log, "/")
	out := lastOf(root, name, tail)
	if rest := tail - int64(len(out)); rest > 0 {
		out = append(lastOf(root, name+".1", rest), out...)
	}
	return out, nil
}

func lastOf(root *os.Root, name string, n int64) []byte {
	f, err := root.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil
	} else if st.Size() > n {
		_, _ = f.Seek(-n, io.SeekEnd)
	}
	out, _ := io.ReadAll(io.LimitReader(f, n))
	return out
}

func memTotalMiB() uint64 {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(raw)) {
		if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			if f := strings.Fields(v); len(f) > 0 {
				kib, _ := strconv.ParseUint(f[0], 10, 64)
				return kib / 1024
			}
		}
	}
	return 0
}
