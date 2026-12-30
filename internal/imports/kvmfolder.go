package imports

// A machine of a KVM host without VirtoMir, saved into a folder over SSH and read back: its
// definition as libvirt gives it, and each disk as a sparse raw file named after its device.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/nbd"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// KVMFolder is what SaveLibvirt writes.
const KVMFolder = "kvm-folder"

const (
	kvmDefinition = "machine.xml"
	kvmVars       = "nvram.raw"
)

var deviceName = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

// SaveLibvirt writes the machine called name on the KVM host at address into dir.
func SaveLibvirt(ctx context.Context, address, name, dir string, report func(string)) (string, error) {
	s, err := openLibvirt(address, run)
	if err != nil {
		return "", err
	}
	h := s.(*libvirtHost)
	report("Reading the machine…")
	ms, err := h.list(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(ms, func(m Machine) bool { return m.Name == name })
	if i < 0 {
		return "", invalidf("There is no machine %q any more.", name)
	}
	m := ms[i]
	switch {
	case m.Blocked != "":
		return "", invalidf("%s: %s", m.Name, m.Blocked)
	case len(m.Disks) == 0:
		return "", invalidf("The machine has no disks to copy.")
	case m.State == "other":
		return "", invalidf("The machine is paused or changing: start it or shut it down first.")
	}
	cmd := h.ssh("virsh -q -c qemu:///system dumpxml --inactive " + shellWord(m.ID))
	def, err := run(ctx, "", cmd[0], cmd[1:]...)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, kvmDefinition), def, 0o600); err != nil {
		return "", err
	}
	if m.State == "running" {
		report("Holding its disks still…")
		thaw, err := h.freeze(ctx, m)
		if err != nil {
			return "", err
		}
		defer thaw()
		// Whatever happens to the copy, the machine must get its own disks back.
		if err := h.saveDisks(ctx, m, dir, report); err != nil {
			return "", err
		}
		report("Joining its disks again…")
		return KVMFolder, thaw()
	}
	return KVMFolder, h.saveDisks(ctx, m, dir, report)
}

func (h *libvirtHost) saveDisks(ctx context.Context, m Machine, dir string, report func(string)) error {
	for i, d := range m.Disks {
		if !deviceName.MatchString(d.Name) {
			return invalidf("The disk %q has a name VirtoMir does not know.", d.Name)
		}
		if err := h.save(ctx, d.ref, filepath.Join(dir, d.Name+".raw"), fmt.Sprintf("Disk %d of %d", i+1, len(m.Disks)), report); err != nil {
			return err
		}
	}
	if m.vars != "" {
		return h.save(ctx, m.vars, filepath.Join(dir, kvmVars), "UEFI variables", report)
	}
	return nil
}

// overlayScript puts every disk of a running machine on an overlay for as long as its standard
// input is open: the files below stand still. It joins them again however it ends, also when
// the connection breaks. Arguments: the UUID, the overlay's suffix, then the devices.
const overlayScript = `set -e
export LC_ALL=C
u=$1 s=$2; shift 2
v="virsh -q -c qemu:///system"
join() {
  bad=0
  for d in "$@"; do
    o=$($v domblklist "$u" </dev/null | awk -v d="$d" '$1==d {sub(/^ *[^ ]+ +/, ""); print}')
    case "$o" in
    *".$s")
      if $v blockcommit "$u" "$d" --active --pivot --wait </dev/null >/dev/null; then rm -f -- "$o"
      else bad=1; fi ;;
    esac
  done
  return $bad
}
trap 'join "$@" || { echo "could not join the disk of $u again: virsh blockcommit $u <disk> --active --pivot" >&2; exit 3; }' EXIT
trap 'exit 1' HUP TERM INT
spec=
for d in "$@"; do spec="$spec --diskspec $d,snapshot=external"; done
for d in $($v domblklist --details "$u" </dev/null | awk '$2!="disk" {print $3}'); do spec="$spec --diskspec $d,snapshot=no"; done
$v snapshot-create-as "$u" "$s" --disk-only --atomic --no-metadata --quiesce $spec </dev/null >/dev/null 2>&1 ||
  $v snapshot-create-as "$u" "$s" --disk-only --atomic --no-metadata $spec </dev/null >/dev/null
echo ready
cat >/dev/null`

// freeze returns what ends it; it may be called twice.
func (h *libvirtHost) freeze(ctx context.Context, m Machine) (func() error, error) {
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	script := "sh -c " + shellWord(overlayScript) + " sh " + shellWord(m.ID) + " virtomir-" + hex.EncodeToString(id)
	for _, d := range m.Disks {
		if !deviceName.MatchString(d.Name) {
			return nil, invalidf("The disk %q has a name VirtoMir does not know.", d.Name)
		}
		script += " " + d.Name
	}
	args := h.ssh(script)
	// Not bound to ctx: a cancelled copy still joins the disks.
	cmd := exec.Command(args[0], args[1:]...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ready := make(chan error, 1)
	go func() {
		b := make([]byte, 6)
		_, err := io.ReadFull(out, b)
		ready <- err
	}()
	thaw := sync.OnceValue(func() error {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			return sourcef("%s", explain(stderr.String(), err))
		}
		return nil
	})
	select {
	case err = <-ready:
	case <-ctx.Done():
		err = ctx.Err()
	case <-time.After(3 * time.Minute):
		err = context.DeadlineExceeded
	}
	if err != nil {
		if ended := thaw(); ended != nil {
			return nil, ended
		}
		return nil, err
	}
	return thaw, nil
}

// save copies one disk as a sparse raw file.
func (h *libvirtHost) save(ctx context.Context, ref, file, what string, report func(string)) error {
	src, err := h.fetch(ctx, ref, "", report)
	if err != nil {
		return err
	}
	defer src.Done()
	const meta = "base:allocation"
	c, err := nbd.Dial(ctx, strings.TrimPrefix(src.Path, "nbd+unix:///?socket="), "", meta)
	if err != nil {
		return err
	}
	defer c.Close()
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	size := c.Size()
	if err := f.Truncate(size); err != nil {
		return err
	}
	const window = 1 << 30
	buf := make([]byte, 4<<20)
	last := time.Time{}
	for at := int64(0); at < size; at += window {
		runs, err := c.Extents(meta, at, min(window, size-at))
		if err != nil {
			return err
		}
		for _, r := range runs {
			if r.Zero() {
				continue
			}
			for off, end := r.Offset, r.Offset+r.Length; off < end; {
				if err := ctx.Err(); err != nil {
					return err
				}
				b := buf[:min(int64(len(buf)), end-off)]
				if _, err := c.ReadAt(b, off); err != nil {
					return fmt.Errorf("read the disk: %w", err)
				}
				if _, err := f.WriteAt(b, off); err != nil {
					return err
				}
				off += int64(len(b))
				if time.Since(last) > time.Second {
					last = time.Now()
					report(fmt.Sprintf("%s: %d%%", what, off*100/max(1, size)))
				}
			}
		}
	}
	return f.Sync()
}

// ---- reading it back -----------------------------------------------------------------------

type kvmFolder struct{ root string }

func openKVMFolder(dir string) (source, error) {
	if !strings.HasPrefix(dir, "/") {
		return nil, invalidf("Give the full path of the folder on this host.")
	}
	return &kvmFolder{root: filepath.Clean(dir)}, nil
}

func (*kvmFolder) close() {}

func (k *kvmFolder) list(context.Context) ([]Machine, error) {
	text, err := readSmall(filepath.Join(k.root, kvmDefinition), 4<<20)
	if err != nil {
		return nil, invalidf("There is no saved KVM machine in %s.", k.root)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(string(text)); err != nil {
		return nil, sourcef("The machine's definition cannot be read: %v", err)
	}
	m := (&libvirtHost{files: map[string][2]string{}}).machine(&x, "shut off", "")
	m.Blocked = "" // it said where the disks were then; they are files here
	for i := range m.Disks {
		d := &m.Disks[i]
		if !deviceName.MatchString(d.Name) {
			return nil, sourcef("The disk %q has a name VirtoMir does not know.", d.Name)
		}
		d.ref = d.Name + ".raw"
		st, err := os.Lstat(filepath.Join(k.root, d.ref))
		if err != nil || !st.Mode().IsRegular() {
			m.Blocked = "The file " + d.ref + " is missing."
			continue
		}
		d.CapacityBytes = uint64(st.Size())
	}
	if m.vars != "" {
		m.vars = kvmVars
	}
	return []Machine{m}, nil
}

func (k *kvmFolder) fetch(_ context.Context, ref, _ string, _ func(string)) (virt.ImportSource, error) {
	if ref != kvmVars && (!strings.HasSuffix(ref, ".raw") || !deviceName.MatchString(strings.TrimSuffix(ref, ".raw"))) {
		return virt.ImportSource{}, invalidf("%q is not a disk.", ref)
	}
	p := filepath.Join(k.root, ref)
	if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() {
		return virt.ImportSource{}, invalidf("The file %s is missing.", ref)
	}
	return virt.ImportSource{Path: p, Format: "raw"}, nil
}
