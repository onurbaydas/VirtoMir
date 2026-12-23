// Package linstor makes LINSTOR's replicated DRBD devices a storage pool (#63): two or three
// hosts keep the same blocks without the footprint of Ceph. A VirtoMir pool is a LINSTOR
// resource group; each volume is a resource of it, which remembers the pool and the volume's
// name in its properties, so every host can tell what is what. Every host gets the device
// (without data of its own where it holds no copy), so machines can move and restart
// anywhere. It drives the linstor command through a Runner.
package linstor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// Runner runs a command and returns its standard output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ErrInvalid is a request that cannot work.
var ErrInvalid = errors.New("invalid")

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Pool is a VirtoMir pool on LINSTOR.
type Pool struct {
	Name string `json:"name"`
	// Group is its resource group, StoragePool the LINSTOR storage pool below it and Copies
	// how many hosts keep the data.
	Group       string `json:"group"`
	StoragePool string `json:"storagePool"`
	Copies      int    `json:"copies"`
}

// Manager knows this host's pools and keeps their links to the devices.
type Manager struct {
	Runner Runner
	Log    *slog.Logger
	Path   string // linstor-pools.json
	Base   string // /dev/virtomir
	// Tmpfiles makes the links at boot, before libvirt starts machines.
	Tmpfiles string // /etc/tmpfiles.d/virtomir-linstor.conf
	// Refresh tells libvirt that a pool's volumes changed.
	Refresh func(pool string) error
	// Node is this host's name in LINSTOR.
	Node string

	mu    sync.Mutex
	pools map[string]Pool
	boot  string // what Tmpfiles holds
	space map[string]spaceAt
}

type spaceAt struct {
	total, free uint64
	at          time.Time
}

// Open loads this host's pools.
func (m *Manager) Open() error {
	m.pools, m.space = map[string]Pool{}, map[string]spaceAt{}
	b, err := os.ReadFile(m.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var list []Pool
	if err := json.Unmarshal(b, &list); err != nil {
		return atomicfile.Quarantine(m.Path, err)
	}
	for _, p := range list {
		m.pools[p.Name] = p
	}
	return nil
}

func (m *Manager) save() error {
	b, err := json.MarshalIndent(slices.SortedFunc(maps.Values(m.pools), func(a, b Pool) int { return strings.Compare(a.Name, b.Name) }), "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(m.Path, b, 0o600)
}

func (m *Manager) pool(name string) (Pool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.pools[name]
	return p, ok
}

// Has reports whether a storage pool is on LINSTOR.
func (m *Manager) Has(name string) bool { _, ok := m.pool(name); return ok }

// Kind and source of a pool, as the Storage page shows them.
func (m *Manager) Kind(name string) (string, string) {
	p, _ := m.pool(name)
	return "linstor", p.Group
}

// list runs a machine-readable listing; LINSTOR wraps the objects in one or two lists.
func (m *Manager) list(ctx context.Context, out any, args ...string) error {
	b, err := m.Runner.Run(ctx, "linstor", append([]string{"-m", "--output-version", "v1"}, args...)...)
	if err != nil {
		return err
	}
	var outer []json.RawMessage
	if err := json.Unmarshal(b, &outer); err != nil {
		return fmt.Errorf("linstor %s: %w", strings.Join(args, " "), err)
	}
	if len(outer) == 0 {
		return nil
	}
	if strings.HasPrefix(strings.TrimSpace(string(outer[0])), "[") {
		b = outer[0]
	}
	return json.Unmarshal(b, out)
}

func (m *Manager) run(ctx context.Context, args ...string) error {
	_, err := m.Runner.Run(ctx, "linstor", args...)
	return err
}

// StoragePool is a LINSTOR storage pool over all hosts that have it.
type StoragePool struct {
	Name       string   `json:"name"`
	Provider   string   `json:"provider"`
	Nodes      []string `json:"nodes"`
	TotalBytes uint64   `json:"totalBytes"`
	FreeBytes  uint64   `json:"freeBytes"`
}

// Status is what LINSTOR offers here.
type Status struct {
	Installed    bool          `json:"installed"`
	Nodes        []string      `json:"nodes"`
	ThisNode     bool          `json:"thisNode"` // this host is one of them
	StoragePools []StoragePool `json:"storagePools"`
	Error        string        `json:"error,omitempty"`
}

// lookPath is replaced in tests.
var lookPath = exec.LookPath

// Status asks the controller.
func (m *Manager) Status(ctx context.Context) Status {
	st := Status{Nodes: []string{}, StoragePools: []StoragePool{}}
	if _, err := lookPath("linstor"); err != nil {
		return st
	}
	st.Installed = true
	var nodes []struct {
		Name string `json:"name"`
	}
	if err := m.list(ctx, &nodes, "node", "list"); err != nil {
		st.Error = err.Error()
		return st
	}
	for _, n := range nodes {
		st.Nodes = append(st.Nodes, n.Name)
		st.ThisNode = st.ThisNode || strings.EqualFold(n.Name, m.Node)
	}
	list, err := m.storagePools(ctx)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.StoragePools = list
	return st
}

type rawPool struct {
	Name     string `json:"storage_pool_name"`
	Node     string `json:"node_name"`
	Provider string `json:"provider_kind"`
	FreeKiB  uint64 `json:"free_capacity"`
	TotalKiB uint64 `json:"total_capacity"`
}

func (m *Manager) storagePools(ctx context.Context) ([]StoragePool, error) {
	var raw []rawPool
	if err := m.list(ctx, &raw, "storage-pool", "list"); err != nil {
		return nil, err
	}
	by := map[string]*StoragePool{}
	for _, r := range raw {
		if r.Provider == "DISKLESS" || r.TotalKiB == 0 {
			continue
		}
		p := by[r.Name]
		if p == nil {
			p = &StoragePool{Name: r.Name, Provider: r.Provider}
			by[r.Name] = p
		}
		p.Nodes = append(p.Nodes, r.Node)
		p.TotalBytes += r.TotalKiB << 10
		p.FreeBytes += r.FreeKiB << 10
	}
	out := []StoragePool{}
	for _, k := range slices.Sorted(maps.Keys(by)) {
		slices.Sort(by[k].Nodes)
		out = append(out, *by[k])
	}
	return out, nil
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,40}$`)

// Add makes (or, on the other hosts, joins) the resource group of a pool.
func (m *Manager) Add(ctx context.Context, name, storagePool string, copies int) error {
	if !nameRE.MatchString(name) {
		return invalidf("a LINSTOR pool's name is made of letters, digits, '-' and '_'")
	}
	st := m.Status(ctx)
	switch {
	case !st.Installed:
		return invalidf("the linstor command is not installed on this host")
	case st.Error != "":
		return fmt.Errorf("the LINSTOR controller does not answer: %s", st.Error)
	case !st.ThisNode:
		return invalidf("this host (%s) is no node of the LINSTOR cluster; add it with linstor node create", m.Node)
	}
	i := slices.IndexFunc(st.StoragePools, func(p StoragePool) bool { return p.Name == storagePool })
	if i < 0 {
		return invalidf("LINSTOR has no storage pool %q", storagePool)
	}
	if n := len(st.StoragePools[i].Nodes); copies < 1 || copies > n {
		return invalidf("%s is on %d hosts, so the data can be kept 1 to %d times", storagePool, n, n)
	}
	var groups []struct {
		Name string `json:"name"`
	}
	if err := m.list(ctx, &groups, "resource-group", "list"); err != nil {
		return err
	}
	p := Pool{Name: name, Group: "virtomir-" + name, StoragePool: storagePool, Copies: copies}
	if !slices.ContainsFunc(groups, func(g struct {
		Name string `json:"name"`
	}) bool {
		return g.Name == p.Group
	}) {
		if err := m.run(ctx, "resource-group", "create", p.Group, "--storage-pool", storagePool, "--place-count", strconv.Itoa(copies)); err != nil {
			return err
		}
		for _, a := range [][]string{
			{"volume-group", "create", p.Group},
			// Both hosts of a live migration have the device open for a moment.
			{"resource-group", "drbd-options", "--allow-two-primaries", "yes", p.Group},
		} {
			if err := m.run(ctx, a...); err != nil {
				_ = m.run(ctx, "resource-group", "delete", p.Group)
				return err
			}
		}
	}
	m.mu.Lock()
	m.pools[name] = p
	err := m.save()
	if err != nil {
		delete(m.pools, name)
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(m.Base, name), 0o755); err != nil {
		return err
	}
	return m.Sync(ctx)
}

// Remove forgets a pool on this host. Its volumes stay in LINSTOR; an empty resource group
// goes, too.
func (m *Manager) Remove(ctx context.Context, name string) error {
	p, ok := m.pool(name)
	if !ok {
		return nil
	}
	m.mu.Lock()
	delete(m.pools, name)
	delete(m.space, name)
	err := m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	_ = m.run(ctx, "resource-group", "delete", p.Group) // LINSTOR refuses one with resources
	_ = m.Sync(ctx)
	return os.RemoveAll(filepath.Join(m.Base, name)) // links only
}

// Volume properties on the resource definition.
const (
	propPool   = "virtomir/pool"
	propVolume = "virtomir/volume"
)

// ResourceName is a LINSTOR name for a volume: its own, made safe, with a short hash that
// keeps "a.b" and "a-b" apart.
func ResourceName(pool, volume string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, volume)
	sum := sha256.Sum256([]byte(pool + "/" + volume))
	return "vm-" + safe[:min(len(safe), 34)] + "-" + hex.EncodeToString(sum[:3])
}

func ctxOp() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Minute)
}

func kib(bytes uint64) string { return strconv.FormatUint((bytes+1023)/1024, 10) + "KiB" }

// Create makes a volume, on as many hosts as the pool keeps copies.
func (m *Manager) Create(pool, name string, bytes uint64) error {
	p, ok := m.pool(pool)
	if !ok {
		return invalidf("%s is no LINSTOR pool", pool)
	}
	if !nameRE.MatchString(pool) || !volumeRE.MatchString(name) { // Sync would never link it
		return invalidf("a volume's name is made of letters, digits, '.', '_', '+' and '-'")
	}
	ctx, cancel := ctxOp()
	defer cancel()
	res := ResourceName(pool, name)
	if err := m.run(ctx, "resource-group", "spawn-resources", p.Group, res, kib(bytes)); err != nil {
		return fmt.Errorf("make the replicated volume: %w", err)
	}
	undo := func(err error) error {
		_ = m.run(ctx, "resource-definition", "delete", res)
		return err
	}
	for k, v := range map[string]string{propPool: pool, propVolume: name} {
		if err := m.run(ctx, "resource-definition", "set-property", "--aux", res, k, v); err != nil {
			return undo(err)
		}
	}
	if err := m.run(ctx, "resource", "make-available", m.Node, res); err != nil {
		return undo(err)
	}
	if err := m.Sync(ctx); err != nil {
		return undo(err)
	}
	// The device appears a moment after LINSTOR has answered.
	link := filepath.Join(m.Base, pool, name)
	for range 50 {
		if _, err := os.Stat(link); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return undo(fmt.Errorf("the device of %s did not appear on this host", name))
}

// Delete removes a volume from every host.
func (m *Manager) Delete(pool, name string) error {
	ctx, cancel := ctxOp()
	defer cancel()
	res, err := m.resourceOf(ctx, pool, name)
	if err != nil {
		return err
	}
	if res != "" {
		if err := m.run(ctx, "resource-definition", "delete", res); err != nil {
			return err
		}
	}
	return m.Sync(ctx)
}

// Resize grows a volume; DRBD tells the machine that uses it.
func (m *Manager) Resize(pool, name string, bytes uint64) error {
	ctx, cancel := ctxOp()
	defer cancel()
	res, err := m.resourceOf(ctx, pool, name)
	if err != nil {
		return err
	}
	if res == "" {
		return invalidf("%s has no volume %s", pool, name)
	}
	return m.run(ctx, "volume-definition", "set-size", res, "0", kib(bytes))
}

// Space is what the pool can hold and still take, with the copies counted.
func (m *Manager) Space(name string) (uint64, uint64, error) {
	p, ok := m.pool(name)
	if !ok {
		return 0, 0, invalidf("%s is no LINSTOR pool", name)
	}
	m.mu.Lock()
	sp := m.space[name]
	m.mu.Unlock()
	if time.Since(sp.at) < 20*time.Second {
		return sp.total, sp.free, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := m.storagePools(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, s := range list {
		if s.Name == p.StoragePool {
			n := uint64(max(1, p.Copies))
			sp = spaceAt{s.TotalBytes / n, s.FreeBytes / n, time.Now()}
			m.mu.Lock()
			m.space[name] = sp
			m.mu.Unlock()
			return sp.total, sp.free, nil
		}
	}
	return 0, 0, fmt.Errorf("LINSTOR has no storage pool %s any more", p.StoragePool)
}

type definition struct {
	Name  string            `json:"name"`
	Props map[string]string `json:"props"`
}

func (m *Manager) definitions(ctx context.Context) ([]definition, error) {
	var defs []definition
	return defs, m.list(ctx, &defs, "resource-definition", "list")
}

func (m *Manager) resourceOf(ctx context.Context, pool, volume string) (string, error) {
	defs, err := m.definitions(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range defs {
		if d.Props["Aux/"+propPool] == pool && d.Props["Aux/"+propVolume] == volume {
			return d.Name, nil
		}
	}
	return "", nil
}

// volumeRE keeps a property written by somebody else from leaving the pool's directory.
var volumeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// Sync gives this host the device of every volume and links it into its pool.
func (m *Manager) Sync(ctx context.Context) error {
	m.mu.Lock()
	pools := maps.Clone(m.pools)
	m.mu.Unlock()
	want := map[string]string{} // link → device
	if len(pools) > 0 {
		defs, err := m.definitions(ctx)
		if err != nil {
			return err
		}
		var placed []struct {
			Name string `json:"name"`
			Node string `json:"node_name"`
		}
		if err := m.list(ctx, &placed, "resource", "list"); err != nil {
			return err
		}
		for _, d := range defs {
			pool, vol := d.Props["Aux/"+propPool], d.Props["Aux/"+propVolume]
			if _, ok := pools[pool]; !ok || !volumeRE.MatchString(vol) || !nameRE.MatchString(strings.TrimPrefix(d.Name, "vm-")) {
				continue
			}
			here := false
			for _, r := range placed {
				here = here || r.Name == d.Name && strings.EqualFold(r.Node, m.Node)
			}
			if !here {
				if err := m.run(ctx, "resource", "make-available", m.Node, d.Name); err != nil {
					m.Log.Warn("LINSTOR: give this host the device", "resource", d.Name, "err", err)
					continue
				}
			}
			want[filepath.Join(m.Base, pool, vol)] = "/dev/drbd/by-res/" + d.Name + "/0"
		}
	}
	return m.link(pools, want)
}

func (m *Manager) link(pools map[string]Pool, want map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := map[string]bool{}
	for name := range pools {
		dir := filepath.Join(m.Base, name)
		if _, err := os.Stat(dir); err != nil {
			changed[name] = true
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if _, ok := want[p]; !ok && e.Type()&os.ModeSymlink != 0 {
				_ = os.Remove(p)
				changed[name] = true
			}
		}
	}
	for link, dev := range want {
		if have, err := os.Readlink(link); err == nil && have == dev {
			continue
		}
		_ = os.Remove(link)
		if err := os.Symlink(dev, link); err != nil {
			return err
		}
		changed[filepath.Base(filepath.Dir(link))] = true
	}
	if err := m.writeTmpfiles(pools, want); err != nil {
		return err
	}
	if m.Refresh != nil {
		for name := range changed {
			if err := m.Refresh(name); err != nil {
				m.Log.Debug("refresh LINSTOR pool", "pool", name, "err", err)
			}
		}
	}
	return nil
}

func (m *Manager) writeTmpfiles(pools map[string]Pool, want map[string]string) error {
	if m.Tmpfiles == "" {
		return nil
	}
	if len(pools) == 0 {
		if err := os.Remove(m.Tmpfiles); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		m.boot = ""
		return nil
	}
	b := []string{"# Written by VirtoMir: the volumes of its LINSTOR pools."}
	for _, n := range slices.Sorted(maps.Keys(pools)) {
		b = append(b, "d "+filepath.Join(m.Base, n)+" 0755 root root -")
	}
	for _, l := range slices.Sorted(maps.Keys(want)) {
		b = append(b, "L "+l+" - - - - "+want[l])
	}
	text := strings.Join(b, "\n") + "\n"
	if text == m.boot {
		return nil
	}
	if err := atomicfile.Write(m.Tmpfiles, []byte(text), 0o644); err != nil {
		return err
	}
	m.boot = text
	return nil
}

// Run keeps the links current: volumes made on other hosts, a reboot.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		m.mu.Lock()
		n := len(m.pools)
		m.mu.Unlock()
		if n > 0 {
			c, cancel := context.WithTimeout(ctx, time.Minute)
			if err := m.Sync(c); err != nil && ctx.Err() == nil {
				m.Log.Warn("LINSTOR", "err", err)
			}
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
