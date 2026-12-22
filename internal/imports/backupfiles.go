package imports

// Machines as files: Proxmox VE's backups (.vma, also .zst, .gz), XenServer's and XCP-ng's
// exports (.xva), and folders Hyper-V's "Export" wrote. They lie in a folder like the machines
// of desktop hypervisors, and vmxFolder finds them.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5" //nolint:gosec // the format's own checksum
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// The kinds of file; a folder source finds all of them.
const (
	VMA        = "vma"
	XVA        = "xva"
	HyperVFile = "hyperv-export"
)

// unpacked opens a file that may be compressed.
func unpacked(file string) (io.Reader, func(), error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	b := bufio.NewReaderSize(f, 1<<20)
	head, _ := b.Peek(4)
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(b)
		if err != nil {
			f.Close()
			return nil, nil, invalidf("%s is damaged: %v", filepath.Base(file), err)
		}
		return z, func() { f.Close() }, nil
	case bytes.Equal(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		z, err := zstd.NewReader(b)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		return z, func() { z.Close(); f.Close() }, nil
	}
	return b, func() { f.Close() }, nil
}

// ---- Proxmox VE: the VMA format (pve-qemu, vma_spec.txt) -------------------------------------

type vmaHeader struct {
	uuid  [16]byte
	conf  []string
	sizes map[int]int64 // device → bytes
	names map[int]string
}

const vmaCluster = 64 << 10

func readVMA(r io.Reader) (vmaHeader, error) {
	h := vmaHeader{sizes: map[int]int64{}, names: map[int]string{}}
	bad := func(why string) (vmaHeader, error) { return h, invalidf("The backup is damaged: %s.", why) }
	fixed := make([]byte, 12288)
	if _, err := io.ReadFull(r, fixed); err != nil {
		return bad("it is too short")
	}
	be := binary.BigEndian
	if string(fixed[:4]) != "VMA\x00" || be.Uint32(fixed[4:]) != 1 {
		return bad("it is not a VMA file")
	}
	copy(h.uuid[:], fixed[8:24])
	blobAt, blobSize, size := be.Uint32(fixed[48:]), be.Uint32(fixed[52:]), be.Uint32(fixed[56:])
	if size < 12288 || size > 64<<20 || uint64(blobAt)+uint64(blobSize) > uint64(size) {
		return bad("its header has an impossible size")
	}
	all := append(fixed, make([]byte, size-12288)...)
	if _, err := io.ReadFull(r, all[12288:]); err != nil {
		return bad("it is too short")
	}
	sum := [16]byte(all[32:48])
	clear(all[32:48])
	if md5.Sum(all) != sum { //nolint:gosec // see above
		return bad("the checksum of its header is wrong")
	}
	blob := func(at uint32) []byte { // a little-endian length, then the data
		if at == 0 || uint64(at)+2 > uint64(blobSize) {
			return nil
		}
		b := all[blobAt+at:]
		n := uint32(b[0]) | uint32(b[1])<<8
		if uint64(at)+2+uint64(n) > uint64(blobSize) {
			return nil
		}
		return b[2 : 2+n]
	}
	text := func(at uint32) string { return strings.TrimRight(string(blob(at)), "\x00") }
	for i := range 256 {
		if text(be.Uint32(all[2044+4*i:])) == "qemu-server.conf" {
			h.conf = strings.Split(strings.TrimRight(string(blob(be.Uint32(all[3068+4*i:]))), "\x00"), "\n")
		}
		d := all[4096+32*i:]
		if n := be.Uint64(d[8:]); n > 0 && n < 1<<60 {
			h.sizes[i], h.names[i] = int64(n), strings.TrimPrefix(text(be.Uint32(d)), "drive-")
		}
	}
	if h.conf == nil {
		return bad("it has no configuration of a virtual machine")
	}
	return h, nil
}

// vmaDisk writes one device of the backup to f.
func vmaDisk(r io.Reader, h vmaHeader, dev int, f *os.File, report func(string)) error {
	head := make([]byte, 512)
	buf := make([]byte, vmaCluster)
	be := binary.BigEndian
	size := h.sizes[dev]
	say := progress("From the backup", size, report)
	for {
		if _, err := io.ReadFull(r, head); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return invalidf("The backup ends in the middle.")
		}
		sum := [16]byte(head[24:40])
		clear(head[24:40])
		if string(head[:4]) != "VMAE" || [16]byte(head[8:24]) != h.uuid || md5.Sum(head) != sum { //nolint:gosec // see above
			return invalidf("The backup is damaged in the middle.")
		}
		for i := range 59 {
			info := be.Uint64(head[40+8*i:])
			mask, d, cluster := uint16(info>>48), int(info>>32&0xff), int64(info&0xffffffff)
			if d == 0 {
				continue
			}
			for b := range 16 {
				if mask&(1<<b) == 0 {
					continue
				}
				p := buf[:4096]
				if _, err := io.ReadFull(r, p); err != nil {
					return invalidf("The backup ends in the middle.")
				}
				at := cluster*vmaCluster + int64(b)*4096
				if d != dev || at >= size || allZero(p) {
					continue
				}
				if _, err := f.WriteAt(p[:min(4096, size-at)], at); err != nil {
					return err
				}
				say(at)
			}
		}
	}
}

func (v *vmxFolder) readVMAFile(file string) (Machine, error) {
	r, done, err := unpacked(file)
	if err != nil {
		return Machine{}, err
	}
	defer done()
	h, err := readVMA(r)
	if err != nil {
		return Machine{}, err
	}
	// vzdump-qemu-100-2026_01_31-02_00_00.vma.zst
	id := "0"
	if f := strings.Split(filepath.Base(file), "-"); len(f) > 2 && f[0] == "vzdump" {
		if _, err := strconv.Atoi(f[2]); err == nil {
			id = f[2]
		}
	}
	m := proxmoxMachine("/nodes/backup/qemu-server/"+id+".conf", h.conf, "backup", nil)
	m.Host, m.Blocked = "", ""
	if m.vars != "" { // the volume's name is one of the old host
		m.vars = ""
		for dev, n := range h.names {
			if n == "efidisk0" {
				m.vars = v.plan(rel(v.root, file)+"#vars", 0, "sata", vmaPlan(file, dev)).ref
			}
		}
	}
	disks := m.Disks
	m.Disks = nil
	for _, d := range disks {
		dev := -1
		for i, n := range h.names {
			if n == d.Name {
				dev = i
			}
		}
		if dev < 0 {
			m.Notes = append(m.Notes, "The disk "+d.Name+" is not in the backup (backup=0), so it stays behind.")
			continue
		}
		x := v.plan(rel(v.root, file)+"#"+d.Name, uint64(h.sizes[dev]), d.bus, vmaPlan(file, dev))
		x.Name = d.Name
		m.Disks = append(m.Disks, x)
	}
	return m, nil
}

func vmaPlan(file string, dev int) plan {
	return func(ctx context.Context, dir string, report func(string)) (virt.ImportSource, error) {
		r, done, err := unpacked(file)
		if err != nil {
			return virt.ImportSource{}, err
		}
		defer done()
		h, err := readVMA(cancellable{ctx, r})
		if err != nil {
			return virt.ImportSource{}, err
		}
		return rawPlan(h.sizes[dev], func(ctx context.Context, f *os.File, report func(string)) error {
			return vmaDisk(cancellable{ctx, r}, h, dev, f, report)
		})(ctx, dir, report)
	}
}

type cancellable struct {
	ctx context.Context
	r   io.Reader
}

func (c cancellable) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// ---- XenServer, XCP-ng: XVA ---------------------------------------------------------------

// xvaValue is a value of XML-RPC, as ova.xml has them.
type xvaValue struct {
	Text   string `xml:",chardata"`
	String string `xml:"string"`
	Bool   string `xml:"boolean"`
	Struct *struct {
		Members []struct {
			Name  string   `xml:"name"`
			Value xvaValue `xml:"value"`
		} `xml:"member"`
	} `xml:"struct"`
	Array *struct {
		Values []xvaValue `xml:"data>value"`
	} `xml:"array"`
}

// plain turns it into what encoding/json would have made of the same data.
func (v xvaValue) plain() any {
	switch {
	case v.Struct != nil:
		m := map[string]any{}
		for _, x := range v.Struct.Members {
			m[x.Name] = x.Value.plain()
		}
		return m
	case v.Array != nil:
		l := make([]any, len(v.Array.Values))
		for i, x := range v.Array.Values {
			l[i] = x.plain()
		}
		return l
	case v.Bool != "":
		return v.Bool == "1"
	case v.String != "":
		return v.String
	}
	return strings.TrimSpace(v.Text)
}

func (v *vmxFolder) readXVA(file string) (Machine, error) {
	r, done, err := unpacked(file)
	if err != nil {
		return Machine{}, err
	}
	defer done()
	t := tar.NewReader(r)
	h, err := t.Next()
	if err != nil || path.Base(h.Name) != "ova.xml" || h.Size > 32<<20 {
		return Machine{}, invalidf("%s is not an export of XenServer or XCP-ng.", filepath.Base(file))
	}
	raw, err := io.ReadAll(t)
	if err != nil {
		return Machine{}, invalidf("%s is damaged.", filepath.Base(file))
	}
	return v.xvaMachine(file, raw)
}

func (v *vmxFolder) xvaMachine(file string, raw []byte) (Machine, error) {
	var doc xvaValue
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return Machine{}, invalidf("The description in %s cannot be read: %v", filepath.Base(file), err)
	}
	top, _ := doc.plain().(map[string]any)
	objects, _ := top["objects"].([]any)
	vms, vbds, vdis, vifs, nets := map[string]xapiVM{}, map[string]xapiVBD{}, map[string]xapiVDI{}, map[string]xapiVIF{}, map[string]xapiNamed{}
	for _, o := range objects {
		m, _ := o.(map[string]any)
		class, _ := m["class"].(string)
		id, _ := m["id"].(string)
		var err error
		switch class {
		case "VM":
			err = remarshal(m["snapshot"], vms, id)
		case "VBD":
			err = remarshal(m["snapshot"], vbds, id)
		case "VDI":
			err = remarshal(m["snapshot"], vdis, id)
		case "VIF":
			err = remarshal(m["snapshot"], vifs, id)
		case "network":
			err = remarshal(m["snapshot"], nets, id)
		}
		if err != nil {
			return Machine{}, invalidf("The description in %s cannot be read: %v", filepath.Base(file), err)
		}
	}
	for id, m := range vms { // an exported template or snapshot is a machine like another
		m.Template, m.Snapshot, m.Power = false, false, "Halted"
		vms[id] = m
	}
	ms := xapiMachines(vms, vbds, vdis, vifs, nets)
	if len(ms) == 0 {
		return Machine{}, invalidf("%s describes no machine.", filepath.Base(file))
	}
	m := ms[0]
	if len(ms) > 1 {
		m.Notes = append(m.Notes, "The file holds several machines (its snapshots); this is the first.")
	}
	for i, d := range m.Disks {
		x := v.plan(rel(v.root, file)+"#"+d.ref, d.CapacityBytes, d.bus, xvaPlan(file, d.ref, int64(d.CapacityBytes)))
		x.Name = d.Name
		m.Disks[i] = x
	}
	return m, nil
}

// remarshal puts a plain value into a map of the types the XAPI answers are read with.
func remarshal[T any](from any, into map[string]T, id string) error {
	var t T
	raw, err := json.Marshal(from)
	if err == nil {
		err = decodeJSON(raw, &t)
	}
	into[id] = t
	return err
}

// xvaPlan puts the disk's chunks, "Ref:12/00000000" and so on, 1 MiB each, back together.
// Empty ones are missing.
func xvaPlan(file, ref string, size int64) plan {
	return rawPlan(size, func(ctx context.Context, f *os.File, report func(string)) error {
		r, done, err := unpacked(file)
		if err != nil {
			return err
		}
		defer done()
		t := tar.NewReader(cancellable{ctx, r})
		buf := make([]byte, 1<<20)
		say := progress("From the export", size, report)
		found := false
		for {
			h, err := t.Next()
			if errors.Is(err, io.EOF) {
				if !found {
					return invalidf("The file does not hold the disk's contents.")
				}
				return nil
			}
			if err != nil {
				return invalidf("The export is damaged or ends early: %v", err)
			}
			d, chunk, ok := strings.Cut(strings.TrimPrefix(h.Name, "./"), "/")
			n, err := strconv.ParseInt(chunk, 10, 64)
			if !ok || d != ref || err != nil { // also the checksums, "00000000.xxhash"
				continue
			}
			found = true
			if h.Size > int64(len(buf)) || n < 0 || n > size>>20 {
				return invalidf("The export has a chunk of an unknown size.")
			}
			b := buf[:h.Size]
			if _, err := io.ReadFull(t, b); err != nil {
				return invalidf("The export ends early.")
			}
			if at := n << 20; at < size && !allZero(b) {
				if _, err := f.WriteAt(b[:min(h.Size, size-at)], at); err != nil {
					return err
				}
			}
			say(n << 20)
		}
	})
}

// ---- Hyper-V: a folder its "Export" wrote -------------------------------------------------

// readHyperVExport takes the folder <name> with "Virtual Machines/<id>.vmcx" and "Virtual Hard
// Disks". The .vmcx is Microsoft's own binary format; the disks say what matters most, and the
// rest is set to usual values and said.
func (v *vmxFolder) readHyperVExport(dir string) (Machine, error) {
	conf := ""
	for _, ext := range []string{"vmcx", "xml"} {
		if fs, _ := filepath.Glob(filepath.Join(glob(dir), "Virtual Machines", "*."+ext)); len(fs) > 0 {
			conf = fs[0]
			break
		}
	}
	disks, _ := filepath.Glob(filepath.Join(glob(dir), "Virtual Hard Disks", "*"))
	if conf == "" || len(disks) == 0 {
		return Machine{}, invalidf("%s is not an export of Hyper-V.", filepath.Base(dir))
	}
	m := Machine{Name: filepath.Base(dir), State: "off", VCPUs: 2, MemoryMiB: 4096,
		Notes: []string{"Hyper-V keeps processors, memory and adapters in a format of its own: it gets 2 processors, 4 GiB and one adapter. Change them before the first start."},
		NICs:  []NIC{{Network: "Hyper-V"}}}
	slices.Sort(disks)
	for _, p := range disks {
		format := map[string]string{".vhdx": "vhdx", ".vhd": "vpc"}[strings.ToLower(filepath.Ext(p))]
		if strings.EqualFold(filepath.Ext(p), ".avhdx") || strings.EqualFold(filepath.Ext(p), ".avhd") {
			m.Blocked = "It was exported with checkpoints: delete them in Hyper-V Manager and export it again."
		}
		if format == "" || inside(p, dir) != nil {
			continue
		}
		size, gpt, err := vhdInfo(p, format)
		if err != nil {
			return Machine{}, err
		}
		if len(m.Disks) == 0 {
			m.UEFI = gpt && format == "vhdx"
		}
		d := v.plan(rel(v.root, p), size, "sata", filePlan(p, dir, format))
		d.Name = filepath.Base(p)
		m.Disks = append(m.Disks, d)
	}
	if len(m.Disks) > 1 {
		m.Notes = append(m.Notes, "It boots from "+m.Disks[0].Name+", the first by name; change the order in its settings if that is wrong.")
	}
	return m, nil
}

// vhdInfo gives the disk's size, and whether the partition table is a GPT.
func vhdInfo(file, format string) (uint64, bool, error) {
	out, err := run(context.Background(), "", "qemu-img", "info", "-U", "--output=json", "-f", format, file)
	if err != nil {
		return 0, false, err
	}
	var info struct {
		Size uint64 `json:"virtual-size"`
	}
	if err := decodeJSON(out, &info); err != nil {
		return 0, false, err
	}
	tmp, err := os.MkdirTemp("", "virtomir-vhd-")
	if err != nil {
		return 0, false, err
	}
	defer os.RemoveAll(tmp)
	head := filepath.Join(tmp, "head")
	if _, err := run(context.Background(), "", "qemu-img", "dd", "-U", "-f", format, "-O", "raw", "bs=512", "count=2", "if="+file, "of="+head); err != nil {
		return 0, false, err
	}
	b, err := os.ReadFile(head)
	return info.Size, len(b) >= 520 && string(b[512:520]) == "EFI PART", err
}

// backupAt reads p when it is one of these.
func (v *vmxFolder) backupAt(p string, dir bool) (Machine, bool, error) {
	name := strings.ToLower(filepath.Base(p))
	switch {
	case dir:
		if st, err := os.Stat(filepath.Join(p, "Virtual Machines")); err != nil || !st.IsDir() {
			return Machine{}, false, nil
		}
		m, err := v.readHyperVExport(p)
		return m, true, err
	case strings.HasSuffix(name, ".vma.lzo"):
		return Machine{Name: filepath.Base(p), State: "off", Blocked: "It is compressed with LZO: unpack it first (lzop -d)."}, true, nil
	case strings.HasSuffix(name, ".vma"), strings.HasSuffix(name, ".vma.zst"), strings.HasSuffix(name, ".vma.gz"):
		m, err := v.readVMAFile(p)
		return broken(p, m, err), true, nil
	case strings.HasSuffix(name, ".xva"), strings.HasSuffix(name, ".xva.gz"), strings.HasSuffix(name, ".xva.zst"):
		m, err := v.readXVA(p)
		return broken(p, m, err), true, nil
	}
	return Machine{}, false, nil
}

// broken shows a file that cannot be read instead of leaving it out without a word.
func broken(p string, m Machine, err error) Machine {
	if err != nil {
		return Machine{Name: filepath.Base(p), State: "off", Blocked: fmt.Sprint(err)}
	}
	return m
}
