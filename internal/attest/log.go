package attest

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
)

// The firmware's log (TCG PC Client Platform Firmware Profile, "crypto agile" format): one
// entry for each thing that went into a register. Nobody signs the log, but adding its entries
// up again has to give the signed registers; entries of others are not shown.

const (
	maxLog   = 4 << 20
	maxLines = 400
	maxText  = 300
)

// Line is one thing that was started or set.
type Line struct {
	Part string `json:"part"`
	Text string `json:"text"`
	// Sum tells two files of the same name apart.
	Sum string `json:"sum,omitempty"`
}

type entry struct {
	pcr    int
	typ    uint32
	digest []byte // SHA-256; nil when the log has none
	data   []byte
}

type logReader struct {
	b   []byte
	bad bool
}

func (r *logReader) take(n int) []byte {
	if n < 0 || n > len(r.b) {
		r.bad, r.b = true, nil
		return nil
	}
	p := r.b[:n]
	r.b = r.b[n:]
	return p
}

func (r *logReader) u16() int {
	if p := r.take(2); p != nil {
		return int(binary.LittleEndian.Uint16(p))
	}
	return 0
}

func (r *logReader) u32() uint32 {
	if p := r.take(4); p != nil {
		return binary.LittleEndian.Uint32(p)
	}
	return 0
}

func parseLog(raw []byte) ([]entry, bool) {
	r := &logReader{b: raw}
	// The first entry is in the old format and lists the algorithms of the others.
	r.take(4 + 4 + 20)
	head := &logReader{b: r.take(int(r.u32()))}
	if !bytes.HasPrefix(head.take(16), []byte("Spec ID Event03")) {
		return nil, false
	}
	head.take(4 + 4) // platform class, version and the size of a number
	sizes := map[int]int{}
	for range min(head.u32(), 16) {
		alg := head.u16()
		sizes[alg] = head.u16()
	}
	if head.bad {
		return nil, false
	}
	const sha = 0x000b
	var out []entry
	for len(r.b) > 0 {
		e := entry{pcr: int(r.u32()), typ: r.u32()}
		n := r.u32()
		if r.bad || n > 16 {
			return nil, false
		}
		for range n {
			alg := r.u16()
			size, ok := sizes[alg]
			if !ok {
				return nil, false
			}
			if d := r.take(size); alg == sha {
				e.digest = d
			}
		}
		e.data = r.take(int(r.u32()))
		if r.bad {
			return nil, false
		}
		out = append(out, e)
	}
	return out, true
}

// explain says in words what is in the registers the log accounts for.
func explain(raw []byte, pcrs map[int][]byte) []Line {
	if len(raw) > maxLog {
		return nil
	}
	entries, ok := parseLog(raw)
	if !ok {
		return nil
	}
	sum := map[int][]byte{}
	for _, e := range entries {
		if e.typ == 3 { // EV_NO_ACTION: says something and changes nothing
			if e.pcr == 0 && bytes.HasPrefix(e.data, []byte("StartupLocality\x00")) && len(e.data) == 17 {
				sum[0] = make([]byte, sha256.Size)
				sum[0][sha256.Size-1] = e.data[16]
			}
			continue
		}
		if len(e.digest) != sha256.Size {
			return nil
		}
		sum[e.pcr] = extend(sum[e.pcr], e.digest)
	}
	if got := stubbed(entries, sum[9]); got != nil && !bytes.Equal(sum[9], pcrs[9]) {
		for _, s := range got {
			if bytes.Equal(s, pcrs[9]) {
				sum[9] = s
			}
		}
	}
	var out []Line
	for _, e := range entries {
		if !slices.Contains(judged, e.pcr) || !bytes.Equal(sum[e.pcr], pcrs[e.pcr]) {
			continue
		}
		if text := say(e); text != "" {
			if l := (Line{partOf(e.pcr), text, hex.EncodeToString(e.digest[:6])}); !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
		if len(out) == maxLines {
			break
		}
	}
	return out
}

func extend(old, digest []byte) []byte {
	if old == nil {
		old = make([]byte, sha256.Size)
	}
	h := sha256.New()
	h.Write(old)
	h.Write(digest)
	return h.Sum(nil)
}

const cmdline = "kernel_cmdline: "

// stubbed gives what register 9 may be after the log's last entry: Linux itself measures its
// command line and first file system once more as it takes over from GRUB, when the log is
// closed already. Both are known from GRUB's own entries.
func stubbed(entries []entry, sum []byte) [][]byte {
	var line string
	var initrd []byte
	for _, e := range entries {
		if s := strings.TrimRight(string(e.data), "\x00"); e.pcr == 8 && strings.HasPrefix(s, cmdline) {
			line = s[len(cmdline):]
		} else if e.pcr == 9 {
			initrd = e.digest
		}
	}
	if line == "" || initrd == nil {
		return nil
	}
	var out [][]byte
	for _, l := range []string{"BOOT_IMAGE=" + line, line} {
		raw, _ := binary.Append(nil, binary.LittleEndian, utf16.Encode([]rune(l)))
		d := sha256.Sum256(raw)
		one := extend(sum, d[:])
		out = append(out, one, extend(one, initrd))
	}
	return out
}

func say(e entry) string {
	switch e.typ {
	case 0x8: // EV_S_CRTM_VERSION
		return clean(wide(e.data))
	case 0xd: // EV_IPL: what the boot loader says it read or did
		s := clean(strings.TrimRight(string(e.data), "\x00"))
		if strings.HasPrefix(s, "grub_cmd: ") {
			return "" // hundreds of them; what they led to is in the other entries
		}
		return s
	case 0x80000001, 0x80000002, 0x800000e0: // a variable of the firmware
		if len(e.data) < 32 {
			return ""
		}
		n := binary.LittleEndian.Uint64(e.data[16:])
		size := binary.LittleEndian.Uint64(e.data[24:])
		if n > 256 || uint64(len(e.data)) < 32+2*n {
			return ""
		}
		name := clean(wide(e.data[32 : 32+2*n]))
		if name == "SecureBoot" {
			if value := e.data[32+2*n:]; size == 1 && len(value) == 1 && value[0] == 1 {
				return "Secure Boot: on"
			}
			return "Secure Boot: off"
		}
		return name
	case 0x80000003, 0x80000004, 0x80000005: // a program or driver that was started
		return program(e.data)
	}
	return ""
}

// program is the file a device path leads to.
func program(b []byte) string {
	if len(b) < 32 {
		return ""
	}
	n := binary.LittleEndian.Uint64(b[24:])
	p := b[32:]
	if n > uint64(len(p)) {
		return ""
	}
	p = p[:n]
	var file string
	for len(p) >= 4 {
		size := int(binary.LittleEndian.Uint16(p[2:]))
		if size < 4 || size > len(p) || p[0] == 0x7f {
			break
		}
		if p[0] == 4 && p[1] == 4 {
			file += wide(p[4:size])
		}
		p = p[size:]
	}
	return clean(file)
}

func wide(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for ; len(b) >= 2; b = b[2:] {
		c := binary.LittleEndian.Uint16(b)
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return string(utf16.Decode(u))
}

// clean makes a text fit to be shown: it comes from another computer.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if r := []rune(s); len(r) > maxText {
		s = string(r[:maxText]) + "…"
	}
	return strings.TrimSpace(s)
}
