package virt

import (
	"os"

	"golang.org/x/sys/unix"
)

// reflink copies a file by sharing its blocks: instant, and no space until one of the two
// changes. Only file systems such as btrfs and XFS can, and only within themselves; the
// caller copies the usual way when it fails.
func reflink(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return unix.EINVAL
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// fsKind names the file systems the Storage page treats in their own way.
func fsKind(path string) string {
	var st unix.Statfs_t
	if unix.Statfs(path, &st) != nil {
		return ""
	}
	switch uint32(st.Type) {
	case unix.BTRFS_SUPER_MAGIC:
		return "btrfs"
	case unix.XFS_SUPER_MAGIC:
		return "xfs"
	case 0x00c36400:
		return "cephfs"
	case 0xff534d42, 0xfe534d42:
		return "smb"
	}
	return ""
}

// FileSystem names the file system a path is on (btrfs, xfs, cephfs, smb; "" for others).
func FileSystem(path string) string { return fsKind(path) }
