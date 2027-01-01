// Package nbd is a small NBD client (the protocol QEMU exports disks with), for exports on a
// UNIX socket: read, write and ask which parts of a disk hold data. Written after the public
// protocol description (NetworkBlockDevice/nbd, doc/proto.md).
package nbd

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	magicOpt      = 0x49484156454F5054 // IHAVEOPT
	magicInit     = 0x4e42444d41474943 // NBDMAGIC
	magicOptReply = 0x3e889045565a9
	magicRequest  = 0x25609513
	magicSimple   = 0x67446698
	magicChunk    = 0x668e33ef

	optGo         = 7
	optStructured = 8
	optSetMeta    = 10

	repAck  = 1
	repInfo = 3
	repMeta = 4

	cmdRead   = 0
	cmdWrite  = 1
	cmdClose  = 2
	cmdFlush  = 3
	cmdZeroes = 6
	cmdStatus = 7

	chunkNone   = 0
	chunkData   = 1
	chunkHole   = 2
	chunkStatus = 5

	flagReadOnly = 1 << 1
	flagZeroes   = 1 << 6

	// MaxRequest is the most one ReadAt or WriteAt asks for at a time; longer ones are split.
	MaxRequest = 16 << 20
)

// Allocation is the context every QEMU export has: which parts of the disk hold data.
const Allocation = "base:allocation"

// AllocationDepth says in which image of a chain data is: 1 the exported one, 2 the one below.
// Only what Serve exports read-only has it. Its flags are a number.
const AllocationDepth = "qemu:allocation-depth"

// DirtyBitmap is the context of a backup job's bitmap: what changed since its checkpoint.
func DirtyBitmap(name string) string { return "qemu:dirty-bitmap:" + name }

// Extent is a run of bytes with the same status.
type Extent struct {
	Offset, Length int64
	Flags          uint32
}

// Zero: an extent of Allocation that reads as zeros.
func (e Extent) Zero() bool { return e.Flags&2 != 0 }

// Dirty: an extent of a DirtyBitmap that changed.
func (e Extent) Dirty() bool { return e.Flags&1 != 0 }

// Conn is one export. Its methods may be called from several goroutines; requests go one
// after the other.
type Conn struct {
	mu     sync.Mutex
	c      net.Conn
	r      *bufio.Reader
	size   int64
	flags  uint16
	ctxs   map[string]uint32
	handle uint64
	err    error // the first protocol or connection error; the connection is then useless
}

// Dial opens export name on the UNIX socket. contexts are the metadata it may be asked for;
// one the server does not have is an error. ctx also ends requests that are under way.
func Dial(ctx context.Context, socket, name string, contexts ...string) (*Conn, error) {
	var d net.Dialer
	raw, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	c := &Conn{c: raw, r: bufio.NewReaderSize(raw, 256<<10), ctxs: map[string]uint32{}}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	if err := c.negotiate(name, contexts); err != nil {
		stop()
		_ = raw.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("NBD export %q: %w", name, err)
	}
	return c, nil
}

// Size of the disk in bytes.
func (c *Conn) Size() int64 { return c.size }

// ReadOnly exports refuse writes.
func (c *Conn) ReadOnly() bool { return c.flags&flagReadOnly != 0 }

func (c *Conn) option(opt uint32, data []byte) error {
	b := binary.BigEndian.AppendUint64(nil, magicOpt)
	b = binary.BigEndian.AppendUint32(b, opt)
	b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
	_, err := c.c.Write(append(b, data...))
	return err
}

// replies hands every reply to opt to each until the final acknowledgement.
func (c *Conn) replies(opt uint32, each func(typ uint32, data []byte)) error {
	for {
		var h struct {
			Magic            uint64
			Opt, Type, Lenth uint32
		}
		if err := binary.Read(c.r, binary.BigEndian, &h); err != nil {
			return err
		}
		if h.Magic != magicOptReply || h.Opt != opt || h.Lenth > 1<<20 {
			return errors.New("the server does not speak the protocol")
		}
		data := make([]byte, h.Lenth)
		if _, err := io.ReadFull(c.r, data); err != nil {
			return err
		}
		switch {
		case h.Type == repAck:
			return nil
		case h.Type&(1<<31) != 0:
			return fmt.Errorf("refused (%#x) %s", h.Type&^(1<<31), data)
		}
		each(h.Type, data)
	}
}

func (c *Conn) negotiate(name string, contexts []string) error {
	_ = c.c.SetDeadline(time.Now().Add(30 * time.Second))
	defer func() { _ = c.c.SetDeadline(time.Time{}) }()
	var h struct {
		Init, Opt uint64
		Flags     uint16
	}
	if err := binary.Read(c.r, binary.BigEndian, &h); err != nil {
		return err
	}
	if h.Init != magicInit || h.Opt != magicOpt || h.Flags&1 == 0 {
		return errors.New("not a (new style) NBD server")
	}
	if err := binary.Write(c.c, binary.BigEndian, uint32(h.Flags&3)); err != nil {
		return err
	}
	str := func(b []byte, s string) []byte { return append(binary.BigEndian.AppendUint32(b, uint32(len(s))), s...) }
	if len(contexts) > 0 {
		if err := errors.Join(c.option(optStructured, nil), c.replies(optStructured, func(uint32, []byte) {})); err != nil {
			return err
		}
		q := binary.BigEndian.AppendUint32(str(nil, name), uint32(len(contexts)))
		for _, m := range contexts {
			q = str(q, m)
		}
		if err := c.option(optSetMeta, q); err != nil {
			return err
		}
		if err := c.replies(optSetMeta, func(t uint32, d []byte) {
			if t == repMeta && len(d) > 4 {
				c.ctxs[string(d[4:])] = binary.BigEndian.Uint32(d)
			}
		}); err != nil {
			return err
		}
		for _, m := range contexts {
			if _, ok := c.ctxs[m]; !ok {
				return fmt.Errorf("it has no %s", m)
			}
		}
	}
	if err := c.option(optGo, binary.BigEndian.AppendUint16(str(nil, name), 0)); err != nil {
		return err
	}
	return c.replies(optGo, func(t uint32, d []byte) {
		if t == repInfo && len(d) == 12 && binary.BigEndian.Uint16(d) == 0 {
			c.size, c.flags = int64(binary.BigEndian.Uint64(d[2:])), binary.BigEndian.Uint16(d[10:])
		}
	})
}

// request sends one command and hands the chunks of its reply to each.
func (c *Conn) request(cmd uint16, off, length int64, payload []byte, simple []byte, each func(typ uint16, n uint32) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	srv, err := c.exchange(cmd, off, length, payload, simple, each)
	if err != nil {
		c.err = err
		_ = c.c.Close()
		return err
	}
	return srv
}

// exchange's first error is the server's answer to this request, the second ends the connection.
func (c *Conn) exchange(cmd uint16, off, length int64, payload, simple []byte, each func(uint16, uint32) error) (srv, fatal error) {
	c.handle++
	h := binary.BigEndian.AppendUint32(make([]byte, 0, 28), magicRequest)
	h = binary.BigEndian.AppendUint16(h, 0)
	h = binary.BigEndian.AppendUint16(h, cmd)
	h = binary.BigEndian.AppendUint64(h, c.handle)
	h = binary.BigEndian.AppendUint64(h, uint64(off))
	h = binary.BigEndian.AppendUint32(h, uint32(length))
	bufs := net.Buffers{h, payload}
	if _, err := bufs.WriteTo(c.c); err != nil {
		return nil, err
	}
	for {
		var magic uint32
		if err := binary.Read(c.r, binary.BigEndian, &magic); err != nil {
			return nil, err
		}
		if magic == magicSimple {
			var r struct {
				Err    uint32
				Handle uint64
			}
			if err := binary.Read(c.r, binary.BigEndian, &r); err != nil {
				return nil, err
			}
			if r.Handle != c.handle {
				return nil, errors.New("NBD: a reply to nothing that was asked")
			}
			if r.Err != 0 {
				return errno(r.Err, ""), nil
			}
			if simple != nil {
				_, err := io.ReadFull(c.r, simple)
				return nil, err
			}
			return nil, nil
		}
		var r struct {
			Flags, Type uint16
			Handle      uint64
			Length      uint32
		}
		if err := binary.Read(c.r, binary.BigEndian, &r); err != nil {
			return nil, err
		}
		if magic != magicChunk || r.Handle != c.handle || r.Length > MaxRequest+64 {
			return nil, errors.New("NBD: unexpected reply")
		}
		switch {
		case r.Type&(1<<15) != 0:
			b := make([]byte, r.Length)
			if _, err := io.ReadFull(c.r, b); err != nil {
				return nil, err
			}
			if len(b) < 6 {
				return nil, errors.New("NBD: unexpected reply")
			}
			msg := b[6:]
			if n := int(binary.BigEndian.Uint16(b[4:])); n < len(msg) {
				msg = msg[:n]
			}
			srv = errno(binary.BigEndian.Uint32(b), string(msg))
		case r.Type == chunkNone:
			if r.Length != 0 {
				return nil, errors.New("NBD: unexpected reply")
			}
		case each == nil:
			return nil, errors.New("NBD: unexpected reply")
		default:
			if err := each(r.Type, r.Length); err != nil {
				return nil, err
			}
		}
		if r.Flags&1 != 0 {
			return srv, nil
		}
	}
}

func errno(n uint32, msg string) error {
	what := map[uint32]string{1: "not permitted", 5: "I/O error", 12: "out of memory", 22: "invalid request", 28: "no space left", 75: "too big", 95: "not supported", 108: "the server is stopping"}[n]
	if what == "" {
		what = fmt.Sprintf("error %d", n)
	}
	if msg = strings.TrimSpace(msg); msg != "" {
		what += ": " + msg
	}
	return errors.New("NBD: " + what)
}

func (c *Conn) check(off, n int64) error {
	if off < 0 || n < 0 || off+n > c.size {
		return fmt.Errorf("NBD: %d bytes at %d are outside the disk", n, off)
	}
	return nil
}

// ReadAt fills p from the disk at off.
func (c *Conn) ReadAt(p []byte, off int64) (int, error) {
	if err := c.check(off, int64(len(p))); err != nil {
		return 0, err
	}
	for done := 0; done < len(p); {
		part := p[done:min(len(p), done+MaxRequest)]
		at := off + int64(done)
		got := 0
		err := c.request(cmdRead, at, int64(len(part)), nil, part, func(typ uint16, n uint32) error {
			var o uint64
			if n < 8 {
				return errors.New("NBD: unexpected reply")
			}
			if err := binary.Read(c.r, binary.BigEndian, &o); err != nil {
				return err
			}
			rel, size := int64(o)-at, int64(n)-8
			if typ == chunkHole {
				var h uint32
				if err := binary.Read(c.r, binary.BigEndian, &h); err != nil {
					return err
				}
				size = int64(h)
			}
			if typ != chunkData && typ != chunkHole || rel < 0 || rel+size > int64(len(part)) {
				return errors.New("NBD: unexpected reply")
			}
			got += int(size)
			if typ == chunkHole {
				clear(part[rel : rel+size])
				return nil
			}
			_, err := io.ReadFull(c.r, part[rel:rel+size])
			return err
		})
		if err != nil {
			return done, err
		}
		if len(c.ctxs) > 0 && got != len(part) {
			return done, errors.New("NBD: a short answer")
		}
		done += len(part)
	}
	return len(p), nil
}

// WriteAt writes p to the disk at off.
func (c *Conn) WriteAt(p []byte, off int64) (int, error) {
	if err := c.check(off, int64(len(p))); err != nil {
		return 0, err
	}
	for done := 0; done < len(p); {
		part := p[done:min(len(p), done+MaxRequest)]
		if err := c.request(cmdWrite, off+int64(done), int64(len(part)), part, nil, nil); err != nil {
			return done, err
		}
		done += len(part)
	}
	return len(p), nil
}

// Zero makes a range read as zeros, without writing them where the server can do that.
func (c *Conn) Zero(off, n int64) error {
	if err := c.check(off, n); err != nil {
		return err
	}
	for n > 0 {
		if c.flags&flagZeroes == 0 {
			part := min(n, 1<<20)
			if _, err := c.WriteAt(make([]byte, part), off); err != nil {
				return err
			}
			off, n = off+part, n-part
			continue
		}
		part := min(n, 1<<30)
		if err := c.request(cmdZeroes, off, part, nil, nil, nil); err != nil {
			return err
		}
		off, n = off+part, n-part
	}
	return nil
}

// Flush makes what was written permanent.
func (c *Conn) Flush() error { return c.request(cmdFlush, 0, 0, nil, nil, nil) }

// Extents lists the runs of context between off and off+n, neighbours with the same flags
// joined.
func (c *Conn) Extents(meta string, off, n int64) ([]Extent, error) {
	id, ok := c.ctxs[meta]
	if !ok {
		return nil, fmt.Errorf("NBD: %s was not asked for", meta)
	}
	if err := c.check(off, n); err != nil {
		return nil, err
	}
	var out []Extent
	for end := off + n; off < end; {
		ask := min(end-off, 1<<31)
		at := off
		err := c.request(cmdStatus, off, ask, nil, nil, func(typ uint16, n uint32) error {
			if typ != chunkStatus || n < 4 || n%8 != 4 {
				return errors.New("NBD: unexpected reply")
			}
			b := make([]byte, n)
			if _, err := io.ReadFull(c.r, b); err != nil {
				return err
			}
			if binary.BigEndian.Uint32(b) != id {
				return nil
			}
			for b = b[4:]; len(b) >= 8 && at < off+ask; b = b[8:] {
				// The last run may go past what was asked for.
				l := min(int64(binary.BigEndian.Uint32(b)), off+ask-at)
				f := binary.BigEndian.Uint32(b[4:])
				if k := len(out) - 1; k >= 0 && out[k].Flags == f && out[k].Offset+out[k].Length == at {
					out[k].Length += l
				} else if l > 0 {
					out = append(out, Extent{at, l, f})
				}
				at += l
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if at == off {
			return nil, errors.New("NBD: no answer about the disk's contents")
		}
		off = at
	}
	return out, nil
}

// Close ends the session.
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		h := binary.BigEndian.AppendUint32(make([]byte, 0, 28), magicRequest)
		h = binary.BigEndian.AppendUint16(h, 0)
		h = binary.BigEndian.AppendUint16(h, cmdClose)
		_, _ = c.c.Write(append(h, make([]byte, 20)...))
		c.err = net.ErrClosed
	}
	return c.c.Close()
}
