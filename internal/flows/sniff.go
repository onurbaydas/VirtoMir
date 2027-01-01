package flows

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Connections between machines of one bridge never reach the connection table unless the
// kernel is told to filter bridges. tcpdump sees them all the same: it reads the packets that
// open and answer TCP connections, without promiscuous mode and without changing anything.

// SniffFilter takes the packets that open and answer TCP connections, and nothing else.
const SniffFilter = "(ip and tcp[tcpflags] & tcp-syn != 0) or (ip6 and ip6[6] = 6 and ip6[53] & 2 != 0)"

// SniffArgs are tcpdump's arguments: every interface, headers only, one line per packet.
func SniffArgs() []string {
	return []string{"-i", "any", "-p", "-nn", "-l", "-tt", "-s", "96", "--immediate-mode", SniffFilter}
}

var sniffRE = regexp.MustCompile(`\bIP6? ([0-9a-f.:]+)\.(\d+) > ([0-9a-f.:]+)\.(\d+): Flags \[([A-Z.]+)\]`)

// sniffLine reads one line of tcpdump: an opened connection, or the answer to one.
func sniffLine(l string) (Conn, bool) {
	m := sniffRE.FindStringSubmatch(l)
	if m == nil || !strings.Contains(m[5], "S") {
		return Conn{}, false
	}
	end := func(a, p string) (netip.AddrPort, bool) {
		ip, err := netip.ParseAddr(a)
		n, err2 := strconv.ParseUint(p, 10, 16)
		return netip.AddrPortFrom(ip, uint16(n)), err == nil && err2 == nil
	}
	from, ok1 := end(m[1], m[2])
	to, ok2 := end(m[3], m[4])
	if !ok1 || !ok2 {
		return Conn{}, false
	}
	if strings.Contains(m[5], ".") { // SYN and ACK: the server answers
		return Conn{Protocol: "tcp", From: to, To: from, Answered: true}, true
	}
	return Conn{Protocol: "tcp", From: from, To: to}, true
}

// maxSniffed connections wait for the next look; a flood does not fill the memory.
const maxSniffed = 20000

// Sniffer keeps tcpdump running while it is switched on.
type Sniffer struct {
	// Start runs the program and returns its output; replaced in tests.
	Start func(ctx context.Context, args []string) (io.ReadCloser, error)

	mu      sync.Mutex
	waiting map[[2]netip.AddrPort]Conn
	err     string
	cancel  context.CancelFunc
}

func startTcpdump(ctx context.Context, args []string) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, "tcpdump", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var said strings.Builder
	cmd.Stderr = &said
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("tcpdump is needed for this: %w", err)
	}
	return &process{ReadCloser: out, cmd: cmd, said: &said}, nil
}

type process struct {
	io.ReadCloser
	cmd  *exec.Cmd
	said *strings.Builder
}

// Close waits for the end and says why it came.
func (p *process) Close() error {
	_ = p.ReadCloser.Close()
	err := p.cmd.Wait()
	if err != nil && p.said.Len() > 0 {
		s := strings.TrimSpace(p.said.String())
		return fmt.Errorf("tcpdump: %s", s[strings.LastIndex(s, "\n")+1:])
	}
	return err
}

// Set switches it on or off.
func (s *Sniffer) Set(ctx context.Context, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on == (s.cancel != nil) {
		return
	}
	if !on {
		s.cancel()
		s.cancel, s.waiting, s.err = nil, nil, ""
		return
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.waiting = map[[2]netip.AddrPort]Conn{}
	go s.run(ctx)
}

func (s *Sniffer) run(ctx context.Context) {
	start := s.Start
	if start == nil {
		start = startTcpdump
	}
	for ctx.Err() == nil {
		out, err := start(ctx, SniffArgs())
		if err == nil {
			s.note("")
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				if c, ok := sniffLine(sc.Text()); ok {
					s.take(c)
				}
			}
			err = out.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.note(err.Error())
		}
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
		}
	}
}

func (s *Sniffer) note(err string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.err = err
	}
}

// take keeps one connection once, however many interfaces its packets passed.
func (s *Sniffer) take(c Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]netip.AddrPort{c.From, c.To}
	if old, ok := s.waiting[k]; ok {
		c.Answered = c.Answered || old.Answered
	} else if s.waiting == nil || len(s.waiting) >= maxSniffed {
		return
	}
	s.waiting[k] = c
}

// Drain hands over what was seen since the last time.
func (s *Sniffer) Drain() (out []Conn, on bool, err string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.waiting {
		out = append(out, c)
	}
	clear(s.waiting)
	return out, s.cancel != nil, s.err
}
