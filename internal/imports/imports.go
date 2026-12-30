// Package imports brings machines over from other hypervisors (ADR-0085): Proxmox VE, XCP-ng and
// XenServer, Hyper-V, oVirt, Nutanix, OpenStack, any KVM host with libvirt, and the folders of
// VMware Workstation, VirtualBox, Parallels and UTM. A Source lists
// what is there and makes one disk after the other readable; internal/virt writes them to a pool
// and defines the machine. The source is only read, and a machine has to be off for it.
//
// Nothing is kept: the address and the password come with every request, and a copy that runs
// holds them in memory until it is done.
package imports

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// The kinds of source.
const (
	Proxmox   = "proxmox"
	Xen       = "xen"        // XCP-ng, XenServer, Citrix Hypervisor
	HyperV    = "hyperv"     // Windows Server, Azure Local, Windows with Hyper-V
	VMX       = "vmx"        // a folder on this host with machines of VMware Workstation …
	VBox      = "virtualbox" // … or of these; every one of the four finds all of them
	PVM       = "parallels"
	UTM       = "utm"
	KVM       = "libvirt" // any host with libvirt, over SSH: HPE VM Essentials, virt-manager …
	OVirt     = "ovirt"   // also Red Hat Virtualization and Oracle Linux Virtualization Manager
	Nutanix   = "nutanix"
	OpenStack = "openstack"
)

// ErrInvalid marks input to correct, ErrSource a source that does not answer as it should.
var (
	ErrInvalid = errors.New("invalid")
	ErrSource  = errors.New("source")
)

type kindError struct {
	kind error
	msg  string
}

func (e *kindError) Error() string        { return e.msg }
func (e *kindError) Is(target error) bool { return target == e.kind }

func invalidf(format string, a ...any) error {
	return &kindError{ErrInvalid, fmt.Sprintf(format, a...)}
}
func sourcef(format string, a ...any) error { return &kindError{ErrSource, fmt.Sprintf(format, a...)} }

// UntrustedCert says that nobody vouches for the source's certificate; whoever recognises the
// fingerprint sends it back in Connection.Fingerprint.
type UntrustedCert struct{ Fingerprint string }

func (e *UntrustedCert) Error() string {
	return "The certificate is not signed by an authority this host trusts. Compare its SHA-256 fingerprint with the one on the server: " + e.Fingerprint
}

// Connection is how to reach a source.
type Connection struct {
	Kind string `json:"kind"`
	// Address: user@host[:port] for Proxmox and Hyper-V (over SSH, with root's key), a host name
	// for XCP-ng, oVirt and Prism, the auth_url for OpenStack, a folder for desktop hypervisors.
	Address  string `json:"address"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Region   string `json:"region,omitempty"` // OpenStack, when the cloud has several
	// Account is the name of a public cloud account saved on this host, or the ID of another
	// hypervisor of it; the caller puts what it stands for in Cloud or Foreign.
	Account     string  `json:"account,omitempty"`
	Cloud       *Cloud  `json:"-"`
	Foreign     Foreign `json:"-"`
	Fingerprint string  `json:"fingerprint,omitempty"`
}

// Machine is one that can be brought over.
type Machine struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	State      string `json:"state"` // running, off, other
	Host       string `json:"host,omitempty"`
	OS         string `json:"os"` // linux, windows, or "" when the source does not say
	VCPUs      int    `json:"vcpus"`
	MemoryMiB  uint64 `json:"memoryMiB"`
	UEFI       bool   `json:"uefi"`
	SecureBoot bool   `json:"secureBoot"`
	TPM        bool   `json:"tpm"`
	Disks      []Disk `json:"disks"`
	NICs       []NIC  `json:"nics"`
	// Notes is what will be different; Blocked why it cannot come over as it is.
	Notes   []string `json:"notes"`
	Blocked string   `json:"blocked,omitempty"`

	vars string // the disk with the UEFI variables
}

// Disk is one disk, the one the machine boots from first.
type Disk struct {
	Name          string `json:"name"`
	CapacityBytes uint64 `json:"capacityBytes,omitempty"`

	ref   string // how the source finds it
	bus   string
	bytes uint64 // what a copy takes, when known
}

// NIC is one adapter.
type NIC struct {
	Network string `json:"network"`
	MAC     string `json:"mac,omitempty"`

	virtio bool // the guest has the driver
}

// source is one kind of hypervisor.
type source interface {
	list(ctx context.Context) ([]Machine, error)
	// fetch makes a disk readable; ref is Disk.ref or Machine.vars.
	fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error)
	close()
}

// Target takes the machine; *virt.Client does.
type Target interface {
	ImportMachine(ctx context.Context, s virt.ImportSpec, report func(string)) (virt.CreateResult, error)
}

// runner runs a program; tests replace it.
type runner func(ctx context.Context, stdin string, name string, args ...string) ([]byte, error)

func open(ctx context.Context, c Connection) (source, error) {
	c.Address = strings.TrimSpace(c.Address)
	switch c.Kind {
	case Proxmox:
		if err := checkSSH(c.Address); err != nil {
			return nil, err
		}
		return &proxmox{ssh: sshTo(c.Address), run: run}, nil
	case HyperV:
		if err := checkSSH(c.Address); err != nil {
			return nil, err
		}
		return &hyperV{address: c.Address, run: run}, nil
	case Xen:
		return dialXAPI(ctx, c)
	case VMX, VBox, PVM, UTM, VMA, XVA, HyperVFile:
		return openVMX(c.Address)
	case KVM:
		return openLibvirt(c.Address, run)
	case KVMFolder:
		return openKVMFolder(c.Address)
	case OVirt:
		return dialOVirt(ctx, c)
	case Nutanix:
		return dialNutanix(ctx, c)
	case OpenStack:
		return dialOpenStack(ctx, c)
	}
	if c.Foreign != nil && (c.Kind == Incus || c.Kind == KubeVirt) {
		return foreign{c.Foreign}, nil
	}
	if c.Cloud != nil && c.Cloud.Kind == c.Kind {
		return c.Cloud.open()
	}
	return nil, invalidf("VirtoMir does not know the platform %q.", c.Kind)
}

// List reads what the source has.
func List(ctx context.Context, c Connection) ([]Machine, error) {
	s, err := open(ctx, c)
	if err != nil {
		return nil, err
	}
	defer s.close()
	return list(ctx, s)
}

func list(ctx context.Context, s source) ([]Machine, error) {
	ms, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	for i := range ms {
		m := &ms[i]
		if m.Notes == nil {
			m.Notes = []string{}
		}
		if m.Disks == nil {
			m.Disks = []Disk{}
		}
		if m.NICs == nil {
			m.NICs = []NIC{}
		}
		switch {
		case m.Blocked != "":
		case len(m.Disks) == 0:
			m.Blocked = "It has no disk to copy."
		case m.State != "off":
			m.Blocked = "Shut it down first: a disk in use would be copied half written."
		}
	}
	slices.SortFunc(ms, func(a, b Machine) int {
		return strings.Compare(strings.ToLower(a.Name)+a.ID, strings.ToLower(b.Name)+b.ID)
	})
	return ms, nil
}

// Request is one machine to bring over.
type Request struct {
	Connection
	Machine string `json:"machine"` // its ID at the source
	Name    string `json:"name"`
	Pool    string `json:"pool"`
	OS      string `json:"os"` // linux, windows, other
	// Networks: the source's network → "network:<name>" or "bridge:<name>" here, or "none".
	Networks map[string]string `json:"networks"`
}

// Check finds what is wrong with a request before a job starts.
func (r Request) Check() error {
	if err := virt.CheckName("Machine", r.Name); err != nil {
		return err
	}
	if r.Machine == "" || r.Pool == "" {
		return invalidf("Choose the machine and the storage pool.")
	}
	if r.OS != "linux" && r.OS != "windows" && r.OS != "other" {
		return invalidf("Say which system runs in it: linux, windows or other.")
	}
	for from, to := range r.Networks {
		if _, err := target(to); err != nil {
			return fmt.Errorf("%s: %w", from, err)
		}
	}
	return nil
}

func target(to string) (*virt.NICSpec, error) {
	kind, name, _ := strings.Cut(to, ":")
	switch {
	case to == "none":
		return nil, nil
	case kind == "network" && name != "":
		return &virt.NICSpec{Network: name}, nil
	case kind == "bridge" && name != "":
		return &virt.NICSpec{Bridge: name}, nil
	}
	return nil, invalidf("Choose the network or bridge it becomes here.")
}

// Import copies the machine and defines it here, switched off. It returns its UUID.
func Import(ctx context.Context, to Target, r Request, report func(string)) (string, error) {
	if err := r.Check(); err != nil {
		return "", err
	}
	report("Reading the machine…")
	s, err := open(ctx, r.Connection)
	if err != nil {
		return "", err
	}
	defer s.close()
	return run1(ctx, s, to, r, report)
}

func run1(ctx context.Context, s source, to Target, r Request, report func(string)) (string, error) {
	ms, err := list(ctx, s)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(ms, func(m Machine) bool { return m.ID == r.Machine })
	if i < 0 {
		return "", invalidf("The source has no machine %q any more.", r.Machine)
	}
	m := ms[i]
	if m.Blocked != "" {
		return "", invalidf("%s: %s", m.Name, m.Blocked)
	}
	spec := virt.ImportSpec{Name: r.Name, Pool: r.Pool, OS: r.OS, VCPUs: m.VCPUs, MemoryMiB: m.MemoryMiB, UEFI: m.UEFI, SecureBoot: m.SecureBoot, TPM: m.TPM}
	disk := func(ref, bus string) virt.ImportDisk {
		return virt.ImportDisk{Bus: bus, Fetch: func(ctx context.Context, dir string, report func(string)) (virt.ImportSource, error) {
			return s.fetch(ctx, ref, dir, report)
		}}
	}
	for _, d := range m.Disks {
		spec.Disks = append(spec.Disks, disk(d.ref, d.bus))
	}
	if m.vars != "" {
		v := disk(m.vars, "sata")
		spec.Vars = &v
	}
	for _, n := range m.NICs {
		nic, err := target(r.Networks[n.Network])
		if err != nil {
			return "", fmt.Errorf("network %s: %w", n.Network, err)
		}
		if nic == nil {
			continue
		}
		nic.MAC = n.MAC
		if !n.virtio && r.OS != "linux" { // every Linux of this century has virtio-net
			nic.Model = "e1000e"
		}
		spec.NICs = append(spec.NICs, *nic)
	}
	res, err := to.ImportMachine(ctx, spec, report)
	return res.UUID, err
}

// ---- programs and SSH ------------------------------------------------------------------

func run(ctx context.Context, stdin string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, sourcef("%s", explain(stderr.String(), err))
	}
	return out, nil
}

// explain is what a program complained about, with what to do about SSH's usual two.
func explain(stderr string, err error) string {
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = err.Error()
	}
	if len(msg) > 800 {
		msg = "…" + msg[len(msg)-800:]
	}
	if strings.Contains(msg, "Permission denied") || strings.Contains(msg, "Host key verification failed") {
		msg += " (this host's root signs in with its SSH key: it has to be in the other host's authorized_keys, and the host known; ssh-copy-id does both)"
	}
	return msg
}

var sshAddress = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.\\-]*@([A-Za-z0-9][A-Za-z0-9.-]*|\[[0-9A-Fa-f:]+\])(:\d{1,5})?$`)

func checkSSH(address string) error {
	if !sshAddress.MatchString(address) {
		return invalidf("The address looks like root@pve-01.example.com, with :port when it is not 22.")
	}
	return nil
}

// sshOptions: BatchMode, because nobody is there to type. port is -p for ssh and -P for sftp.
func sshOptions(address, port string) (args []string, dest string) {
	user, host, _ := strings.Cut(address, "@")
	args = []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=8", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4"}
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.HasSuffix(host, "]") {
		args = append(args, port, host[i+1:])
		host = host[:i]
	}
	return args, user + "@" + strings.Trim(host, "[]")
}

// sshTo gives the command line for a remote command; extra options go before the address.
func sshTo(address string) func(command string, extra ...string) []string {
	return func(command string, extra ...string) []string {
		args, dest := sshOptions(address, "-p")
		return append(append(append([]string{"ssh", "-T"}, args...), extra...), "--", dest, command)
	}
}

// size reports how much of a file has arrived until stop is closed.
func watchFile(file string, total uint64, report func(string), stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(2 * time.Second):
		}
		if st, err := os.Stat(file); err == nil && total > 0 {
			report(fmt.Sprintf("%d %%", min(100, uint64(st.Size())*100/total)))
		}
	}
}
