package virt

// Disks and memory of a running machine at one moment, again and again (internal/journal,
// ready.go). libvirt saves the memory while the machine runs and at the end, within the pause of
// a live migration, moves its disks on to new overlays. What is then below is that moment, and the
// overlay of the time before holds exactly what changed since. It is read, then committed into
// the machine's own image, so there are never more than two overlays.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/journal"
	"github.com/onurbaydas/virtomir/internal/nbd"
)

const readyMark = ".virtomir-ready-"

// readyRE is what is added to an image's name for its overlays.
var readyRE = regexp.MustCompile(`\.virtomir-ready-[0-9]+\b`)

// ownImage is the machine's own image behind an overlay of ours, or p itself.
func ownImage(p string) string {
	if i := strings.LastIndex(p, readyMark); i > 0 {
		if _, err := strconv.Atoi(p[i+len(readyMark):]); err == nil {
			return p[:i]
		}
	}
	return p
}

// nextOverlay is the first free name after the overlay p.
func nextOverlay(p string) string {
	own, n := ownImage(p), 0
	if own != p {
		n, _ = strconv.Atoi(p[len(own)+len(readyMark):])
	}
	for n++; ; n++ {
		next := own + readyMark + strconv.Itoa(n)
		if _, err := os.Lstat(next); errors.Is(err, os.ErrNotExist) {
			return next
		}
	}
}

// memoryRefusal says why a machine's memory cannot be kept together with its disks.
func memoryRefusal(x *libvirtxml.Domain) string {
	if x.Devices == nil {
		return ""
	}
	if x.LaunchSecurity != nil && (x.LaunchSecurity.SEV != nil || x.LaunchSecurity.SEVSNP != nil || x.LaunchSecurity.TDX != nil) {
		return "This is a confidential machine: nobody outside can read its memory."
	}
	if len(x.Devices.Hostdevs) > 0 {
		return "A device of this host is passed through to the machine, and its state cannot be saved."
	}
	for _, f := range x.Devices.Filesystems {
		if f.Driver != nil && f.Driver.Type == "virtiofs" {
			return "The machine has a folder of this host, which another host does not have."
		}
	}
	for _, d := range backupDisks(x) {
		if d.Source.File == nil {
			return fmt.Sprintf("Disk %s is not an image file; the memory can only be kept with those.", targetOf(&d))
		}
	}
	return ""
}

func captureDoc(x *libvirtxml.Domain, memory string) (doc string, prior map[string]libvirtxml.DomainDisk, err error) {
	s := libvirtxml.DomainSnapshot{Name: "virtomir-ready", Memory: &libvirtxml.DomainSnapshotMemory{Snapshot: "external", File: memory},
		Disks: &libvirtxml.DomainSnapshotDisks{}}
	prior = map[string]libvirtxml.DomainDisk{}
	for _, d := range backupDisks(x) {
		if d.Source.File == nil {
			return "", nil, refusedf("Disk %s is not an image file.", targetOf(&d))
		}
		prior[d.Target.Dev] = d
	}
	for _, d := range x.Devices.Disks {
		if d.Target == nil {
			continue
		}
		sd := libvirtxml.DomainSnapshotDisk{Name: d.Target.Dev, Snapshot: "no"}
		if p, ok := prior[d.Target.Dev]; ok {
			sd.Snapshot, sd.Driver = "external", &libvirtxml.DomainDiskDriver{Type: "qcow2"}
			sd.Source = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: nextOverlay(p.Source.File.File)}}
		}
		s.Disks.Disks = append(s.Disks.Disks, sd)
	}
	doc, err = s.Marshal()
	return doc, prior, err
}

// Capture saves memory and disks of a running machine at one moment.
func (c *Client) Capture(ctx context.Context, uuid, file string, f func(journal.ChangeSet) error) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	release, err := c.leases.take("continuous protection", false, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	x, err := c.parseDomain(l, d, false)
	if err != nil {
		return err
	}
	if why := memoryRefusal(x); why != "" {
		return refusedf("%s", why)
	}
	doc, prior, err := captureDoc(x, file)
	if err != nil {
		return err
	}
	ours := 0
	for _, p := range prior {
		if ownImage(p.Source.File.File) != p.Source.File.File {
			ours++
		}
	}
	if ours != 0 && ours != len(prior) {
		return errors.New("the disks are not at the same state")
	}
	stop := context.AfterFunc(ctx, func() { _ = l.DomainAbortJob(d) })
	_, err = l.DomainSnapshotCreateXML(d, doc, uint32(libvirt.DomainSnapshotCreateLive|libvirt.DomainSnapshotCreateAtomic|libvirt.DomainSnapshotCreateNoMetadata))
	stop()
	at := time.Now()
	if err != nil {
		return errors.Join(ctx.Err(), classify(err))
	}
	if err := f(journal.ChangeSet{At: at, Incremental: ours > 0, Each: func(target string, data func(int64, []byte) error, zero func(int64, int64) error) error {
		p, ok := prior[target]
		if !ok {
			return fmt.Errorf("the machine has no disk %s", target)
		}
		return readLayer(ctx, p.Source.File.File, diskFormat(p), ours > 0, data, zero)
	}}); err != nil {
		return err
	}
	if ours == 0 {
		return nil
	}
	for target, p := range prior {
		top := p.Source.File.File
		c.liftDeny(formatUUID(d.UUID), ownImage(top))
		if err := l.DomainBlockCommit(d, target, libvirt.OptString{ownImage(top)}, libvirt.OptString{top}, 0, 0); err != nil {
			return classify(err)
		}
		if err := c.jobEnd(ctx, l, d, target); err != nil {
			return err
		}
		x, err := c.parseDomain(l, d, false)
		if err != nil {
			return err
		}
		if inChain(findDisk(x, target), top) {
			return fmt.Errorf("the changes of disk %s did not get into its own image", target)
		}
		if err := os.Remove(top); err != nil {
			c.log.Warn("image not deleted", "path", top, "err", err)
		}
	}
	return nil
}

func inChain(d *libvirtxml.DomainDisk, file string) bool {
	if d == nil {
		return false
	}
	if s, _ := diskSource(d.Source); s == file {
		return true
	}
	for b := d.BackingStore; b != nil; b = b.BackingStore {
		if s, _ := diskSource(b.Source); s == file {
			return true
		}
	}
	return false
}

// readLayer reads an image: all of it, or only what is in its own file and not below.
func readLayer(ctx context.Context, file, format string, top bool, data func(int64, []byte) error, zero func(int64, int64) error) error {
	socket, stop, err := nbd.Serve(ctx, file, format, false)
	if err != nil {
		return err
	}
	defer stop()
	conn, err := nbd.Dial(ctx, socket, "disk", nbd.Allocation, nbd.AllocationDepth)
	if err != nil {
		return err
	}
	defer conn.Close()
	buf := make([]byte, 1<<20)
	for at, n := int64(0), int64(0); at < conn.Size(); at += n {
		n = min(conn.Size()-at, 16<<30)
		status, err := conn.Extents(nbd.Allocation, at, n)
		if err != nil {
			return err
		}
		mine := []nbd.Extent{{Offset: at, Length: n, Flags: 1}}
		if top {
			depth, err := conn.Extents(nbd.AllocationDepth, at, n)
			if err != nil {
				return err
			}
			mine = mine[:0]
			for _, e := range depth {
				if e.Flags == 1 { // the image itself; 2 is the one below
					mine = append(mine, e)
				}
			}
		}
		for _, e := range changed(status, mine) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if e.Zero {
				if err := zero(e.Offset, e.Length); err != nil {
					return err
				}
				continue
			}
			for off, end := e.Offset, e.Offset+e.Length; off < end; {
				b := buf[:min(int64(len(buf)), end-off)]
				if _, err := conn.ReadAt(b, off); err != nil {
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
}

// jobEnd waits for a disk's job to end.
func (c *Client) jobEnd(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, target string) error {
	for wait := 20 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		found, _, _, _, _, err := l.DomainGetBlockJobInfo(d, target, 0)
		if err != nil {
			return classify(err)
		}
		if found == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// Uncapture makes a machine use only its own images again, with everything it wrote.
func (c *Client) Uncapture(ctx context.Context, uuid string) error {
	l, d, err := c.lookup(uuid)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	sum, err := summary(l, d)
	if err != nil {
		return classify(err)
	}
	running := isOn(sum.State) || sum.State == StatePaused
	x, err := c.parseDomain(l, d, !running)
	if err != nil {
		return err
	}
	var disks []libvirtxml.DomainDisk
	for _, disk := range backupDisks(x) {
		if f := disk.Source.File; f != nil && ownImage(f.File) != f.File {
			disks = append(disks, disk)
		}
	}
	if len(disks) == 0 {
		return nil
	}
	release, err := c.leases.take("continuous protection", !running, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	for _, disk := range disks {
		top, target := disk.Source.File.File, disk.Target.Dev
		if running {
			err = c.commitLive(ctx, l, d, target, ownImage(top))
		} else {
			err = c.commitOff(ctx, l, d, target, top)
		}
		if err != nil {
			return fmt.Errorf("disk %s: %w", target, err)
		}
		if left, err := filepath.Glob(globEscape(ownImage(top)) + readyMark + "*"); err == nil {
			for _, f := range left {
				if ownImage(f) == ownImage(top) {
					_ = os.Remove(f)
				}
			}
		}
	}
	c.log.Info("machine uses its own images again", "domain", d.Name)
	return nil
}

var globEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace

// commitLive ends with the machine on its own image.
func (c *Client) commitLive(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, target, own string) error {
	started := false
	for wait := 20 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		x, err := c.parseDomain(l, d, false)
		if err != nil {
			return err
		}
		disk := findDisk(x, target)
		if disk == nil {
			return fmt.Errorf("the machine has no disk %s any more", target)
		}
		if src, _ := diskSource(disk.Source); src == own && disk.Mirror == nil {
			return nil
		}
		switch m := disk.Mirror; {
		case m == nil && started:
			return errors.New("the changes did not get into the machine's own image")
		case m == nil: // also after a restart, when a commit of a lower overlay may still run
			if err := c.jobEnd(ctx, l, d, target); err != nil {
				return err
			}
			c.liftDeny(formatUUID(d.UUID), own)
			if err := l.DomainBlockCommit(d, target, libvirt.OptString{own}, nil, 0, libvirt.DomainBlockCommitActive); err != nil {
				return classify(err)
			}
			started = true
		case m.Job != "active-commit":
			return errors.New("the disk is being copied by something else")
		case m.Ready == "yes":
			if err := l.DomainBlockJobAbort(d, target, libvirt.DomainBlockJobAbortPivot); err != nil {
				return classify(err)
			}
			started = true
		default:
			started = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Client) commitOff(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, target, top string) error {
	own := ownImage(top)
	chain, err := qemuImgInfo(ctx, top, "qcow2")
	if err != nil {
		return err
	}
	i := slices.IndexFunc(chain, func(i imageInfo) bool { return i.Filename == own })
	if i < 1 {
		return fmt.Errorf("%s does not lead to %s", filepath.Base(top), filepath.Base(own))
	}
	if out, err := exec.CommandContext(ctx, "qemu-img", "commit", "-q", "-f", "qcow2", "-b", own, top).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return err
	}
	if _, err := exchangeImages(x, []journal.Image{{Target: target, Path: own, Format: chain[i].Format}}); err != nil {
		return err
	}
	doc, err := x.Marshal()
	if err != nil {
		return err
	}
	_, err = l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	return classify(err)
}

// RunOn starts a machine that is off with the memory in file. If the memory does not fit here,
// the machine starts like after a power cut, and the notes say why.
func (c *Client) RunOn(ctx context.Context, uuid, file string) ([]string, error) {
	l, d, release, err := c.offMachine(uuid, "going back in time")
	if err != nil {
		return nil, err
	}
	defer release()
	raw, err := l.DomainSaveImageGetXMLDesc(file, uint32(libvirt.DomainSaveImageXMLSecure))
	if err == nil {
		var now *libvirtxml.Domain
		if now, err = c.parseDomain(l, d, true); err != nil {
			return nil, err
		}
		var doc string
		if doc, err = savedDoc(raw, now); err == nil {
			err = l.DomainRestoreFlags(file, libvirt.OptString{doc}, uint32(libvirt.DomainSaveRunning))
		}
	}
	if err != nil {
		c.log.Warn("saved memory not usable", "domain", d.Name, "err", err)
		if e := l.DomainCreate(d); e != nil {
			return nil, classify(e)
		}
		return []string{"Its memory could not be used here (" + classify(err).Error() + "), so it started like after a power cut."}, nil
	}
	c.log.Info("machine runs on from saved memory", "domain", d.Name)
	for range 10 { // the guest believes it is still then
		if l.DomainSetTime(d, 0, 0, libvirt.DomainTimeSync) == nil {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(time.Second):
		}
	}
	return []string{"Its clock may be behind: the guest agent did not answer. Most systems set it themselves after a while."}, nil
}

// savedDoc is the definition of the saved machine with the disks it has here.
func savedDoc(saved string, now *libvirtxml.Domain) (string, error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(saved); err != nil {
		return "", err
	}
	if x.Devices == nil {
		return "", errors.New("the saved machine has no devices")
	}
	for i := range x.Devices.Disks {
		d := &x.Devices.Disks[i]
		if d.Target == nil {
			continue
		}
		have := findDisk(now, d.Target.Dev)
		if have == nil {
			return "", fmt.Errorf("the machine has no disk %s any more", d.Target.Dev)
		}
		d.Source, d.BackingStore, d.Mirror = have.Source, nil, nil
		if have.Driver != nil && have.Driver.Type != "" && d.Driver != nil {
			d.Driver.Type = have.Driver.Type
		}
	}
	return x.Marshal()
}
