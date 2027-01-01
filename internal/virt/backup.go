package virt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/digitalocean/go-libvirt"
	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"libvirt.org/go/libvirtxml"
)

// Backup is one full backup of a machine: its definition plus a copy of every own disk,
// in <dir>/<machine>-<uuid8>/<timestamp>/ with a manifest.json describing it.
type Backup struct {
	ID          string       `json:"id"` // "<machine dir>/<timestamp>"
	Domain      string       `json:"domain"`
	DomainUUID  string       `json:"domainUuid"`
	Kind        string       `json:"kind,omitempty"` // "container": its files in one tar (see containerdata.go)
	Created     time.Time    `json:"created"`
	Live        bool         `json:"live"`      // taken while running (libvirt backup job)
	Automatic   bool         `json:"automatic"` // made by a schedule (subject to its retention)
	Disks       []BackupDisk `json:"disks"`
	SizeBytes   uint64       `json:"sizeBytes"`
	DurationSec float64      `json:"durationSec"`
	Note        string       `json:"note,omitempty"`
	// Incremental: its disk files hold only what changed since Parent (another backup ID of
	// the same machine) and build on Parent's files. Checkpoint is the libvirt checkpoint
	// taken with it, which the next incremental backup starts from (see backup_incr.go).
	Incremental bool   `json:"incremental,omitempty"`
	Parent      string `json:"parent,omitempty"`
	Checkpoint  string `json:"checkpoint,omitempty"`
	// Consistency of a live backup: "frozen" when the guest agent held the file systems still
	// (and flushed what was in memory) while it began, "crash" when not: as if the power had
	// gone. ConsistencyNote says why not. Empty for backups made before this was recorded.
	Consistency     string `json:"consistency,omitempty"`
	ConsistencyNote string `json:"consistencyNote,omitempty"`
	// Verified is when the disk files were last checked (qemu-img check and checksums, see
	// backup_verify.go); CheckError is what that check found wrong ("" = fine).
	Verified   *time.Time `json:"verified,omitempty"`
	CheckError string     `json:"checkError,omitempty"`
	// Location is the earlier backup folder this backup is in ("" = the current one); not stored.
	Location string `json:"location,omitempty"`
	// Foreign is set for a machine of another platform (Kind "platform", backup_foreign.go).
	Foreign *ForeignMachine `json:"foreign,omitempty"`
}

type BackupDisk struct {
	Target    string `json:"target"`
	File      string `json:"file"` // relative to the backup directory
	Source    string `json:"source"`
	SizeBytes uint64 `json:"sizeBytes"`
	SHA256    string `json:"sha256,omitempty"` // of File, recorded when the backup was made
	KeyID     string `json:"keyId,omitempty"`  // the disk key File is encrypted with
}

const manifestName = "manifest.json"

// BackupDir is where backups go; it must be on a disk with room (NFS mounts work).
type BackupDir string

func (b BackupDir) check() error {
	if !filepath.IsAbs(string(b)) {
		return invalidf("The backup location must be an absolute path.")
	}
	return nil
}

// ListBackups scans the backup directory and the earlier backup locations (see
// backup_dirs.go); uuid "" lists all machines. Newest first.
func (c *Client) ListBackups(dir BackupDir, uuid string) ([]Backup, error) {
	out, err := c.listIn(dir, uuid)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, b := range out {
		seen[b.ID] = true
	}
	for _, old := range c.backupDirs(dir)[1:] {
		more, err := c.listIn(old, uuid)
		if err != nil {
			continue
		}
		for _, b := range more {
			if !seen[b.ID] {
				seen[b.ID] = true
				b.Location = string(old)
				out = append(out, b)
			}
		}
	}
	slices.SortFunc(out, func(a, b Backup) int { return b.Created.Compare(a.Created) })
	return out, nil
}

func readManifest(path string) (Backup, error) {
	var b Backup
	raw, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	return b, json.Unmarshal(raw, &b)
}

func writeManifest(dest string, b Backup) error {
	raw, _ := json.MarshalIndent(b, "", "  ")
	// Never half a manifest: a backup whose manifest cannot be read is in no list.
	return atomicfile.Write(filepath.Join(dest, manifestName), raw, 0o640)
}

// backupPath resolves a backup ID inside dir, refusing anything that escapes it.
func backupPath(dir BackupDir, id string) (string, error) {
	local := filepath.FromSlash(id)
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("%w: no backup %s", ErrNotFound, id)
	}
	p := filepath.Join(string(dir), local)
	rel, err := filepath.Rel(string(dir), p)
	if err != nil || strings.HasPrefix(rel, "..") || strings.Count(filepath.ToSlash(rel), "/") != 1 || strings.HasSuffix(rel, partialSuffix) {
		return "", fmt.Errorf("%w: no backup %s", ErrNotFound, id)
	}
	if _, err := os.Stat(filepath.Join(p, manifestName)); err != nil {
		return "", fmt.Errorf("%w: no backup %s", ErrNotFound, id)
	}
	return p, nil
}

// DeleteBackup removes one backup directory.
func (c *Client) DeleteBackup(dir BackupDir, id string) error {
	loc, p, err := c.locateBackup(dir, id)
	if err != nil {
		return err
	}
	if deps := dependents(loc, id); len(deps) > 0 {
		return refusedf("Incremental backup %s builds on %s. Delete the newer backups of its chain first.", deps[0], id)
	}
	if err := refuseUsed(loc, id); err != nil {
		return err
	}
	if err := os.RemoveAll(p); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(p)) // the machine's folder, if now empty
	c.log.Info("backup deleted", "backup", id)
	return nil
}

// backupDisks are the disks worth backing up: the machine's own writable disks.
func backupDisks(x *libvirtxml.Domain) []libvirtxml.DomainDisk {
	var out []libvirtxml.DomainDisk
	if x.Devices == nil {
		return out
	}
	for _, d := range x.Devices.Disks {
		if orDefault(d.Device, "disk") != "disk" || d.ReadOnly != nil || d.Shareable != nil || d.Target == nil {
			continue
		}
		if src, _ := diskSource(d.Source); src == "" {
			continue
		}
		out = append(out, d)
	}
	return out
}

func machineFolder(name, uuid string) string {
	return fmt.Sprintf("%s-%s", name, strings.ReplaceAll(uuid, "-", "")[:8])
}

// partialSuffix marks a backup folder that is still being written. It gets its final name
// only once the manifest is in it, so a crash never leaves something that looks complete.
const partialSuffix = ".partial"

// backupNames serializes picking and finalizing backup folder names in this process.
var backupNames sync.Mutex

// reserveBackupDir creates a new, empty <stamp>[-n].partial folder in machineDir whose
// final name <stamp>[-n] is free too: two backups started in the same second never share
// a folder (and one's failure never deletes the other's files).
func reserveBackupDir(machineDir, stamp string) (partial, final string, err error) {
	backupNames.Lock()
	defer backupNames.Unlock()
	for n := 1; n < 1000; n++ {
		name := stamp
		if n > 1 {
			name = fmt.Sprintf("%s-%d", stamp, n)
		}
		final = filepath.Join(machineDir, name)
		if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		partial = final + partialSuffix
		switch err := os.Mkdir(partial, 0o750); {
		case err == nil:
			return partial, final, nil
		case errors.Is(err, fs.ErrExist):
			continue
		default:
			return "", "", fmt.Errorf("create backup folder: %w", err)
		}
	}
	return "", "", fmt.Errorf("create backup folder: no free name for %s in %s", stamp, machineDir)
}

// finishBackupDir gives a complete backup its final name, once it is on disk. A finished
// backup lets older ones go (retention) and drops the checkpoints before its own; if it
// were still only in memory then, a power loss would leave no backup at all.
func finishBackupDir(partial, final string) error {
	if err := syncTree(partial); err != nil {
		return fmt.Errorf("finish backup: write it to disk: %w", err)
	}
	backupNames.Lock()
	defer backupNames.Unlock()
	if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("finish backup: %s appeared meanwhile", final)
	}
	if err := os.Rename(partial, final); err != nil {
		return fmt.Errorf("finish backup: %w", err)
	}
	syncDir(filepath.Dir(final)) // the new name itself
	return nil
}

// syncTree flushes every file below dir, and the folders, to disk.
func syncTree(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			syncDir(p)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		// A file system that cannot flush on request (some network mounts say so) is not
		// a failed backup; a real write error is.
		if err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
			return fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		return nil
	})
}

// syncDir flushes a folder's entries (new files, renames); best effort, as not every file
// system lets a folder be flushed.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// SweepPartialBackups removes backup folders left half-written (by a crash or a restart
// during a backup) in dir. Only folders in which nothing changed for olderThan go, so a
// backup that another host writes to a shared location right now is left alone.
func (c *Client) SweepPartialBackups(dir BackupDir, olderThan time.Duration) (int, error) {
	if err := dir.check(); err != nil {
		return 0, err
	}
	matches, err := filepath.Glob(filepath.Join(string(dir), "*", "*"+partialSuffix))
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, m := range matches {
		if !idleSince(m, time.Now().Add(-olderThan)) {
			continue
		}
		if err := os.RemoveAll(m); err != nil {
			errs = append(errs, err)
			continue
		}
		c.log.Warn("removed an unfinished backup", "path", m)
		n++
	}
	return n, errors.Join(errs...)
}

// idleSince reports whether the folder and every file directly in it are older than t.
func idleSince(folder string, t time.Time) bool {
	st, err := os.Stat(folder)
	if err != nil || !st.IsDir() || st.ModTime().After(t) {
		return false
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.ModTime().After(t) {
			return false
		}
	}
	return true
}

// BackupDomain takes a backup. Running machines are backed up live and consistently with
// libvirt's backup job (no downtime, no snapshot left behind) — incrementally when opts and
// the machine allow it (see backup_incr.go); stopped ones are copied in full with qemu-img.
// Progress goes to report.
func (c *Client) BackupDomain(ctx context.Context, dir BackupDir, uuid string, opts BackupOptions, report func(string)) (Backup, error) {
	if err := dir.check(); err != nil {
		return Backup{}, err
	}
	l, d, err := c.lookup(uuid)
	if err != nil {
		return Backup{}, err
	}
	// Taken before the state is read: a machine found shut off stays so (VirtoMir refuses
	// to start it) until its disks are copied.
	release, err := c.leases.take("backup", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return Backup{}, err
	}
	defer release()
	sum, err := summary(l, d)
	if err != nil {
		return Backup{}, classify(err)
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return Backup{}, err
	}
	if c.isLXC(l) {
		return c.backupContainer(ctx, l, d, dir, x, isOn(sum.State), opts, report)
	}
	disks := backupDisks(x)
	if len(disks) == 0 {
		return Backup{}, refusedf("%s has no disks to back up.", d.Name)
	}
	started := time.Now()
	stamp := started.UTC().Format("20060102-150405")
	machineDir := filepath.Join(string(dir), machineFolder(d.Name, formatUUID(d.UUID)))
	if err := os.MkdirAll(machineDir, 0o750); err != nil {
		return Backup{}, fmt.Errorf("create backup folder: %w", err)
	}
	dest, final, err := reserveBackupDir(machineDir, stamp)
	if err != nil {
		return Backup{}, err
	}
	stamp = filepath.Base(final) // with its -n suffix, if any
	fail := func(err error) (Backup, error) {
		if rerr := os.RemoveAll(dest); rerr != nil {
			c.log.Warn("could not remove the failed backup", "path", dest, "err", rerr)
		}
		return Backup{}, err
	}

	b := Backup{Domain: d.Name, DomainUUID: formatUUID(d.UUID), Created: started.UTC(), Automatic: opts.Automatic}
	qcow2 := true
	for _, disk := range disks {
		src, _ := diskSource(disk.Source)
		key := c.ownDiskKey(l, disk)
		b.Disks = append(b.Disks, BackupDisk{Target: disk.Target.Dev, File: disk.Target.Dev + ".qcow2", Source: src, KeyID: key})
		qcow2 = qcow2 && diskFormat(disk) == "qcow2" && key == "" // encrypted disks: always a full backup
	}

	if isOn(sum.State) || sum.State == StatePaused {
		b.Live = true
		for _, bd := range b.Disks {
			if bd.KeyID == "" {
				continue
			}
			if err := c.LoadDiskKey(ctx, bd.KeyID); err != nil {
				return fail(fmt.Errorf("back up the encrypted disk %s: %w", bd.Target, err))
			}
		}
		// Only qcow2 disks can keep the dirty bitmap a checkpoint needs.
		var parent Backup
		incremental := false
		if qcow2 {
			b.Checkpoint = checkpointPrefix + stamp
			// Only backups in the current location: an incremental one links to its parent
			// by a path relative to the machine's folder.
			if earlier, err := c.listIn(dir, b.DomainUUID); err == nil {
				parent, incremental = pickParent(earlier, checkpointNames(l, d), b.Disks, opts.FullEvery, func(id string) bool {
					return backupFilesExist(dir, earlier, id)
				})
			}
		}
		// QEMU writes the copy itself, as its own unprivileged user.
		uid, gid, ok := qemuOwner(l, d)
		if ok {
			if err := letQEMUWrite(dir, dest, uid, gid); err != nil {
				return fail(err)
			}
		}
		from := ""
		if incremental {
			from = parent.Checkpoint
		}
		if err := c.backupRoom(l, d, dir, disks, incremental); err != nil {
			return fail(err)
		}
		freezeErr, err := c.liveBackup(ctx, l, d, dest, b.Disks, from, b.Checkpoint, report)
		b.Consistency, b.ConsistencyNote = consistencyOf(freezeErr)
		if ok {
			reclaim(dest)
		}
		if err == nil && incremental {
			b.Incremental, b.Parent = true, parent.ID
			err = rebaseOnParent(ctx, dest, b.Disks, parent)
		}
		if err != nil {
			if b.Checkpoint != "" {
				if cp, cerr := l.DomainCheckpointLookupByName(d, b.Checkpoint, 0); cerr == nil {
					_ = l.DomainCheckpointDelete(cp, 0)
				}
			}
			return fail(err)
		}
	} else {
		if err := c.backupRoom(l, d, dir, disks, false); err != nil {
			return fail(err)
		}
		for i, bd := range b.Disks {
			report(fmt.Sprintf("Copying disk %s (%d of %d)…", bd.Target, i+1, len(b.Disks)))
			// Opened as the format libvirt uses, never probed (see imagefmt.go).
			format := diskFormat(disks[i])
			if _, err := checkedImage(ctx, bd.Source, format, true); err != nil {
				return fail(fmt.Errorf("copy %s: %w", bd.Target, err))
			}
			if bd.KeyID != "" {
				if err := copyCrypt(ctx, bd.Source, format, filepath.Join(dest, bd.File), bd.KeyID); err != nil {
					return fail(fmt.Errorf("copy %s: %w", bd.Target, err))
				}
				continue
			}
			cmd := exec.CommandContext(ctx, "qemu-img", convertArgs(format, bd.Source, filepath.Join(dest, bd.File), true)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fail(fmt.Errorf("copy %s: %v: %s", bd.Target, err, strings.TrimSpace(string(out))))
			}
		}
		// Started behind VirtoMir's back (virsh) while the disks were copied: the copy may
		// mix old and new blocks, so it is not kept.
		if now, err := summary(l, d); err != nil {
			return fail(classify(err))
		} else if isOn(now.State) || now.State == StatePaused {
			return fail(refusedf("%s was started while its disks were copied, so the copy may be inconsistent and was discarded. Back it up again.", d.Name))
		}
	}

	// The definition, without live-only details, so a restore is a normal define.
	inactive, err := l.DomainGetXMLDesc(d, libvirt.DomainXMLInactive)
	if err != nil {
		return fail(classify(err))
	}
	if err := os.WriteFile(filepath.Join(dest, "domain.xml"), []byte(inactive), 0o640); err != nil {
		return fail(err)
	}
	for i := range b.Disks {
		if st, err := os.Stat(filepath.Join(dest, b.Disks[i].File)); err == nil {
			b.Disks[i].SizeBytes = uint64(st.Size())
			b.SizeBytes += uint64(st.Size())
		}
	}
	// A backup that does not pass its own check is no backup: the run fails (and alerts).
	if err := verifyBackupFiles(ctx, dest, &b, true, report); err != nil {
		return fail(fmt.Errorf("the new backup failed its check, so it was discarded: %w", err))
	}
	b.DurationSec = time.Since(started).Seconds()
	if err := writeManifest(dest, b); err != nil {
		return fail(err)
	}
	if err := finishBackupDir(dest, final); err != nil {
		return fail(err)
	}
	rel, _ := filepath.Rel(string(dir), final)
	b.ID = filepath.ToSlash(rel)
	// The new checkpoint is the base of the next incremental backup; older ones go.
	if b.Checkpoint != "" {
		c.dropCheckpoints(l, d, b.Checkpoint)
	}
	c.log.Info("backup done", "domain", d.Name, "live", b.Live, "incremental", b.Incremental, "bytes", b.SizeBytes, "seconds", int(b.DurationSec))
	return b, nil
}

// backupFilesExist reports whether backup id (one of all) still has its manifest and disks.
func backupFilesExist(dir BackupDir, all []Backup, id string) bool {
	i := slices.IndexFunc(all, func(b Backup) bool { return b.ID == id })
	if i < 0 {
		return false
	}
	for _, bd := range all[i].Disks {
		if _, err := os.Stat(filepath.Join(string(dir), filepath.FromSlash(id), bd.File)); err != nil {
			return false
		}
	}
	return true
}

// backupXML is the push-mode <domainbackup> that writes each disk to a qcow2 file in dest.
func backupXML(dest string, disks []BackupDisk) string {
	var xb strings.Builder
	xb.WriteString("<domainbackup mode='push'><disks>")
	for _, bd := range disks {
		fmt.Fprintf(&xb, "<disk name='%s' backup='yes' type='file'><target file='%s'>%s</target><driver type='qcow2'/></disk>",
			xmlEscape(bd.Target), xmlEscape(filepath.Join(dest, bd.File)), encryptionXML(bd.KeyID))
	}
	xb.WriteString("</disks></domainbackup>")
	return xb.String()
}

// whileFrozen begins something while the guest's file systems are frozen, and thaws them
// whatever happened: also when the freeze reported an error, because a guest that answered too
// late did freeze.
func whileFrozen(freeze, thaw, begin func() error) (freezeErr, thawErr, err error) {
	freezeErr = freeze()
	defer func() {
		for range 3 {
			if thawErr = thaw(); thawErr == nil {
				return
			}
			if freezeErr != nil { // no agent: there is nothing to thaw
				thawErr = nil
				return
			}
		}
	}()
	return freezeErr, nil, begin()
}

// consistencyOf puts the outcome of the freeze into the backup's record.
func consistencyOf(freezeErr error) (state, note string) {
	if freezeErr == nil {
		return "frozen", ""
	}
	return "crash", classify(freezeErr).Error()
}

// liveBackup runs a libvirt push-mode backup job into dest and waits for it: incremental
// since checkpoint from unless that is "", taking checkpoint cp unless that is "". freezeErr
// is why the guest's file systems could not be frozen for it.
func (c *Client) liveBackup(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, dest string, disks []BackupDisk, from, cp string, report func(string)) (freezeErr, err error) {
	if from != "" {
		report("Starting incremental live backup…")
	} else {
		report("Starting live backup…")
	}
	var cpXML libvirt.OptString
	if cp != "" {
		cpXML = libvirt.OptString{checkpointXML(cp, disks)}
	}
	// Application consistency: with a guest agent, freeze the guest's filesystems only for
	// the moment the job starts. The backup copies that point in time, so the guest thaws
	// right away instead of staying frozen for the whole copy.
	freezeErr, thawErr, err := whileFrozen(
		func() error { _, err := l.DomainFsfreeze(d, nil, 0); return err },
		func() error { _, err := l.DomainFsthaw(d, nil, 0); return err },
		func() error { return l.DomainBackupBegin(d, backupXMLFrom(dest, disks, from), cpXML, 0) })
	if thawErr != nil {
		c.log.Error("guest file systems may still be frozen after a backup began", "domain", d.Name, "err", thawErr)
		report("The guest did not confirm that its file systems are writable again; look at the machine.")
	}
	if err != nil {
		return freezeErr, classify(err)
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = l.DomainAbortJob(d)
			return freezeErr, ctx.Err()
		case <-t.C:
		}
		typ, params, err := l.DomainGetJobStats(d, 0)
		if err != nil {
			return freezeErr, classify(err)
		}
		if libvirt.DomainJobType(typ) == libvirt.DomainJobNone {
			break
		}
		var done, total uint64
		for _, p := range params {
			switch p.Field {
			case "disk_processed":
				done = paramUint(p.Value)
			case "disk_total":
				total = paramUint(p.Value)
			}
		}
		if total > 0 {
			report(fmt.Sprintf("Backing up live: %d %% of %s", done*100/total, humanBytes(total)))
		}
	}
	// The job ended; ask how.
	typ, params, err := l.DomainGetJobStats(d, libvirt.DomainJobStatsCompleted)
	if err != nil {
		return freezeErr, classify(err)
	}
	if libvirt.DomainJobType(typ) != libvirt.DomainJobCompleted {
		msg := "the backup job did not complete"
		for _, p := range params {
			if p.Field == "errmsg" {
				msg = paramString(p.Value)
			}
		}
		return freezeErr, errors.New(msg)
	}
	return freezeErr, nil
}

// qemuOwner is the user and group the machine's QEMU process runs as (libvirt's DAC label,
// e.g. "+64055:+64055"). ok is false when QEMU runs as root or the label is unknown.
func qemuOwner(l *libvirt.Libvirt, d libvirt.Domain) (uid, gid int, ok bool) {
	raw, err := l.DomainGetXMLDesc(d, 0)
	if err != nil {
		return 0, 0, false
	}
	var x libvirtxml.Domain
	if x.Unmarshal(raw) != nil {
		return 0, 0, false
	}
	for _, s := range x.SecLabel {
		if s.Model == "dac" {
			return parseDACLabel(s.Label)
		}
	}
	return 0, 0, false
}

func parseDACLabel(label string) (uid, gid int, ok bool) {
	u, g, found := strings.Cut(label, ":")
	if !found {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(strings.TrimPrefix(u, "+")+" "+strings.TrimPrefix(g, "+"), "%d %d", &uid, &gid); err != nil {
		return 0, 0, false
	}
	return uid, gid, uid != 0
}

// letQEMUWrite hands the backup folder to QEMU's user for the duration of a live backup.
// The folders above it inside the backup location only get the pass-through bit (o+x, no
// listing); folders above the backup location are not touched; if QEMU cannot pass one of
// them, the user is told which and how to fix it.
func letQEMUWrite(dir BackupDir, dest string, uid, gid int) error {
	root := filepath.Clean(string(dir))
	for p := filepath.Dir(dest); ; p = filepath.Dir(p) {
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !canPass(st, uid, gid) {
			inside := p == root || strings.HasPrefix(p, root+string(filepath.Separator))
			if !inside {
				return refusedf("QEMU (user %d) cannot reach the backup location because it may not pass through %s. "+
					"Allow it with: chmod o+x %s", uid, p, p)
			}
			if err := os.Chmod(p, st.Mode().Perm()|0o001); err != nil {
				return err
			}
		}
		if parent := filepath.Dir(p); parent == p {
			break
		}
	}
	if err := os.Chown(dest, uid, gid); err != nil {
		return fmt.Errorf("prepare backup folder: %w", err)
	}
	return os.Chmod(dest, 0o700)
}

// reclaim gives the backup folder and its files back to root, readable only by root's group.
func reclaim(dest string) {
	_ = os.Chown(dest, 0, 0)
	_ = os.Chmod(dest, 0o750)
	entries, _ := os.ReadDir(dest)
	for _, e := range entries {
		p := filepath.Join(dest, e.Name())
		_ = os.Chown(p, 0, 0)
		_ = os.Chmod(p, 0o640)
	}
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "'", "&apos;", `"`, "&quot;").Replace(s)
}

// RestoreBackup creates a new machine from a backup: disks are copied into pool, the
// definition gets the new name, a new UUID and new MAC addresses. The original machine
// (if it still exists) is never touched. A backup whose files no longer match their
// recorded checksums, or whose last check failed, is only restored with force.
func (c *Client) RestoreBackup(ctx context.Context, dir BackupDir, id, name, pool string, force bool, report func(string)) (string, error) {
	if err := checkName("Machine", name); err != nil {
		return "", err
	}
	_, p, err := c.locateBackup(dir, id)
	if err != nil {
		return "", err
	}
	b, err := readManifest(filepath.Join(p, manifestName))
	if err != nil {
		return "", err
	}
	if b.CheckError != "" && !force {
		return "", refusedf("This backup failed its last check (%s). Restore it anyway only if you accept that it may be damaged.", b.CheckError)
	}
	raw, err := os.ReadFile(filepath.Join(p, "domain.xml"))
	if err != nil {
		return "", err
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(string(raw)); err != nil {
		return "", err
	}
	if b.Kind == containerKind {
		release, err := c.leases.take("restore", false, nameKey(name))
		if err != nil {
			return "", err
		}
		defer release()
		return c.restoreContainer(ctx, p, b, &x, name, force, report)
	}
	l, err := c.conn()
	if err != nil {
		return "", err
	}
	release, err := c.leases.take("restore", false, nameKey(name))
	if err != nil {
		return "", err
	}
	defer release()
	if _, err := l.DomainLookupByName(name); err == nil {
		return "", refusedf("A machine named %s already exists.", name)
	}
	sp, err := l.StoragePoolLookupByName(pool)
	if err != nil {
		return "", classify(err)
	}
	praw, err := l.StoragePoolGetXMLDesc(sp, 0)
	if err != nil {
		return "", classify(err)
	}
	var px libvirtxml.StoragePool
	if err := px.Unmarshal(praw); err != nil {
		return "", err
	}
	fileTarget := !isBlockPool(pool) && (px.Type == "dir" || px.Type == "netfs" || px.Type == "fs")
	switch {
	case fileTarget && (px.Target == nil || px.Target.Path == ""):
		return "", invalidf("Pool %s has no target folder.", pool)
	case !fileTarget && px.Type != "logical" && px.Type != "zfs" && !isBlockPool(pool):
		return "", invalidf("Restore into a directory, NFS, file system, LVM or ZFS pool (pool %s is %s).", pool, px.Type)
	}
	if !force {
		if err := checksumsMatch(ctx, p, b, report); err != nil {
			return "", err
		}
	}

	// Backups are qcow2 files VirtoMir wrote: standalone, or for an incremental backup a
	// chain inside the machine's backup folder; anything else is refused. All are read
	// first so a pool without room is refused before anything is written.
	chains := make([][]imageInfo, len(b.Disks))
	for i, bd := range b.Disks {
		chain, err := checkedImage(ctx, filepath.Join(p, bd.File), "qcow2", b.Incremental)
		if err == nil {
			err = chainInside(filepath.Dir(p), chain)
		}
		if err != nil {
			return "", fmt.Errorf("restore %s: %w", bd.Target, err)
		}
		chains[i] = chain
	}
	// libvirt keeps a pool's free space from its last refresh, which can be long stale.
	_ = l.StoragePoolRefresh(sp, 0)
	if _, _, _, avail, err := l.StoragePoolGetInfo(sp); err == nil {
		if need := restoreNeed(chains, !fileTarget); need > avail {
			return "", refusedf("Pool %s has %s free; restoring this backup needs about %s. Free some space or pick another pool.",
				pool, humanBytes(avail), humanBytes(need))
		}
	}

	prepareClone(&x, name)
	var written []string             // files this restore created
	var volumes []libvirt.StorageVol // block volumes this restore created
	var finished []func()
	defer func() {
		for _, f := range finished {
			f()
		}
	}()
	rollback := func() {
		for _, f := range written {
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				c.log.Warn("restore rollback: could not remove a copied disk", "path", f, "err", err)
			}
		}
		for _, v := range volumes {
			dropVolume(c.log, l, v)
		}
		_ = l.StoragePoolRefresh(sp, 0)
	}
	for i, bd := range b.Disks {
		report(fmt.Sprintf("Restoring disk %s (%d of %d)…", bd.Target, i+1, len(b.Disks)))
		src := filepath.Join(p, bd.File)
		chain := chains[i]
		disk := findDisk(&x, bd.Target)
		if fileTarget {
			dst := filepath.Join(px.Target.Path, fmt.Sprintf("%s-%s.qcow2", name, bd.Target))
			if _, err := os.Stat(dst); err == nil {
				rollback()
				return "", refusedf("%s already exists in pool %s.", filepath.Base(dst), pool)
			}
			// Registered before the copy (dst did not exist, see above): a failed or cancelled
			// convert must not leave a partial disk behind that blocks the next attempt.
			written = append(written, dst)
			finished = append(finished, inFlight.add(dst))
			if bd.KeyID != "" {
				if err := copyCrypt(ctx, src, "qcow2", dst, bd.KeyID); err != nil {
					rollback()
					return "", fmt.Errorf("restore %s: %w", bd.Target, err)
				}
			} else if out, err := exec.CommandContext(ctx, "qemu-img", convertArgs("qcow2", src, dst, false)...).CombinedOutput(); err != nil {
				rollback()
				return "", fmt.Errorf("restore %s: %v: %s", bd.Target, err, strings.TrimSpace(string(out)))
			}
			if disk != nil {
				disk.Source = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: dst}}
				disk.Encryption = nil
				if bd.KeyID != "" {
					disk.Source.Encryption = luks(bd.KeyID)
				}
				disk.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "qcow2", Cache: driverCache(disk.Driver), Discard: "unmap"}
				disk.BackingStore = nil
			}
			continue
		}
		if bd.KeyID != "" {
			rollback()
			return "", refusedf("Disk %s is encrypted: restore it into a pool of files (directory or NFS).", bd.Target)
		}
		// LVM / ZFS: a raw volume of the disk's virtual size, written in place.
		size := uint64(0)
		if len(chain) > 0 {
			size = chain[0].VirtualSize
		}
		if size == 0 {
			rollback()
			return "", fmt.Errorf("restore %s: the size of the backed-up disk is unknown", bd.Target)
		}
		vol, dst, err := createVolume(l, pool, fmt.Sprintf("%s-%s", name, bd.Target), size, "raw")
		if err != nil {
			rollback()
			return "", fmt.Errorf("restore %s: %w", bd.Target, err)
		}
		volumes = append(volumes, vol)
		finished = append(finished, inFlight.add(dst))
		cmd := exec.CommandContext(ctx, "qemu-img", "convert", "-n", "-f", "qcow2", "-O", "raw", src, dst)
		if out, err := cmd.CombinedOutput(); err != nil {
			rollback()
			return "", fmt.Errorf("restore %s: %v: %s", bd.Target, err, strings.TrimSpace(string(out)))
		}
		if disk != nil {
			disk.Source = &libvirtxml.DomainDiskSource{Block: &libvirtxml.DomainDiskSourceBlock{Dev: dst}}
			disk.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw", Cache: driverCache(disk.Driver), IO: "native", Discard: "unmap"}
			disk.BackingStore = nil
		}
	}
	_ = l.StoragePoolRefresh(sp, 0)
	doc, err := x.Marshal()
	if err != nil {
		rollback()
		return "", err
	}
	report("Defining " + name + "…")
	nd, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	if err != nil {
		rollback()
		return "", classify(err)
	}
	c.log.Info("backup restored", "backup", id, "as", name, "pool", pool)
	return formatUUID(nd.UUID), nil
}

// restoreNeed estimates the bytes a restore writes into the pool: a block volume (LVM, ZFS)
// takes the disk's whole size; a qcow2 file at most what its backup chain holds.
func restoreNeed(chains [][]imageInfo, block bool) uint64 {
	var need uint64
	for _, chain := range chains {
		if len(chain) == 0 {
			continue
		}
		if block {
			need += chain[0].VirtualSize
			continue
		}
		for _, img := range chain {
			need += img.ActualSize
		}
	}
	return need
}

func driverCache(d *libvirtxml.DomainDiskDriver) string {
	if d == nil {
		return ""
	}
	return d.Cache
}

// PruneBackups deletes the automatic backups of a machine that keep (given their creation
// times, newest first) does not keep. Manual backups are never touched, and neither is a
// backup that a kept incremental backup builds on.
func (c *Client) PruneBackups(dir BackupDir, uuid string, keep func([]time.Time) []bool) (int, error) {
	all, err := c.ListBackups(dir, uuid)
	if err != nil {
		return 0, err
	}
	var auto []Backup
	var times []time.Time
	for _, b := range all {
		if b.Automatic {
			auto, times = append(auto, b), append(times, b.Created)
		}
	}
	drop := map[string]bool{}
	for i, k := range keep(times) {
		if !k {
			drop[auto[i].ID] = true
		}
	}
	c.keepUsed(dir, drop)
	parent := map[string]string{}
	for _, b := range all {
		parent[b.ID] = b.Parent
	}
	for _, b := range all {
		if drop[b.ID] {
			continue
		}
		for p := b.Parent; p != ""; p = parent[p] {
			delete(drop, p)
		}
	}
	// Newest first, so a chain goes from its end and every delete finds no dependents.
	n := 0
	var errs []error
	for _, b := range auto {
		if drop[b.ID] {
			if err := c.DeleteBackup(dir, b.ID); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", b.ID, err))
				continue
			}
			n++
		}
	}
	return n, errors.Join(errs...)
}
