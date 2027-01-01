package virt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/nbd"
)

// diskStreams are a machine's disks opened for reading at one point in time: from the image
// files of a machine that is off, or through a pull-mode backup job of one that runs. Nothing
// is copied to a file on the way.
type diskStreams struct {
	Live bool
	// FreezeErr is why the guest's file systems could not be frozen for a running machine.
	FreezeErr error
	disks     []libvirtxml.DomainDisk
	open      func(ctx context.Context, target string, contexts ...string) (*nbd.Conn, error)
	finish    []func()
}

func (s *diskStreams) Close() {
	for i := len(s.finish) - 1; i >= 0; i-- {
		s.finish[i]()
	}
	s.finish = nil
}

// openDisks opens the disks of d. The caller holds a lease that keeps the machine off when it
// is off. from is the checkpoint a running machine's changes are asked since ("" for none);
// the changes are then in the context nbd.DirtyBitmap("backup-"+target).
func (c *Client) openDisks(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, disks []libvirtxml.DomainDisk, from string, checkpoint libvirt.OptString) (*diskStreams, error) {
	for _, disk := range disks {
		if diskKeyID(disk) != "" {
			return nil, refusedf("Disk %s of %s is encrypted, and reading it this way would hand it out unencrypted. VirtoMir's own backups keep it encrypted.", targetOf(&disk), d.Name)
		}
	}
	sum, err := summary(l, d)
	if err != nil {
		return nil, classify(err)
	}
	s := &diskStreams{disks: disks, Live: isOn(sum.State) || sum.State == StatePaused}
	if s.Live {
		err = c.pullBackup(l, d, s, from, checkpoint)
	} else {
		s.open = func(ctx context.Context, target string, contexts ...string) (*nbd.Conn, error) {
			for _, disk := range disks {
				if disk.Target.Dev != target {
					continue
				}
				src, _ := diskSource(disk.Source)
				format := diskFormat(disk)
				if _, err := checkedImage(ctx, src, format, true); err != nil {
					return nil, err
				}
				sock, stop, err := nbd.Serve(ctx, src, format, false)
				if err != nil {
					return nil, err
				}
				s.finish = append(s.finish, func() { _ = stop() })
				return nbd.Dial(ctx, sock, "disk", contexts...)
			}
			return nil, fmt.Errorf("no disk %s", target)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// pullBackup starts a backup job that offers the disks on a socket in the running machine's
// own libvirt folder: the place both AppArmor's and SELinux's profiles let its QEMU write.
func (c *Client) pullBackup(l *libvirt.Libvirt, d libvirt.Domain, s *diskStreams, from string, checkpoint libvirt.OptString) error {
	raw, err := l.DomainGetXMLDesc(d, 0)
	if err != nil {
		return classify(err)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(raw); err != nil || x.ID == nil {
		return refusedf("%s stopped just now. Try again.", d.Name)
	}
	dirs, _ := filepath.Glob(fmt.Sprintf("/var/lib/libvirt/qemu/domain-%d-*", *x.ID))
	if len(dirs) != 1 {
		return refusedf("Reading the disks of a running machine is not possible with this host's libvirt. Shut %s down first.", d.Name)
	}
	sock := filepath.Join(dirs[0], "virtomir-nbd.sock")
	if _, err := os.Lstat(sock); err == nil {
		// A job of ours that a crash left behind: the machine's lease says none runs now.
		if typ, _, err := l.DomainGetJobStats(d, 0); err == nil && libvirt.DomainJobType(typ) != libvirt.DomainJobNone {
			_ = l.DomainAbortJob(d)
		}
		_ = os.Remove(sock)
	}
	var b strings.Builder
	b.WriteString("<domainbackup mode='pull'>")
	if from != "" {
		fmt.Fprintf(&b, "<incremental>%s</incremental>", xmlEscape(from))
	}
	fmt.Fprintf(&b, "<server transport='unix' socket='%s'/><disks>", xmlEscape(sock))
	var scratches []string
	stamp := time.Now().UTC().Format("20060102-150405.000")
	for _, disk := range s.disks {
		fmt.Fprintf(&b, "<disk name='%s' backup='yes' type='file' exportname='%[1]s'", xmlEscape(disk.Target.Dev))
		if from != "" {
			fmt.Fprintf(&b, " exportbitmap='backup-%s'", xmlEscape(disk.Target.Dev))
		}
		// What the guest overwrites meanwhile is kept in a scratch file: next to an image
		// file, or in a file pool for block storage.
		src, _ := diskSource(disk.Source)
		dir := filepath.Dir(src)
		if disk.Source.File == nil {
			if dir = roomiestPool(l); dir == "" {
				return refusedf("Disk %s of %s is on block storage: copying it while the machine runs needs a directory pool for the changes made meanwhile. Shut the machine down, or add a directory pool.", disk.Target.Dev, d.Name)
			}
		}
		scratch := filepath.Join(dir, fmt.Sprintf(".%s-%s.%s.scratch", d.Name, disk.Target.Dev, stamp))
		scratches = append(scratches, scratch)
		fmt.Fprintf(&b, "><scratch file='%s'/></disk>", xmlEscape(scratch))
	}
	b.WriteString("</disks></domainbackup>")
	freezeErr, thawErr, err := whileFrozen(
		func() error { _, err := l.DomainFsfreeze(d, nil, 0); return err },
		func() error { _, err := l.DomainFsthaw(d, nil, 0); return err },
		func() error { return l.DomainBackupBegin(d, b.String(), checkpoint, 0) })
	s.FreezeErr = freezeErr
	if thawErr != nil {
		c.log.Error("guest file systems may still be frozen after its disks were opened", "domain", d.Name, "err", thawErr)
	}
	if err != nil {
		return classify(err)
	}
	s.finish = append(s.finish, func() {
		if err := l.DomainAbortJob(d); err != nil { // a pull job ends like this
			c.log.Warn("could not end the backup job", "domain", d.Name, "err", err)
		}
		for t := time.Now(); time.Since(t) < 10*time.Second; time.Sleep(50 * time.Millisecond) {
			if typ, _, err := l.DomainGetJobStats(d, 0); err != nil || libvirt.DomainJobType(typ) == libvirt.DomainJobNone {
				break
			}
		}
		for _, f := range scratches {
			_ = os.Remove(f) // libvirt removes them itself; not after a crash
		}
	})
	s.open = func(ctx context.Context, target string, contexts ...string) (*nbd.Conn, error) {
		conn, err := nbd.Dial(ctx, sock, target, contexts...)
		if err != nil && ctx.Err() == nil {
			if sum, serr := summary(l, d); serr == nil && !isOn(sum.State) && sum.State != StatePaused {
				err = errors.Join(refusedf("%s was shut down while its disks were copied. Try again.", d.Name), err)
			}
		}
		return conn, err
	}
	return nil
}

// roomiestPool is the folder of the file pool with the most free space.
func roomiestPool(l *libvirt.Libvirt) string {
	pools, _, err := l.ConnectListAllStoragePools(1, libvirt.ConnectListStoragePoolsActive)
	if err != nil {
		return ""
	}
	best, most := "", uint64(0)
	for _, p := range pools {
		dir, err := poolDirectory(l, p)
		if err != nil {
			continue
		}
		if free, _, ok := diskSpace(dir); ok && free > most {
			best, most = dir, free
		}
	}
	return best
}
