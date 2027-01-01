// Package nvmet offers volumes of this host to other computers as NVMe disks over TCP, with
// the target that is part of Linux (nvmet). The kernel forgets everything at a restart, so what
// is offered is kept in a file and set up again; only what VirtoMir made is ever touched.
// The other side, connecting to such disks, is in internal/storageeff.
package nvmet

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
)

// Root is where the kernel's target is set up.
const Root = "/sys/kernel/config/nvmet"

// model is how VirtoMir knows its own subsystems again.
const model = "VirtoMir"

// Errors for the API.
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("there is no such offered disk")
)

func invalidf(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...))
}

// Guest is a computer that may connect.
type Guest struct {
	NQN string `json:"nqn"`
	// Name as people know it; Member is its ID when it is in the same cluster.
	Name   string `json:"name,omitempty"`
	Member string `json:"member,omitempty"`
	// Secret it has to know, in the form nvme-cli takes ("DHHC-1:…").
	Secret string `json:"secret"`
}

// Export is a volume that is offered.
type Export struct {
	ID        string  `json:"id"` // a UUID
	Name      string  `json:"name"`
	Pool      string  `json:"pool"`
	Volume    string  `json:"volume"`
	Path      string  `json:"path"`
	SizeBytes uint64  `json:"sizeBytes"`
	Address   string  `json:"address"`
	Port      int     `json:"port"`
	Guests    []Guest `json:"guests"`
}

// NQN is the name of the disk in the protocol.
func (e Export) NQN() string { return "nqn.2014-08.org.nvmexpress:uuid:" + e.ID }

var (
	nqnRE  = regexp.MustCompile(`^nqn\.[0-9]{4}-[0-9]{2}\.[A-Za-z0-9.-]+(:[A-Za-z0-9._:-]+)?$`)
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
)

// Check says what is wrong with an export.
func (e Export) Check() error {
	if _, err := uuid.Parse(e.ID); err != nil {
		return invalidf("the ID is no UUID")
	}
	if !nameRE.MatchString(e.Name) {
		return invalidf("a name has letters, digits, dots, dashes and underscores")
	}
	a, err := netip.ParseAddr(e.Address)
	if err != nil || a.Zone() != "" || a.IsMulticast() {
		return invalidf("%q is not an address of this host", e.Address)
	}
	if a.IsUnspecified() {
		return invalidf("choose one address; a disk is not offered on every network at once")
	}
	if e.Port < 1 || e.Port > 65535 {
		return invalidf("the port is 1 to 65535")
	}
	if !filepath.IsAbs(e.Path) || strings.ContainsAny(e.Path, "\n\r") {
		return invalidf("this volume is no file or device of this host")
	}
	if len(e.Guests) == 0 {
		return invalidf("choose who may connect")
	}
	seen := map[string]bool{}
	for _, g := range e.Guests {
		if !nqnRE.MatchString(g.NQN) || len(g.NQN) > 223 {
			return invalidf("%q is not the NVMe name of a computer (nqn.2014-08.org.nvmexpress:uuid:…, in /etc/nvme/hostnqn there)", g.NQN)
		}
		if seen[g.NQN] {
			return invalidf("%s is named twice", g.NQN)
		}
		seen[g.NQN] = true
		if !ValidSecret(g.Secret) {
			return invalidf("the secret of %s is damaged", g.NQN)
		}
	}
	return nil
}

// NewSecret makes a secret for one computer: 32 random bytes and their checksum.
func NewSecret() string {
	k := make([]byte, 32)
	_, _ = rand.Read(k) // never fails
	return "DHHC-1:00:" + base64.StdEncoding.EncodeToString(binary.LittleEndian.AppendUint32(k, crc32.ChecksumIEEE(k))) + ":"
}

// ValidSecret checks form and checksum.
func ValidSecret(s string) bool {
	p := strings.Split(s, ":")
	if len(p) != 4 || p[0] != "DHHC-1" || p[1] != "00" || p[3] != "" {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(p[2])
	return err == nil && len(b) == 36 && crc32.ChecksumIEEE(b[:32]) == binary.LittleEndian.Uint32(b[32:])
}

// Target offers exports; tests have one without a kernel.
type Target interface {
	Offer(e Export) error
	Withdraw(e Export) error
	Live(e Export) bool
}

// Keeper has the exports of this host.
type Keeper struct {
	file   string
	target Target

	mu      sync.Mutex
	exports []Export
}

// Open reads the exports in file.
func Open(file string, target Target) (*Keeper, error) {
	k := &Keeper{file: file, target: target}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return k, nil
	}
	if err != nil {
		return nil, err
	}
	return k, json.Unmarshal(raw, &k.exports)
}

func (k *Keeper) save(list []Export) error {
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := k.file + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // secrets
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if c := f.Close(); err == nil {
		err = c
	}
	if err == nil {
		err = os.Rename(tmp, k.file)
	}
	if err == nil {
		k.exports = list
	}
	return err
}

func clone(list []Export) []Export {
	out := make([]Export, len(list))
	for i, e := range list {
		e.Guests = slices.Clone(e.Guests)
		out[i] = e
	}
	return out
}

// List of the exports.
func (k *Keeper) List() []Export {
	k.mu.Lock()
	defer k.mu.Unlock()
	return clone(k.exports)
}

// Get one.
func (k *Keeper) Get(id string) (Export, error) {
	for _, e := range k.List() {
		if e.ID == id {
			return e, nil
		}
	}
	return Export{}, ErrNotFound
}

// Users says which volumes are offered, by path: nothing else may write them.
func (k *Keeper) Users() map[string]string {
	out := map[string]string{}
	for _, e := range k.List() {
		out[e.Path] = "the NVMe disk " + e.Name + " (offered to other computers)"
	}
	return out
}

// Add offers a volume, or changes who may have it.
func (k *Keeper) Add(e Export) error {
	if err := e.Check(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	list := clone(k.exports)
	at := slices.IndexFunc(list, func(x Export) bool { return x.ID == e.ID })
	for i, x := range list {
		if i != at && (x.Name == e.Name || x.Path == e.Path) {
			return invalidf("%s is offered already", x.Name)
		}
	}
	old := k.exports
	if at < 0 {
		list = append(list, e)
	} else {
		list[at] = e
	}
	// Written down first: what the kernel has and the file does not would never go away.
	if err := k.save(list); err != nil {
		return err
	}
	if err := k.target.Offer(e); err != nil {
		if at < 0 {
			_ = k.target.Withdraw(e)
			_ = k.save(old)
		}
		return err
	}
	return nil
}

// Remove stops offering a volume; the volume stays.
func (k *Keeper) Remove(id string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	at := slices.IndexFunc(k.exports, func(x Export) bool { return x.ID == id })
	if at < 0 {
		return ErrNotFound
	}
	if err := k.target.Withdraw(k.exports[at]); err != nil {
		return err
	}
	return k.save(slices.Delete(clone(k.exports), at, at+1))
}

// Restore sets everything up as it is written down, after a restart of the host or daemon.
func (k *Keeper) Restore() []error {
	k.mu.Lock()
	defer k.mu.Unlock()
	var errs []error
	for _, e := range k.exports {
		if err := k.target.Offer(e); err != nil {
			errs = append(errs, fmt.Errorf("offer %s: %w", e.Name, err))
		}
	}
	return errs
}

// Secret of a computer that has one already, or a new one.
func (k *Keeper) Secret(nqn string) string {
	for _, e := range k.List() {
		for _, g := range e.Guests {
			if g.NQN == nqn {
				return g.Secret
			}
		}
	}
	return NewSecret()
}

// Live: the kernel offers it now.
func (k *Keeper) Live(e Export) bool { return k.target.Live(e) }

// Kernel is the target that is part of Linux.
type Kernel struct {
	Root string
	// Prepare loads its modules.
	Prepare func() error
}

// Live: the kernel offers it now.
func (k *Kernel) Live(e Export) bool {
	port, ok := k.findPort(e.Address, e.Port)
	if !ok {
		return false
	}
	_, err := os.Lstat(filepath.Join(k.Root, "ports", port, "subsystems", e.NQN()))
	return err == nil && k.read("subsystems", e.NQN(), "namespaces", "1", "enable") == "1"
}

func (k *Kernel) read(p ...string) string {
	b, err := os.ReadFile(filepath.Join(append([]string{k.Root}, p...)...))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// set writes one attribute, if it does not say so already.
func (k *Kernel) set(value string, p ...string) error {
	if k.read(p...) == value {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(append([]string{k.Root}, p...)...), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	if c := f.Close(); err == nil {
		err = c
	}
	if err != nil {
		return fmt.Errorf("%s: %w", p[len(p)-1], errors.Unwrap(err))
	}
	return nil
}

func (k *Kernel) mkdir(p ...string) error {
	err := os.Mkdir(filepath.Join(append([]string{k.Root}, p...)...), 0o755)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

func (k *Kernel) link(target []string, p ...string) error {
	err := os.Symlink(filepath.Join(append([]string{k.Root}, target...)...), filepath.Join(append([]string{k.Root}, p...)...))
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

func (k *Kernel) names(p ...string) []string {
	list, _ := os.ReadDir(filepath.Join(append([]string{k.Root}, p...)...))
	out := []string{}
	for _, d := range list {
		out = append(out, d.Name())
	}
	return out
}

func (k *Kernel) findPort(addr string, port int) (string, bool) {
	for _, n := range k.names("ports") {
		if k.read("ports", n, "addr_trtype") == "tcp" && k.read("ports", n, "addr_traddr") == addr && k.read("ports", n, "addr_trsvcid") == strconv.Itoa(port) {
			return n, true
		}
	}
	return "", false
}

// allow lets a computer connect. The kernel has one secret for each computer, whatever it
// connects to (see Secret).
func (k *Kernel) allow(nqn string, g Guest) error {
	if err := k.mkdir("hosts", g.NQN); err != nil {
		return err
	}
	if has := k.read("hosts", g.NQN, "dhchap_key"); has != "" && has != g.Secret {
		return fmt.Errorf("another program of this host has given %s a secret already", g.NQN)
	}
	// Everybody on this host could read it otherwise.
	_ = os.Chmod(filepath.Join(k.Root, "hosts", g.NQN, "dhchap_key"), 0o600)
	if err := k.set(g.Secret, "hosts", g.NQN, "dhchap_key"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("this kernel cannot ask for a secret (CONFIG_NVME_TARGET_AUTH, Linux 6.0 and newer), so anybody in the network could take the disk")
		}
		return fmt.Errorf("the secret was not taken: %w", err)
	}
	return k.link([]string{"hosts", g.NQN}, "subsystems", nqn, "allowed_hosts", g.NQN)
}

// Offer makes the kernel offer e, from any state in between.
func (k *Kernel) Offer(e Export) error {
	if k.Prepare != nil {
		if err := k.Prepare(); err != nil {
			return err
		}
	}
	if _, err := os.Stat(e.Path); err != nil {
		return fmt.Errorf("the volume is not there: %w", err)
	}
	nqn := e.NQN()
	if err := k.mkdir("subsystems", nqn); err != nil {
		return fmt.Errorf("the kernel's NVMe target cannot be set up: %w", err)
	}
	// Older kernels have no model; the name alone is enough then.
	_ = k.set(model, "subsystems", nqn, "attr_model")
	_ = k.set(strings.ReplaceAll(e.ID, "-", "")[:20], "subsystems", nqn, "attr_serial")
	if err := k.set("0", "subsystems", nqn, "attr_allow_any_host"); err != nil {
		return err
	}
	for _, g := range e.Guests {
		if err := k.allow(nqn, g); err != nil {
			return err
		}
	}
	for _, have := range k.names("subsystems", nqn, "allowed_hosts") {
		if !slices.ContainsFunc(e.Guests, func(g Guest) bool { return g.NQN == have }) {
			if err := os.Remove(filepath.Join(k.Root, "subsystems", nqn, "allowed_hosts", have)); err != nil {
				return err
			}
			k.dropHost(have)
		}
	}
	if err := k.mkdir("subsystems", nqn, "namespaces", "1"); err != nil {
		return err
	}
	if k.read("subsystems", nqn, "namespaces", "1", "enable") != "1" {
		if err := k.set(e.Path, "subsystems", nqn, "namespaces", "1", "device_path"); err != nil {
			return err
		}
		_ = k.set(e.ID, "subsystems", nqn, "namespaces", "1", "device_uuid")
		if err := k.set("1", "subsystems", nqn, "namespaces", "1", "enable"); err != nil {
			return fmt.Errorf("the volume cannot be offered: %w", err)
		}
	}
	// The port last: nobody connects to half a disk.
	port, ok := k.findPort(e.Address, e.Port)
	if !ok {
		for n := 20000; ; n++ {
			if port = strconv.Itoa(n); !slices.Contains(k.names("ports"), port) {
				break
			}
		}
		if err := k.mkdir("ports", port); err != nil {
			return err
		}
		family := "ipv4"
		if a, _ := netip.ParseAddr(e.Address); a.Is6() && !a.Is4In6() {
			family = "ipv6"
		}
		for _, v := range [][2]string{{"addr_trtype", "tcp"}, {"addr_adrfam", family}, {"addr_traddr", e.Address}, {"addr_trsvcid", strconv.Itoa(e.Port)}} {
			if err := k.set(v[1], "ports", port, v[0]); err != nil {
				_ = os.Remove(filepath.Join(k.Root, "ports", port))
				return err
			}
		}
	}
	if err := k.link([]string{"subsystems", nqn}, "ports", port, "subsystems", nqn); err != nil {
		k.dropPort(port)
		return fmt.Errorf("%s port %d cannot be used: %w", e.Address, e.Port, errors.Unwrap(err))
	}
	return nil
}

// Withdraw takes e out of the kernel.
func (k *Kernel) Withdraw(e Export) error {
	nqn := e.NQN()
	gone := func(p ...string) error {
		err := os.Remove(filepath.Join(append([]string{k.Root}, p...)...))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, port := range k.names("ports") {
		if !slices.Contains(k.names("ports", port, "subsystems"), nqn) {
			continue
		}
		if err := gone("ports", port, "subsystems", nqn); err != nil {
			return err
		}
		k.dropPort(port)
	}
	if !slices.Contains(k.names("subsystems"), nqn) {
		return nil
	}
	_ = k.set("0", "subsystems", nqn, "namespaces", "1", "enable")
	for _, h := range k.names("subsystems", nqn, "allowed_hosts") {
		if err := gone("subsystems", nqn, "allowed_hosts", h); err != nil {
			return err
		}
		k.dropHost(h)
	}
	if err := gone("subsystems", nqn, "namespaces", "1"); err != nil {
		return err
	}
	return gone("subsystems", nqn)
}

// dropPort removes a port nothing is offered on any more, if it is one of VirtoMir's.
func (k *Kernel) dropPort(port string) {
	if n, err := strconv.Atoi(port); err == nil && n >= 20000 && len(k.names("ports", port, "subsystems")) == 0 {
		_ = os.Remove(filepath.Join(k.Root, "ports", port))
	}
}

// dropHost removes a computer no disk names any more; the kernel refuses while one does.
func (k *Kernel) dropHost(nqn string) { _ = os.Remove(filepath.Join(k.Root, "hosts", nqn)) }
