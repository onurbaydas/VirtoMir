package hypervisors

// What the platforms on other hosts have beyond the calls every hypervisor shares (ADR-0086):
// Proxmox VE, VMware, Hyper-V, XCP-ng, plain KVM, oVirt, Nutanix and OpenStack. Each driver
// implements the interfaces its platform has; the API asks with a type assertion, and the UI
// shows only what Detail.Can names.

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

// The platforms that are added with an address and, mostly, a password.
const (
	Proxmox   = "proxmox"
	VMware    = "vmware"
	HyperV    = "hyperv"
	XCPng     = "xcpng"
	KVM       = "kvm"
	OVirt     = "ovirt"
	Nutanix   = "nutanix"
	OpenStack = "openstack"
)

// Platforms in the order they are shown.
var Platforms = []string{Proxmox, VMware, HyperV, XCPng, KVM, OVirt, Nutanix, OpenStack}

// overSSH are reached with this host's root key; the password only puts the key there.
var overSSH = []string{HyperV, KVM, Xen, Bhyve, CloudHypervisor}

// OverSSH says whether the kind is reached with this host's SSH key.
func OverSSH(kind string) bool { return slices.Contains(overSSH, kind) }

// Usage is what a machine or a node takes right now. The rates are bytes per second.
type Usage struct {
	CPUPercent    float64 `json:"cpuPercent"` // of its own CPUs
	MemoryUsedMiB int64   `json:"memoryUsedMiB"`
	DiskRead      float64 `json:"diskRead"`
	DiskWrite     float64 `json:"diskWrite"`
	NetIn         float64 `json:"netIn"`
	NetOut        float64 `json:"netOut"`
}

// counters only grow; two readings make the rates of Usage. at is when they were read.
type counters struct {
	at                                 time.Time
	cpu                                float64 // seconds, 0: the platform gives CPUPercent itself
	diskRead, diskWrite, netIn, netOut float64
}

// Node is one host of a platform.
type Node struct {
	Name string `json:"name"`
	// State: online, maintenance or offline.
	State     string `json:"state"`
	Version   string `json:"version,omitempty"`
	CPUs      int    `json:"cpus"`
	MemoryMiB int64  `json:"memoryMiB"`
	Machines  int    `json:"machines"`
	Usage     *Usage `json:"usage,omitempty"`
}

// Datastore is a place for disks.
type Datastore struct {
	Name       string `json:"name"`
	Node       string `json:"node,omitempty"` // empty: every node reaches it
	Type       string `json:"type,omitempty"`
	TotalBytes uint64 `json:"totalBytes"`
	UsedBytes  uint64 `json:"usedBytes"`
}

// Net is a network machines can be on.
type Net struct {
	Name string `json:"name"`
	Node string `json:"node,omitempty"`
	Type string `json:"type,omitempty"`
}

// Inventory is what a platform is made of, besides its machines.
type Inventory struct {
	Nodes    []Node      `json:"nodes"`
	Stores   []Datastore `json:"stores"`
	Networks []Net       `json:"networks"`
}

// Inventorier knows its nodes, stores and networks.
type Inventorier interface {
	Inventory(ctx context.Context) (Inventory, error)
}

// Change is new hardware for a machine; a zero field stays as it is.
type Change struct {
	VCPUs     int   `json:"vcpus,omitempty"`
	MemoryMiB int64 `json:"memoryMiB,omitempty"`
	// GrowDisk names a disk of Detail.Disks that becomes GrowToGiB large.
	GrowDisk  string `json:"growDisk,omitempty"`
	GrowToGiB int64  `json:"growToGiB,omitempty"`
	// AddDiskGiB adds an empty disk on Storage.
	AddDiskGiB int64  `json:"addDiskGiB,omitempty"`
	Storage    string `json:"storage,omitempty"`
	// NIC names an adapter of Detail.NICs that moves to Network.
	NIC     string `json:"nic,omitempty"`
	Network string `json:"network,omitempty"`
	// Size of a cloud (Options.Sizes) the machine gets.
	Size string `json:"size,omitempty"`
}

// Changer can change the hardware of a machine.
type Changer interface {
	Change(ctx context.Context, id string, c Change) error
}

// Cloner copies a machine on its platform; it returns the ID of the copy.
type Cloner interface {
	Clone(ctx context.Context, id, name string, report func(string)) (string, error)
}

// Migrator moves a machine to another node, live while it runs.
type Migrator interface {
	Migrate(ctx context.Context, id, node string, report func(string)) error
}

// Screen is an open connection to a VNC server; Password is what it asks for.
type Screen struct {
	Conn     net.Conn
	Password string
}

// Grapher has a screen a browser can show.
type Grapher interface {
	Screen(ctx context.Context, id string) (Screen, error)
}

// Linker has a console of its own to open in a new tab.
type Linker interface {
	ConsoleLink(ctx context.Context, id string) (string, error)
}

// Saver writes a machine, running or not, into the new folder dir in a format internal/imports
// reads back. It returns the kind of import that does.
type Saver interface {
	Save(ctx context.Context, id, dir string, report func(string)) (kind string, err error)
}

// Source can be imported from with the connection that is already there.
type Source interface {
	ImportFrom() (imports.Connection, error)
}

// What Detail.Can names.
const (
	CanChange  = "change"
	CanClone   = "clone"
	CanMigrate = "migrate"
	CanScreen  = "screen"
	CanLink    = "link"
	CanBackup  = "backup"
	CanImport  = "import"
	CanDelete  = "delete"
	// Of a cloud: rules of the firewall in front of the machine, an address that stays.
	CanFirewall = "firewall"
	CanAddress  = "address"
)

// can lists what h does at all; the driver takes away what the machine cannot do now.
func can(h Hypervisor) []string {
	out := []string{CanDelete}
	add := func(ok bool, what string) {
		if ok {
			out = append(out, what)
		}
	}
	_, ok := h.(Changer)
	add(ok, CanChange)
	_, ok = h.(Cloner)
	add(ok, CanClone)
	_, ok = h.(Migrator)
	add(ok, CanMigrate)
	_, ok = h.(Grapher)
	add(ok, CanScreen)
	_, ok = h.(Linker)
	add(ok, CanLink)
	_, ok = h.(Saver)
	add(ok, CanBackup)
	_, ok = h.(Source)
	add(ok, CanImport)
	_, ok = h.(Firewaller)
	add(ok, CanFirewall)
	return out
}

func without(list []string, what ...string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return slices.Contains(what, s) })
}

// check refuses a change before the platform is asked.
func (c Change) check(d Detail) error {
	switch {
	case c == Change{}:
		return invalidf("there is nothing to change")
	case c.VCPUs < 0 || c.VCPUs > 512:
		return invalidf("choose between 1 and 512 CPUs")
	case c.MemoryMiB < 0 || c.MemoryMiB > 0 && c.MemoryMiB < 64:
		return invalidf("the memory must be at least 64 MiB")
	case c.AddDiskGiB < 0 || c.AddDiskGiB > 64<<10:
		return invalidf("the disk size is not usable")
	case c.AddDiskGiB > 0 && c.Storage == "":
		return invalidf("choose where the new disk goes")
	case c.NIC != "" && c.Network == "":
		return invalidf("choose the network")
	}
	if c.GrowDisk != "" {
		i := slices.IndexFunc(d.Disks, func(x Disk) bool { return x.Name == c.GrowDisk })
		if i < 0 {
			return invalidf("the machine has no disk %q", c.GrowDisk)
		}
		if c.GrowToGiB > 64<<10 || uint64(max(0, c.GrowToGiB))<<30 <= d.Disks[i].SizeBytes {
			return invalidf("a disk can only grow: choose more than %d GiB", d.Disks[i].SizeBytes>>30)
		}
	}
	if c.NIC != "" && !slices.ContainsFunc(d.NICs, func(n NIC) bool { return n.Name == c.NIC }) {
		return invalidf("the machine has no adapter %q", c.NIC)
	}
	return nil
}

// platformInfo is the Info of a platform before it was asked.
func platformInfo(r Remote) Info {
	return Info{ID: r.ID(), Kind: r.Kind, Name: r.Name, Address: r.Address, State: "stopped"}
}

// classed puts an error of internal/imports into the classes of this package. A certificate
// that is not trusted stays what it is.
func classed(err error) error {
	var cert *imports.UntrustedCert
	switch {
	case err == nil, errors.As(err, &cert), errors.Is(err, ErrBusy), errors.Is(err, ErrInvalid), errors.Is(err, ErrNotFound):
		return err
	case errors.Is(err, imports.ErrInvalid):
		return invalidf("%v", err)
	case errors.Is(err, imports.ErrSource):
		if imports.StatusOf(err) == 404 {
			return errors.Join(ErrNotFound, err)
		}
		return refusedf("%v", err)
	}
	return err
}

// kept is a session that is opened when it is needed and again when it ended.
type kept[T any] struct {
	open  func(ctx context.Context) (T, error)
	close func(T)
	life  time.Duration

	mu    sync.Mutex
	have  bool
	it    T
	until time.Time
	retry time.Time
	err   error
}

func (k *kept[T]) get(ctx context.Context) (T, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.have && time.Now().Before(k.until) {
		return k.it, nil
	}
	var none T
	// A wrong password every few seconds would lock the account.
	if time.Now().Before(k.retry) {
		return none, k.err
	}
	k.dropLocked()
	it, err := k.open(ctx)
	if err != nil {
		err = classed(err)
		if ctx.Err() == nil {
			k.err, k.retry = err, time.Now().Add(30*time.Second)
		}
		return none, err
	}
	k.it, k.have, k.until, k.retry = it, true, time.Now().Add(k.life), time.Time{}
	return it, nil
}

func (k *kept[T]) dropLocked() {
	if k.have && k.close != nil {
		go k.close(k.it)
	}
	var none T
	k.it, k.have = none, false
}

// drop forgets the session: the next call signs in again.
func (k *kept[T]) drop() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.dropLocked()
}

// poll asks until check says it is done.
func poll(ctx context.Context, every time.Duration, check func() (bool, error)) error {
	for {
		ok, err := check()
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

// newName checks the name of a machine on a platform, which allows more than nameRE does.
func newName(name string) error {
	if name == "" || len(name) > 63 || strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") ||
		strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
		return invalidf("the name takes letters, digits and dashes (at most 63)")
	}
	return nil
}

// snapName checks the name of a snapshot.
func snapName(name string) error {
	if name == "" || len(name) > 40 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" || !letter(name[0]) {
		return invalidf("the name of a snapshot starts with a letter and takes letters, digits, - and _ (at most 40)")
	}
	return nil
}

func letter(b byte) bool { return b|0x20 >= 'a' && b|0x20 <= 'z' }

// copyTo writes r to w and says how far it is; total 0 means that nobody knows.
func copyTo(ctx context.Context, w io.Writer, r io.Reader, total int64, what string, report func(string)) (int64, error) {
	stop := context.AfterFunc(ctx, func() {
		if c, ok := r.(io.Closer); ok {
			_ = c.Close()
		}
	})
	defer stop()
	n, err := io.CopyBuffer(struct{ io.Writer }{w}, &told{r: r, total: total, what: what, report: report}, make([]byte, 1<<20))
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	return n, err
}
