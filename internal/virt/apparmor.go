package virt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// On Debian and Ubuntu libvirt gives every running machine an AppArmor profile of its own. Once an
// overlay lies over the machine's image, it writes `deny "image" w,` into it, to keep refused
// writes out of the log. A deny wins over every rule that allows, also over the one libvirt itself
// adds when the overlay is committed into the image again: QEMU gets "Permission denied".

var apparmorDir = "/etc/apparmor.d/libvirt" // tests replace it

// reloadProfile hands a profile to the kernel; tests replace it.
var reloadProfile = func(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "apparmor_parser", "-r", path).Run()
}

// liftDeny lets a machine write to its own image again, which something is about to be committed
// into. Without AppArmor, or without such a line, it does nothing.
func (c *Client) liftDeny(uuid, image string) {
	profile := filepath.Join(apparmorDir, "libvirt-"+uuid)
	raw, err := os.ReadFile(profile + ".files")
	if err != nil {
		return
	}
	lines := strings.SplitAfter(string(raw), "\n")
	n := len(lines)
	lines = slices.DeleteFunc(lines, func(l string) bool { return strings.TrimSpace(l) == `deny "`+image+`" w,` })
	if len(lines) == n {
		return
	}
	if err := atomicfile.Write(profile+".files", []byte(strings.Join(lines, "")), 0o644); err == nil {
		err = reloadProfile(profile)
	}
	if err != nil {
		c.log.Warn("AppArmor may keep the machine from writing to its own image", "image", image, "err", err)
	}
}
