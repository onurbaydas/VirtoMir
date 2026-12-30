package hypervisors

// Proxmox VE through its API: every node of the cluster behind one address, virtual machines
// and containers. A machine's ID is its VMID, which is unique in the cluster. The disks of a
// backup or a copy come over SSH with this host's key, because the API does not hand them out.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

type proxmox struct {
	r    Remote
	sess kept[*imports.REST]
}

func newProxmox(r Remote) *proxmox {
	p := &proxmox{r: r}
	// A ticket lasts two hours; a token has no end, and asking again costs one call.
	p.sess = kept[*imports.REST]{open: p.signIn, close: (*imports.REST).Close, life: 90 * time.Minute}
	return p
}

func (p *proxmox) close() { p.sess.drop() }

func proxmoxREST(r Remote) (*imports.REST, error) {
	at, err := imports.HTTPSHost(r.Address, "8006")
	if err != nil {
		return nil, err
	}
	return imports.NewREST("Proxmox VE", at+"/api2/json", r.Fingerprint, nil), nil
}

func (p *proxmox) signIn(ctx context.Context) (*imports.REST, error) {
	c, err := proxmoxREST(p.r)
	if err != nil {
		return nil, err
	}
	if p.r.Username == "" || p.r.Password == "" {
		return nil, invalidf("give the user (usually root) and the password")
	}
	user := p.r.Username
	if !strings.Contains(user, "@") {
		user += "@pam"
	}
	if strings.Contains(user, "!") { // an API token: user@realm!name and its secret
		c.SetHead(func(h http.Header) { h.Set("Authorization", "PVEAPIToken="+user+"="+p.r.Password) })
		if err := c.Do(ctx, http.MethodGet, "/version", nil, nil); err != nil {
			if imports.StatusOf(err) == http.StatusUnauthorized {
				return nil, refusedf("Proxmox VE refuses the API token: it was deleted, has expired, or the secret is wrong")
			}
			return nil, err
		}
		return c, nil
	}
	var got struct {
		Data struct {
			Ticket string `json:"ticket"`
			CSRF   string `json:"CSRFPreventionToken"`
			TFA    num    `json:"NeedTFA"`
		} `json:"data"`
	}
	err = c.Do(ctx, http.MethodPost, "/access/ticket", url.Values{"username": {user}, "password": {p.r.Password}}, &got)
	if imports.StatusOf(err) == http.StatusUnauthorized {
		return nil, refusedf("Proxmox VE refuses the user or the password")
	}
	if err != nil {
		return nil, err
	}
	if got.Data.TFA != 0 {
		return nil, refusedf("this user signs in with a second factor: make an API token in Proxmox VE (Datacenter, Permissions, API Tokens) and give its ID, like root@pam!virtomir, as the user and its secret as the password")
	}
	c.SetHead(func(h http.Header) {
		h.Set("Cookie", "PVEAuthCookie="+url.QueryEscape(got.Data.Ticket))
		h.Set("CSRFPreventionToken", got.Data.CSRF)
	})
	return c, nil
}

// proxmoxRoles are what VirtoMir's own token may do: machines, their disks and networks, and
// reading the rest. It cannot change users, nodes or storages.
const proxmoxRoles = "PVEVMAdmin,PVEDatastoreUser,PVEAuditor,PVESDNUser"

// enroll makes a token of VirtoMir's own, so that the password need not be kept. Where the user
// may not do that, the password stays.
func (p *proxmox) enroll(ctx context.Context) (user, secret string, err error) {
	user = p.r.Username
	if strings.Contains(user, "!") {
		return user, p.r.Password, nil
	}
	if !strings.Contains(user, "@") {
		user += "@pam"
	}
	c, err := p.sess.get(ctx)
	if err != nil {
		return "", "", err
	}
	tag := make([]byte, 3)
	_, _ = rand.Read(tag)
	name := "virtomir-" + hex.EncodeToString(tag)
	at := "/access/users/" + url.PathEscape(user) + "/token/" + name
	var got struct {
		Data struct {
			Value string `json:"value"`
		} `json:"data"`
	}
	if err := c.Do(ctx, http.MethodPost, at, url.Values{"privsep": {"1"}, "comment": {"Made by VirtoMir, which manages the machines here"}}, &got); err != nil || got.Data.Value == "" {
		return p.r.Username, p.r.Password, nil //nolint:nilerr // see above
	}
	err = c.Do(ctx, http.MethodPut, "/access/acl", url.Values{"path": {"/"}, "roles": {proxmoxRoles}, "tokens": {user + "!" + name}, "propagate": {"1"}}, nil)
	if err != nil {
		after(ctx, func(ctx context.Context) { _ = c.Do(ctx, http.MethodDelete, at, nil, nil) })
		return p.r.Username, p.r.Password, nil //nolint:nilerr // see above
	}
	return user + "!" + name, got.Data.Value, nil
}

// num is a number Proxmox writes as a number, a string or a bool, depending on the call.
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	switch s {
	case "", "null", "false":
		*n = 0
		return nil
	case "true":
		*n = 1
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*n = num(v)
	return nil
}

// call reads the data of an answer into into.
func (p *proxmox) call(ctx context.Context, method, path string, form url.Values, into any) error {
	c, err := p.sess.get(ctx)
	if err != nil {
		return err
	}
	var body any
	if form != nil && method != http.MethodDelete {
		body = form
	} else if form != nil {
		path += "?" + form.Encode()
	}
	var got struct {
		Data any `json:"data"`
	}
	got.Data = into
	err = c.Do(ctx, method, path, body, &got)
	if imports.StatusOf(err) == http.StatusUnauthorized {
		p.sess.drop() // the next call signs in again
	}
	// Proxmox answers 500 for what is not there, and for every refusal.
	if err != nil && strings.Contains(err.Error(), "does not exist") {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return classed(err)
}

// task runs a call that starts a task and waits for its end.
func (p *proxmox) task(ctx context.Context, method, path string, form url.Values, report func(string)) error {
	var upid string
	if err := p.call(ctx, method, path, form, &upid); err != nil {
		return err
	}
	f := strings.Split(upid, ":") // UPID:node:…
	if len(f) < 2 || f[0] != "UPID" {
		return nil
	}
	at := "/nodes/" + url.PathEscape(f[1]) + "/tasks/" + url.PathEscape(upid)
	err := poll(ctx, pollEvery, func() (bool, error) {
		var st struct {
			Status string `json:"status"`
			Exit   string `json:"exitstatus"`
		}
		if err := p.call(ctx, http.MethodGet, at+"/status", nil, &st); err != nil {
			return false, err
		}
		if st.Status != "stopped" {
			if report != nil {
				var log []struct {
					T string `json:"t"`
				}
				if p.call(ctx, http.MethodGet, at+"/log?limit=1000", nil, &log) == nil && len(log) > 0 {
					report(log[len(log)-1].T)
				}
			}
			return false, nil
		}
		if st.Exit != "OK" && !strings.HasPrefix(st.Exit, "WARNINGS") {
			return true, refusedf("Proxmox VE: %s", st.Exit)
		}
		return true, nil
	})
	if ctx.Err() != nil {
		after(ctx, func(ctx context.Context) { _ = p.call(ctx, http.MethodDelete, at, nil, nil) })
	}
	return err
}

func (p *proxmox) Info(ctx context.Context) Info {
	in := platformInfo(p.r)
	var v struct {
		Version string `json:"version"`
	}
	if err := p.call(ctx, http.MethodGet, "/version", nil, &v); err != nil {
		in.Message = err.Error()
		return in
	}
	in.State, in.Version = "running", v.Version
	return in
}

type pveResource struct {
	Type      string `json:"type"`
	ID        num    `json:"vmid"`
	Name      string `json:"name"`
	Node      string `json:"node"`
	Status    string `json:"status"`
	Template  num    `json:"template"`
	CPUs      num    `json:"maxcpu"`
	CPU       num    `json:"cpu"`
	Memory    num    `json:"maxmem"`
	MemUsed   num    `json:"mem"`
	DiskMax   num    `json:"maxdisk"`
	DiskUsed  num    `json:"disk"`
	DiskRead  num    `json:"diskread"`
	DiskWrite num    `json:"diskwrite"`
	NetIn     num    `json:"netin"`
	NetOut    num    `json:"netout"`
	Storage   string `json:"storage"`
	Shared    num    `json:"shared"`
	Plugin    string `json:"plugintype"`
	Content   string `json:"content"`
}

func (r pveResource) usage() *Usage {
	return &Usage{CPUPercent: float64(r.CPU) * 100, MemoryUsedMiB: int64(r.MemUsed) >> 20}
}

func (r pveResource) guest() bool { return r.Type == "qemu" || r.Type == "lxc" }

func (r pveResource) at() string {
	return "/nodes/" + url.PathEscape(r.Node) + "/" + r.Type + "/" + strconv.Itoa(int(r.ID))
}

func (p *proxmox) resources(ctx context.Context) ([]pveResource, error) {
	var rs []pveResource
	err := p.call(ctx, http.MethodGet, "/cluster/resources", nil, &rs)
	return rs, err
}

func (p *proxmox) machine(r pveResource) Machine {
	m := Machine{Hypervisor: p.r.ID(), ID: strconv.Itoa(int(r.ID)), Name: r.Name, Type: "vm", State: "stopped", VCPUs: int(r.CPUs), MemoryMiB: int64(r.Memory) >> 20,
		Addresses: []string{}, Node: r.Node, Template: r.Template != 0}
	if r.Type == "lxc" {
		m.Type = "container"
	}
	switch r.Status {
	case "running":
		m.State = "running"
		m.Usage = r.usage()
		m.raw = counters{at: time.Now(), diskRead: float64(r.DiskRead), diskWrite: float64(r.DiskWrite), netIn: float64(r.NetIn), netOut: float64(r.NetOut)}
	case "paused", "suspended":
		m.State = "paused"
	case "stopped":
	default:
		m.State = "unknown" // its node is gone
	}
	if m.Name == "" {
		m.Name = m.ID
	}
	return m
}

func (p *proxmox) Machines(ctx context.Context) ([]Machine, error) {
	rs, err := p.resources(ctx)
	if err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, r := range rs {
		if r.guest() {
			out = append(out, p.machine(r))
		}
	}
	return out, nil
}

func (p *proxmox) Inventory(ctx context.Context) (Inventory, error) {
	rs, err := p.resources(ctx)
	if err != nil {
		return Inventory{}, err
	}
	var inv Inventory
	count := map[string]int{}
	seen := map[string]bool{}
	for _, r := range rs {
		switch {
		case r.guest():
			count[r.Node]++
		case r.Type == "node":
			n := Node{Name: r.Node, State: "offline", CPUs: int(r.CPUs), MemoryMiB: int64(r.Memory) >> 20}
			if r.Status == "online" {
				n.State, n.Usage = "online", r.usage()
			}
			inv.Nodes = append(inv.Nodes, n)
		case r.Type == "storage":
			d := Datastore{Name: r.Storage, Node: r.Node, Type: r.Plugin, TotalBytes: uint64(r.DiskMax), UsedBytes: uint64(r.DiskUsed)}
			if r.Shared != 0 {
				if d.Node = ""; seen[r.Storage] {
					continue
				}
				seen[r.Storage] = true
			}
			inv.Stores = append(inv.Stores, d)
		}
	}
	for i := range inv.Nodes {
		n := &inv.Nodes[i]
		n.Machines = count[n.Name]
		if n.State != "online" {
			continue
		}
		for _, b := range p.bridges(ctx, n.Name) {
			inv.Networks = append(inv.Networks, Net{Name: b, Node: n.Name, Type: "bridge"})
		}
	}
	return inv, nil
}

// bridges a machine on the node can be on, SDN's networks included.
func (p *proxmox) bridges(ctx context.Context, node string) []string {
	var list []struct {
		Name string `json:"iface"`
	}
	if p.call(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/network?type=any_bridge", nil, &list) != nil {
		return nil
	}
	var out []string
	for _, b := range list {
		out = append(out, b.Name)
	}
	slices.Sort(out)
	return out
}

func (p *proxmox) find(ctx context.Context, id string) (pveResource, error) {
	rs, err := p.resources(ctx)
	if err != nil {
		return pveResource{}, err
	}
	for _, r := range rs {
		if r.guest() && strconv.Itoa(int(r.ID)) == id {
			return r, nil
		}
	}
	return pveResource{}, fmt.Errorf("%w: Proxmox VE has no machine %s", ErrNotFound, id)
}

var (
	pveDisk = regexp.MustCompile(`^((scsi|virtio|sata|ide)\d+|rootfs|mp\d+|efidisk0|tpmstate0)$`)
	pveNIC  = regexp.MustCompile(`^net\d+$`)
	pveSize = regexp.MustCompile(`^(\d+(?:\.\d+)?)([KMGT]?)$`)
)

func pveOptions(v string) (first string, opts map[string]string) {
	opts = map[string]string{}
	for i, part := range strings.Split(v, ",") {
		k, val, ok := strings.Cut(part, "=")
		if !ok && i == 0 {
			first = part
			continue
		}
		opts[k] = val
		if i == 0 {
			first = part
		}
	}
	return first, opts
}

func pveBytes(s string) uint64 {
	f := pveSize.FindStringSubmatch(s)
	if f == nil {
		return 0
	}
	n, _ := strconv.ParseFloat(f[1], 64)
	shift := map[string]int{"K": 10, "M": 20, "G": 30, "T": 40}[f[2]]
	return uint64(n * float64(uint64(1)<<shift))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (p *proxmox) Machine(ctx context.Context, id string) (Detail, error) {
	r, err := p.find(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Machine: p.machine(r), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: true, Can: can(p)}
	var conf map[string]any
	if err := p.call(ctx, http.MethodGet, r.at()+"/config", nil, &conf); err != nil {
		return Detail{}, err
	}
	d.Autostart = fmt.Sprint(conf["onboot"]) == "1"
	d.Definition = pveText(conf)
	for _, k := range sortedKeys(conf) {
		v := fmt.Sprint(conf[k])
		switch {
		case pveDisk.MatchString(k):
			src, o := pveOptions(v)
			d.Disks = append(d.Disks, Disk{Name: k, Source: src, SizeBytes: pveBytes(o["size"]), ReadOnly: o["media"] == "cdrom"})
		case pveNIC.MatchString(k):
			first, o := pveOptions(v)
			n := NIC{Name: k, Network: o["bridge"], MAC: imports.MAC(o["hwaddr"])}
			if _, mac, ok := strings.Cut(first, "="); ok && n.MAC == "" {
				n.MAC = imports.MAC(mac)
			}
			d.NICs = append(d.NICs, n)
		}
	}
	if d.State == "running" && r.Type == "qemu" {
		var st struct {
			QMP string `json:"qmpstatus"`
		}
		if p.call(ctx, http.MethodGet, r.at()+"/status/current", nil, &st) == nil && (st.QMP == "paused" || st.QMP == "suspended") {
			d.State = "paused"
		}
		if strings.HasPrefix(fmt.Sprint(conf["agent"]), "1") || strings.Contains(fmt.Sprint(conf["agent"]), "enabled=1") {
			d.Addresses = p.agentAddresses(ctx, r)
		}
	}
	if d.State == "running" && r.Type == "lxc" {
		var ifs []struct {
			Name string `json:"name"`
			Inet string `json:"inet"`
			Six  string `json:"inet6"`
		}
		if p.call(ctx, http.MethodGet, r.at()+"/interfaces", nil, &ifs) == nil {
			for _, i := range ifs {
				if a, _, _ := strings.Cut(i.Inet, "/"); i.Name != "lo" && a != "" {
					d.Addresses = append(d.Addresses, a)
				}
			}
		}
	}
	var snaps []struct {
		Name string `json:"name"`
		Time num    `json:"snaptime"`
	}
	if err := p.call(ctx, http.MethodGet, r.at()+"/snapshot", nil, &snaps); err == nil {
		for _, s := range snaps {
			if s.Name != "current" {
				d.Snapshots = append(d.Snapshots, Snapshot{Name: s.Name, Created: time.Unix(int64(s.Time), 0)})
			}
		}
	}
	d.Actions = actionsFor(d.State, r.Type == "qemu")
	_, serial := conf["serial0"]
	d.Console = d.State == "running" && (r.Type == "lxc" || serial)
	if r.Type == "lxc" {
		d.Can = without(d.Can, CanScreen, CanBackup, CanImport)
	}
	if d.State != "running" && d.State != "paused" {
		d.Can = without(d.Can, CanScreen)
	}
	if p.r.SSH == "" {
		d.Can = without(d.Can, CanBackup, CanImport)
	}
	if d.Template {
		d.Actions, d.Can, d.CanSnapshot = []string{}, []string{CanClone, CanDelete}, false
	}
	if rs, err := p.resources(ctx); err == nil {
		for _, n := range rs {
			if n.Type == "node" && n.Status == "online" && n.Node != r.Node {
				d.Nodes = append(d.Nodes, n.Node)
			}
		}
		slices.Sort(d.Nodes)
	}
	if len(d.Nodes) == 0 {
		d.Can = without(d.Can, CanMigrate)
	}
	return d, nil
}

// pveText writes a configuration the way /etc/pve has it.
func pveText(conf map[string]any) string {
	var b strings.Builder
	for _, k := range sortedKeys(conf) {
		if k != "digest" {
			fmt.Fprintf(&b, "%s: %v\n", k, conf[k])
		}
	}
	return b.String()
}

func (p *proxmox) agentAddresses(ctx context.Context, r pveResource) []string {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out := []string{}
	var got struct {
		Result []struct {
			Name string `json:"name"`
			IPs  []struct {
				Address string `json:"ip-address"`
			} `json:"ip-addresses"`
		} `json:"result"`
	}
	if p.call(ctx, http.MethodGet, r.at()+"/agent/network-get-interfaces", nil, &got) != nil {
		return out
	}
	for _, i := range got.Result {
		for _, a := range i.IPs {
			if i.Name != "lo" && !strings.HasPrefix(a.Address, "127.") && !strings.HasPrefix(a.Address, "fe80:") && a.Address != "::1" {
				out = append(out, a.Address)
			}
		}
	}
	return out
}

func (p *proxmox) Options(ctx context.Context) (Options, error) {
	inv, err := p.Inventory(ctx)
	if err != nil {
		return Options{}, err
	}
	rs, err := p.resources(ctx)
	if err != nil {
		return Options{}, err
	}
	o := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}, {Value: "container", Label: "System container (LXC)"}}, SSHKey: true, Autostart: true}
	add := func(list *[]Choice, c Choice) {
		if !slices.ContainsFunc(*list, func(x Choice) bool { return x.Value == c.Value }) {
			*list = append(*list, c)
		}
	}
	for _, r := range rs {
		if r.guest() && r.Template != 0 {
			typ := map[string]string{"qemu": "vm", "lxc": "container"}[r.Type]
			add(&o.Images, Choice{Value: "template:" + strconv.Itoa(int(r.ID)), Label: "Template " + r.Name, Types: []string{typ}})
		}
	}
	for _, r := range rs {
		if r.Type != "storage" || r.Status != "available" {
			continue
		}
		has := strings.Split(r.Content, ",")
		if slices.Contains(has, "images") || slices.Contains(has, "rootdir") {
			var types []string
			if !slices.Contains(has, "rootdir") {
				types = []string{"vm"}
			} else if !slices.Contains(has, "images") {
				types = []string{"container"}
			}
			add(&o.Storages, Choice{Value: r.Storage, Label: r.Storage, Types: types})
		}
		for content, typ := range map[string]string{"iso": "vm", "vztmpl": "container", "import": "vm"} {
			if !slices.Contains(has, content) {
				continue
			}
			var files []struct {
				ID string `json:"volid"`
			}
			if p.call(ctx, http.MethodGet, "/nodes/"+url.PathEscape(r.Node)+"/storage/"+url.PathEscape(r.Storage)+"/content?content="+content, nil, &files) != nil {
				continue
			}
			for _, f := range files {
				_, name, _ := strings.Cut(f.ID, "/")
				if content == "import" && !slices.Contains([]string{".qcow2", ".raw", ".vmdk"}, strings.ToLower(filepath.Ext(name))) {
					continue // an OVA, which its own import wizard takes apart
				}
				add(&o.Images, Choice{Value: f.ID, Label: name, Types: []string{typ}})
			}
		}
	}
	add(&o.Images, Choice{Value: "none", Label: "Nothing: an empty disk", Types: []string{"vm"}})
	for _, n := range inv.Networks {
		add(&o.Networks, Choice{Value: n.Name, Label: n.Name})
	}
	for _, n := range inv.Nodes {
		if n.State == "online" {
			o.Groups = append(o.Groups, Choice{Value: n.Name, Label: n.Name})
		}
	}
	switch {
	case len(o.Storages) == 0:
		o.Missing = "no storage there takes disks of machines"
	case len(o.Networks) == 0:
		o.Missing = "no node there has a bridge"
	}
	return o, nil
}

func (p *proxmox) nextID(ctx context.Context) (string, error) {
	var id num
	err := p.call(ctx, http.MethodGet, "/cluster/nextid", nil, &id)
	return strconv.Itoa(int(id)), err
}

// format asks for qcow2 on storages that keep disks as files: raw ones have no snapshots there.
func (p *proxmox) format(ctx context.Context, storage string) string {
	rs, err := p.resources(ctx)
	if err == nil && slices.ContainsFunc(rs, func(r pveResource) bool {
		return r.Type == "storage" && r.Storage == storage && slices.Contains([]string{"dir", "nfs", "cifs", "cephfs"}, r.Plugin)
	}) {
		return ",format=qcow2"
	}
	return ""
}

func (p *proxmox) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	o, err := p.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(o, 0, 0); err != nil {
		return "", err
	}
	id, err := p.nextID(ctx)
	if err != nil {
		return "", err
	}
	node := "/nodes/" + url.PathEscape(s.Group)
	set := url.Values{"cores": {strconv.Itoa(s.VCPUs)}, "memory": {strconv.FormatInt(s.MemoryMiB, 10)}, "onboot": {strconv.Itoa(boolInt(s.Autostart))}}
	kind := "qemu"
	switch tpl, isTemplate := strings.CutPrefix(s.Image, "template:"); {
	case isTemplate:
		from, err := p.find(ctx, tpl)
		if err != nil {
			return "", err
		}
		kind = from.Type
		report("Copying the template…")
		f := url.Values{"newid": {id}, "full": {"1"}, "storage": {s.Storage}, map[string]string{"qemu": "name", "lxc": "hostname"}[kind]: {s.Name}}
		if s.Group != from.Node {
			f.Set("target", s.Group)
		}
		if err := p.task(ctx, http.MethodPost, from.at()+"/clone", f, report); err != nil {
			return "", err
		}
		if s.SSHKey != "" && kind == "qemu" {
			set.Set("sshkeys", strings.ReplaceAll(url.QueryEscape(s.SSHKey), "+", "%20")) // encoded twice, as its own UI does
		}
		if err := p.call(ctx, http.MethodPut, node+"/"+kind+"/"+id+"/config", set, nil); err != nil {
			return id, fmt.Errorf("the machine was created, but its hardware could not be set: %w", err)
		}
	case s.Type == "container":
		kind = "lxc"
		if s.DiskGiB == 0 {
			s.DiskGiB = 8
		}
		set.Set("vmid", id)
		set.Set("hostname", s.Name)
		set.Set("ostemplate", s.Image)
		set.Set("unprivileged", "1")
		set.Set("features", "nesting=1") // systemd in a container needs it
		set.Set("rootfs", fmt.Sprintf("%s:%d", s.Storage, s.DiskGiB))
		set.Set("net0", "name=eth0,bridge="+s.Network+",ip=dhcp,ip6=auto")
		if s.SSHKey != "" {
			set.Set("ssh-public-keys", s.SSHKey)
		}
		if err := p.task(ctx, http.MethodPost, node+"/lxc", set, report); err != nil {
			return "", err
		}
	default:
		disk := strings.Contains(s.Image, ":import/")
		if s.SSHKey != "" && !disk {
			return "", invalidf("a key can only be put into containers, disk images and copies of templates")
		}
		if s.DiskGiB == 0 && !disk {
			s.DiskGiB = 32
		}
		format := p.format(ctx, s.Storage)
		windows := strings.Contains(strings.ToLower(s.Image), "win") && !strings.Contains(strings.ToLower(s.Image), "virtio")
		set.Set("vmid", id)
		set.Set("name", s.Name)
		set.Set("cpu", "x86-64-v2-AES")
		if windows { // it installs without a driver disk on SATA and e1000e
			set.Set("ostype", "win11")
			set.Set("machine", "q35")
			set.Set("bios", "ovmf")
			set.Set("efidisk0", s.Storage+":1,efitype=4m,pre-enrolled-keys=1")
			set.Set("tpmstate0", s.Storage+":1,version=v2.0")
			set.Set("sata0", fmt.Sprintf("%s:%d,discard=on%s", s.Storage, s.DiskGiB, format))
			set.Set("net0", "e1000e,bridge="+s.Network)
			set.Set("boot", "order=sata0;ide2")
		} else {
			set.Set("ostype", "l26")
			set.Set("scsihw", "virtio-scsi-single")
			set.Set("scsi0", fmt.Sprintf("%s:%d,discard=on,iothread=1%s", s.Storage, s.DiskGiB, format))
			set.Set("net0", "virtio,bridge="+s.Network)
			set.Set("boot", "order=scsi0;ide2")
			set.Set("agent", "enabled=1")
		}
		switch {
		case disk: // an image that is installed already, mostly one for clouds
			set.Set("scsi0", fmt.Sprintf("%s:0,import-from=%s,discard=on,iothread=1%s", s.Storage, s.Image, format))
			set.Set("boot", "order=scsi0")
			set.Set("serial0", "socket")
			set.Set("ide2", s.Storage+":cloudinit")
			set.Set("ipconfig0", "ip=dhcp,ip6=auto")
			if s.SSHKey != "" {
				set.Set("sshkeys", strings.ReplaceAll(url.QueryEscape(s.SSHKey), "+", "%20"))
			}
		case s.Image != "none":
			set.Set("ide2", s.Image+",media=cdrom")
		default:
			set.Set("boot", strings.TrimSuffix(set.Get("boot"), ";ide2"))
		}
		if err := p.task(ctx, http.MethodPost, node+"/qemu", set, report); err != nil {
			return "", err
		}
		if disk && s.DiskGiB > 0 {
			var conf map[string]any
			if err := p.call(ctx, http.MethodGet, node+"/qemu/"+id+"/config", nil, &conf); err != nil {
				return id, err
			}
			if _, set := pveOptions(fmt.Sprint(conf["scsi0"])); pveBytes(set["size"]) < uint64(s.DiskGiB)<<30 {
				if err := p.task(ctx, http.MethodPut, node+"/qemu/"+id+"/resize", url.Values{"disk": {"scsi0"}, "size": {strconv.FormatInt(s.DiskGiB, 10) + "G"}}, nil); err != nil {
					return id, fmt.Errorf("the machine was created, but its disk could not be made larger: %w", err)
				}
			}
		}
	}
	if s.Start {
		report("Starting it…")
		if err := p.task(ctx, http.MethodPost, node+"/"+kind+"/"+id+"/status/start", url.Values{}, nil); err != nil {
			return id, fmt.Errorf("the machine was created but does not start: %w", err)
		}
	}
	return id, nil
}

func (p *proxmox) Action(ctx context.Context, id, action string) error {
	r, err := p.find(ctx, id)
	if err != nil {
		return err
	}
	do, ok := map[string]string{"start": "start", "shutdown": "shutdown", "reboot": "reboot", "poweroff": "stop", "pause": "suspend", "resume": "resume"}[action]
	if !ok || r.Type == "lxc" && (action == "pause" || action == "resume") {
		return invalidf("no such action")
	}
	f := url.Values{}
	if action == "shutdown" {
		f.Set("timeout", "90") // the API's caller waits two minutes
	}
	return p.task(ctx, http.MethodPost, r.at()+"/status/"+do, f, nil)
}

func (p *proxmox) Delete(ctx context.Context, id string) error {
	r, err := p.find(ctx, id)
	if err != nil {
		return err
	}
	if r.Status == "running" {
		return refusedf("%s is running; stop it first", r.Name)
	}
	return p.task(ctx, http.MethodDelete, r.at(), url.Values{"purge": {"1"}}, nil)
}

func (p *proxmox) Snapshot(ctx context.Context, id, do, name string) error {
	r, err := p.find(ctx, id)
	if err != nil {
		return err
	}
	if err := snapName(name); err != nil {
		return err
	}
	switch do {
	case "take":
		return p.task(ctx, http.MethodPost, r.at()+"/snapshot", url.Values{"snapname": {name}, "description": {"VirtoMir"}}, nil)
	case "restore":
		return p.task(ctx, http.MethodPost, r.at()+"/snapshot/"+name+"/rollback", url.Values{"start": {strconv.Itoa(boolInt(r.Status == "running"))}}, nil) // it ends a running machine otherwise
	}
	return p.task(ctx, http.MethodDelete, r.at()+"/snapshot/"+name, nil, nil)
}

func (p *proxmox) Change(ctx context.Context, id string, c Change) error {
	d, err := p.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	r, err := p.find(ctx, id)
	if err != nil {
		return err
	}
	set := url.Values{}
	if c.VCPUs > 0 {
		set.Set("cores", strconv.Itoa(c.VCPUs))
		if r.Type == "qemu" {
			set.Set("sockets", "1")
			set.Set("delete", "vcpus")
		}
	}
	if c.MemoryMiB > 0 {
		set.Set("memory", strconv.FormatInt(c.MemoryMiB, 10))
	}
	if c.NIC != "" {
		var conf map[string]any
		if err := p.call(ctx, http.MethodGet, r.at()+"/config", nil, &conf); err != nil {
			return err
		}
		parts := strings.Split(fmt.Sprint(conf[c.NIC]), ",")
		for i := range parts {
			if strings.HasPrefix(parts[i], "bridge=") {
				parts[i] = "bridge=" + c.Network
			}
		}
		set.Set(c.NIC, strings.Join(parts, ","))
	}
	if c.AddDiskGiB > 0 {
		bus := map[string]string{"qemu": "scsi", "lxc": "mp"}[r.Type]
		n := 0
		for slices.ContainsFunc(d.Disks, func(x Disk) bool { return x.Name == bus+strconv.Itoa(n) }) {
			n++
		}
		v := fmt.Sprintf("%s:%d", c.Storage, c.AddDiskGiB)
		if r.Type == "lxc" {
			v += fmt.Sprintf(",mp=/mnt/disk%d", n)
		} else {
			v += p.format(ctx, c.Storage)
		}
		set.Set(bus+strconv.Itoa(n), v)
	}
	if len(set) > 0 {
		if err := p.call(ctx, http.MethodPut, r.at()+"/config", set, nil); err != nil {
			return err
		}
	}
	if c.GrowDisk != "" {
		return p.task(ctx, http.MethodPut, r.at()+"/resize", url.Values{"disk": {c.GrowDisk}, "size": {fmt.Sprintf("%dG", c.GrowToGiB)}}, nil)
	}
	return nil
}

func (p *proxmox) Clone(ctx context.Context, id, name string, report func(string)) (string, error) {
	if err := newName(name); err != nil {
		return "", err
	}
	r, err := p.find(ctx, id)
	if err != nil {
		return "", err
	}
	next, err := p.nextID(ctx)
	if err != nil {
		return "", err
	}
	return next, p.task(ctx, http.MethodPost, r.at()+"/clone", url.Values{"newid": {next}, "full": {"1"},
		map[string]string{"qemu": "name", "lxc": "hostname"}[r.Type]: {name}}, report)
}

func (p *proxmox) Migrate(ctx context.Context, id, node string, report func(string)) error {
	r, err := p.find(ctx, id)
	if err != nil {
		return err
	}
	if node == r.Node {
		return refusedf("%s is already on %s", r.Name, node)
	}
	f := url.Values{"target": {node}}
	switch {
	case r.Type == "lxc" && r.Status == "running":
		f.Set("restart", "1") // containers cannot move while they run
	case r.Type == "qemu":
		f.Set("with-local-disks", "1")
		if r.Status == "running" {
			f.Set("online", "1")
		}
	}
	return p.task(ctx, http.MethodPost, r.at()+"/migrate", f, report)
}

type pveProxy struct {
	Port   num    `json:"port"`
	Ticket string `json:"ticket"`
	User   string `json:"user"`
}

func (p *proxmox) socket(ctx context.Context, r pveResource, v pveProxy) (*websocket.Conn, error) {
	c, err := p.sess.get(ctx)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	probe, _ := http.NewRequest(http.MethodGet, c.Base(), nil)
	c.Sign(probe.Header)
	for _, k := range []string{"Cookie", "Authorization"} {
		if x := probe.Header.Get(k); x != "" {
			h.Set(k, x)
		}
	}
	q := url.Values{"port": {strconv.Itoa(int(v.Port))}, "vncticket": {v.Ticket}}
	ws, res, err := websocket.Dial(ctx, c.Base()+r.at()+"/vncwebsocket?"+q.Encode(), &websocket.DialOptions{HTTPClient: c.HTTP(), HTTPHeader: h, Subprotocols: []string{"binary"}})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		return nil, refusedf("Proxmox VE does not open the console: %v", imports.CleanHTTP(err, "it"))
	}
	ws.SetReadLimit(64 << 20)
	return ws, nil
}

func (p *proxmox) Screen(ctx context.Context, id string) (Screen, error) {
	r, err := p.find(ctx, id)
	if err != nil {
		return Screen{}, err
	}
	if r.Type != "qemu" || r.Status != "running" {
		return Screen{}, refusedf("the machine has to run for its screen")
	}
	var v pveProxy
	if err := p.call(ctx, http.MethodPost, r.at()+"/vncproxy", url.Values{"websocket": {"1"}}, &v); err != nil {
		return Screen{}, err
	}
	ws, err := p.socket(ctx, r, v)
	if err != nil {
		return Screen{}, err
	}
	return Screen{Conn: websocket.NetConn(ctx, ws, websocket.MessageBinary), Password: v.Ticket}, nil
}

// pveTerminal speaks the protocol of Proxmox' termproxy: "0:length:keys", "1:cols:rows:", and
// "2" to stay awake; what comes back is plain.
type pveTerminal struct {
	ws   *websocket.Conn
	ctx  context.Context
	stop context.CancelFunc
	left []byte
}

func (t *pveTerminal) Read(b []byte) (int, error) {
	for len(t.left) == 0 {
		_, msg, err := t.ws.Read(t.ctx)
		if err != nil {
			return 0, io.EOF
		}
		t.left = msg
	}
	n := copy(b, t.left)
	t.left = t.left[n:]
	return n, nil
}

func (t *pveTerminal) say(s string) error {
	return t.ws.Write(t.ctx, websocket.MessageBinary, []byte(s))
}
func (t *pveTerminal) Write(b []byte) (int, error) {
	return len(b), t.say(fmt.Sprintf("0:%d:%s", len(b), b))
}
func (t *pveTerminal) Resize(cols, rows int) error { return t.say(fmt.Sprintf("1:%d:%d:", cols, rows)) }
func (t *pveTerminal) Close() error                { t.stop(); return t.ws.CloseNow() }

func (p *proxmox) Console(ctx context.Context, id string) (engines.Terminal, error) {
	r, err := p.find(ctx, id)
	if err != nil {
		return nil, err
	}
	var v pveProxy
	f := url.Values{}
	if r.Type == "qemu" {
		f.Set("serial", "serial0")
	}
	if err := p.call(ctx, http.MethodPost, r.at()+"/termproxy", f, &v); err != nil {
		return nil, err
	}
	ws, err := p.socket(ctx, r, v)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	t := &pveTerminal{ws: ws, ctx: ctx, stop: stop}
	if err := t.say(v.User + ":" + v.Ticket + "\n"); err != nil {
		_ = t.Close()
		return nil, err
	}
	_, hello, err := ws.Read(ctx)
	if err != nil || !strings.HasPrefix(string(hello), "OK") {
		_ = t.Close()
		return nil, refusedf("Proxmox VE does not open the console")
	}
	t.left = hello[2:]
	go func() {
		tick := time.NewTicker(25 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if t.say("2") != nil {
					return
				}
			}
		}
	}()
	return t, nil
}

// ---- disks, over SSH -------------------------------------------------------------------------

const needsSSH = "this needs root's SSH key on the Proxmox VE host: remove it here and add it again as root with the password, and VirtoMir puts the key there"

func (p *proxmox) ImportFrom() (imports.Connection, error) {
	if p.r.SSH == "" {
		return imports.Connection{}, refusedf(needsSSH)
	}
	return imports.Connection{Kind: imports.Proxmox, Address: p.r.SSH}, nil
}

// onNode runs a command on the node a machine is on; the nodes of a cluster reach each other.
func onNode(node, command string) string {
	return "if [ \"$(basename \"$(readlink /etc/pve/local)\")\" = " + quote(node) + " ]; then " + command + "; else ssh -o BatchMode=yes " + quote(node) + " " + quote(command) + "; fi"
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (p *proxmox) Save(ctx context.Context, id, dir string, report func(string)) (string, error) {
	r, err := p.find(ctx, id)
	if err != nil {
		return "", err
	}
	switch {
	case r.Type != "qemu":
		return "", refusedf("only virtual machines are backed up here; use Proxmox VE's own backup for containers")
	case p.r.SSH == "":
		return "", refusedf(needsSSH)
	}
	f, err := os.OpenFile(filepath.Join(dir, r.Name+".vma.zst"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	report("Proxmox VE writes the backup")
	err = sshPipe(ctx, p.r.SSH, onNode(r.Node, "vzdump "+id+" --mode snapshot --compress zstd --stdout"), nil, &counted{w: f, what: "Received", report: report})
	return imports.VMA, errors.Join(vzdumpError(err), f.Close())
}

// vzdumpError keeps the reason of a failed vzdump, not its whole log.
func vzdumpError(err error) error {
	if err == nil {
		return nil
	}
	for line := range strings.Lines(err.Error()) {
		if _, why, ok := strings.Cut(line, "ERROR: "); ok {
			return refusedf("Proxmox VE: %s", strings.TrimSpace(why))
		}
	}
	return err
}

// Receive makes the machine with empty disks and writes them over SSH.
func (p *proxmox) Receive(ctx context.Context, m imports.Outgoing, to Place, report func(string)) (id string, err error) {
	if p.r.SSH == "" {
		return "", refusedf(needsSSH)
	}
	o, err := p.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := to.check(o, m); err != nil {
		return "", err
	}
	if id, err = p.nextID(ctx); err != nil {
		return "", err
	}
	node := "/nodes/" + url.PathEscape(to.Group)
	set := url.Values{"vmid": {id}, "name": {to.Name}, "cores": {strconv.Itoa(m.VCPUs)}, "memory": {strconv.FormatUint(m.MemoryMiB, 10)},
		"ostype": {"l26"}, "scsihw": {"virtio-scsi-single"}, "net0": {"virtio,bridge=" + to.Network}, "machine": {"q35"}}
	if m.OS == "windows" {
		set.Set("ostype", "win11")
	}
	if m.UEFI {
		set.Set("bios", "ovmf")
		set.Set("efidisk0", fmt.Sprintf("%s:1,efitype=4m,pre-enrolled-keys=%d", to.Storage, boolInt(m.SecureBoot)))
	}
	if m.TPM {
		set.Set("tpmstate0", to.Storage+":1,version=v2.0")
	}
	var names []string
	count := map[string]int{}
	for _, d := range m.Disks {
		bus := d.Bus
		if bus != "scsi" && bus != "sata" && bus != "virtio" {
			bus = "sata"
		}
		name := bus + strconv.Itoa(count[bus])
		count[bus]++
		names = append(names, name)
		set.Set(name, fmt.Sprintf("%s:%d,format=raw", to.Storage, gibOf(d.Size)))
	}
	if len(names) == 0 {
		return "", refusedf("the machine has no disks")
	}
	set.Set("boot", "order="+names[0])
	report("Creating " + to.Name + "…")
	if err := p.task(ctx, http.MethodPost, node+"/qemu", set, nil); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			after(ctx, func(ctx context.Context) { _ = p.Delete(ctx, id) })
		}
	}()
	var conf map[string]any
	if err := p.call(ctx, http.MethodGet, node+"/qemu/"+id+"/config", nil, &conf); err != nil {
		return "", err
	}
	conv := "sparse,notrunc,fsync"
	if inv, err := p.Inventory(ctx); err != nil || slices.ContainsFunc(inv.Stores, func(d Datastore) bool { return d.Name == to.Storage && (d.Type == "lvm" || d.Type == "iscsidirect") }) {
		conv = "notrunc,fsync"
	}
	for i, d := range m.Disks {
		vol, _ := pveOptions(fmt.Sprint(conf[names[i]]))
		// Holes stay holes, except on plain LVM, where they would show what was there before.
		cmd := `set -e; p=$(pvesm path ` + quote(vol) + `); case "$p" in /*) ;; *) echo "disks on this storage cannot be written directly" >&2; exit 1;; esac; dd of="$p" bs=1M iflag=fullblock conv=` + conv + ` status=none`
		r := &told{r: d.Reader(), total: d.Size, what: fmt.Sprintf("Disk %d of %d", i+1, len(m.Disks)), report: report}
		if err := sshPipe(ctx, p.r.SSH, onNode(to.Group, cmd), r, io.Discard); err != nil {
			return "", err
		}
	}
	return id, nil
}
