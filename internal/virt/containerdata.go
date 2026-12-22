package virt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"libvirt.org/go/libvirtxml"
)

// What a system container's root file system needs beyond running (#35): backups (a tar with
// the same folder, checks and retention as a machine's backups), snapshots where the
// container folder is on btrfs or ZFS, and moving a stopped container to another host.

// rootfsTarget and rootfsArchive name a container's only "disk" in a backup and a move.
const (
	rootfsTarget  = "rootfs"
	rootfsArchive = "rootfs.tar.gz"
	containerKind = "container"
)

// ctRun runs a storage tool and returns its output (a variable for tests).
var ctRun = func(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", refusedf("%s is not installed on this host.", name)
		}
		return "", fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(lastLines(string(out), 3)))
	}
	return string(out), nil
}

// containerRoot is the root file system folder of a container VirtoMir made; anything
// outside the container folder is refused.
func (c *Client) containerRoot(x *libvirtxml.Domain) (string, error) {
	if x.Devices != nil {
		for _, f := range x.Devices.Filesystems {
			if f.Target == nil || f.Target.Dir != "/" || f.Source == nil || f.Source.Mount == nil {
				continue
			}
			root := filepath.Clean(f.Source.Mount.Dir)
			rel, err := filepath.Rel(filepath.Clean(c.containerDir()), root)
			if err == nil && filepath.IsLocal(rel) && strings.Count(filepath.ToSlash(rel), "/") == 1 {
				return root, nil
			}
			return "", refusedf("The files of %s are in %s, not in VirtoMir's container folder, so only its definition is managed here.", x.Name, root)
		}
	}
	return "", refusedf("%s has no root file system of its own.", x.Name)
}

// tarArgs keep owners, extended attributes and ACLs; a container's IDs are stored as they
// are on the host (shifted), the same on every host.
func tarArgs(mode string, extra ...string) []string {
	return append([]string{mode, "--numeric-owner", "--xattrs", "--xattrs-include=*", "--acls"}, extra...)
}

// packRootfs writes root as a compressed tar to w. Files that change while they are read are
// no failure (tar's exit status 1): a paused or snapshotted container has none.
func packRootfs(ctx context.Context, root string, w io.Writer) error {
	cmd := exec.CommandContext(ctx, "tar", tarArgs("-cz", "--one-file-system", "-C", root, ".")...)
	cmd.Stdout = w
	var msg strings.Builder
	cmd.Stderr = &msg
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pack the container: %v: %s", err, lastLines(msg.String(), 3))
	}
	return nil
}

func unpackRootfs(ctx context.Context, r io.Reader, root string) error {
	cmd := exec.CommandContext(ctx, "tar", tarArgs("-xz", "--same-owner", "-p", "-C", root)...)
	cmd.Stdin = r
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("unpack the container: %v: %s", err, lastLines(string(out), 3))
	}
	if st, err := os.Stat(filepath.Join(root, "etc")); err != nil || !st.IsDir() {
		return invalidf("The archive holds no root file system.")
	}
	return nil
}

// tarCheck reads a container archive to its end (the check of a new backup).
var tarCheck = func(ctx context.Context, path string) error {
	out, err := exec.CommandContext(ctx, "gzip", "-t", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("check %s: %v: %s", filepath.Base(path), err, lastLines(string(out), 3))
	}
	return nil
}

// held runs f while a running container is paused, so its files hold still. The container
// goes on afterwards, whatever f did.
func held(l *libvirt.Libvirt, d libvirt.Domain, running bool, f func() error) (err error) {
	if !running {
		return f()
	}
	if err := l.DomainSuspend(d); err != nil {
		return classify(err)
	}
	defer func() {
		if rerr := l.DomainResume(d); rerr != nil && err == nil {
			err = fmt.Errorf("continue %s: %w", d.Name, classify(rerr))
		}
	}()
	return f()
}

// packContainer writes the container's files to w. A running one is paused only for the
// moment of a snapshot where the file system can take one, else for the whole copy.
func (c *Client) packContainer(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, root string, running bool, w io.Writer, report func(string)) error {
	if running {
		if v, err := openRootVolume(ctx, root); err == nil && v.own {
			name := "virtomir-copy-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			err := held(l, d, true, func() error { return v.take(ctx, name, "") })
			if err != nil {
				return err
			}
			defer func() { _ = v.drop(context.WithoutCancel(ctx), name) }()
			report("Copying the files…")
			return packRootfs(ctx, v.path(name), w)
		}
		report("Copying the files (the container is paused meanwhile)…")
	} else {
		report("Copying the files…")
	}
	return held(l, d, running, func() error { return packRootfs(ctx, root, w) })
}

// backupContainer is BackupDomain for a container; the caller holds its lease.
func (c *Client) backupContainer(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, dir BackupDir, x *libvirtxml.Domain, running bool, opts BackupOptions, report func(string)) (Backup, error) {
	root, err := c.containerRoot(x)
	if err != nil {
		return Backup{}, err
	}
	started := time.Now()
	machineDir := filepath.Join(string(dir), machineFolder(d.Name, formatUUID(d.UUID)))
	if err := os.MkdirAll(machineDir, 0o750); err != nil {
		return Backup{}, fmt.Errorf("create backup folder: %w", err)
	}
	dest, final, err := reserveBackupDir(machineDir, started.UTC().Format("20060102-150405"))
	if err != nil {
		return Backup{}, err
	}
	fail := func(err error) (Backup, error) {
		_ = os.RemoveAll(dest)
		return Backup{}, err
	}
	b := Backup{Domain: d.Name, DomainUUID: formatUUID(d.UUID), Kind: containerKind, Created: started.UTC(), Live: running, Automatic: opts.Automatic,
		Disks: []BackupDisk{{Target: rootfsTarget, File: rootfsArchive, Source: root}}}
	if running {
		b.Consistency = "frozen"
	}
	f, err := os.OpenFile(filepath.Join(dest, rootfsArchive), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return fail(err)
	}
	err = errors.Join(c.packContainer(ctx, l, d, root, running, f, report), f.Close())
	if err != nil {
		return fail(err)
	}
	doc, err := x.Marshal()
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "domain.xml"), []byte(doc), 0o640); err != nil {
		return fail(err)
	}
	if st, err := os.Stat(filepath.Join(dest, rootfsArchive)); err == nil {
		b.Disks[0].SizeBytes, b.SizeBytes = uint64(st.Size()), uint64(st.Size())
	}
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
	c.log.Info("backup done", "container", d.Name, "live", b.Live, "bytes", b.SizeBytes, "seconds", int(b.DurationSec))
	return b, nil
}

// restoreContainer is RestoreBackup for a container: a new one next to the original.
func (c *Client) restoreContainer(ctx context.Context, folder string, b Backup, x *libvirtxml.Domain, name string, force bool, report func(string)) (string, error) {
	l, err := c.lxc()
	if err != nil {
		return "", err
	}
	if len(b.Disks) != 1 || b.Disks[0].File != rootfsArchive {
		return "", refusedf("This backup holds no container.")
	}
	if !force {
		if err := checksumsMatch(ctx, folder, b, report); err != nil {
			return "", err
		}
	}
	f, err := os.Open(filepath.Join(folder, rootfsArchive))
	if err != nil {
		return "", err
	}
	defer f.Close()
	report("Unpacking the files…")
	root, err := c.PutContainerFiles(ctx, name, f)
	if err != nil {
		return "", err
	}
	prepareClone(x, name)
	uuid, err := c.defineContainer(l, x, root)
	if err != nil {
		_ = c.DropContainerFiles(name)
		return "", err
	}
	c.log.Info("backup restored", "container", name)
	return uuid, nil
}

// cloneContainer copies a stopped container; the caller holds its lease.
func (c *Client) cloneContainer(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, name string, report func(string)) (string, error) {
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return "", err
	}
	root, err := c.containerRoot(x)
	if err != nil {
		return "", err
	}
	report("Copying the files…")
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(packRootfs(ctx, root, pw)) }()
	copied, err := c.PutContainerFiles(ctx, name, pr)
	pr.Close()
	if err != nil {
		return "", err
	}
	prepareClone(x, name)
	uuid, err := c.defineContainer(l, x, copied)
	if err != nil {
		_ = c.DropContainerFiles(name)
		return "", err
	}
	c.log.Info("container cloned", "from", d.Name, "to", name)
	return uuid, nil
}

// defineContainer defines x with its files in root.
func (c *Client) defineContainer(l *libvirt.Libvirt, x *libvirtxml.Domain, root string) (string, error) {
	if x.Type != "lxc" || x.Devices == nil {
		return "", invalidf("This is not the definition of a system container.")
	}
	for i := range x.Devices.Filesystems {
		fs := &x.Devices.Filesystems[i]
		if fs.Target != nil && fs.Target.Dir == "/" && fs.Source != nil && fs.Source.Mount != nil {
			fs.Source.Mount.Dir = root
		}
	}
	if err := c.readdress(x, root); err != nil {
		return "", err
	}
	doc, err := x.Marshal()
	if err != nil {
		c.dropAddress(x)
		return "", err
	}
	d, err := l.DomainDefineXML(doc)
	if err != nil {
		c.dropAddress(x)
		return "", classify(err)
	}
	uuid := formatUUID(d.UUID)
	m := c.meta(l, d)
	m.Kind = containerKind
	_ = c.writeMeta(l, d, m)
	c.remember(uuid, m)
	return uuid, nil
}

// containerHome is the folder of a container named name, which must not exist yet.
func (c *Client) containerHome(name string) (string, error) {
	if !nameRE.MatchString(name) {
		return "", invalidf("Machine name %q is not allowed.", name)
	}
	home := filepath.Join(c.containerDir(), name)
	if _, err := os.Lstat(home); err == nil {
		return "", refusedf("%s already exists; remove it or choose another name.", home)
	}
	return home, nil
}

// PutContainerFiles unpacks a container's files (as packed by a backup or a move) for a
// container named name that does not exist yet, and returns the root file system's folder.
func (c *Client) PutContainerFiles(ctx context.Context, name string, r io.Reader) (string, error) {
	l, err := c.lxc()
	if err != nil {
		return "", err
	}
	if c.nameTaken(l, name) {
		return "", refusedf("A machine named %s already exists here.", name)
	}
	if q, err := c.conn(); err == nil && c.nameTaken(q, name) {
		return "", refusedf("A machine named %s already exists here.", name)
	}
	home, err := c.containerHome(name)
	if err != nil {
		return "", err
	}
	if err := c.ensureContainerDir(); err != nil {
		return "", err
	}
	root := filepath.Join(home, "rootfs")
	if err := makeRootfs(ctx, root); err != nil {
		return "", err
	}
	if err := unpackRootfs(ctx, r, root); err != nil {
		_ = removeRootfsHome(context.WithoutCancel(ctx), home)
		return "", err
	}
	return root, nil
}

// DropContainerFiles removes files put there by PutContainerFiles, unless a container uses them.
func (c *Client) DropContainerFiles(name string) error {
	if !nameRE.MatchString(name) {
		return invalidf("Machine name %q is not allowed.", name)
	}
	l, err := c.lxc()
	if err != nil {
		return err
	}
	if c.nameTaken(l, name) {
		return refusedf("%s exists; delete the container instead.", name)
	}
	return removeRootfsHome(context.Background(), filepath.Join(c.containerDir(), name))
}

// PackContainer writes the files of a stopped container to w, for a move.
func (c *Client) PackContainer(ctx context.Context, uuid string, w io.Writer) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return err
	}
	root, err := c.containerRoot(x)
	if err != nil {
		return err
	}
	release, err := c.leases.take("move", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	if on, err := l.DomainIsActive(d); err != nil {
		return classify(err)
	} else if on == 1 {
		return refusedf("Shut %s down first.", d.Name)
	}
	return packRootfs(ctx, root, w)
}

// ---- Snapshots ---------------------------------------------------------------------------

// rootVolume is a container's root file system on a file system with snapshots: a ZFS
// dataset or a btrfs subvolume of its own, or still a plain folder on one (own is false).
type rootVolume struct {
	kind    string // zfs or btrfs
	root    string
	own     bool
	dataset string // zfs: the dataset of root, or the one root would become a child of
}

var errNoSnapshots = errors.New("no snapshots")

// openRootVolume finds out what kind of file system a container's files are on.
func openRootVolume(ctx context.Context, root string) (rootVolume, error) {
	v := rootVolume{root: root}
	out, err := ctRun(ctx, "stat", "-f", "-c", "%T", root)
	if err != nil {
		return v, err
	}
	switch v.kind = strings.TrimSpace(out); v.kind {
	case "btrfs":
		// A subvolume's own folder always has inode 256.
		ino, err := ctRun(ctx, "stat", "-c", "%i", root)
		if err != nil {
			return v, err
		}
		v.own = strings.TrimSpace(ino) == "256"
	case "zfs":
		out, err := ctRun(ctx, "zfs", "list", "-H", "-o", "name,mountpoint", root)
		if err != nil {
			return v, err
		}
		f := strings.SplitN(strings.TrimSpace(out), "\t", 2)
		if len(f) != 2 {
			return v, fmt.Errorf("zfs list: unexpected answer %q", out)
		}
		v.dataset, v.own = f[0], f[1] == root
	default:
		return v, errNoSnapshots
	}
	return v, nil
}

// makeRootfs creates root (and its parent) as a volume of its own where the file system has
// them, so the container can be snapshotted from the start; else as a plain folder.
func makeRootfs(ctx context.Context, root string) error {
	home := filepath.Dir(root)
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	v, err := openRootVolume(ctx, home)
	if err == nil {
		v.root = root
		if err = v.create(ctx, root); err == nil {
			return nil
		}
	}
	return os.MkdirAll(root, 0o755)
}

// create makes an empty volume at path (inside the volume's file system).
func (v rootVolume) create(ctx context.Context, path string) error {
	var err error
	if v.kind == "btrfs" {
		_, err = ctRun(ctx, "btrfs", "subvolume", "create", path)
	} else {
		_, err = ctRun(ctx, "zfs", "create", "-p", "-o", "mountpoint="+path, v.childDataset(path))
	}
	if err != nil {
		return err
	}
	return os.Chmod(path, 0o755)
}

// childDataset names the dataset for a container's folder: <parent>/<container>.
func (v rootVolume) childDataset(root string) string {
	return v.dataset + "/" + filepath.Base(filepath.Dir(root))
}

// removeRootfsHome deletes a container's folder with its volume and snapshots.
func removeRootfsHome(ctx context.Context, home string) error {
	root := filepath.Join(home, "rootfs")
	if v, err := openRootVolume(ctx, root); err == nil && v.own {
		if v.kind == "zfs" {
			if _, err := ctRun(ctx, "zfs", "destroy", "-r", v.dataset); err != nil {
				return err
			}
		} else {
			snaps, _ := v.list(ctx)
			for _, s := range snaps {
				if err := v.drop(ctx, s.Name); err != nil {
					return err
				}
			}
			if _, err := ctRun(ctx, "btrfs", "subvolume", "delete", root); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(home)
}

// adopt turns a plain folder into a volume of its own (the container is stopped): its files
// are copied, sharing their blocks on btrfs.
func (v *rootVolume) adopt(ctx context.Context) error {
	next, old := v.root+".new", v.root+".old"
	if v.kind == "btrfs" {
		if err := v.create(ctx, next); err != nil {
			return err
		}
		if _, err := ctRun(ctx, "cp", "-a", "--reflink=auto", v.root+"/.", next); err != nil {
			_, _ = ctRun(context.WithoutCancel(ctx), "btrfs", "subvolume", "delete", next)
			return err
		}
		if err := os.Rename(v.root, old); err != nil {
			return err
		}
		if err := os.Rename(next, v.root); err != nil {
			return errors.Join(err, os.Rename(old, v.root))
		}
	} else {
		if err := os.Rename(v.root, old); err != nil {
			return err
		}
		ds := v.childDataset(v.root)
		err := v.create(ctx, v.root)
		if err == nil {
			_, err = ctRun(ctx, "cp", "-a", old+"/.", v.root)
		}
		if err != nil {
			_, _ = ctRun(context.WithoutCancel(ctx), "zfs", "destroy", ds)
			_ = os.Remove(v.root)
			return errors.Join(err, os.Rename(old, v.root))
		}
		v.dataset = ds
	}
	v.own = true
	return os.RemoveAll(old)
}

func (v rootVolume) snapDir() string { return filepath.Join(filepath.Dir(v.root), "snapshots") }

// path is where a snapshot's files can be read.
func (v rootVolume) path(name string) string {
	if v.kind == "btrfs" {
		return filepath.Join(v.snapDir(), name)
	}
	return filepath.Join(v.root, ".zfs", "snapshot", name)
}

type snapNote struct {
	Description string    `json:"description,omitempty"`
	Created     time.Time `json:"created"`
	Running     bool      `json:"running,omitempty"`
	Parent      string    `json:"parent,omitempty"`
}

// notes are the snapshots' descriptions, next to the root file system.
func (v rootVolume) notes() map[string]snapNote {
	out := map[string]snapNote{}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(v.root), "snapshots.json"))
	if err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func (v rootVolume) saveNotes(n map[string]snapNote) error {
	raw, _ := json.MarshalIndent(n, "", "  ")
	return atomicfile.Write(filepath.Join(filepath.Dir(v.root), "snapshots.json"), raw, 0o600)
}

func (v rootVolume) take(ctx context.Context, name, _ string) error {
	if v.kind == "zfs" {
		_, err := ctRun(ctx, "zfs", "snapshot", v.dataset+"@"+name)
		return err
	}
	if err := os.MkdirAll(v.snapDir(), 0o700); err != nil {
		return err
	}
	_, err := ctRun(ctx, "btrfs", "subvolume", "snapshot", "-r", v.root, v.path(name))
	return err
}

func (v rootVolume) drop(ctx context.Context, name string) error {
	if v.kind == "zfs" {
		_, err := ctRun(ctx, "zfs", "destroy", v.dataset+"@"+name)
		return err
	}
	_, err := ctRun(ctx, "btrfs", "subvolume", "delete", v.path(name))
	return err
}

// list is the volume's snapshots, oldest first. ZFS replication's and other tools' snapshots
// show up too, with their creation time.
func (v rootVolume) list(ctx context.Context) ([]Snapshot, error) {
	if !v.own {
		return []Snapshot{}, nil
	}
	notes := v.notes()
	out := []Snapshot{}
	add := func(name string, created int64) {
		if strings.HasPrefix(name, "virtomir-copy-") {
			return
		}
		n, known := notes[name]
		s := Snapshot{Name: name, Description: n.Description, Parent: n.Parent, State: string(StateShutoff), Created: created, Location: v.kind}
		if known {
			s.Created = n.Created.Unix()
		}
		if n.Running {
			s.State = string(StateRunning)
		}
		out = append(out, s)
	}
	if v.kind == "zfs" {
		raw, err := ctRun(ctx, "zfs", "list", "-H", "-p", "-d", "1", "-t", "snapshot", "-o", "name,creation", "-s", "creation", v.dataset)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(raw) {
			f := strings.Fields(line)
			if len(f) != 2 {
				continue
			}
			_, name, _ := strings.Cut(f[0], "@")
			at, _ := strconv.ParseInt(f[1], 10, 64)
			add(name, at)
		}
	} else {
		entries, err := os.ReadDir(v.snapDir())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			at := int64(0)
			if i, err := e.Info(); err == nil {
				at = i.ModTime().Unix()
			}
			add(e.Name(), at)
		}
		slices.SortFunc(out, func(a, b Snapshot) int { return int(a.Created - b.Created) })
	}
	if len(out) > 0 {
		cur := v.notes()["."].Parent
		i := slices.IndexFunc(out, func(s Snapshot) bool { return s.Name == cur })
		if i < 0 {
			i = len(out) - 1
		}
		out[i].Current = true
	}
	return out, nil
}

// revert makes the root file system what it was at name. ZFS can only go back to the newest
// snapshot; on btrfs the given-up state stays as the snapshot keep (unless keep is "").
func (v rootVolume) revert(ctx context.Context, name string) error {
	if v.kind == "zfs" {
		_, err := ctRun(ctx, "zfs", "rollback", v.dataset+"@"+name)
		return err
	}
	next, old := v.root+".new", v.root+".old"
	if _, err := ctRun(ctx, "btrfs", "subvolume", "snapshot", v.path(name), next); err != nil {
		return err
	}
	if err := os.Rename(v.root, old); err != nil {
		return err
	}
	if err := os.Rename(next, v.root); err != nil {
		return errors.Join(err, os.Rename(old, v.root))
	}
	_, err := ctRun(context.WithoutCancel(ctx), "btrfs", "subvolume", "delete", old)
	return err
}

// containerVolume is a container's root volume, with a clear refusal where there are no snapshots.
func (c *Client) containerVolume(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain) (rootVolume, error) {
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return rootVolume{}, err
	}
	root, err := c.containerRoot(x)
	if err != nil {
		return rootVolume{}, err
	}
	v, err := openRootVolume(ctx, root)
	if errors.Is(err, errNoSnapshots) {
		return v, refusedf("Snapshots of a container need its files on btrfs or ZFS; %s is on %s. Take a backup instead.", c.containerDir(), v.kind)
	}
	return v, err
}

// SnapshotsUnsupported says why a container on this host can have no snapshots ("" when it
// can, and for virtual machines).
func (c *Client) SnapshotsUnsupported(uuid string) string {
	l, d, err := c.lookup(uuid)
	if err != nil || !c.isLXC(l) {
		return ""
	}
	if _, err := c.containerVolume(context.Background(), l, d); err != nil {
		return err.Error()
	}
	return ""
}

func (c *Client) listContainerSnapshots(l *libvirt.Libvirt, d libvirt.Domain) ([]Snapshot, error) {
	v, err := c.containerVolume(context.Background(), l, d)
	if err != nil {
		return []Snapshot{}, nil // SnapshotsUnsupported says why
	}
	return v.list(context.Background())
}

func (c *Client) snapshotContainer(l *libvirt.Libvirt, d libvirt.Domain, spec SnapshotSpec) (string, error) {
	ctx := context.Background()
	v, err := c.containerVolume(ctx, l, d)
	if err != nil {
		return "", err
	}
	release, err := c.leases.take("snapshot", false, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return "", err
	}
	defer release()
	on, err := l.DomainIsActive(d)
	if err != nil {
		return "", classify(err)
	}
	if !v.own {
		if on == 1 {
			return "", refusedf("Shut %s down for its first snapshot: its files move into a %s volume of their own then. Later snapshots can be taken while it runs.", d.Name, v.kind)
		}
		if err := v.adopt(ctx); err != nil {
			return "", fmt.Errorf("move the files of %s into a volume of their own: %w", d.Name, err)
		}
	}
	have, err := v.list(ctx)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(have, func(s Snapshot) bool { return s.Name == spec.Name }) {
		return "", refusedf("%s has a snapshot named %s already.", d.Name, spec.Name)
	}
	if err := held(l, d, on == 1, func() error { return v.take(ctx, spec.Name, spec.Description) }); err != nil {
		return "", err
	}
	parent := ""
	for _, s := range have {
		if s.Current {
			parent = s.Name
		}
	}
	notes := v.notes()
	notes[spec.Name] = snapNote{Description: spec.Description, Created: time.Now().UTC(), Running: on == 1, Parent: parent}
	notes["."] = snapNote{Parent: spec.Name}
	if err := v.saveNotes(notes); err != nil {
		c.log.Warn("snapshot note not saved", "container", d.Name, "err", err)
	}
	c.log.Info("snapshot created", "container", d.Name, "snapshot", spec.Name)
	return spec.Name, nil
}

func (c *Client) revertContainer(l *libvirt.Libvirt, d libvirt.Domain, name string, safety bool) (RevertResult, error) {
	ctx := context.Background()
	var res RevertResult
	v, err := c.containerVolume(ctx, l, d)
	if err != nil {
		return res, err
	}
	snaps, err := v.list(ctx)
	if err != nil {
		return res, err
	}
	i := slices.IndexFunc(snaps, func(s Snapshot) bool { return s.Name == name })
	if i < 0 {
		return res, fmt.Errorf("%w: no snapshot %s", ErrNotFound, name)
	}
	if on, err := l.DomainIsActive(d); err != nil {
		return res, classify(err)
	} else if on == 1 {
		return res, refusedf("Shut %s down first: its files are replaced.", d.Name)
	}
	if v.kind == "zfs" {
		if i != len(snaps)-1 {
			return res, refusedf("ZFS can only go back to the newest snapshot. Delete the ones after %s first (%s is the newest).", name, snaps[len(snaps)-1].Name)
		}
		if safety {
			res.SafetyNote = "No safety snapshot: on ZFS a newer snapshot would block going back."
		}
	} else if safety {
		n := "before-revert-" + time.Now().Format("20060102-150405")
		if _, err := c.snapshotContainer(l, d, SnapshotSpec{Name: n, Description: "Taken automatically before going back to an older snapshot."}); err != nil {
			res.SafetyNote = "No safety snapshot: " + err.Error()
		} else {
			res.SafetySnapshot = n
		}
	}
	release, err := c.leases.take("snapshot revert", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return res, err
	}
	defer release()
	if err := v.revert(ctx, name); err != nil {
		return res, err
	}
	notes := v.notes()
	notes["."] = snapNote{Parent: name}
	_ = v.saveNotes(notes)
	c.log.Info("snapshot reverted", "container", d.Name, "snapshot", name)
	return res, nil
}

func (c *Client) deleteContainerSnapshot(l *libvirt.Libvirt, d libvirt.Domain, name string) error {
	ctx := context.Background()
	v, err := c.containerVolume(ctx, l, d)
	if err != nil {
		return err
	}
	snaps, err := v.list(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(snaps, func(s Snapshot) bool { return s.Name == name }) {
		return fmt.Errorf("%w: no snapshot %s", ErrNotFound, name)
	}
	if err := v.drop(ctx, name); err != nil {
		return err
	}
	notes := v.notes()
	gone := notes[name]
	delete(notes, name)
	for k, n := range notes {
		if n.Parent == name {
			n.Parent = gone.Parent
			notes[k] = n
		}
	}
	_ = v.saveNotes(notes)
	c.log.Info("snapshot deleted", "container", d.Name, "snapshot", name)
	return nil
}
