package virt

// Backups of machines on other platforms (ADR-0086). They share the folder, the list, the
// retention, the checks and the off-site copies with the backups of this host's machines; what
// is inside is the platform's own format, which internal/imports reads.

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// foreignKind marks a backup of a machine on another platform.
const foreignKind = "platform"

// ForeignMachine says where such a backup is from and how it is read.
type ForeignMachine struct {
	Hypervisor string `json:"hypervisor"` // its ID in internal/hypervisors
	Host       string `json:"host"`       // and what people call it
	Machine    string `json:"machine"`
	Format     string `json:"format"` // the kind of internal/imports
}

var folderUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// BackupForeign makes a backup folder, has fill write the machine into it, and gives it a
// manifest. b brings Domain, DomainUUID, Automatic, Live and Foreign; fill sets the format.
func BackupForeign(ctx context.Context, log *slog.Logger, dir BackupDir, b Backup, fill func(folder string) (format string, err error), report func(string)) (Backup, error) {
	if err := dir.check(); err != nil {
		return Backup{}, err
	}
	name := strings.Trim(folderUnsafe.ReplaceAllString(b.Domain, "-"), "-.")
	if name == "" {
		name = "machine"
	}
	machineDir := filepath.Join(string(dir), machineFolder(name[:min(len(name), 80)], b.DomainUUID))
	if err := os.MkdirAll(machineDir, 0o750); err != nil {
		return Backup{}, fmt.Errorf("create backup folder: %w", err)
	}
	started := time.Now()
	dest, final, err := reserveBackupDir(machineDir, started.UTC().Format("20060102-150405"))
	if err != nil {
		return Backup{}, err
	}
	// The sweep takes a folder nothing changes in for an abandoned one: a platform that
	// prepares its export for an hour writes nothing meanwhile.
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				_ = os.Chtimes(dest, now, now)
			}
		}
	}()
	err = func() error {
		defer close(stop)
		b.Kind, b.Created = foreignKind, started.UTC()
		format, err := fill(dest)
		if err != nil {
			return err
		}
		b.Foreign.Format = format
		b.Disks, b.SizeBytes = nil, 0
		err = filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			st, err := d.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dest, p)
			b.Disks = append(b.Disks, BackupDisk{Target: rel, File: rel, SizeBytes: onDisk(st)})
			b.SizeBytes += onDisk(st)
			return nil
		})
		if err != nil {
			return err
		}
		if b.SizeBytes == 0 {
			return refusedf("The platform sent nothing.")
		}
		if err := verifyBackupFiles(ctx, dest, &b, true, report); err != nil {
			return err
		}
		b.DurationSec = time.Since(started).Seconds()
		if err := writeManifest(dest, b); err != nil {
			return err
		}
		return finishBackupDir(dest, final)
	}()
	if err != nil {
		if rerr := os.RemoveAll(dest); rerr != nil {
			log.Warn("could not remove the failed backup", "path", dest, "err", rerr)
		}
		_ = os.Remove(machineDir) // only when it is empty
		return Backup{}, err
	}
	b.ID = filepath.Base(machineDir) + "/" + filepath.Base(final)
	return b, nil
}

// onDisk is what a file takes: raw disks are written without their empty parts.
func onDisk(st fs.FileInfo) uint64 {
	n := uint64(st.Size())
	if s, ok := st.Sys().(*syscall.Stat_t); ok && s.Blocks >= 0 {
		n = min(n, uint64(s.Blocks)*512)
	}
	return n
}

// ForeignBackup finds the backup id and its folder; ok is false for one of this host's own
// machines, or one that is not there. Its files are compared with their checksums unless force.
func (c *Client) ForeignBackup(ctx context.Context, dir BackupDir, id string, force bool, report func(string)) (b Backup, folder string, ok bool, err error) {
	_, p, err := c.locateBackup(dir, id)
	if err != nil {
		return b, "", false, nil // whoever restores it says so
	}
	if b, err = readManifest(filepath.Join(p, manifestName)); err != nil || b.Foreign == nil {
		return b, "", false, nil
	}
	b.ID = id
	if force {
		return b, p, true, nil
	}
	if b.CheckError != "" {
		return b, p, true, refusedf("This backup failed its last check (%s). Restore it anyway only if you accept that it may be damaged.", b.CheckError)
	}
	return b, p, true, checksumsMatch(ctx, p, b, report)
}

// readableCheck: the platform's format has no check of its own here; the checksum tells.
func readableCheck(_ context.Context, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	return f.Close()
}
