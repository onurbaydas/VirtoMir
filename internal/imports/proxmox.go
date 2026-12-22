package imports

// Proxmox VE: the configurations in /etc/pve, and the disks as Proxmox' own storage layer finds
// them, whatever they are on (LVM-thin, ZFS, Ceph, files, linked clones). qemu-nbd on the node
// opens one read-only on a UNIX socket, and SSH brings that socket here.

import (
	"bytes"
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type proxmox struct {
	ssh func(command string, extra ...string) []string
	run runner
}

func (p *proxmox) close() {}

// The node's name, which machines run, and every configuration of the cluster.
const proxmoxList = `[ -d /etc/pve/qemu-server ] || { echo "This is not a Proxmox VE node (no /etc/pve/qemu-server)." >&2; exit 1; }
echo "=node $(basename "$(readlink /etc/pve/local)")"
qm list | awk 'NR>1 {print "=state " $1 " " ($0 ~ / stopped /)}'
for f in /etc/pve/nodes/*/qemu-server/*.conf; do [ -e "$f" ] && echo "=conf $f" && cat "$f" && echo; done`

func (p *proxmox) list(ctx context.Context) ([]Machine, error) {
	cmd := p.ssh(proxmoxList)
	out, err := p.run(ctx, "", cmd[0], cmd[1:]...)
	if err != nil {
		return nil, err
	}
	return parseProxmox(string(out)), nil
}

func parseProxmox(out string) []Machine {
	node := ""
	stopped := map[string]bool{}
	var ms []Machine
	var conf []string
	path := ""
	flush := func() {
		if path != "" {
			ms = append(ms, proxmoxMachine(path, conf, node, stopped))
		}
		path, conf = "", nil
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "=node "):
			node = strings.TrimPrefix(line, "=node ")
		case strings.HasPrefix(line, "=state "):
			f := strings.Fields(line)
			stopped[f[1]] = len(f) > 2 && f[2] == "1"
		case strings.HasPrefix(line, "=conf "):
			flush()
			path = strings.TrimPrefix(line, "=conf ")
		default:
			conf = append(conf, line)
		}
	}
	flush()
	return ms
}

var (
	proxmoxDisk = regexp.MustCompile(`^(scsi|virtio|sata|ide)(\d+)$`)
	proxmoxNIC  = regexp.MustCompile(`^net\d+$`)
	proxmoxVol  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*:[A-Za-z0-9_][A-Za-z0-9_./+-]*$`)
)

func proxmoxMachine(path string, lines []string, local string, stopped map[string]bool) Machine {
	id := strings.TrimSuffix(filepath.Base(path), ".conf")
	host := filepath.Base(filepath.Dir(filepath.Dir(path)))
	m := Machine{ID: id, Name: "vm-" + id, State: "off", Host: host, OS: "linux", VCPUs: 1, MemoryMiB: 512}
	conf := map[string]string{}
	var keys []string
	for _, l := range lines {
		if strings.HasPrefix(l, "[") {
			break // snapshots and pending changes follow
		}
		if k, v, ok := strings.Cut(l, ": "); ok && !strings.HasPrefix(l, "#") {
			conf[k] = strings.TrimSpace(v)
			keys = append(keys, k)
		}
	}
	number := func(k string, def int) int {
		if n, err := strconv.Atoi(conf[k]); err == nil && n > 0 {
			return n
		}
		return def
	}
	if conf["name"] != "" {
		m.Name = conf["name"]
	}
	if strings.HasPrefix(conf["ostype"], "w") {
		m.OS = "windows"
	} else if conf["ostype"] == "" || conf["ostype"] == "other" || conf["ostype"] == "solaris" {
		m.OS = ""
	}
	m.VCPUs = number("cores", 1) * number("sockets", 1)
	// memory: 2048, or current=2048 since 8.1
	mem, _, _ := strings.Cut(strings.TrimPrefix(conf["memory"], "current="), ",")
	if n, err := strconv.ParseUint(mem, 10, 64); err == nil {
		m.MemoryMiB = n
	}
	m.UEFI = conf["bios"] == "ovmf"
	m.TPM = strings.Contains(conf["tpmstate0"], "version=v2.0")
	if efi, opts := volume(conf["efidisk0"]); m.UEFI && proxmoxVol.MatchString(efi) {
		m.SecureBoot = opts["pre-enrolled-keys"] == "1"
		if opts["efitype"] == "4m" {
			m.vars = efi
		}
	}
	if m.UEFI && m.vars == "" {
		m.Notes = append(m.Notes, "Its UEFI boot entries stay behind. If it does not find its system, pick the boot file once in the firmware's menu.")
	}
	if m.TPM {
		m.Notes = append(m.Notes, tpmNote)
	}
	if host != local {
		m.Blocked = fmt.Sprintf("It is on node %s: connect to that one.", host)
	} else if done, known := stopped[id]; known && !done {
		m.State = "running"
	}

	slices.Sort(keys)
	boot := conf["boot"]
	rank := func(k string) int {
		if _, order, ok := strings.Cut(boot, "order="); ok {
			if i := slices.Index(strings.Split(order, ";"), k); i >= 0 {
				return i
			}
		} else if k == conf["bootdisk"] {
			return 0
		}
		return 1000
	}
	for _, k := range keys {
		v := conf[k]
		switch {
		case proxmoxDisk.MatchString(k):
			vol, opts := volume(v)
			if opts["media"] == "cdrom" || vol == "none" {
				continue
			}
			if !proxmoxVol.MatchString(vol) {
				m.Blocked = fmt.Sprintf("%s is a device of the node itself (%s), which cannot be copied from here: detach it first.", k, vol)
				continue
			}
			bus := proxmoxDisk.FindStringSubmatch(k)[1]
			// The guest has a driver for the controller it runs on.
			switch {
			case bus == "ide", bus == "scsi" && !strings.HasPrefix(conf["scsihw"], "virtio-scsi"):
				bus = "sata"
			}
			m.Disks = append(m.Disks, Disk{Name: k, CapacityBytes: proxmoxSize(opts["size"]), ref: vol, bus: bus})
		case proxmoxNIC.MatchString(k):
			model, opts := volume(v)
			model, mac, _ := strings.Cut(model, "=")
			n := NIC{Network: opts["bridge"], MAC: strings.ToLower(mac), virtio: model == "virtio"}
			if n.Network == "" {
				n.Network = "NAT"
			}
			if opts["tag"] != "" {
				n.Network += " (VLAN " + opts["tag"] + ")"
			}
			m.NICs = append(m.NICs, n)
		case strings.HasPrefix(k, "hostpci"), strings.HasPrefix(k, "usb") && strings.HasPrefix(v, "host="):
			m.Notes = append(m.Notes, "The passed-through device "+k+" stays behind; give it one of this host's.")
		case k == "args":
			m.Notes = append(m.Notes, "Its extra QEMU arguments stay behind.")
		case strings.HasPrefix(k, "ipconfig"):
			// The cloud-init drive is not copied; what it set up is on the disk already.
		}
	}
	slices.SortStableFunc(m.Disks, func(a, b Disk) int { return rank(a.Name) - rank(b.Name) })
	return m
}

const tpmNote = "Its TPM starts empty here: have BitLocker's recovery key at hand."

// volume splits "local-lvm:vm-100-disk-0,size=32G" into the volume and its options.
func volume(v string) (string, map[string]string) {
	parts := strings.Split(v, ",")
	opts := map[string]string{}
	for _, p := range parts[1:] {
		k, val, _ := strings.Cut(p, "=")
		opts[k] = val
	}
	return strings.TrimPrefix(strings.TrimPrefix(parts[0], "file="), "volume="), opts
}

func proxmoxSize(s string) uint64 {
	if s == "" {
		return 0
	}
	shift := map[byte]uint{'K': 10, 'M': 20, 'G': 30, 'T': 40}[s[len(s)-1]]
	n, err := strconv.ParseFloat(strings.TrimRight(s, "KMGT"), 64)
	if err != nil || n < 0 {
		return 0
	}
	return uint64(n * float64(uint64(1)<<shift))
}

// proxmoxServe asks Proxmox where the volume is (and makes it available: a stopped machine's
// logical volume is not), and serves it until this end closes.
func proxmoxServe(vol, dir string) string {
	return `set -e
out=$(perl -MPVE::Storage -e 'my $v = shift; my $c = PVE::Storage::config(); PVE::Storage::activate_volumes($c, [$v]); my $f = (PVE::Storage::parse_volname($c, $v))[6] || "raw"; my $p = PVE::Storage::path($c, $v); print "$f\n$p\n"' '` + vol + `')
` + nbdServe(`"$(printf '%s\n' "$out" | sed -n 1p)"`, `"$(printf '%s\n' "$out" | sed -n 2p)"`, dir)
}

// nbdServe runs qemu-nbd until its standard input ends; format and file are shell words.
// It listens before it opens the file, so qemu-img tries that first.
func nbdServe(format, file, dir string) string {
	return `qemu-img info -U -f ` + format + ` ` + file + ` >/dev/null
mkdir -m 700 ` + dir + `
p=
trap '[ -z "$p" ] || kill $p 2>/dev/null || :; rm -rf ` + dir + `' EXIT
qemu-nbd -r -t -e 8 -f ` + format + ` -k ` + dir + `/s ` + file + ` </dev/null &
p=$!
while [ ! -S ` + dir + `/s ]; do kill -0 $p 2>/dev/null || exit 1; sleep 0.1; done
echo ready
cat >/dev/null`
}

func (p *proxmox) fetch(ctx context.Context, ref, _ string, _ func(string)) (virt.ImportSource, error) {
	if !proxmoxVol.MatchString(ref) {
		return virt.ImportSource{}, invalidf("%q is not a volume.", ref)
	}
	return nbdOverSSH(ctx, p.ssh, func(dir string) string { return proxmoxServe(ref, dir) })
}

// nbdOverSSH starts the server at the other end and hands its socket on as one of this host.
func nbdOverSSH(ctx context.Context, ssh func(string, ...string) []string, serve func(dir string) string) (virt.ImportSource, error) {
	// Not in the pool: a socket's path has at most 107 characters.
	local, err := os.MkdirTemp("", "virtomir-nbd-")
	if err != nil {
		return virt.ImportSource{}, err
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	remote := "/run/virtomir-" + hex.EncodeToString(id)
	sock := filepath.Join(local, "s")
	args := ssh(serve(remote), "-o", "ExitOnForwardFailure=yes", "-o", "ControlPath=none", "-L", sock+":"+remote+"/s")
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return virt.ImportSource{}, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return virt.ImportSource{}, err
	}
	if err := cmd.Start(); err != nil {
		return virt.ImportSource{}, err
	}
	var once sync.Once
	done := func() {
		once.Do(func() {
			_ = in.Close() // ends cat at the other end, and with it qemu-nbd
			exited := make(chan struct{})
			go func() { _ = cmd.Wait(); close(exited) }()
			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
			_ = os.RemoveAll(local)
		})
	}
	ready := make([]byte, 6)
	if _, err := io.ReadFull(out, ready); err != nil || string(ready) != "ready\n" {
		done()
		if ctx.Err() != nil {
			return virt.ImportSource{}, ctx.Err()
		}
		return virt.ImportSource{}, sourcef("The disk cannot be opened: %s", explain(stderr.String(), err))
	}
	return virt.ImportSource{Path: "nbd+unix:///?socket=" + sock, Format: "raw", Done: done}, nil
}
