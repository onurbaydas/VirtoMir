package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/ceph"
	"github.com/onurbaydas/virtomir/internal/linstor"
	"github.com/onurbaydas/virtomir/internal/storconn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Pools libvirt has no type of its own for (#63): btrfs subvolumes and mounted Ceph file
// systems become directory pools, LINSTOR's replicated devices a block pool.

// StorageBackends is what this host could make such pools of, so that nothing is typed.
type StorageBackends struct {
	// Btrfs are the places of btrfs file systems a subvolume can go to.
	Btrfs   []string       `json:"btrfs"`
	LINSTOR linstor.Status `json:"linstor"`
	CephFS  CephFSBackend  `json:"cephfs"`
}

// CephFSBackend: whether this host manages a Ceph cluster, and its file systems.
type CephFSBackend struct {
	Managed     bool     `json:"managed"`
	FileSystems []string `json:"fileSystems"`
	Error       string   `json:"error,omitempty"`
}

// BlockPooler is the part of the backend that registers block pools with libvirt.
type BlockPooler interface {
	CreateBlockPool(name string) error
}

// PoolChecker is the part of the backend that knows where a pool may be.
type PoolChecker interface {
	CheckPool(name, path string) (string, error)
}

func (s *Server) storageBackends(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out := StorageBackends{Btrfs: btrfsPlaces("/proc/self/mounts"), CephFS: CephFSBackend{FileSystems: []string{}},
		LINSTOR: linstor.Status{Nodes: []string{}, StoragePools: []linstor.StoragePool{}}}
	if s.linstor != nil {
		out.LINSTOR = s.linstor.Status(ctx)
	}
	if _, ok := s.cephConfig(); ok {
		out.CephFS.Managed = true
		if list, err := ceph.CephFS(ctx, s.cephRunner); err != nil {
			out.CephFS.Error = err.Error()
		} else {
			out.CephFS.FileSystems = list
		}
	}
	s.writeJSON(w, http.StatusOK, out)
}

// btrfsPlaces are the mount points of btrfs file systems, one per file system.
func btrfsPlaces(mounts string) []string {
	out := []string{}
	f, err := os.Open(mounts)
	if err != nil {
		return out
	}
	defer f.Close()
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) < 4 || p[2] != "btrfs" || seen[p[0]] || !strings.HasPrefix(p[3], "rw") {
			continue
		}
		seen[p[0]] = true
		out = append(out, strings.ReplaceAll(p[1], `\040`, " "))
	}
	slices.Sort(out)
	return out
}

// createPoolHere makes a pool of any kind on this host.
func (s *Server) createPoolHere(ctx context.Context, spec *virt.PoolSpec) error {
	switch spec.Type {
	case "btrfs":
		return s.createBtrfsPool(ctx, *spec)
	case storconn.KindCephFS:
		if err := s.cephFSAccess(ctx, spec); err != nil {
			return err
		}
		if err := virt.CheckName("Pool", spec.Name); err != nil {
			return err
		}
		if err := storconn.Prepare(ctx, s.cephRunner, storconn.KindCephFS); err != nil {
			return err
		}
		storconn.PrepareBase(ctx, s.cephRunner)
		dir, err := storconn.MountCephFS(ctx, s.cephRunner, spec.Name, spec.FS, spec.Export, spec.Monitors, spec.CephUser, spec.CephKey)
		if err != nil {
			return err
		}
		if err := s.backend.CreatePool(virt.PoolSpec{Name: spec.Name, Path: dir}); err != nil {
			_ = storconn.UnmountSMB(ctx, s.cephRunner, spec.Name)
			return err
		}
		return nil
	case "linstor":
		b, ok := s.backend.(BlockPooler)
		if !ok || s.linstor == nil {
			return errors.New("LINSTOR pools are not available on this host")
		}
		if err := virt.CheckName("Pool", spec.Name); err != nil {
			return err
		}
		pools, err := s.backend.ListPools()
		if err != nil {
			return err
		}
		if slices.ContainsFunc(pools, func(p virt.Pool) bool { return p.Name == spec.Name }) {
			return fmt.Errorf("%w: there is a pool %s already", storconn.ErrInvalid, spec.Name)
		}
		if err := s.linstor.Add(ctx, spec.Name, spec.Source, spec.Copies); err != nil {
			return err
		}
		if err := b.CreateBlockPool(spec.Name); err != nil {
			_ = s.linstor.Remove(ctx, spec.Name)
			return err
		}
		return nil
	}
	return s.backend.CreatePool(*spec)
}

// createBtrfsPool puts a pool into a subvolume of its own, so that it can be snapshotted,
// limited and sent by itself; images in it are copied by sharing blocks.
func (s *Server) createBtrfsPool(ctx context.Context, spec virt.PoolSpec) error {
	b, ok := s.backend.(PoolChecker)
	if !ok {
		return errors.New("btrfs pools are not available on this host")
	}
	path, err := b.CheckPool(spec.Name, spec.Path) // before a folder is made
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: %s already exists", storconn.ErrInvalid, path)
	}
	parent := filepath.Dir(path)
	for !exists(parent) {
		parent = filepath.Dir(parent)
	}
	if virt.FileSystem(parent) != "btrfs" {
		return fmt.Errorf("%w: %s is not on a btrfs file system", storconn.ErrInvalid, parent)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if _, err := s.cephRunner.Run(ctx, "btrfs", "subvolume", "create", path); err != nil {
		return err
	}
	if err := s.backend.CreatePool(virt.PoolSpec{Name: spec.Name, Path: path}); err != nil {
		_, _ = s.cephRunner.Run(ctx, "btrfs", "subvolume", "delete", path) // made a moment ago
		return err
	}
	return nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// cephFSAccess fills in the monitors, user and key of the Ceph cluster this host manages.
func (s *Server) cephFSAccess(ctx context.Context, spec *virt.PoolSpec) error {
	if spec.Type != storconn.KindCephFS || spec.CephKey != "" {
		return nil
	}
	cfg, ok := s.cephConfig()
	if !ok {
		return fmt.Errorf("%w: give the monitors, a user and its key; this host manages no Ceph cluster", storconn.ErrInvalid)
	}
	user, key, err := ceph.CephFSAccess(ctx, s.cephRunner, spec.FS)
	if err != nil {
		return err
	}
	spec.Monitors, spec.CephUser, spec.CephKey = nil, user, key
	for _, m := range cfg.MonEndpoints { // the old protocol's port, which mount.ceph speaks
		host, _, _ := strings.Cut(m, ":")
		spec.Monitors = append(spec.Monitors, host)
	}
	return nil
}
