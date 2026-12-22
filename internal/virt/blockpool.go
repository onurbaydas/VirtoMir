package virt

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// Block pools (#63): storage libvirt has no pool type for, such as LINSTOR's replicated DRBD
// devices. libvirt sees a directory below BlockPoolBase with one link per volume to its
// device; making, growing and deleting volumes goes through the storage's own tools.

// BlockPoolBase is below /dev, so that a machine's private /dev gets the links it needs.
const BlockPoolBase = "/dev/virtomir"

// BlockBackend is the storage behind block pools.
type BlockBackend interface {
	// Has reports whether a storage pool is one of its.
	Has(pool string) bool
	// Kind and Source describe the pool ("linstor", its resource group).
	Kind(pool string) (kind, source string)
	// Create makes a volume of at least size bytes and links it into the pool's directory.
	Create(pool, name string, bytes uint64) error
	Delete(pool, name string) error
	Resize(pool, name string, bytes uint64) error
	Space(pool string) (total, free uint64, err error)
}

// Block is the storage behind block pools; nil: none.
var Block BlockBackend

func isBlockPool(pool string) bool { return Block != nil && Block.Has(pool) }

// BlockPoolDir is the directory of a block pool.
func BlockPoolDir(pool string) string { return filepath.Join(BlockPoolBase, pool) }

// blockPoolOf names the block pool a path belongs to ("" for none).
func blockPoolOf(path string) string {
	rest, ok := strings.CutPrefix(path, BlockPoolBase+"/")
	pool, _, inside := strings.Cut(rest, "/")
	if !ok || !inside || !isBlockPool(pool) {
		return ""
	}
	return pool
}

func addBlockPool(info *Pool) {
	if !isBlockPool(info.Name) {
		return
	}
	info.Type, info.Source = Block.Kind(info.Name)
	total, free, err := Block.Space(info.Name)
	if err != nil {
		return
	}
	info.CapacityBytes, info.AvailableBytes, info.AllocationBytes = total, free, total-min(free, total)
}

// createBlockVolume makes a volume of a block pool and lets libvirt find it.
func createBlockVolume(l *libvirt.Libvirt, p libvirt.StoragePool, name string, bytes uint64) (libvirt.StorageVol, string, error) {
	if err := Block.Create(p.Name, name, bytes); err != nil {
		return libvirt.StorageVol{}, "", err
	}
	vol, path, err := findVolume(l, p, name)
	if err != nil {
		_ = Block.Delete(p.Name, name)
	}
	return vol, path, err
}

// findVolume rescans a pool for a volume made outside libvirt.
func findVolume(l *libvirt.Libvirt, p libvirt.StoragePool, name string) (libvirt.StorageVol, string, error) {
	if err := l.StoragePoolRefresh(p, 0); err != nil {
		return libvirt.StorageVol{}, "", classify(err)
	}
	vol, err := l.StorageVolLookupByName(p, name)
	if err != nil {
		return vol, "", classify(err)
	}
	path, err := l.StorageVolGetPath(vol)
	return vol, path, classify(err)
}

// deleteVol deletes a volume with whatever made it.
func deleteVol(l *libvirt.Libvirt, v libvirt.StorageVol) error {
	if !isBlockPool(v.Pool) {
		return l.StorageVolDelete(v, libvirt.StorageVolDeleteNormal)
	}
	if err := Block.Delete(v.Pool, v.Name); err != nil {
		return err
	}
	if p, err := l.StoragePoolLookupByName(v.Pool); err == nil {
		_ = l.StoragePoolRefresh(p, 0)
	}
	return nil
}

// resizeVol grows a volume with whatever made it.
func resizeVol(l *libvirt.Libvirt, v libvirt.StorageVol, bytes uint64) error {
	if !isBlockPool(v.Pool) {
		return l.StorageVolResize(v, bytes, 0)
	}
	if err := Block.Resize(v.Pool, v.Name, bytes); err != nil {
		return err
	}
	if p, err := l.StoragePoolLookupByName(v.Pool); err == nil {
		_ = l.StoragePoolRefresh(p, 0)
	}
	return nil
}

// imageSource points a disk at an image: a file, or a block device as what it is (QEMU
// refuses a device given as a file).
func imageSource(path string) *libvirtxml.DomainDiskSource {
	if strings.HasPrefix(path, "/dev/") {
		return &libvirtxml.DomainDiskSource{Block: &libvirtxml.DomainDiskSourceBlock{Dev: path}}
	}
	return &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: path}}
}

// volumeSource is a volume of a pool that keeps no files. libvirt finds the device itself,
// except in block pools, which it takes for directories.
func volumeSource(pool, name string) *libvirtxml.DomainDiskSource {
	if isBlockPool(pool) {
		return imageSource(filepath.Join(BlockPoolDir(pool), name))
	}
	return &libvirtxml.DomainDiskSource{Volume: &libvirtxml.DomainDiskSourceVolume{Pool: pool, Volume: name}}
}

// CreateBlockPool registers the directory of a block pool with libvirt.
func (c *Client) CreateBlockPool(name string) error {
	if err := checkName("Pool", name); err != nil {
		return err
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	dir := BlockPoolDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	x := libvirtxml.StoragePool{Type: "dir", Name: name, Target: &libvirtxml.StoragePoolTarget{Path: dir}}
	doc, err := x.Marshal()
	if err != nil {
		return err
	}
	p, err := l.StoragePoolDefineXML(doc, 0)
	if err != nil {
		return classify(err)
	}
	if err := l.StoragePoolCreate(p, 0); err != nil {
		_ = l.StoragePoolUndefine(p)
		return classify(err)
	}
	_ = l.StoragePoolSetAutostart(p, 1)
	c.log.Info("pool created", "pool", name, "path", dir)
	return nil
}

// RefreshBlockPool rescans a block pool whose volumes changed, and starts one libvirt could
// not start at boot because its directory was not there yet.
func (c *Client) RefreshBlockPool(name string) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	p, err := l.StoragePoolLookupByName(name)
	if err != nil {
		return classify(err)
	}
	if a, err := l.StoragePoolIsActive(p); err == nil && a == 0 {
		if auto, err := l.StoragePoolGetAutostart(p); err != nil || auto == 0 {
			return nil // stopped on purpose
		}
		return classify(l.StoragePoolCreate(p, 0))
	}
	return classify(l.StoragePoolRefresh(p, 0))
}
