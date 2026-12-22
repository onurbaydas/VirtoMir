package virt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/digitalocean/go-libvirt"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// LVM thin pools (#11). libvirt's logical pools know no thin volumes, so VirtoMir remembers
// which thin pool of the volume group a storage pool uses, and makes the volumes itself.

// ThinPool is an LVM thin pool and how full it really is.
type ThinPool struct {
	Name         string  `json:"name"`
	SizeBytes    uint64  `json:"sizeBytes"`
	DataPercent  float64 `json:"dataPercent"`
	MetaPercent  float64 `json:"metaPercent"`
	VirtualBytes uint64  `json:"virtualBytes"` // what its volumes were promised together
}

// free is the room for data; metadata that fills up stops the pool just the same.
func (t ThinPool) free() uint64 {
	used := max(t.DataPercent, t.MetaPercent)
	return uint64(float64(t.SizeBytes) * max(0, 100-used) / 100)
}

type thinSettings struct {
	mu    sync.Mutex
	path  string
	pools map[string]string // storage pool → thin pool
}

var thin = &thinSettings{pools: map[string]string{}}

// OpenThinPools loads which storage pools use a thin pool.
func OpenThinPools(path string) error {
	thin.mu.Lock()
	defer thin.mu.Unlock()
	thin.path = path
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &thin.pools); err != nil || thin.pools == nil {
		thin.pools = map[string]string{}
		return atomicfile.Quarantine(path, cmp.Or(err, errors.New("empty")))
	}
	return nil
}

func (t *thinSettings) of(pool string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pools[pool]
}

func (t *thinSettings) set(pool, name string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.pools[pool]
	if name == "" {
		delete(t.pools, pool)
	} else {
		t.pools[pool] = name
	}
	b, err := json.MarshalIndent(t.pools, "", "  ")
	if err == nil && t.path != "" {
		err = atomicfile.Write(t.path, b, 0o600)
	}
	if err != nil {
		if old == "" {
			delete(t.pools, pool)
		} else {
			t.pools[pool] = old
		}
	}
	return err
}

// lvm runs one LVM command (replaced in tests).
var lvm = func(prog string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = errors.New(msg)
		}
		return out, fmt.Errorf("%s: %w", prog, err)
	}
	return out, nil
}

// thinPoolsIn lists the thin pools of a volume group.
func thinPoolsIn(vg string) ([]ThinPool, error) {
	out, err := lvm("lvs", "--reportformat", "json", "--units", "b", "--nosuffix", "-o", "lv_name,lv_attr,lv_size,data_percent,metadata_percent,pool_lv", vg)
	if err != nil {
		return nil, err
	}
	return parseThinPools(out)
}

func parseThinPools(out []byte) ([]ThinPool, error) {
	var r struct {
		Report []struct {
			LV []struct {
				Name string `json:"lv_name"`
				Attr string `json:"lv_attr"`
				Size string `json:"lv_size"`
				Data string `json:"data_percent"`
				Meta string `json:"metadata_percent"`
				Pool string `json:"pool_lv"`
			} `json:"lv"`
		} `json:"report"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("lvs: %w", err)
	}
	list, virtual := []ThinPool{}, map[string]uint64{}
	for _, rep := range r.Report {
		for _, lv := range rep.LV {
			size, _ := strconv.ParseUint(lv.Size, 10, 64)
			if lv.Pool != "" {
				virtual[lv.Pool] += size
			}
			if strings.HasPrefix(lv.Attr, "t") {
				t := ThinPool{Name: lv.Name, SizeBytes: size}
				t.DataPercent, _ = strconv.ParseFloat(lv.Data, 64)
				t.MetaPercent, _ = strconv.ParseFloat(lv.Meta, 64)
				list = append(list, t)
			}
		}
	}
	for i := range list {
		list[i].VirtualBytes = virtual[list[i].Name]
	}
	return list, nil
}

// addThin gives an LVM pool the numbers of the thin pool it uses, so that what is free on
// the pages and in the alerts is what the machines can really still write.
func addThin(info *Pool) {
	name := thin.of(info.Name)
	if info.Type != "logical" || name == "" || info.Source == "" {
		return
	}
	info.Thin = &ThinPool{Name: name}
	list, err := thinPoolsIn(info.Source)
	if err != nil {
		return
	}
	for _, t := range list {
		if t.Name == name {
			info.Thin = &t
			info.CapacityBytes, info.AvailableBytes = t.SizeBytes, t.free()
			info.AllocationBytes = t.SizeBytes - t.free()
		}
	}
}

// createThin makes a thin volume and lets libvirt find it.
func createThin(l *libvirt.Libvirt, p libvirt.StoragePool, vg, name string, bytes uint64) (libvirt.StorageVol, string, error) {
	const extent = 4 << 20
	bytes = (bytes + extent - 1) / extent * extent
	if _, err := lvm("lvcreate", "--yes", "--wipesignatures", "n", "--virtualsize", strconv.FormatUint(bytes, 10)+"b", "--thin", "--name", name, vg+"/"+thin.of(p.Name)); err != nil {
		return libvirt.StorageVol{}, "", fmt.Errorf("make the thin volume: %w", err)
	}
	vol, path, err := func() (libvirt.StorageVol, string, error) {
		if err := l.StoragePoolRefresh(p, 0); err != nil {
			return libvirt.StorageVol{}, "", classify(err)
		}
		vol, err := l.StorageVolLookupByName(p, name)
		if err != nil {
			return vol, "", classify(err)
		}
		path, err := l.StorageVolGetPath(vol)
		return vol, path, classify(err)
	}()
	if err != nil {
		_, _ = lvm("lvremove", "--yes", vg+"/"+name)
	}
	return vol, path, err
}

// ThinPoolSpec chooses the thin pool of an LVM pool: one that exists, a new one (Create with
// a size), or none ("").
type ThinPoolSpec struct {
	Name    string `json:"name"`
	Create  bool   `json:"create,omitempty"`
	SizeGiB uint64 `json:"sizeGiB,omitempty"`
}

var lvNameRE = regexp.MustCompile(`^[A-Za-z0-9_+.][A-Za-z0-9_+.-]{0,100}$`)

func (c *Client) volumeGroup(pool string) (string, error) {
	l, err := c.conn()
	if err != nil {
		return "", err
	}
	p, err := l.StoragePoolLookupByName(pool)
	if err != nil {
		return "", classify(err)
	}
	info, err := poolInfo(l, p)
	if err != nil {
		return "", err
	}
	if info.Type != "logical" || info.Source == "" {
		return "", invalidf("Only LVM pools have thin pools.")
	}
	return info.Source, nil
}

// ThinPools lists the thin pools of an LVM pool's volume group.
func (c *Client) ThinPools(pool string) ([]ThinPool, error) {
	vg, err := c.volumeGroup(pool)
	if err != nil {
		return nil, err
	}
	return thinPoolsIn(vg)
}

// SetThinPool says which thin pool new volumes of an LVM pool come from.
func (c *Client) SetThinPool(pool string, s ThinPoolSpec) error {
	vg, err := c.volumeGroup(pool)
	if err != nil {
		return err
	}
	if s.Name == "" {
		return thin.set(pool, "")
	}
	if !lvNameRE.MatchString(s.Name) {
		return invalidf("A thin pool's name is made of letters, digits, _ . + and -.")
	}
	list, err := thinPoolsIn(vg)
	if err != nil {
		return err
	}
	there := false
	for _, t := range list {
		there = there || t.Name == s.Name
	}
	switch {
	case s.Create && there:
		return refusedf("Volume group %s already has a thin pool named %s.", vg, s.Name)
	case s.Create:
		if s.SizeGiB < 1 {
			return invalidf("Say how big the thin pool is.")
		}
		if _, err := lvm("lvcreate", "--yes", "--type", "thin-pool", "--size", strconv.FormatUint(s.SizeGiB, 10)+"g", "--name", s.Name, vg); err != nil {
			return refusedf("The thin pool was not made: %v", err)
		}
	case !there:
		return invalidf("Volume group %s has no thin pool named %s.", vg, s.Name)
	}
	c.log.Info("thin pool chosen", "pool", pool, "thin", s.Name, "created", s.Create)
	return thin.set(pool, s.Name)
}
