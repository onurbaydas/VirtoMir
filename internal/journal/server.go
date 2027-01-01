package journal

// The NBD server QEMU mirrors a disk to, written after the public protocol description
// (NetworkBlockDevice/nbd, doc/proto.md). A write is answered as soon as it is in the queue; an
// export that cannot take one closes the connection, which ends the mirror and not the machine.

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	nbdMagic     = 0x4e42444d41474943
	nbdOptMagic  = 0x49484156454F5054
	nbdRepMagic  = 0x3e889045565a9
	nbdReqMagic  = 0x25609513
	nbdSimple    = 0x67446698
	nbdMaxLength = 32 << 20
)

// Export is what one connection reads and writes.
type Export interface {
	Size() int64
	ReadOnly() bool
	// Zeroes: "make this range zeros" is offered. Not while blocks are compared: QEMU would
	// first zero the whole disk and then send it.
	Zeroes() bool
	ReadAt(p []byte, off int64) (int, error)
	Write(p []byte, off int64) error // takes p over
	Zero(off, n int64) error
	// Gone: the connection has ended.
	Gone()
}

// Server offers exports under names nobody can guess; there is no list of them.
type Server struct {
	l  net.Listener
	mu sync.Mutex
	m  map[string]*offered
	wg sync.WaitGroup
}

type offered struct {
	e    Export
	conn net.Conn
}

// Serve answers on l until Close. For QEMU l is a port of the loopback address: the sockets of
// other programs are out of reach for a confined QEMU, connecting to a port is not.
func Serve(l net.Listener) *Server {
	s := &Server{l: l, m: map[string]*offered{}}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer c.Close()
				s.serve(c)
			}()
		}
	}()
	return s
}

// ExportPrefix starts the name of every export for a machine's mirror.
const ExportPrefix = "virtomir-journal-"

// Offer makes e reachable, for one connection at a time, and returns its name.
func (s *Server) Offer(e Export) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	name := ExportPrefix + hex.EncodeToString(b)
	s.mu.Lock()
	s.m[name] = &offered{e: e}
	s.mu.Unlock()
	return name
}

// Withdraw ends an export and its connection.
func (s *Server) Withdraw(name string) {
	s.mu.Lock()
	o := s.m[name]
	delete(s.m, name)
	s.mu.Unlock()
	if o != nil && o.conn != nil {
		_ = o.conn.Close()
	}
}

// Addr is where it listens.
func (s *Server) Addr() net.Addr { return s.l.Addr() }

// Close ends all connections.
func (s *Server) Close() error {
	err := s.l.Close()
	s.mu.Lock()
	var names []string
	for n := range s.m {
		names = append(names, n)
	}
	s.mu.Unlock()
	for _, n := range names {
		s.Withdraw(n)
	}
	s.wg.Wait()
	return err
}

func (s *Server) take(name string, c net.Conn) *offered {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.m[name]
	if o == nil || o.conn != nil {
		return nil
	}
	o.conn = c
	return o
}

func (s *Server) serve(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	r, w := bufio.NewReaderSize(c, 256<<10), bufio.NewWriterSize(c, 64<<10)
	o, err := s.negotiate(c, r, w)
	if err != nil || o == nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	transmit(r, w, o.e)
	s.mu.Lock()
	o.conn = nil
	s.mu.Unlock()
	o.e.Gone()
}

func exportFlags(e Export) uint16 {
	f := uint16(1 | 1<<2) // flags are valid, flush
	if e.ReadOnly() {
		return f | 1<<1 | 1<<8 // reading over several connections would be fine too
	}
	f |= 1<<3 | 1<<5 // FUA, trim
	if e.Zeroes() {
		f |= 1 << 6
	}
	return f
}

func (s *Server) negotiate(c net.Conn, r *bufio.Reader, w *bufio.Writer) (*offered, error) {
	be := binary.BigEndian
	b := be.AppendUint64(nil, nbdMagic)
	b = be.AppendUint64(b, nbdOptMagic)
	b = be.AppendUint16(b, 3) // fixed newstyle, no zeroes
	if _, err := c.Write(b); err != nil {
		return nil, err
	}
	var flags uint32
	if err := binary.Read(r, be, &flags); err != nil {
		return nil, err
	}
	reply := func(opt, typ uint32, data []byte) {
		h := be.AppendUint64(nil, nbdRepMagic)
		h = be.AppendUint32(h, opt)
		h = be.AppendUint32(h, typ)
		h = be.AppendUint32(h, uint32(len(data)))
		_, _ = w.Write(append(h, data...))
	}
	for range 64 {
		var h struct {
			Magic    uint64
			Opt, Len uint32
		}
		if err := binary.Read(r, be, &h); err != nil {
			return nil, err
		}
		if h.Magic != nbdOptMagic || h.Len > 64<<10 {
			return nil, errors.New("not an NBD client")
		}
		data := make([]byte, h.Len)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, err
		}
		const unsupported, unknown = 1<<31 | 1, 1<<31 | 6
		switch h.Opt {
		case 1: // EXPORT_NAME
			o := s.take(string(data), c)
			if o == nil {
				return nil, errors.New("no such export")
			}
			b := be.AppendUint64(nil, uint64(o.e.Size()))
			b = be.AppendUint16(b, exportFlags(o.e))
			if flags&2 == 0 {
				b = append(b, make([]byte, 124)...)
			}
			_, err := c.Write(b)
			return o, err
		case 2: // ABORT
			reply(h.Opt, 1, nil)
			return nil, w.Flush()
		case 6, 7: // INFO, GO
			if len(data) < 6 || uint64(be.Uint32(data)) > uint64(len(data)-6) {
				reply(h.Opt, 1<<31|3, nil)
				break
			}
			name := string(data[4 : 4+be.Uint32(data)])
			var o *offered
			if h.Opt == 7 {
				o = s.take(name, c)
			} else {
				s.mu.Lock()
				o = s.m[name]
				s.mu.Unlock()
			}
			if o == nil {
				reply(h.Opt, unknown, nil)
				break
			}
			info := be.AppendUint16(nil, 0)
			info = be.AppendUint64(info, uint64(o.e.Size()))
			reply(h.Opt, 3, be.AppendUint16(info, exportFlags(o.e)))
			block := be.AppendUint16(nil, 3)
			block = be.AppendUint32(block, 1)
			block = be.AppendUint32(block, 4096)
			reply(h.Opt, 3, be.AppendUint32(block, nbdMaxLength))
			reply(h.Opt, 1, nil)
			if h.Opt == 7 {
				return o, w.Flush()
			}
		default:
			reply(h.Opt, unsupported, nil)
		}
		if err := w.Flush(); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("too many options")
}

// transmit serves requests in order until the connection or the export ends.
func transmit(r *bufio.Reader, w *bufio.Writer, e Export) {
	be := binary.BigEndian
	h := make([]byte, 28)
	for {
		if r.Buffered() == 0 && w.Flush() != nil {
			return
		}
		if _, err := io.ReadFull(r, h); err != nil || be.Uint32(h) != nbdReqMagic {
			return
		}
		cmd, off, n := be.Uint16(h[6:]), int64(be.Uint64(h[16:])), int64(be.Uint32(h[24:]))
		inside := off >= 0 && off <= e.Size() && n <= e.Size()-off
		code := uint32(0)
		var data []byte
		switch cmd {
		case 0:
			if !inside || n > nbdMaxLength {
				code = 22
				break
			}
			data = make([]byte, n)
			if _, err := e.ReadAt(data, off); err != nil && !errors.Is(err, io.EOF) {
				code, data = 5, nil
			}
		case 1:
			if n > nbdMaxLength {
				return
			}
			p := make([]byte, n)
			if _, err := io.ReadFull(r, p); err != nil {
				return
			}
			switch {
			case e.ReadOnly():
				code = 1
			case !inside:
				code = 28
			default:
				if e.Write(p, off) != nil {
					return
				}
			}
		case 2:
			_ = w.Flush()
			return
		case 3: // what is queued is on its way; the machine's own disk is flushed by QEMU
		case 4, 6:
			switch {
			case e.ReadOnly():
				code = 1
			case !inside:
				code = 22
			default:
				if e.Zero(off, n) != nil {
					return
				}
			}
		default:
			code = 22
		}
		b := be.AppendUint32(make([]byte, 0, 16), nbdSimple)
		b = be.AppendUint32(b, code)
		if _, err := w.Write(append(b, h[8:16]...)); err != nil {
			return
		}
		if _, err := w.Write(data); err != nil {
			return
		}
	}
}

// mirrorExport feeds one disk of a run.
type mirrorExport struct {
	r    *Run
	disk int
	gone func()
}

// Export is the target for the mirror of a disk; gone is called when its connection ends.
func (r *Run) Export(disk int, gone func()) Export { return &mirrorExport{r, disk, gone} }

func (m *mirrorExport) Size() int64    { return m.r.j.meta.Disks[m.disk].Size }
func (m *mirrorExport) ReadOnly() bool { return false }
func (m *mirrorExport) Zeroes() bool   { return m.r.fresh }
func (m *mirrorExport) ReadAt([]byte, int64) (int, error) {
	return 0, errors.New("a mirror only writes")
}
func (m *mirrorExport) Write(p []byte, off int64) error { return m.r.Write(time.Now(), m.disk, off, p) }
func (m *mirrorExport) Zero(off, n int64) error         { return m.r.Zero(time.Now(), m.disk, off, n) }
func (m *mirrorExport) Gone()                           { m.gone() }

type viewExport struct {
	v    *View
	disk int
}

// Export offers a disk of the view for reading.
func (v *View) Export(disk int) Export { return viewExport{v, disk} }

func (e viewExport) Size() int64                             { return e.v.disks[e.disk].Size }
func (e viewExport) ReadOnly() bool                          { return true }
func (e viewExport) Zeroes() bool                            { return false }
func (e viewExport) ReadAt(p []byte, off int64) (int, error) { return e.v.ReadDisk(e.disk, p, off) }
func (e viewExport) Write([]byte, int64) error               { return errors.New("read only") }
func (e viewExport) Zero(int64, int64) error                 { return errors.New("read only") }
func (e viewExport) Gone()                                   {}
