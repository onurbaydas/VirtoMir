package flows

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

// The kernel's connection table, in its two forms: the text of /proc/net/nf_conntrack where
// the kernel still has it, and the netlink messages conntrack(8) reads.

func protocolName(n int) string {
	switch n {
	case 6:
		return "tcp"
	case 17:
		return "udp"
	case 1, 58:
		return "icmp"
	case 132:
		return "sctp"
	}
	return strconv.Itoa(n)
}

// ParseProc reads /proc/net/nf_conntrack. A line it does not understand is left out.
func ParseProc(r io.Reader) ([]Conn, error) {
	var out []Conn
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if c, ok := procLine(sc.Text()); ok {
			out = append(out, c)
		}
	}
	return out, sc.Err()
}

func procLine(l string) (Conn, bool) {
	f := strings.Fields(l)
	if len(f) < 6 || f[0] != "ipv4" && f[0] != "ipv6" {
		return Conn{}, false
	}
	n, err := strconv.Atoi(f[3])
	if err != nil {
		return Conn{}, false
	}
	c := Conn{Protocol: protocolName(n), Answered: true}
	var addr [2][2]netip.Addr // the opened way and the way back: source, destination
	var port [2][2]uint16
	way := -1
	for _, w := range f[4:] {
		if w == "[UNREPLIED]" {
			c.Answered = false
			continue
		}
		k, v, ok := strings.Cut(w, "=")
		if !ok {
			continue
		}
		if k == "src" {
			way++
		}
		if way < 0 || way > 1 {
			continue
		}
		switch k {
		case "src", "dst":
			a, err := netip.ParseAddr(v)
			if err != nil {
				return Conn{}, false
			}
			addr[way][index(k == "dst")] = a
		case "sport", "dport":
			p, err := strconv.ParseUint(v, 10, 16)
			if err != nil {
				return Conn{}, false
			}
			port[way][index(k == "dport")] = uint16(p)
		case "bytes":
			b, _ := strconv.ParseUint(v, 10, 64)
			c.Bytes += b
			c.Counted = true
		}
	}
	return finish(c, addr, port)
}

func index(second bool) int {
	if second {
		return 1
	}
	return 0
}

func finish(c Conn, addr [2][2]netip.Addr, port [2][2]uint16) (Conn, bool) {
	if !addr[0][0].IsValid() || !addr[0][1].IsValid() {
		return Conn{}, false
	}
	c.From = netip.AddrPortFrom(addr[0][0], port[0][0])
	c.To = netip.AddrPortFrom(addr[0][1], port[0][1])
	if addr[1][0].IsValid() {
		c.Peer = netip.AddrPortFrom(addr[1][0], port[1][0])
	}
	// The kernel picks up connections it did not see open, some of them from the answering
	// side: a low port that calls a temporary one is the server (FTP's data port is not).
	if s, t := c.From.Port(), c.target().Port(); c.Protocol == "tcp" && t >= 32768 && s < 10000 && s != 20 && s != 0 {
		c.From, c.To, c.Peer = c.target(), c.From, c.From
	}
	return c, true
}

// ---- Netlink ------------------------------------------------------------------------------

const (
	nlmsgError     = 2
	nlmsgDone      = 3
	ctNew          = 1 << 8 // NFNL_SUBSYS_CTNETLINK, IPCTNL_MSG_CT_NEW: what a dump answers with
	ctGet          = 1<<8 | 1
	nlaTypeMask    = 0x3fff // without the nested and byte order flags
	statusSeen     = 1 << 1 // IPS_SEEN_REPLY
	nlFlagsRequest = 0x1 | 0x300
)

// dumpRequest asks for the whole table of one address family (2 IPv4, 10 IPv6).
func dumpRequest(family byte, seq uint32) []byte {
	b := make([]byte, 20)
	binary.NativeEndian.PutUint32(b[0:], 20)
	binary.NativeEndian.PutUint16(b[4:], ctGet)
	binary.NativeEndian.PutUint16(b[6:], nlFlagsRequest)
	binary.NativeEndian.PutUint32(b[8:], seq)
	b[16] = family // struct nfgenmsg: family, version, resource
	return b
}

var errShort = errors.New("a message of the kernel's connection table ends early")

// parseNetlink reads one buffer of a dump; done is true after its last message.
func parseNetlink(b []byte) (out []Conn, done bool, err error) {
	for len(b) >= 16 {
		n := int(binary.NativeEndian.Uint32(b))
		if n < 16 || n > len(b) {
			return out, false, errShort
		}
		body := b[16:n]
		switch binary.NativeEndian.Uint16(b[4:]) {
		case nlmsgDone:
			return out, true, nil
		case nlmsgError:
			if len(body) < 4 {
				return out, false, errShort
			}
			if code := int32(binary.NativeEndian.Uint32(body)); code != 0 {
				return out, true, netlinkError(-code)
			}
			return out, true, nil
		case ctNew:
			if len(body) >= 4 {
				if c, ok := netlinkConn(body[4:]); ok {
					out = append(out, c)
				}
			}
		}
		if n = (n + 3) &^ 3; n >= len(b) {
			break
		}
		b = b[n:]
	}
	return out, false, nil
}

// attrs calls fn for every attribute in b.
func attrs(b []byte, fn func(kind uint16, v []byte)) {
	for len(b) >= 4 {
		n := int(binary.NativeEndian.Uint16(b))
		if n < 4 || n > len(b) {
			return
		}
		fn(binary.NativeEndian.Uint16(b[2:])&nlaTypeMask, b[4:n])
		if n = (n + 3) &^ 3; n >= len(b) {
			return
		}
		b = b[n:]
	}
}

func netlinkConn(b []byte) (Conn, bool) {
	var c Conn
	var addr [2][2]netip.Addr
	var port [2][2]uint16
	attrs(b, func(kind uint16, v []byte) {
		switch kind {
		case 1, 2: // CTA_TUPLE_ORIG, CTA_TUPLE_REPLY
			way := int(kind) - 1
			attrs(v, func(kind uint16, v []byte) {
				switch kind {
				case 1: // CTA_TUPLE_IP: source and destination, IPv4 1 and 2, IPv6 3 and 4
					attrs(v, func(kind uint16, v []byte) {
						if a, ok := netip.AddrFromSlice(v); ok && kind >= 1 && kind <= 4 {
							addr[way][(kind-1)%2] = a
						}
					})
				case 2: // CTA_TUPLE_PROTO: number, source port, destination port
					attrs(v, func(kind uint16, v []byte) {
						switch {
						case kind == 1 && len(v) == 1:
							c.Protocol = protocolName(int(v[0]))
						case (kind == 2 || kind == 3) && len(v) == 2:
							port[way][kind-2] = binary.BigEndian.Uint16(v)
						}
					})
				}
			})
		case 3: // CTA_STATUS
			if len(v) == 4 {
				c.Answered = binary.BigEndian.Uint32(v)&statusSeen != 0
			}
		case 9, 10: // CTA_COUNTERS_ORIG, CTA_COUNTERS_REPLY
			attrs(v, func(kind uint16, v []byte) {
				if kind == 2 && len(v) == 8 { // CTA_COUNTERS_BYTES
					c.Bytes += binary.BigEndian.Uint64(v)
					c.Counted = true
				}
			})
		}
	})
	if c.Protocol == "" {
		return Conn{}, false
	}
	return finish(c, addr, port)
}
