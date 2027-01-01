// Package journal keeps what a machine writes to its disks, in order and with the time, so the
// disks can be read as they were at (nearly) any moment.
//
// A journal is a folder: a base image of every disk as it was at the start of the kept time
// (the horizon), and segments of an append-only log with everything written since. Reading a
// moment is the base with the log up to that moment on top. When the oldest segment is older
// than the time to keep, or the log is too large, it is rolled into the base.
//
// The changes come from QEMU itself: a block mirror in write-blocking mode whose target is the
// NBD server in this package (server.go). A guest's write is complete only when it is in the
// queue here as well, so a write that depends on an earlier one always comes after it in the
// log, also on another disk: all disks of a machine share one log. Every prefix of the log is
// therefore a state the machine could have had after a power cut (crash-consistent).
package journal

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"time"
)

type kind uint8

const (
	recData  kind = 1 // payload is what was written
	recZero  kind = 2 // the range reads as zeros
	recSync  kind = 3 // from here on the disks are being compared again: no moment is whole
	recReady kind = 4 // from here on every moment is whole
	recPoint kind = 5 // this one moment is whole; the payload has the time it stands for
	recLost  kind = 6 // the source is gone; the payload has the reason
	recXML   kind = 7 // the machine's definition from here on (streams only)

	// Of a stream to another host only (copy.go).
	recHello kind = 8  // who sends, and what
	recBase  kind = 9  // a part of the base
	recWhole kind = 10 // the base is complete; the payload says what it is
	recAlive kind = 11 // nothing newer than the header's time is missing
	recNames kind = 12 // the bookmarks

	recMemory   kind = 13 // a part of the machine's memory
	recRemember kind = 14 // it is complete
)

func (k kind) mark() bool { return k == recSync || k == recReady || k == recPoint || k == recLost }

const (
	recordMagic = 0x4c4a4d56 // "VMJL"
	headerSize  = 56
	// maxPayload is the most one record holds; longer writes are split. Split or not, a guest
	// learns of the write only when all of it is there.
	maxPayload = 4 << 20

	segmentMagic  = "VMJSEG1\n"
	segmentHeader = 64
	indexMagic    = "VMJIDX1\n"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func checksum(b []byte) uint32 { return crc32.Checksum(b, castagnoli) }

// header is what stands before each payload in the log and in a stream to another host.
//
//	0 magic u32 | 4 kind u8 | 5 disk u8 | 6 reserved u16 | 8 seq u64 | 16 time i64 (ns)
//	24 offset u64 | 32 length u64 | 40 payload u32 | 44 payload crc u32 | 48 reserved u32
//	52 crc u32 of the 52 bytes before
type header struct {
	kind    kind
	disk    uint8
	seq     uint64
	ts      int64
	off     int64
	n       int64 // bytes of the disk; for recData the same as payload
	payload uint32
	crc     uint32
}

func (h *header) encode(b []byte) {
	le := binary.LittleEndian
	clear(b[:headerSize])
	le.PutUint32(b, recordMagic)
	b[4], b[5] = byte(h.kind), h.disk
	le.PutUint64(b[8:], h.seq)
	le.PutUint64(b[16:], uint64(h.ts))
	le.PutUint64(b[24:], uint64(h.off))
	le.PutUint64(b[32:], uint64(h.n))
	le.PutUint32(b[40:], h.payload)
	le.PutUint32(b[44:], h.crc)
	le.PutUint32(b[52:], checksum(b[:52]))
}

var errTorn = errors.New("the log ends in the middle of a record")

func (h *header) decode(b []byte) error { return h.decodeUpTo(b, recXML) }

func (h *header) decodeUpTo(b []byte, last kind) error {
	le := binary.LittleEndian
	if len(b) < headerSize || le.Uint32(b) != recordMagic || le.Uint32(b[52:]) != checksum(b[:52]) {
		return errTorn
	}
	*h = header{kind: kind(b[4]), disk: b[5], seq: le.Uint64(b[8:]), ts: int64(le.Uint64(b[16:])),
		off: int64(le.Uint64(b[24:])), n: int64(le.Uint64(b[32:])), payload: le.Uint32(b[40:]), crc: le.Uint32(b[44:])}
	if h.payload > maxPayload || h.off < 0 || h.n < 0 || h.off+h.n < h.off || h.kind < recData || h.kind > last ||
		h.kind == recData && h.n != int64(h.payload) {
		return errTorn
	}
	return nil
}

// mark is a record that says something about the moments around it.
type mark struct {
	Kind   kind      `json:"kind"`
	Seq    uint64    `json:"seq"`
	TS     int64     `json:"ts"`
	At     time.Time `json:"at,omitzero"`      // recPoint; recLost: the end of the time that is whole
	Reason string    `json:"reason,omitempty"` // recLost
}

// segment is one file of the log.
type segment struct {
	path        string
	first, last uint64 // sequence numbers; last < first: empty
	firstTS     int64
	lastTS      int64
	size        int64
	marks       []mark
	// headers of the segment that is still written; a sealed one has them in its index file.
	headers []byte
	sealed  bool
}

func (s *segment) empty() bool      { return s.last < s.first }
func (s *segment) index() string    { return s.path + ".idx" }
func (s *segment) began() time.Time { return time.Unix(0, s.firstTS) }

func (s *segment) note(h header, payload []byte, raw []byte) {
	if s.empty() {
		s.firstTS = h.ts
	}
	s.last, s.lastTS = h.seq, h.ts
	s.size += headerSize + int64(h.payload)
	if h.kind.mark() {
		s.marks = append(s.marks, parseMark(h, payload))
	}
	s.headers = append(s.headers, raw[:headerSize]...)
}

func parseMark(h header, payload []byte) mark {
	m := mark{Kind: h.kind, Seq: h.seq, TS: h.ts}
	switch h.kind {
	case recPoint:
		if len(payload) == 8 {
			m.At = time.Unix(0, int64(binary.LittleEndian.Uint64(payload))).UTC()
		}
	case recLost:
		m.At, m.Reason = time.Unix(0, h.off).UTC(), string(payload)
	}
	return m
}

func segmentHead(id string, first uint64) []byte {
	b := make([]byte, segmentHeader)
	copy(b, segmentMagic)
	binary.LittleEndian.PutUint64(b[8:], first)
	copy(b[16:48], id)
	binary.LittleEndian.PutUint32(b[60:], checksum(b[:60]))
	return b
}

// scanSegment reads a segment from its start and stops at the first record that is not whole.
// torn says whether something came after that. Payloads are checked as well.
func scanSegment(path, id string, first uint64) (s *segment, torn bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	s = &segment{path: path, first: first, last: first - 1}
	r := bufio.NewReaderSize(f, 1<<20)
	head := make([]byte, segmentHeader)
	if _, err := io.ReadFull(r, head); err != nil || !bytes.Equal(head, segmentHead(id, first)) {
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, false, err
		}
		return s, true, nil // size 0: not even its head is there
	}
	s.size = segmentHeader
	raw, payload := make([]byte, headerSize), make([]byte, maxPayload)
	for {
		n, err := io.ReadFull(r, raw)
		if n == 0 && errors.Is(err, io.EOF) {
			return s, false, nil
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return s, true, nil
			}
			return nil, false, err
		}
		var h header
		if h.decode(raw) != nil || h.seq != s.last+1 || h.ts < s.lastTS {
			return s, true, nil
		}
		p := payload[:h.payload]
		if _, err := io.ReadFull(r, p); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return s, true, nil
			}
			return nil, false, err
		}
		if checksum(p) != h.crc {
			return s, true, nil
		}
		s.note(h, p, raw)
	}
}

// indexSummary is the first line of an index file: enough to open a journal without reading
// its log.
type indexSummary struct {
	First   uint64 `json:"first"`
	Last    uint64 `json:"last"`
	FirstTS int64  `json:"firstTs"`
	LastTS  int64  `json:"lastTs"`
	Size    int64  `json:"size"`
	Marks   []mark `json:"marks,omitempty"`
}

// encodeIndex: magic, length and crc of the summary, summary, headers, crc of the headers.
func (s *segment) encodeIndex() ([]byte, error) {
	sum, err := json.Marshal(indexSummary{s.first, s.last, s.firstTS, s.lastTS, s.size, s.marks})
	if err != nil {
		return nil, err
	}
	b := append([]byte(indexMagic), make([]byte, 8)...)
	binary.LittleEndian.PutUint32(b[8:], uint32(len(sum)))
	binary.LittleEndian.PutUint32(b[12:], checksum(sum))
	b = append(append(b, sum...), s.headers...)
	return binary.LittleEndian.AppendUint32(b, checksum(s.headers)), nil
}

// readIndex reads a sealed segment's summary, and with all its headers too.
func readIndex(path string, all bool) (*segment, error) {
	bad := func(err error) (*segment, error) { return nil, fmt.Errorf("index of %s: %w", path, err) }
	f, err := os.Open(path + ".idx")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, 16)
	if _, err := io.ReadFull(f, head); err != nil || string(head[:8]) != indexMagic {
		return bad(errTorn)
	}
	n := binary.LittleEndian.Uint32(head[8:])
	if n > 64<<20 {
		return bad(errTorn)
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(f, raw); err != nil || checksum(raw) != binary.LittleEndian.Uint32(head[12:]) {
		return bad(errTorn)
	}
	var sum indexSummary
	if err := json.Unmarshal(raw, &sum); err != nil {
		return bad(err)
	}
	s := &segment{path: path, first: sum.First, last: sum.Last, firstTS: sum.FirstTS, lastTS: sum.LastTS, size: sum.Size, marks: sum.Marks, sealed: true}
	if !all {
		return s, nil
	}
	rest, err := io.ReadAll(f)
	if err != nil {
		return bad(err)
	}
	want := int(s.last-s.first+1) * headerSize
	if len(rest) != want+4 || checksum(rest[:want]) != binary.LittleEndian.Uint32(rest[want:]) {
		return bad(errTorn)
	}
	s.headers = rest[:want]
	return s, nil
}

// each calls f for every header with the place of its record in the file.
func eachHeader(headers []byte, f func(h header, pos int64) error) error {
	pos := int64(segmentHeader)
	for ; len(headers) >= headerSize; headers = headers[headerSize:] {
		var h header
		if err := h.decode(headers); err != nil {
			return err
		}
		if err := f(h, pos); err != nil {
			return err
		}
		pos += headerSize + int64(h.payload)
	}
	return nil
}
