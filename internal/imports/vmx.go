package imports

// VMware Workstation, Fusion and Player keep a machine in a folder: a .vmx with its settings and
// .vmdk disks, often split into files of 2 GB, with a chain of them after a snapshot. qemu-img
// reads all of that; what the files refer to is checked first, because a descriptor could name
// any file of this host.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// vmxFolder is a folder with machines of desktop hypervisors; desktop.go has the other ones.
type vmxFolder struct {
	root  string
	plans map[string]plan
}

func (v *vmxFolder) close() {}

func openVMX(dir string) (source, error) {
	if !strings.HasPrefix(dir, "/") {
		return nil, invalidf("Give the full path of the folder on this host, like /srv/vmware.")
	}
	root, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return nil, invalidf("This host has no folder %s.", dir)
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, invalidf("%s is not a folder.", dir)
	}
	return &vmxFolder{root: root}, nil
}

func (v *vmxFolder) list(ctx context.Context) ([]Machine, error) {
	var ms []Machine
	seen := 0
	err := filepath.WalkDir(v.root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if seen++; seen > 100000 {
			return invalidf("%s holds too many files; choose the folder with the machines.", v.root)
		}
		if err != nil {
			return nil // a folder that cannot be read hides nothing else
		}
		rel, _ := filepath.Rel(v.root, p)
		if m, bundle, err := v.machineAt(p, d); err == nil {
			m.ID = rel
			ms = append(ms, m)
			if bundle {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if strings.Count(rel, "/") >= 4 {
				return fs.SkipDir
			}
			return nil
		}
		return nil
	})
	return ms, err
}

var vmxDisk = regexp.MustCompile(`^(scsi|sata|ide|nvme)(\d+):(\d+)\.filename$`)

func readVMX(path string) (Machine, error) {
	data, err := readSmall(path, 1<<20)
	if err != nil {
		return Machine{}, err
	}
	c := map[string]string{}
	for sc := bufio.NewScanner(bytes.NewReader(data)); sc.Scan(); {
		if k, val, ok := strings.Cut(sc.Text(), "="); ok {
			c[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(val), `"`)
		}
	}
	dir := filepath.Dir(path)
	yes := func(k string) bool { return strings.EqualFold(c[k], "TRUE") }
	m := Machine{Name: c["displayname"], State: "off", VCPUs: 1, MemoryMiB: 1024, UEFI: strings.EqualFold(c["firmware"], "efi")}
	if m.Name == "" {
		m.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if n, err := strconv.Atoi(c["numvcpus"]); err == nil && n > 0 {
		m.VCPUs = n
	}
	if n, err := strconv.ParseUint(c["memsize"], 10, 64); err == nil && n > 0 {
		m.MemoryMiB = n
	}
	m.SecureBoot = m.UEFI && yes("uefi.secureboot.enabled")
	m.TPM = yes("vtpm.present") || yes("managedvm.autoaddvtpm")
	if os := strings.ToLower(c["guestos"]); strings.HasPrefix(os, "win") {
		m.OS = "windows"
	} else if os != "" && !strings.HasPrefix(os, "other") && !strings.HasPrefix(os, "darwin") && !strings.HasPrefix(os, "freebsd") || strings.HasPrefix(os, "other") && strings.Contains(os, "linux") {
		m.OS = "linux"
	}
	if locks, _ := filepath.Glob(filepath.Join(glob(dir), "*.vmx.lck")); len(locks) > 0 {
		m.State = "running"
	}
	if s := c["checkpoint.vmstate"]; s != "" {
		m.State = "other"
		m.Blocked = "It is suspended: resume it and shut it down first."
	}
	if c["encryption.keysafe"] != "" {
		m.Blocked = "It is encrypted: remove the encryption in VMware first."
	}
	type dev struct {
		Disk
		order string
	}
	var disks []dev
	for k, file := range c {
		g := vmxDisk.FindStringSubmatch(k)
		if g == nil || !yes(strings.TrimSuffix(k, ".filename")+".present") && c[strings.TrimSuffix(k, ".filename")+".present"] != "" || strings.HasPrefix(strings.ToLower(c[strings.TrimSuffix(k, ".filename")+".devicetype"]), "cdrom") || !strings.EqualFold(filepath.Ext(file), ".vmdk") {
			continue
		}
		name := g[1] + g[2] + ":" + g[3]
		d := dev{Disk{Name: name, ref: filepath.Join(dir, filepath.FromSlash(file)), bus: "sata"}, g[1] + strings.Repeat("0", max(0, 3-len(g[2]))) + g[2] + strings.Repeat("0", max(0, 3-len(g[3]))) + g[3]}
		size, err := checkVMDK(d.ref, dir, 0)
		if filepath.IsAbs(file) || err != nil {
			m.Blocked = "The disk " + name + " (" + file + ") cannot be used"
			if err != nil {
				m.Blocked += ": " + err.Error()
			} else {
				m.Blocked += ": it is outside the machine's folder."
			}
		}
		d.CapacityBytes = size
		disks = append(disks, d)
	}
	slices.SortFunc(disks, func(a, b dev) int { return strings.Compare(a.order, b.order) })
	for _, d := range disks {
		m.Disks = append(m.Disks, d.Disk)
	}
	for i := range 10 {
		p := "ethernet" + strconv.Itoa(i)
		if !yes(p + ".present") {
			continue
		}
		n := NIC{Network: c[p+".vnet"], MAC: macFrom(c[p+".address"])}
		if n.Network == "" {
			n.Network = c[p+".connectiontype"]
		}
		if n.Network == "" {
			n.Network = "bridged"
		}
		if n.MAC == "" {
			n.MAC = macFrom(c[p+".generatedaddress"])
		}
		m.NICs = append(m.NICs, n)
	}
	if m.TPM {
		m.Notes = append(m.Notes, tpmNote)
	}
	if m.OS != "windows" {
		if m.UEFI {
			m.Notes = append(m.Notes, "Its UEFI boot entries stay behind. If it does not find its system, pick the boot file once in the firmware's menu.")
		}
		m.Notes = append(m.Notes, initramfsNote)
	}
	return m, nil
}

// glob quotes a folder's name for filepath.Glob.
func glob(dir string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(dir)
}

func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

var vmdkExtent = regexp.MustCompile(`(?m)^[ \t]*(RW|RDONLY|NOACCESS)\s+(\d+)\s+(\S+)(?:\s+"([^"]*)")?`)
var vmdkParent = regexp.MustCompile(`(?m)^[ \t]*parentFileNameHint\s*=\s*"([^"]*)"`)

// checkVMDK follows a disk to its extents and parents and refuses all that lead out of the
// folder. It returns the size the machine sees.
func checkVMDK(path, dir string, depth int) (uint64, error) {
	if depth > 40 {
		return 0, invalidf("the chain of snapshots does not end.")
	}
	if err := inside(path, dir); err != nil {
		return 0, err
	}
	text, embedded, err := vmdkDescriptor(path)
	if err != nil {
		return 0, err
	}
	extents := vmdkExtent.FindAllStringSubmatch(text, -1)
	if len(extents) == 0 {
		return 0, invalidf("%s does not say what it consists of.", filepath.Base(path))
	}
	var sectors uint64
	for _, e := range extents {
		n, err := strconv.ParseUint(e[2], 10, 62)
		if err != nil {
			return 0, err
		}
		sectors += n
		switch {
		case e[3] == "ZERO":
		case e[3] != "SPARSE" && e[3] != "FLAT" && e[3] != "VMFS" && e[3] != "VMFSSPARSE" && e[3] != "SESPARSE":
			return 0, invalidf("%s uses a whole disk or partition of the old computer.", filepath.Base(path))
		case embedded: // its one extent is the file itself, under whatever name it had
			if len(extents) != 1 {
				return 0, invalidf("%s refers to more files than itself.", filepath.Base(path))
			}
		default:
			file := filepath.Join(filepath.Dir(path), filepath.FromSlash(e[4]))
			if e[4] == "" || filepath.IsAbs(e[4]) {
				return 0, invalidf("%s refers to %q.", filepath.Base(path), e[4])
			}
			if err := inside(file, dir); err != nil {
				return 0, err
			}
		}
	}
	if p := vmdkParent.FindStringSubmatch(text); p != nil {
		if filepath.IsAbs(p[1]) || strings.Contains(p[1], ":") {
			return 0, invalidf("%s builds on %s, outside the folder. Make a full clone in VMware first.", filepath.Base(path), p[1])
		}
		if _, err := checkVMDK(filepath.Join(filepath.Dir(path), filepath.FromSlash(p[1])), dir, depth+1); err != nil {
			return 0, err
		}
	}
	return sectors * 512, nil
}

// inside takes only plain files that really are in the folder, also behind links.
func inside(path, dir string) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return invalidf("%s is missing.", filepath.Base(path))
	}
	rel, err := filepath.Rel(dir, real)
	if err != nil || !filepath.IsLocal(rel) {
		return invalidf("%s is outside the machine's folder.", filepath.Base(path))
	}
	if st, err := os.Stat(real); err != nil || !st.Mode().IsRegular() {
		return invalidf("%s is not a file.", filepath.Base(path))
	}
	return nil
}

// vmdkDescriptor reads the text of a disk: a file of its own, or in a sparse extent.
func vmdkDescriptor(path string) (text string, embedded bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	head := make([]byte, 64)
	n, _ := io.ReadFull(f, head)
	if n == 64 && string(head[:4]) == "KDMV" {
		at, size := binary.LittleEndian.Uint64(head[28:]), binary.LittleEndian.Uint64(head[36:])
		// Without a capacity of its own it is only a descriptor in disguise, and qemu would open
		// what that names.
		if binary.LittleEndian.Uint64(head[12:]) == 0 {
			return "", false, invalidf("%s is not a VMDK this version reads.", filepath.Base(path))
		}
		if at == 0 || size == 0 || size > 2048 || at > 1<<30 {
			return "", false, invalidf("%s is one part of a split disk.", filepath.Base(path))
		}
		b := make([]byte, size*512)
		if _, err := f.ReadAt(b, int64(at*512)); err != nil {
			return "", false, err
		}
		return string(bytes.TrimRight(b, "\x00")), true, nil
	}
	if !bytes.HasPrefix(head[:n], []byte("# Disk DescriptorFile")) {
		return "", false, invalidf("%s is not a VMDK this version reads.", filepath.Base(path))
	}
	b, err := readSmall(path, 1<<20)
	return string(b), false, err
}

// checkOpened asks qemu-img which files it would open for the disk, the parents and extents of
// all of them included, and takes only those of the folder.
func checkOpened(ctx context.Context, path, dir string) error {
	out, err := run(ctx, "", "qemu-img", "info", "--output=json", "--backing-chain", "-U", "-f", "vmdk", path)
	if err != nil {
		return err
	}
	var chain []struct {
		Filename string `json:"filename"`
		Format   string `json:"format"`
		Specific struct {
			Data struct {
				Extents []struct {
					Filename string `json:"filename"`
				} `json:"extents"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(out, &chain); err != nil || len(chain) == 0 {
		return sourcef("qemu-img's answer about %s cannot be read.", filepath.Base(path))
	}
	for _, img := range chain {
		if img.Format != "vmdk" {
			return invalidf("%s is not a VMDK, although the disk builds on it.", filepath.Base(img.Filename))
		}
		files := []string{img.Filename}
		for _, x := range img.Specific.Data.Extents {
			files = append(files, x.Filename)
		}
		for _, f := range files {
			if err := inside(f, dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func (v *vmxFolder) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	if p := v.plans[ref]; p != nil {
		return p(ctx, dir, report)
	}
	// Again, right before it is read: ref comes from the list a moment ago.
	if _, err := checkVMDK(ref, filepath.Dir(ref), 0); err != nil {
		return virt.ImportSource{}, err
	}
	if err := checkOpened(ctx, ref, filepath.Dir(ref)); err != nil {
		return virt.ImportSource{}, err
	}
	return virt.ImportSource{Path: ref, Format: "vmdk", Chained: true}, nil
}
