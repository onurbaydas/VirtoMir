// Package snmp makes VirtoMir visible to network monitoring (#91): an AgentX sub-agent
// (RFC 2741) of the host's own snmpd, so VirtoMir opens no port, and traps for alerts. The
// objects are described in contrib/snmp/VIRTOMIR-MIB.txt.
package snmp

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"sort"
	"sync"
	"time"
)

// DefaultSocket is where snmpd's AgentX master listens.
const DefaultSocket = "/var/agentx/master"

// OID is an object identifier.
type OID []uint32

func compare(a, b OID) int { return slices.Compare(a, b) }

func (o OID) under(prefix OID) bool {
	return len(o) >= len(prefix) && compare(o[:len(prefix)], prefix) == 0
}

func (o OID) with(n ...uint32) OID { return append(slices.Clone(o), n...) }

// Var is one object with its value: an int32, a Gauge or a string.
type Var struct {
	OID   OID
	Value any
}

// Gauge is an unsigned 32-bit value that stays at its maximum rather than wrapping.
type Gauge uint32

// ToGauge caps v.
func ToGauge(v float64) Gauge {
	switch {
	case !(v > 0):
		return 0
	case v >= 1<<32-1:
		return 1<<32 - 1
	}
	return Gauge(v)
}

// The PDU types and flags of RFC 2741 that are used.
const (
	pduOpen     = 1
	pduClose    = 2
	pduRegister = 3
	pduGet      = 5
	pduGetNext  = 6
	pduGetBulk  = 7
	pduTestSet  = 8
	pduCommit   = 9
	pduUndo     = 10
	pduCleanup  = 11
	pduResponse = 18

	flagNonDefaultContext = 1 << 3
	flagNetworkOrder      = 1 << 4

	typeInteger = 2
	typeString  = 4
	typeGauge   = 66
	typeNoSuch  = 129 // noSuchInstance
	typeEnd     = 130 // endOfMibView

	errNotWritable = 17
)

type header struct {
	Type, Flags                     byte
	Session, Transaction, Packet, N uint32
}

// Agent keeps a session with the master agent.
type Agent struct {
	Socket string
	Root   OID
	Descr  string
	// Walk returns every object, in any order. Its answer is used for a few seconds, so one
	// poll of a table does not read the host again for each cell.
	Walk func() []Var
	Log  *slog.Logger

	mu        sync.Mutex
	connected bool
	lastErr   error
	vars      []Var
	at        time.Time
}

// State tells whether the master agent talks to VirtoMir, and why not.
func (a *Agent) State() (connected bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.connected, a.lastErr
}

func (a *Agent) set(connected bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.connected, a.lastErr = connected, err
}

// Run stays connected until ctx ends; snmpd may come and go.
func (a *Agent) Run(ctx context.Context) {
	logged := ""
	for ctx.Err() == nil {
		err := a.serve(ctx)
		a.set(false, err)
		if err != nil && ctx.Err() == nil && err.Error() != logged {
			logged = err.Error()
			a.Log.Info("SNMP: no session with snmpd", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
	}
	a.set(false, nil)
}

func (a *Agent) serve(ctx context.Context) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", a.Socket)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("snmpd offers no AgentX socket (it is not running, or its configuration lacks \"master agentx\")")
		}
		return err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	r := bufio.NewReader(c)
	var out payload
	out.b = append(out.b, 0, 0, 0, 0) // default timeout
	out.oid(a.Root, false)
	out.str(a.Descr)
	h, _, err := call(c, r, header{Type: pduOpen, Packet: 1}, out.b)
	if err != nil {
		return err
	}
	session := h.Session
	out = payload{b: []byte{0, 127, 0, 0}} // timeout, priority, no range
	out.oid(a.Root, false)
	if _, _, err := call(c, r, header{Type: pduRegister, Session: session, Packet: 2}, out.b); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	a.set(true, nil)
	a.Log.Info("SNMP: serving through snmpd")
	for {
		h, body, err := read(r)
		if err != nil {
			return err
		}
		var res []byte
		switch h.Type {
		case pduClose:
			return errors.New("snmpd closed the session")
		case pduResponse, pduCleanup:
			continue // no answer
		case pduGet, pduGetNext, pduGetBulk:
			if res, err = a.answer(h, body); err != nil {
				return err
			}
		case pduTestSet, pduCommit, pduUndo:
			res = result(errNotWritable, 1)
		default:
			res = result(0, 0)
		}
		h.Type, h.Flags = pduResponse, flagNetworkOrder
		if err := write(c, h, res); err != nil {
			return err
		}
	}
}

func result(code, index uint16) []byte {
	b := make([]byte, 8) // sysUpTime 0: the master fills in its own
	binary.BigEndian.PutUint16(b[4:], code)
	binary.BigEndian.PutUint16(b[6:], index)
	return b
}

func call(c net.Conn, r *bufio.Reader, h header, body []byte) (header, []byte, error) {
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = c.SetDeadline(time.Time{}) }()
	h.Flags = flagNetworkOrder
	if err := write(c, h, body); err != nil {
		return h, nil, err
	}
	got, res, err := read(r)
	if err != nil {
		return got, nil, err
	}
	if got.Type != pduResponse || len(res) < 8 {
		return got, nil, errors.New("snmpd gave an unexpected answer")
	}
	if code := binary.BigEndian.Uint16(res[4:]); code != 0 {
		return got, nil, fmt.Errorf("snmpd refused with AgentX error %d", code)
	}
	return got, res[8:], nil
}

func write(w io.Writer, h header, body []byte) error {
	b := make([]byte, 20, 20+len(body))
	b[0], b[1], b[2] = 1, h.Type, h.Flags
	for i, v := range []uint32{h.Session, h.Transaction, h.Packet, uint32(len(body))} {
		binary.BigEndian.PutUint32(b[4+4*i:], v)
	}
	_, err := w.Write(append(b, body...))
	return err
}

// read returns a PDU with its numbers turned into network order.
func read(r io.Reader) (header, []byte, error) {
	b := make([]byte, 20)
	if _, err := io.ReadFull(r, b); err != nil {
		return header{}, nil, err
	}
	if b[0] != 1 {
		return header{}, nil, fmt.Errorf("AgentX version %d", b[0])
	}
	h := header{Type: b[1], Flags: b[2]}
	order := h.order()
	h.Session, h.Transaction, h.Packet, h.N = order.Uint32(b[4:]), order.Uint32(b[8:]), order.Uint32(b[12:]), order.Uint32(b[16:])
	if h.N > 1<<20 || h.N%4 != 0 {
		return h, nil, errors.New("a PDU of impossible size")
	}
	body := make([]byte, h.N)
	_, err := io.ReadFull(r, body)
	return h, body, err
}

func (h header) order() binary.ByteOrder {
	if h.Flags&flagNetworkOrder != 0 {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

// payload builds a body in network order.
type payload struct{ b []byte }

func (p *payload) u32(v uint32) { p.b = binary.BigEndian.AppendUint32(p.b, v) }

func (p *payload) oid(o OID, include bool) {
	inc := byte(0)
	if include {
		inc = 1
	}
	prefix := byte(0)
	if len(o) > 5 && slices.Equal(o[:4], OID{1, 3, 6, 1}) && o[4] <= 255 {
		prefix, o = byte(o[4]), o[5:]
	}
	p.b = append(p.b, byte(len(o)), prefix, inc, 0)
	for _, n := range o {
		p.u32(n)
	}
}

func (p *payload) str(s string) {
	p.u32(uint32(len(s)))
	p.b = append(p.b, s...)
	for len(p.b)%4 != 0 {
		p.b = append(p.b, 0)
	}
}

func (p *payload) bind(o OID, v any) {
	typ := func(t byte) { p.b = append(p.b, 0, t, 0, 0) }
	switch v := v.(type) {
	case int32:
		typ(typeInteger)
		p.oid(o, false)
		p.u32(uint32(v))
	case Gauge:
		typ(typeGauge)
		p.oid(o, false)
		p.u32(uint32(v))
	case string:
		typ(typeString)
		p.oid(o, false)
		p.str(v[:min(len(v), 255)])
	case byte: // typeNoSuch or typeEnd
		typ(v)
		p.oid(o, false)
	}
}

// parser reads a body in the byte order of its PDU.
type parser struct {
	b     []byte
	order binary.ByteOrder
	err   error
}

func (p *parser) take(n int) []byte {
	if p.err != nil || len(p.b) < n {
		p.err = errors.New("a PDU that ends too early")
		return make([]byte, n)
	}
	b := p.b[:n]
	p.b = p.b[n:]
	return b
}

func (p *parser) oid() (o OID, include bool) {
	h := p.take(4)
	if h[1] != 0 {
		o = OID{1, 3, 6, 1, uint32(h[1])}
	}
	if h[0] > 128 {
		p.err = errors.New("an OID of impossible size")
		return nil, false
	}
	for range h[0] {
		o = append(o, p.order.Uint32(p.take(4)))
	}
	return o, h[2] != 0
}

// tree is every object, sorted, at most a few seconds old.
func (a *Agent) tree() []Var {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.vars == nil || time.Since(a.at) > 3*time.Second {
		vars := a.Walk()
		sort.Slice(vars, func(i, j int) bool { return compare(vars[i].OID, vars[j].OID) < 0 })
		a.vars, a.at = vars, time.Now()
	}
	return a.vars
}

func (a *Agent) answer(h header, body []byte) ([]byte, error) {
	p := parser{b: body, order: h.order()}
	if h.Flags&flagNonDefaultContext != 0 {
		n := int(p.order.Uint32(p.take(4)))
		if n > len(p.b) {
			return nil, errors.New("a PDU that ends too early")
		}
		p.take((n + 3) / 4 * 4)
	}
	nonRepeaters, repeat := 0, 1
	if h.Type == pduGetBulk {
		b := p.take(4)
		nonRepeaters, repeat = int(p.order.Uint16(b)), int(p.order.Uint16(b[2:]))
	}
	type ask struct {
		from, to OID
		include  bool
	}
	var asks []ask
	for p.err == nil && len(p.b) > 0 {
		from, inc := p.oid()
		to, _ := p.oid()
		asks = append(asks, ask{from, to, inc})
	}
	if p.err != nil {
		return nil, p.err
	}
	vars := a.tree()
	out := payload{b: result(0, 0)}
	find := func(o OID) (int, bool) {
		return slices.BinarySearchFunc(vars, o, func(v Var, o OID) int { return compare(v.OID, o) })
	}
	if h.Type == pduGet {
		for _, q := range asks {
			if i, ok := find(q.from); ok {
				out.bind(q.from, vars[i].Value)
			} else {
				out.bind(q.from, byte(typeNoSuch))
			}
		}
		return out.b, nil
	}
	next := func(q *ask) bool {
		i, exact := find(q.from)
		if exact && !q.include {
			i++
		}
		if i >= len(vars) || len(q.to) > 0 && compare(vars[i].OID, q.to) >= 0 {
			out.bind(q.from, byte(typeEnd))
			return false
		}
		out.bind(vars[i].OID, vars[i].Value)
		q.from, q.include = vars[i].OID, false
		return true
	}
	nonRepeaters = min(nonRepeaters, len(asks))
	if h.Type == pduGetNext {
		nonRepeaters = len(asks)
	}
	for i := range asks[:nonRepeaters] {
		next(&asks[i])
	}
	for range repeat {
		more := false
		for i := nonRepeaters; i < len(asks); i++ {
			more = next(&asks[i]) || more
		}
		if !more || len(out.b) > 32<<10 { // the master asks again for the rest
			break
		}
	}
	return out.b, nil
}
