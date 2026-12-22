package zfsrep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Starting a machine from its replica (#34). After every pass the source tells the target
// (a member of its cluster) which machines the copies belong to; the target keeps their
// definitions. A copy a machine runs on carries the property virtomir:active, and a source
// that sees it stops sending: its -F would roll the running disk back.

const (
	zvolDir    = "/dev/zvol/"
	activeProp = "virtomir:active"
)

// ReplicaDisk is one disk of a machine and where its copy is.
type ReplicaDisk struct {
	Dev      string    `json:"dev"`
	Path     string    `json:"path"`    // on the source
	Dataset  string    `json:"dataset"` // on the target
	Task     string    `json:"task"`    // the replication on the source
	Snapshot string    `json:"snapshot"`
	Synced   time.Time `json:"synced"`
}

// Replica is a machine whose disks another host replicates here.
type Replica struct {
	UUID       string         `json:"uuid"`
	Name       string         `json:"name"`
	SourceID   string         `json:"sourceId"` // member ID
	SourceName string         `json:"sourceName"`
	XML        string         `json:"xml,omitempty"`
	Firewall   *virt.Firewall `json:"firewall,omitempty"`
	Disks      []ReplicaDisk  `json:"disks"`
	// Missing are its disks no replication copies: it cannot start here without them.
	Missing []string  `json:"missing"`
	Updated time.Time `json:"updated"`
	// Started is when it was started here from the copy.
	Started time.Time `json:"started,omitzero"`
}

// Describe matches a machine's disks with the replications to one target; ok is false when
// none of its disks is copied there.
func Describe(doc string, tasks []Status, host string) (disks []ReplicaDisk, missing []string, ok bool, err error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(doc); err != nil {
		return nil, nil, false, err
	}
	disks, missing = []ReplicaDisk{}, []string{}
	if x.Devices == nil {
		return disks, missing, false, nil
	}
	for _, d := range x.Devices.Disks {
		if d.Device != "" && d.Device != "disk" || d.Target == nil {
			continue
		}
		path := ""
		if d.Source != nil && d.Source.Block != nil {
			path = d.Source.Block.Dev
		}
		i := slices.IndexFunc(tasks, func(t Status) bool {
			return t.Spec.TargetHost == host && path == zvolDir+t.Spec.Source() && !t.LastSync.IsZero()
		})
		if i < 0 {
			missing = append(missing, d.Target.Dev)
			continue
		}
		t := tasks[i]
		disks = append(disks, ReplicaDisk{Dev: d.Target.Dev, Path: path, Dataset: t.Spec.Target(), Task: t.Spec.ID, Snapshot: t.LastSnapshot, Synced: t.LastSync})
	}
	return disks, missing, len(disks) > 0, nil
}

// Definition is the machine as it runs here: on the copies, without media of the old host.
func (r Replica) Definition() (string, error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(r.XML); err != nil {
		return "", err
	}
	if x.Devices != nil {
		for i := range x.Devices.Disks {
			d := &x.Devices.Disks[i]
			if d.Device == "cdrom" || d.Device == "floppy" {
				d.Source = nil
				continue
			}
			if d.Source == nil || d.Source.Block == nil {
				continue
			}
			for _, c := range r.Disks {
				if c.Path == d.Source.Block.Dev {
					d.Source.Block.Dev = zvolDir + c.Dataset
				}
			}
		}
	}
	if x.OS != nil && x.OS.NVRam != nil {
		x.OS.NVRam.NVRam = "" // UEFI variables do not travel; libvirt makes fresh ones
	}
	return x.Marshal()
}

// SetActive marks (or unmarks) the machine's copies as in use.
func (m *Manager) SetActive(ctx context.Context, r Replica, on bool) error {
	for _, d := range r.Disks {
		if !datasetRE.MatchString(d.Dataset) {
			return fmt.Errorf("%w: dataset %q", ErrInvalid, d.Dataset)
		}
		args := []string{"inherit", activeProp, d.Dataset}
		if on {
			args = []string{"set", activeProp + "=" + r.UUID, d.Dataset}
		}
		if _, err := m.run.Run(ctx, "zfs", args...); err != nil {
			return fmt.Errorf("the copy %s: %w", d.Dataset, err)
		}
	}
	return nil
}

// inUse tells whether a machine runs on the target dataset, or did since it was handed over.
func (m *Manager) inUse(ctx context.Context, zfs []string, dataset string) bool {
	out, err := m.run.Run(ctx, zfs[0], append(slices.Clone(zfs[1:]), "get", "-H", "-o", "value", activeProp, dataset)...)
	v := strings.TrimSpace(string(out))
	return err == nil && v != "" && v != "-"
}

// Datasets lists the volumes and file systems of this host, to choose from.
func (m *Manager) Datasets(ctx context.Context) []string {
	out, err := m.run.Run(ctx, "zfs", "list", "-H", "-o", "name", "-t", "volume,filesystem")
	if err != nil {
		return []string{}
	}
	return strings.Fields(string(out))
}

// Replicas is what the other members replicate to this host.
type Replicas struct {
	path string
	mu   sync.Mutex
	list map[string]Replica
}

// OpenReplicas loads path (a missing file is fine).
func OpenReplicas(path string) (*Replicas, error) {
	r := &Replicas{path: path, list: map[string]Replica{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &r.list); err != nil {
		r.list = map[string]Replica{}
		return r, atomicfile.Quarantine(path, err)
	}
	return r, nil
}

func (r *Replicas) save() error {
	raw, err := json.MarshalIndent(r.list, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(r.path, raw, 0o600)
}

// List returns the replicas by name, without their definitions.
func (r *Replicas) List() []Replica {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Replica, 0, len(r.list))
	for _, x := range r.list {
		x.XML, x.Firewall = "", nil
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b Replica) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Get returns one replica with its definition.
func (r *Replicas) Get(uuid string) (Replica, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	x, ok := r.list[uuid]
	if !ok {
		return x, fmt.Errorf("%w: no replica of machine %s", ErrNotFound, uuid)
	}
	return x, nil
}

// Put stores what the source tells. A replica that was started here is left alone.
func (r *Replicas) Put(x Replica) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.list[x.UUID]; ok && !old.Started.IsZero() && x.Started.IsZero() {
		return fmt.Errorf("%w: %s was started from its copy here", ErrBusy, x.Name)
	}
	r.list[x.UUID] = x
	return r.save()
}

// Drop forgets a replica.
func (r *Replicas) Drop(uuid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.list, uuid)
	return r.save()
}
