package virt

// What internal/journal needs of libvirt: the mirror of a running machine's disks into a
// journal, its changes since a checkpoint, and machines and images made of an earlier moment.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/journal"
)

var _ journal.Host = (*Client)(nil)

const journalClient = "virtomir-journal"

// JournalMachine is a machine as a journal sees it.
func (c *Client) JournalMachine(uuid string) (journal.Machine, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return journal.Machine{}, err
	}
	sum, err := summary(l, d)
	if err != nil {
		return journal.Machine{}, classify(err)
	}
	m := journal.Machine{UUID: formatUUID(d.UUID), Name: d.Name, Running: isOn(sum.State) || sum.State == StatePaused, Qcow2: true}
	if m.XML, err = l.DomainGetXMLDesc(d, libvirt.DomainXMLInactive); err != nil {
		return m, classify(err)
	}
	x, err := c.parseDomain(l, d, !m.Running)
	if err != nil {
		return m, err
	}
	m.Why, m.NoMemory = journalRefusal(x, c.meta(l, d).Kind), memoryRefusal(x)
	m.XML = readyRE.ReplaceAllString(m.XML, "")
	for _, disk := range backupDisks(x) {
		t := disk.Target.Dev
		used, size, _, err := l.DomainGetBlockInfo(d, t, 0)
		if err != nil && m.Running {
			return m, classify(err)
		}
		src, _ := diskSource(disk.Source)
		m.Qcow2 = m.Qcow2 && diskFormat(disk) == "qcow2"
		m.Disks = append(m.Disks, journal.MachineDisk{Disk: journal.Disk{Target: t, Size: int64(size)}, Path: ownImage(src), Used: int64(used)})
	}
	return m, nil
}

// journalRefusal says why a machine cannot have a journal; "" when it can.
func journalRefusal(x *libvirtxml.Domain, kind string) string {
	if x.Type == "lxc" || kind == "container" {
		return "This is a system container; only virtual machines can be protected continuously."
	}
	if len(backupDisks(x)) == 0 {
		return "The machine has no disks to protect."
	}
	for _, d := range x.Devices.Disks {
		if d.Target == nil {
			continue
		}
		if d.Encryption != nil || d.Source != nil && d.Source.Encryption != nil {
			return fmt.Sprintf("Disk %s is encrypted and its journal would not be, so it is not protected this way.", d.Target.Dev)
		}
		if d.Shareable != nil && d.ReadOnly == nil {
			return fmt.Sprintf("Disk %s is shared with other machines, whose writes a journal would miss.", d.Target.Dev)
		}
	}
	return ""
}

func mirrorXML(t journal.Target) string {
	return fmt.Sprintf("<disk type='network'><driver name='qemu' type='raw' discard='unmap'/><source protocol='nbd' name='%s'><host name='%s' port='%s'/></source></disk>",
		xmlEscape(t.Export), xmlEscape(t.Host), xmlEscape(t.Port))
}

// StartMirror copies a disk of a running machine into a journal, and each write from then on
// before the guest hears that it is done (libvirt 8.0 and QEMU 3.0 or newer).
func (c *Client) StartMirror(uuid, disk string, t journal.Target, rate int64) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	release, err := c.leases.take("continuous protection", false, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	err = l.DomainBlockCopy(d, disk, mirrorXML(t), []libvirt.TypedParam{{Field: libvirt.DomainBlockCopyBandwidth, Value: *libvirt.NewTypedParamValueUllong(uint64(rate))}},
		libvirt.DomainBlockCopyReuseExt|libvirt.DomainBlockCopyTransientJob|libvirt.DomainBlockCopySynchronousWrites)
	return classify(err)
}

// MirrorState looks at a disk's copy job.
func (c *Client) MirrorState(uuid, disk string) (journal.Mirror, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return journal.Mirror{}, err
	}
	x, err := c.parseDomain(l, d, false)
	if err != nil {
		return journal.Mirror{}, err
	}
	m := mirrorOf(findDisk(x, disk))
	if m.Ours && !m.Ready {
		if found, _, _, cur, end, err := l.DomainGetBlockJobInfo(d, disk, 0); err == nil && found != 0 {
			m.Done, m.Total = int64(cur), int64(end)
		}
	}
	return m, nil
}

func mirrorOf(disk *libvirtxml.DomainDisk) journal.Mirror {
	if disk == nil || disk.Mirror == nil {
		return journal.Mirror{}
	}
	s := disk.Mirror.Source
	if s == nil || s.Network == nil || s.Network.Protocol != "nbd" || !strings.HasPrefix(s.Network.Name, journal.ExportPrefix) {
		return journal.Mirror{Other: true}
	}
	return journal.Mirror{Ours: true, Ready: disk.Mirror.Ready == "yes"}
}

// MirrorRate limits the copy to rate bytes a second.
func (c *Client) MirrorRate(uuid, disk string, rate int64) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	return classify(l.DomainBlockJobSetSpeed(d, disk, uint64(rate), libvirt.DomainBlockJobSpeedBandwidthBytes))
}

// StopMirror ends a copy into a journal. The machine keeps its own disk.
func (c *Client) StopMirror(uuid, disk string) error {
	s, err := c.MirrorState(uuid, disk)
	if err != nil || !s.Ours {
		return err
	}
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	return classify(l.DomainBlockJobAbort(d, disk, 0))
}

// Changes reads a running machine's disks as they are now, or what changed since from.
func (c *Client) Changes(ctx context.Context, uuid, from string, f func(journal.ChangeSet) error) (next string, err error) {
	s, err := c.StartBackupSession(uuid, journalClient, from)
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if e := c.EndBackupSession(uuid, s.ID, ok); err == nil && e != nil {
			err = e
		}
	}()
	err = f(journal.ChangeSet{At: s.Started, Incremental: s.Incremental, Each: func(target string, data func(int64, []byte) error, zero func(int64, int64) error) error {
		r, err := c.SessionDisk(uuid, s.ID, target)
		if err != nil {
			return err
		}
		defer r.Close()
		buf := make([]byte, 1<<20)
		for at := int64(0); at >= 0; {
			var runs []SessionExtent
			if runs, at, err = c.SessionExtents(uuid, s.ID, target, at); err != nil {
				return err
			}
			for _, e := range runs {
				if err := ctx.Err(); err != nil {
					return err
				}
				if e.Zero {
					if err := zero(e.Offset, e.Length); err != nil {
						return err
					}
					continue
				}
				if _, err := r.Seek(e.Offset, io.SeekStart); err != nil {
					return err
				}
				for off, end := e.Offset, e.Offset+e.Length; off < end; {
					b := buf[:min(int64(len(buf)), end-off)]
					if _, err := io.ReadFull(r, b); err != nil {
						return err
					}
					if err := data(off, b); err != nil {
						return err
					}
					off += int64(len(b))
				}
			}
		}
		return nil
	}})
	ok = err == nil
	if err != nil {
		return "", err
	}
	return s.Checkpoint, nil
}

// PoolFolders are the started directory, file system and NFS pools.
func (c *Client) PoolFolders() (map[string]string, error) {
	l, err := c.conn()
	if err != nil {
		return nil, err
	}
	pools, err := c.ListPools()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range pools {
		if !p.Active {
			continue
		}
		if dir, err := c.filePoolPath(l, p.Name); err == nil {
			out[p.Name] = dir
		}
	}
	return out, nil
}

// MakeMachine defines a new machine from an earlier definition and the disks fill writes.
func (c *Client) MakeMachine(ctx context.Context, xml string, disks []journal.Disk, n journal.NewMachine, fill func(int, journal.DiskWriter) error) (string, []string, error) {
	if n.Disconnected {
		var err error
		if xml, err = unplugged(xml); err != nil {
			return "", nil, err
		}
	}
	spec := RestoreSpec{DomainXML: xml, ArchiveImport: ArchiveImport{Name: n.Name, Pool: n.Pool, Networks: n.Networks, KeepIdentity: n.KeepIdentity, own: true}}
	for _, d := range disks {
		spec.Disks = append(spec.Disks, SessionDisk{Target: d.Target, SizeBytes: d.Size})
	}
	s, err := c.StartRestoreSession(journalClient, spec)
	if err != nil {
		return "", nil, err
	}
	giveUp := func(err error) (string, []string, error) {
		_, _ = c.EndRestoreSession(s.ID, false)
		return "", nil, err
	}
	for i, d := range disks {
		if err := fill(i, func(off int64, p []byte) error {
			_, err := c.WriteRestoreDisk(s.ID, d.Target, off, int64(len(p)), bytes.NewReader(p))
			return errors.Join(ctx.Err(), err)
		}); err != nil {
			return giveUp(err)
		}
	}
	r, err := c.EndRestoreSession(s.ID, true)
	if err != nil {
		return giveUp(err)
	}
	return r.UUID, r.Notes, nil
}

// SwapDisks gives a machine that is off new images, next to its old ones, which stay.
func (c *Client) SwapDisks(ctx context.Context, uuid string, disks []journal.Disk, create func(int, string) error) ([]journal.Image, error) {
	l, d, release, err := c.offMachine(uuid, "going back in time")
	if err != nil {
		return nil, err
	}
	defer release()
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return nil, err
	}
	if why := journalRefusal(x, c.meta(l, d).Kind); why != "" {
		return nil, refusedf("%s", why)
	}
	now := backupDisks(x)
	stamp := time.Now().UTC().Format("20060102-150405")
	var images []journal.Image
	for _, disk := range disks {
		i := slices.IndexFunc(now, func(o libvirtxml.DomainDisk) bool { return o.Target.Dev == disk.Target })
		if i < 0 {
			return nil, refusedf("%s has no disk %s any more. Make a new machine of that moment instead.", d.Name, disk.Target)
		}
		if now[i].Source.File == nil {
			return nil, refusedf("Disk %s is not an image file. Make a new machine of that moment instead.", disk.Target)
		}
		p := filepath.Join(filepath.Dir(now[i].Source.File.File), fmt.Sprintf("%s-%s-%s.qcow2", d.Name, disk.Target, stamp))
		images = append(images, journal.Image{Target: disk.Target, Path: p, Format: "qcow2"})
	}
	if len(now) != len(disks) {
		return nil, refusedf("%s has disks now that it did not have then. Make a new machine of that moment instead.", d.Name)
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	for _, dir := range dirsOf(images) {
		go guardRoom(ctx, dir, stop)
	}
	undo := func(err error) ([]journal.Image, error) {
		for _, i := range images {
			_ = os.Remove(i.Path)
		}
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		}
		return nil, err
	}
	for i, img := range images {
		if _, err := os.Lstat(img.Path); err == nil {
			images = images[:i]
			return undo(refusedf("%s exists already.", img.Path))
		}
	}
	for i, img := range images {
		done := inFlight.add(img.Path)
		defer done()
		if err := errors.Join(create(i, img.Path), context.Cause(ctx)); err != nil {
			return undo(err)
		}
	}
	old, err := c.pointDisks(l, d, images)
	if err != nil {
		return undo(err)
	}
	c.log.Info("machine went back in time", "domain", d.Name, "old images", old)
	return old, nil
}

// unplugged is a definition whose adapters have no link.
func unplugged(doc string) (string, error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(doc); err != nil {
		return "", err
	}
	if x.Devices != nil {
		for i := range x.Devices.Interfaces {
			x.Devices.Interfaces[i].Link = &libvirtxml.DomainInterfaceLink{State: "down"}
		}
	}
	return x.Marshal()
}

func dirsOf(images []journal.Image) []string {
	var out []string
	for _, i := range images {
		out = appendUnique(out, filepath.Dir(i.Path))
	}
	return out
}

// PointDisks makes a machine that is off use these images and answers those it used.
func (c *Client) PointDisks(uuid string, images []journal.Image) ([]journal.Image, error) {
	l, d, release, err := c.offMachine(uuid, "undoing")
	if err != nil {
		return nil, err
	}
	defer release()
	for _, i := range images {
		if !fileExists(i.Path) {
			return nil, refusedf("%s is not there any more, so this cannot be undone.", i.Path)
		}
	}
	return c.pointDisks(l, d, images)
}

func (c *Client) offMachine(uuid, op string) (*libvirt.Libvirt, libvirt.Domain, func(), error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return nil, d, nil, err
	}
	release, err := c.leases.take(op, true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return nil, d, nil, err
	}
	sum, err := summary(l, d)
	if err == nil && sum.State != StateShutoff && sum.State != StateCrashed {
		err = refusedf("Shut %s down first.", d.Name)
	}
	if err == nil {
		if n, serr := l.DomainSnapshotNum(d, 0); serr == nil && n > 0 {
			err = refusedf("%s has snapshots, which belong to its present images. Delete them first, or make a new machine of that moment.", d.Name)
		}
	}
	if err == nil {
		if saved, serr := l.DomainHasManagedSaveImage(d, 0); serr == nil && saved != 0 {
			err = refusedf("%s is suspended to disk, and its memory fits only its present disks. Start it and shut it down first.", d.Name)
		}
	}
	if err != nil {
		release()
		return nil, d, nil, classify(err)
	}
	return l, d, release, nil
}

func (c *Client) pointDisks(l *libvirt.Libvirt, d libvirt.Domain, images []journal.Image) ([]journal.Image, error) {
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return nil, err
	}
	old, err := exchangeImages(x, images)
	if err != nil {
		return nil, err
	}
	// The records of changes are in the old images; a backup without them is a full one.
	if cps, _, err := l.DomainListAllCheckpoints(d, 1, 0); err == nil {
		for _, cp := range cps {
			if err := l.DomainCheckpointDelete(cp, libvirt.DomainCheckpointDeleteMetadataOnly); err != nil {
				return nil, classify(err)
			}
		}
	}
	doc, err := x.Marshal()
	if err != nil {
		return nil, err
	}
	if _, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate); err != nil {
		return nil, classify(err)
	}
	return old, nil
}

// exchangeImages points the disks of a definition at other image files.
func exchangeImages(x *libvirtxml.Domain, images []journal.Image) ([]journal.Image, error) {
	var old []journal.Image
	for _, i := range images {
		disk := findDisk(x, i.Target)
		if disk == nil || disk.Source == nil || disk.Source.File == nil {
			return nil, refusedf("The machine has no disk %s with an image file.", i.Target)
		}
		if i.Format != "qcow2" && i.Format != "raw" {
			return nil, invalidf("%q is no format for a disk.", i.Format)
		}
		old = append(old, journal.Image{Target: i.Target, Path: disk.Source.File.File, Format: diskFormat(*disk)})
		setDiskImage(disk, i.Path)
		disk.Driver.Type = i.Format
	}
	return old, nil
}
