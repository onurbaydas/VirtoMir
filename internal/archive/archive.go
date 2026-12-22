// Package archive reads and writes a machine as one file (docs/machine-archive.md): a tar
// compressed with zstd that holds a manifest, the definition, the firmware's variables, the
// TPM's state and the disks as sparse raw images. It is written and read as a stream, so
// neither side needs room for a second copy, and GNU tar can open it.
package archive

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// The entries, in this order. The manifest comes first so that a few KiB of the file are
// enough to know what is in it.
const (
	ManifestName = "virtomir.json"
	DomainName   = "domain.xml"
	NVRAMName    = "nvram.fd"
	TPMDir       = "tpm/"
	DiskDir      = "disks/"

	Format  = "virtomir-machine"
	Version = 1
	// Ext is what the files are called.
	Ext = ".vm.tar.zst"
)

// Manifest describes the machine.
type Manifest struct {
	Format  string    `json:"format"`
	Version int       `json:"version"`
	Created time.Time `json:"created"`
	Name    string    `json:"name"`
	UUID    string    `json:"uuid"`
	VCPUs   int       `json:"vcpus"`
	// MemoryMiB and the firmware are for people; domain.xml has the last word.
	MemoryMiB uint64 `json:"memoryMiB"`
	Firmware  string `json:"firmware"` // bios or uefi
	TPM       bool   `json:"tpm"`
	Disks     []Disk `json:"disks"`
	// Networks are the libvirt networks and host bridges the adapters use, in order.
	Networks []string `json:"networks"`
	// Live: copied while it ran; Consistency is then frozen (the guest agent paused the file
	// systems) or crash.
	Live        bool     `json:"live"`
	Consistency string   `json:"consistency,omitempty"`
	Notes       []string `json:"notes"` // what does not travel
}

// Disk is one disk of the machine.
type Disk struct {
	Target    string `json:"target"` // vda
	File      string `json:"file"`   // disks/vda.raw
	SizeBytes int64  `json:"sizeBytes"`
	DataBytes int64  `json:"dataBytes"` // without the parts that were never written
}

var targetRE = regexp.MustCompile(`^[a-z]{2,8}$`)

func (m Manifest) check() error {
	if m.Format != Format {
		return errors.New("this is not a VirtoMir machine archive")
	}
	if m.Version != Version {
		return fmt.Errorf("this archive has format version %d; this VirtoMir reads version %d. Update VirtoMir", m.Version, Version)
	}
	seen := map[string]bool{}
	for _, d := range m.Disks {
		if !targetRE.MatchString(d.Target) || d.File != DiskDir+d.Target+".raw" || seen[d.Target] ||
			d.SizeBytes <= 0 || d.SizeBytes%512 != 0 || d.DataBytes < 0 || d.DataBytes > d.SizeBytes {
			return errors.New("the archive's manifest describes an impossible disk")
		}
		seen[d.Target] = true
	}
	return nil
}

// Extent is a part of a disk that holds data.
type Extent struct{ Offset, Length int64 }

// Writer writes an archive.
type Writer struct {
	z  *zstd.Encoder
	tw *tar.Writer
}

// NewWriter starts an archive on w.
func NewWriter(w io.Writer) (*Writer, error) {
	z, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, err
	}
	return &Writer{z: z, tw: tar.NewWriter(z)}, nil
}

// Manifest writes the first entry.
func (w *Writer) Manifest(m Manifest) error {
	m.Format, m.Version = Format, Version
	if err := m.check(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := w.File(ManifestName, b); err != nil {
		return err
	}
	// The receiver can read it now, before the first disk.
	return errors.Join(w.tw.Flush(), w.z.Flush())
}

// File writes a small entry.
func (w *Writer) File(name string, data []byte) error {
	if err := w.tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: time.Unix(0, 0)}); err != nil {
		return err
	}
	_, err := w.tw.Write(data)
	return err
}

// maxExtents keeps the map of a fragmented disk small enough for every tar reader; small
// gaps are written as zeros instead.
const maxExtents = 20000

// Coalesce joins extents over the smallest gaps that leave at most maxExtents.
func Coalesce(in []Extent) []Extent {
	for gap := int64(0); ; gap = max(64<<10, gap*4) {
		out := make([]Extent, 0, min(len(in), maxExtents+1))
		for _, e := range in {
			if e.Length <= 0 {
				continue
			}
			if k := len(out) - 1; k >= 0 && e.Offset-(out[k].Offset+out[k].Length) <= gap {
				out[k].Length = e.Offset + e.Length - out[k].Offset
				continue
			}
			out = append(out, e)
		}
		if len(out) <= maxExtents {
			return out
		}
	}
}

// Disk writes a disk of size bytes from r: a sparse file in the PAX format 1.0 of GNU tar,
// which holds the extents and leaves out the rest. progress gets the bytes of data so far.
func (w *Writer) Disk(name string, size int64, extents []Extent, r io.ReaderAt, progress func(int64)) error {
	if err := w.tw.Flush(); err != nil {
		return err
	}
	extents = Coalesce(extents)
	var data int64
	var m strings.Builder
	for _, e := range extents {
		data += e.Length
	}
	list := extents
	if len(list) == 0 || list[len(list)-1].Offset+list[len(list)-1].Length < size {
		list = append(list[:len(list):len(list)], Extent{size, 0}) // GNU tar marks the end like this
	}
	fmt.Fprintf(&m, "%d\n", len(list))
	for _, e := range list {
		fmt.Fprintf(&m, "%d\n%d\n", e.Offset, e.Length)
	}
	m.WriteString(strings.Repeat("\x00", pad(int64(m.Len()))))
	stored := int64(m.Len()) + data

	base := name[strings.LastIndexByte(name, '/')+1:]
	var pax strings.Builder
	for _, kv := range [][2]string{{"GNU.sparse.major", "1"}, {"GNU.sparse.minor", "0"}, {"GNU.sparse.name", name},
		{"GNU.sparse.realsize", strconv.FormatInt(size, 10)}, {"size", strconv.FormatInt(stored, 10)}} {
		pax.WriteString(paxRecord(kv[0], kv[1]))
	}
	head := string(ustar("PaxHeaders/"+base, 'x', int64(pax.Len()))) + pax.String() + strings.Repeat("\x00", pad(int64(pax.Len())))
	inHeader := stored
	if inHeader >= 1<<33 {
		inHeader = 0 // too long for the old field; readers take the size from the PAX header
	}
	head += string(ustar("GNUSparseFile.0/"+base, '0', inHeader)) + m.String()
	if _, err := io.WriteString(w.z, head); err != nil {
		return err
	}
	buf := make([]byte, 4<<20)
	var done int64
	for _, e := range extents {
		for at := e.Offset; at < e.Offset+e.Length; {
			b := buf[:min(int64(len(buf)), e.Offset+e.Length-at)]
			if n, err := r.ReadAt(b, at); n < len(b) {
				return err
			}
			if _, err := w.z.Write(b); err != nil {
				return err
			}
			at += int64(len(b))
			done += int64(len(b))
			progress(done)
		}
	}
	_, err := w.z.Write(make([]byte, pad(data)))
	return err
}

// Close ends the archive. One that was not closed is refused by Reader.
func (w *Writer) Close() error {
	if err := w.tw.Close(); err != nil {
		return err
	}
	return w.z.Close()
}

// Abort gives up; what was written is no archive.
func (w *Writer) Abort() { w.z.Reset(io.Discard); _ = w.z.Close() }

func pad(n int64) int { return int(-n & 511) }

func paxRecord(k, v string) string {
	n := len(k) + len(v) + 3
	size := n + len(strconv.Itoa(n))
	if len(strconv.Itoa(size)) != len(strconv.Itoa(n)) {
		size = n + len(strconv.Itoa(size))
	}
	return fmt.Sprintf("%d %s=%s\n", size, k, v)
}

func ustar(name string, typ byte, size int64) []byte {
	b := make([]byte, 512)
	copy(b, name)
	copy(b[100:], "0000600\x000000000\x000000000\x00")
	copy(b[124:], fmt.Sprintf("%011o\x00%011o\x00", size, 0))
	copy(b[148:], "        ")
	b[156] = typ
	copy(b[257:], "ustar\x0000")
	sum := 0
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

// Reader reads an archive.
type Reader struct {
	z        *zstd.Decoder
	tr       *tar.Reader
	Manifest Manifest
}

// ErrFormat: not an archive, or a damaged one.
var ErrFormat = errors.New("not a readable machine archive")

func bad(err error) error { return fmt.Errorf("%w: %v", ErrFormat, err) }

// NewReader reads the manifest from r.
func NewReader(r io.Reader) (*Reader, error) {
	// A frame says how much memory it needs; no archive of ours needs more than this.
	z, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(128<<20))
	if err != nil {
		return nil, bad(err)
	}
	a := &Reader{z: z, tr: tar.NewReader(z)}
	name, b, err := a.next()
	if err == nil && name != ManifestName {
		err = errors.New("it does not start with " + ManifestName)
	}
	if err == nil {
		err = json.Unmarshal(b, &a.Manifest)
	}
	if err == nil {
		err = a.Manifest.check()
	}
	if err != nil {
		z.Close()
		return nil, bad(err)
	}
	return a, nil
}

func (a *Reader) next() (string, []byte, error) {
	h, err := a.tr.Next()
	if err != nil {
		return "", nil, err
	}
	if h.Typeflag != tar.TypeReg {
		return "", nil, fmt.Errorf("%s is not a plain file", h.Name)
	}
	if h.Size > 16<<20 {
		return "", nil, fmt.Errorf("%s is too big", h.Name)
	}
	b, err := io.ReadAll(a.tr)
	return h.Name, b, err
}

// Next returns the next entry: a disk of the manifest with disk set and its contents to be
// read from the Reader (holes read as zeros), or a small file with its data. At the end,
// after the whole file was checked, it returns io.EOF.
func (a *Reader) Next() (name string, data []byte, disk *Disk, err error) {
	h, err := a.tr.Next()
	if err == io.EOF {
		// The tar ended. zstd checks its checksum when its frame ends.
		if _, err := io.Copy(io.Discard, a.z); err != nil {
			return "", nil, nil, bad(err)
		}
		return "", nil, nil, io.EOF
	}
	if err != nil {
		return "", nil, nil, bad(err)
	}
	if h.Typeflag != tar.TypeReg {
		return "", nil, nil, bad(fmt.Errorf("%s is not a plain file", h.Name))
	}
	for i, d := range a.Manifest.Disks {
		if d.File == h.Name {
			if h.Size != d.SizeBytes {
				return "", nil, nil, bad(fmt.Errorf("%s has %d bytes, the manifest says %d", h.Name, h.Size, d.SizeBytes))
			}
			return h.Name, nil, &a.Manifest.Disks[i], nil
		}
	}
	if h.Size > 16<<20 {
		return "", nil, nil, bad(fmt.Errorf("%s is too big", h.Name))
	}
	if data, err = io.ReadAll(a.tr); err != nil {
		return "", nil, nil, bad(err)
	}
	return h.Name, data, nil, nil
}

// Read reads the disk Next returned.
func (a *Reader) Read(p []byte) (int, error) {
	n, err := a.tr.Read(p)
	if err != nil && err != io.EOF {
		err = bad(err)
	}
	return n, err
}

// Close frees the decoder.
func (a *Reader) Close() { a.z.Close() }
