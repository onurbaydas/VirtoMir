package imports

// Disks of VirtualBox and Parallels with snapshots: a chain of files, each with the blocks
// written since. qemu-img reads neither chain, so the layers are put together here.

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// layer is one file of a chain.
type layer struct {
	f     *os.File
	size  int64 // what the machine sees
	block int64
	// at says where block i is in the file.
	at func(i int64) (offset int64, kind blockKind)
}

type blockKind int

const (
	absent blockKind = iota // the layer below has it
	zeroes
	stored
)

const maxDisk = 1 << 46 // 64 TiB

// openVDI reads a VirtualBox disk: a header, a map with one number per block, the blocks.
func openVDI(path string) (*layer, vdiHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, vdiHeader{}, err
	}
	l, h, err := readVDI(f)
	if err != nil {
		f.Close()
		return nil, h, err
	}
	return l, h, nil
}

type vdiHeader struct {
	kind         uint32 // 1 dynamic, 2 fixed, 4 differencing
	uuid, parent string
}

func readVDI(f *os.File) (*layer, vdiHeader, error) {
	name := filepath.Base(f.Name())
	b := make([]byte, 0x1c8)
	if _, err := f.ReadAt(b, 0); err != nil || binary.LittleEndian.Uint32(b[0x40:]) != 0xbeda107f {
		return nil, vdiHeader{}, invalidf("%s is not a VDI file.", name)
	}
	u32 := func(at int) int64 { return int64(binary.LittleEndian.Uint32(b[at:])) }
	h := vdiHeader{kind: uint32(u32(0x4c)), uuid: vdiUUID(b[0x188:]), parent: vdiUUID(b[0x1b8:])}
	size, block, extra, blocks := int64(binary.LittleEndian.Uint64(b[0x170:])), u32(0x178), u32(0x17c), u32(0x180)
	mapAt, dataAt := u32(0x154), u32(0x158)
	if b[0x46] != 1 || b[0x47] != 0 || h.kind != 1 && h.kind != 2 && h.kind != 4 || size <= 0 || size > maxDisk || block < 4096 || block > 1<<26 || block%512 != 0 || extra != 0 || blocks != (size+block-1)/block {
		return nil, h, invalidf("%s is a VDI of a kind VirtoMir does not read.", name)
	}
	raw := make([]byte, blocks*4)
	if _, err := f.ReadAt(raw, mapAt); err != nil {
		return nil, h, invalidf("%s is cut off.", name)
	}
	return &layer{f: f, size: size, block: block, at: func(i int64) (int64, blockKind) {
		switch n := binary.LittleEndian.Uint32(raw[i*4:]); n {
		case 0xffffffff:
			return 0, absent
		case 0xfffffffe:
			return 0, zeroes
		default:
			return dataAt + int64(n)*block, stored
		}
	}}, h, nil
}

// vdiUUID is how VirtualBox writes the 16 bytes: the first three groups little endian.
func vdiUUID(b []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]), b[8:10], b[10:16])
}

// openHDS reads one file of a Parallels disk: expanding with a map of clusters, or plain.
func openHDS(path string, plain bool, sectors int64) (*layer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	l, err := readHDS(f, plain, sectors)
	if err != nil {
		f.Close()
	}
	return l, err
}

func readHDS(f *os.File, plain bool, sectors int64) (*layer, error) {
	name := filepath.Base(f.Name())
	if sectors <= 0 || sectors > maxDisk/512 {
		return nil, invalidf("%s has no size.", name)
	}
	if plain {
		return &layer{f: f, size: sectors * 512, block: 1 << 20, at: func(i int64) (int64, blockKind) { return i << 20, stored }}, nil
	}
	b := make([]byte, 64)
	if _, err := f.ReadAt(b, 0); err != nil {
		return nil, invalidf("%s is cut off.", name)
	}
	cluster := int64(binary.LittleEndian.Uint32(b[28:])) * 512
	entries := int64(binary.LittleEndian.Uint32(b[32:]))
	unit := int64(512)
	switch string(b[:16]) {
	case "WithoutFreeSpace":
	case "WithouFreSpacExt":
		unit = cluster
	default:
		return nil, invalidf("%s is not a Parallels disk.", name)
	}
	if binary.LittleEndian.Uint32(b[16:]) != 2 || cluster < 512 || cluster > 1<<26 || entries < (sectors*512+cluster-1)/cluster || entries > 1<<27 {
		return nil, invalidf("%s is a Parallels disk of a kind VirtoMir does not read.", name)
	}
	raw := make([]byte, entries*4)
	if _, err := f.ReadAt(raw, 64); err != nil {
		return nil, invalidf("%s is cut off.", name)
	}
	return &layer{f: f, size: sectors * 512, block: cluster, at: func(i int64) (int64, blockKind) {
		n := binary.LittleEndian.Uint32(raw[i*4:])
		if n == 0 {
			return 0, absent
		}
		return int64(n) * unit, stored
	}}, nil
}

// flatten writes what the chain shows, the newest layer first, to a sparse file at offset base.
func flatten(ctx context.Context, chain []*layer, out *os.File, base int64, report func(string)) error {
	size, step := chain[0].size, chain[0].block
	for _, l := range chain {
		step = min(step, l.block)
	}
	for _, l := range chain {
		if l.block%step != 0 {
			return invalidf("The snapshots of this disk have blocks that do not fit together.")
		}
	}
	buf, zero := make([]byte, step), make([]byte, step)
	last := time.Now()
	for pos := int64(0); pos < size; pos += step {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n := min(step, size-pos)
	layers:
		for _, l := range chain {
			if pos >= l.size { // the disk grew after this one
				continue
			}
			at, kind := l.at(pos / l.block)
			switch kind {
			case absent:
				continue
			case stored:
				got, err := l.f.ReadAt(buf[:n], at+pos%l.block)
				if err != nil && err != io.EOF {
					return err
				}
				clear(buf[got:n])
				if pos+n > l.size {
					clear(buf[l.size-pos : n])
				}
				if !bytes.Equal(buf[:n], zero[:n]) {
					if _, err := out.WriteAt(buf[:n], base+pos); err != nil {
						return err
					}
				}
			}
			break layers
		}
		if time.Since(last) > 2*time.Second {
			last = time.Now()
			report(fmt.Sprintf("%d %%", pos*100/size))
		}
	}
	return nil
}
