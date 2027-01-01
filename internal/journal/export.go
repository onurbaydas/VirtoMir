package journal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/nbd"
)

// Formats a moment can be written as.
var Formats = []string{"qcow2", "raw"}

// WriteFile writes a disk of the view to a new image file. A failure leaves nothing behind.
func (v *View) WriteFile(ctx context.Context, disk int, path, format string, progress func(done int64)) (err error) {
	size := v.disks[disk].Size
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		_ = f.Close()
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	var done int64
	copyTo := func(write func(p []byte, off int64) (int, error)) error {
		return v.Walk(ctx, disk, func(off int64, p []byte) error {
			_, err := write(p, off)
			if done += int64(len(p)); progress != nil {
				progress(done)
			}
			return err
		})
	}
	switch format {
	case "raw":
		return errors.Join(f.Truncate(size), copyTo(f.WriteAt), f.Sync())
	case "qcow2":
	default:
		return fmt.Errorf("%q is no format for a disk image", format)
	}
	if out, err := exec.CommandContext(ctx, "qemu-img", "create", "-q", "-f", "qcow2", path, strconv.FormatInt(size, 10)).CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img: %v: %s", err, strings.TrimSpace(string(out)))
	}
	socket, stop, err := nbd.Serve(ctx, path, "qcow2", true)
	if err != nil {
		return err
	}
	c, err := nbd.Dial(ctx, socket, "disk")
	if err != nil {
		return errors.Join(err, stop())
	}
	err = copyTo(c.WriteAt)
	if err == nil {
		err = c.Flush()
	}
	_ = c.Close()
	return errors.Join(err, stop(), f.Sync())
}
