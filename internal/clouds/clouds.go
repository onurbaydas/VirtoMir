// Package clouds manages the machines of public clouds with an account saved on this host
// (ADR-0089): list, power, create, resize, snapshots, firewall, fixed addresses, and what it all
// costs a month at list prices. One file per cloud; internal/hypervisors shows an account as one
// more platform. Nothing is installed in the cloud and nothing is kept about it here.
package clouds

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

// Machine is one row of the list.
type Machine struct {
	ID   string
	Name string
	// State: running, stopped, starting, failed or unknown.
	State     string
	Size      string
	VCPUs     int
	MemoryMiB int64
	Image     string
	Region    string
	Addresses []string // public ones first
	Created   time.Time
	// Monthly is what it costs a month at list prices when it runs all the time, without
	// traffic and tax; 0: nobody knows.
	Monthly  float64
	Currency string
}

// Disk of a machine; ID is what Grow takes.
type Disk struct {
	ID   string
	Name string
	GiB  int64
	Boot bool
}

// NIC of a machine.
type NIC struct{ Name, Network, MAC string }

// Snapshot of a machine.
type Snapshot struct {
	ID      string
	Name    string
	Created time.Time
}

// Rule lets something in.
type Rule struct {
	ID       string `json:"id"`
	Protocol string `json:"protocol"` // tcp, udp, icmp or any
	Ports    string `json:"ports"`    // "22", "8000-8100", or "" for all
	Source   string `json:"source"`   // a network like 0.0.0.0/0; other clouds' words for "their own machines" are kept as they are
	Note     string `json:"note,omitempty"`
	// Shared: other machines use the rule too, so it is not removed here.
	Shared bool `json:"shared,omitempty"`
}

// Firewall of a machine in its cloud. Without one everything gets in.
type Firewall struct {
	On    bool   `json:"on"`
	Rules []Rule `json:"rules"`
}

// Detail is everything a machine's page shows.
type Detail struct {
	Machine
	Disks     []Disk
	NICs      []NIC
	Snapshots []Snapshot
	Firewall  *Firewall // nil: it could not be read
	// Fixed: the public address stays when the machine is stopped.
	Fixed bool
	Raw   any
}

// Size a machine can have.
type Size struct {
	Name      string
	VCPUs     int
	MemoryMiB int64
	DiskGiB   int64 // 0: chosen apart
	Arch      string
	Monthly   float64
}

// Choice is an entry of a list; Arch says which sizes an image fits ("": all).
type Choice struct{ ID, Name, Arch string }

// Offer is what a new machine can be made of in one region.
type Offer struct {
	Sizes    []Size
	Images   []Choice
	Networks []Choice
	Currency string
	// Disk: the size of the disk is chosen; at least MinDisk GiB.
	Disk    bool
	MinDisk int64
	Missing string
}

// New is a machine to make. The key goes to the image's own user.
type New struct {
	Name    string
	Region  string
	Size    string
	Image   string
	Network string
	DiskGiB int64
	// SSHKey is not needed for a copy of a machine that came from here: it has its own users.
	SSHKey string
	Start  bool
}

// Provider is one account.
type Provider interface {
	// Check signs in and asks something small.
	Check(ctx context.Context) error
	Machines(ctx context.Context) ([]Machine, error)
	Machine(ctx context.Context, id string) (Detail, error)
	// Power: start, shutdown (the system switches itself off), poweroff or reboot.
	Power(ctx context.Context, id, action string) error
	Delete(ctx context.Context, id string) error
	Regions(ctx context.Context) ([]Choice, error)
	Offer(ctx context.Context, region string) (Offer, error)
	Create(ctx context.Context, n New, report func(string)) (id string, err error)
	Resize(ctx context.Context, id, size string, report func(string)) error
	// Snapshot takes, restores or deletes ("take", "restore", "delete") one of the boot disk.
	Snapshot(ctx context.Context, id, do, name string) error
	Allow(ctx context.Context, id string, r Rule) error
	Revoke(ctx context.Context, id, rule string) error
	// Link is the machine's page in the cloud's own console.
	Link(id string) string
	Close()
}

// Fixer can give a machine a public address that stays, and take it back.
type Fixer interface {
	Fix(ctx context.Context, id string, on bool) error
}

// Grower can make a disk larger; the system inside sees it at the next start at the latest.
type Grower interface {
	Grow(ctx context.Context, id, disk string, gib int64) error
}

// Copier knows how internal/imports calls a machine, and with which account it is copied.
type Copier interface {
	CopyFrom(ctx context.Context, id string) (imports.Cloud, string, error)
}

// Open makes the provider of an account; nothing is sent yet.
func Open(c imports.Cloud) (Provider, error) { return open(c, Transport) }

// Transport is a cloud that tests made up; nil: the real ones.
var Transport http.RoundTripper

func open(c imports.Cloud, t http.RoundTripper) (Provider, error) {
	s, err := imports.DialCloud(c, t)
	if err != nil {
		return nil, err
	}
	b := base{CloudSession: s, c: c}
	switch c.Kind {
	case imports.AWS:
		return &aws{base: b}, nil
	case imports.Azure:
		return &azure{base: b}, nil
	case imports.Google:
		return &google{base: b}, nil
	case imports.Oracle:
		return &oracle{base: b}, nil
	case imports.Hetzner:
		return &hetzner{base: b}, nil
	case imports.DigitalOcean:
		return &digitalocean{base: b}, nil
	case imports.Vultr:
		return &vultr{base: b}, nil
	case imports.Linode:
		return &linode{base: b}, nil
	case imports.Scaleway:
		return &scaleway{base: b}, nil
	}
	return nil, imports.Invalidf("VirtoMir cannot manage machines of the cloud %q.", c.Kind)
}

type base struct {
	*imports.CloudSession
	c imports.Cloud
}

// ---- shared by the drivers ---------------------------------------------------------------------

var pollEvery = 3 * time.Second // shorter in tests

// wait asks until check says it is done, for at most limit.
func wait(ctx context.Context, what string, limit time.Duration, check func() (bool, error)) error {
	for end := time.Now().Add(limit); ; {
		ok, err := check()
		if ok || err != nil {
			return err
		}
		if time.Now().After(end) {
			return imports.Sourcef("%s did not get ready within %s.", what, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

func notFound(err error) bool { return imports.StatusOf(err) == http.StatusNotFound }

var noMachine = func() error { return missing("the machine") }

func missing(what string) error { return &gone{what} }

type gone struct{ what string }

func (g *gone) Error() string        { return "the cloud does not know " + g.what + " (any more)" }
func (g *gone) Is(target error) bool { return target == ErrGone }

// ErrGone is what a machine or snapshot that does not exist answers with.
var ErrGone = errors.New("gone")

var plainID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._()-]{0,254}$`)

// split takes an ID made of a place and a name apart.
func split(id string) (place, name string, err error) {
	place, name, ok := strings.Cut(id, "~")
	if !ok || !plainID.MatchString(place) || !plainID.MatchString(name) {
		return "", "", noMachine()
	}
	return place, name, nil
}

func plainOnly(id string) error {
	if !plainID.MatchString(id) {
		return noMachine()
	}
	return nil
}

func digits(id string) error {
	if id == "" || strings.Trim(id, "0123456789") != "" {
		return noMachine()
	}
	return nil
}

func esc(s string) string { return url.PathEscape(s) }

// ports reads "22" or "8000-8100"; "" is every port.
func ports(s string) (from, to int, err error) {
	if s == "" {
		return 1, 65535, nil
	}
	a, b, two := strings.Cut(s, "-")
	if !two {
		b = a
	}
	from, e1 := strconv.Atoi(strings.TrimSpace(a))
	to, e2 := strconv.Atoi(strings.TrimSpace(b))
	if e1 != nil || e2 != nil || from < 1 || to > 65535 || from > to {
		return 0, 0, imports.Invalidf("A port is a number from 1 to 65535, or a range like 8000-8100.")
	}
	return from, to, nil
}

// span writes ports back; all of them are "".
func span(from, to int) string {
	switch {
	case from <= 1 && to >= 65535 || from == 0 && to == 0 || from < 0:
		return ""
	case from == to || to == 0:
		return strconv.Itoa(from)
	}
	return fmt.Sprintf("%d-%d", from, to)
}

// Check makes a rule one that every cloud takes.
func (r *Rule) Check() error {
	r.Protocol, r.Ports, r.Source = strings.ToLower(strings.TrimSpace(r.Protocol)), strings.ReplaceAll(r.Ports, " ", ""), strings.TrimSpace(r.Source)
	if !slices.Contains([]string{"tcp", "udp", "icmp"}, r.Protocol) {
		return imports.Invalidf("Choose TCP, UDP or ICMP.")
	}
	if r.Protocol == "icmp" {
		r.Ports = ""
	} else if from, to, err := ports(r.Ports); err != nil {
		return err
	} else {
		r.Ports = span(from, to)
	}
	if r.Source == "" {
		r.Source = "0.0.0.0/0"
	}
	if a, err := netip.ParseAddr(r.Source); err == nil && a.Zone() == "" {
		r.Source = netip.PrefixFrom(a, a.BitLen()).String()
	}
	p, err := netip.ParsePrefix(r.Source)
	if err != nil {
		return imports.Invalidf("Where from is an address or a network like 203.0.113.0/24.")
	}
	r.Source = p.Masked().String()
	return nil
}

func v6(source string) bool { return strings.Contains(source, ":") }

// starter are the rules a firewall gets that is switched on by its first rule: whoever is signed
// in over SSH stays so, and pings are answered.
func starter(r Rule) []Rule {
	out := []Rule{{Protocol: "tcp", Ports: "22", Source: "0.0.0.0/0"}, {Protocol: "tcp", Ports: "22", Source: "::/0"}, {Protocol: "icmp", Source: "0.0.0.0/0"}}
	if !slices.ContainsFunc(out, func(x Rule) bool { return x.same(r) }) {
		out = append(out, r)
	}
	return out
}

func (r Rule) same(o Rule) bool {
	return r.Protocol == o.Protocol && r.Ports == o.Ports && r.Source == o.Source
}

// ruleID names a rule by what it says, for clouds that give rules no ID.
func (r Rule) ruleID() string {
	return strings.NewReplacer("/", "_", ":", ".").Replace(r.Protocol + "-" + r.Ports + "-" + r.Source)
}

func find(list []Rule, id string) (Rule, error) {
	i := slices.IndexFunc(list, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return Rule{}, missing("this rule")
	}
	if list[i].Shared {
		return Rule{}, imports.Invalidf("Other machines use this rule too: change it in the cloud's own console.")
	}
	return list[i], nil
}

func snapshot(list []Snapshot, name string) (Snapshot, error) {
	i := slices.IndexFunc(list, func(s Snapshot) bool { return s.Name == name })
	if i < 0 {
		return Snapshot{}, missing("the snapshot " + name)
	}
	return list[i], nil
}

// off refuses what needs a stopped machine.
func (m Machine) off() error {
	if m.State != "stopped" {
		return imports.Invalidf("%s is not switched off; stop it first.", m.Name)
	}
	return nil
}

func round(x float64) float64 { return math.Round(x*100) / 100 }

// month has 730 hours on every price list.
func month(hour float64) float64 { return round(hour * 730) }

func number(s string) float64 { f, _ := strconv.ParseFloat(s, 64); return f }

func bySize(a, b Size) int {
	if (a.Monthly == 0) != (b.Monthly == 0) { // unknown prices last
		return cmp.Compare(b.Monthly, a.Monthly)
	}
	return cmp.Or(cmp.Compare(a.Monthly, b.Monthly), cmp.Compare(a.VCPUs, b.VCPUs), cmp.Compare(a.MemoryMiB, b.MemoryMiB), cmp.Compare(a.Name, b.Name))
}

// Sorted puts the cheapest size first.
func Sorted(sizes []Size) []Size { return slices.SortedFunc(slices.Values(sizes), bySize) }

func byName(a, b Choice) int { return cmp.Compare(a.Name, b.Name) }

// regionFirst puts the account's own region in front.
func regionFirst(list []Choice, first string) []Choice {
	slices.SortFunc(list, byName)
	if i := slices.IndexFunc(list, func(c Choice) bool { return c.ID == first }); i > 0 {
		c := list[i]
		list = slices.Insert(slices.Delete(list, i, i+1), 0, c)
	}
	return list
}

func rfc(s string) time.Time {
	for _, f := range []string{time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(f, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// raw is a machine as the cloud describes it, for reading.
func raw(b json.RawMessage) any {
	var v any
	_ = json.Unmarshal(b, &v)
	return v
}

// both decodes an answer into into and keeps it as it came.
type both[T any] struct {
	v   T
	raw json.RawMessage
}

func (b *both[T]) UnmarshalJSON(x []byte) error {
	b.raw = slices.Clone(x)
	return json.Unmarshal(x, &b.v)
}

// kept is an answer that does not change often: price lists, sizes. It is fetched in the
// background, once however many ask, so that a slow price list holds up nobody.
type kept[T any] struct {
	mu sync.Mutex
	m  map[string]*keptOne[T]
}

type keptOne[T any] struct {
	done  chan struct{}
	v     T
	err   error
	until time.Time
}

// get waits for the answer. Good ones are kept for a day, failures for a quarter of an hour:
// an account that may not read prices still lists its machines quickly.
func (k *kept[T]) get(ctx context.Context, key string, ask func(context.Context) (T, error)) (T, error) {
	k.mu.Lock()
	o := k.m[key]
	if o != nil {
		select {
		case <-o.done:
			if time.Now().After(o.until) {
				o = nil
			}
		default:
		}
	}
	if o == nil {
		o = &keptOne[T]{done: make(chan struct{})}
		if k.m == nil {
			k.m = map[string]*keptOne[T]{}
		}
		k.m[key] = o
		go func() {
			own, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
			defer cancel()
			defer close(o.done)
			o.v, o.err = ask(own)
			o.until = time.Now().Add(24 * time.Hour)
			if o.err != nil {
				o.until = time.Now().Add(15 * time.Minute)
			}
		}()
	}
	k.mu.Unlock()
	select {
	case <-o.done:
		return o.v, o.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

// maybe is get for what a page can do without: it waits a moment only, longer in an Offer.
func (k *kept[T]) maybe(ctx context.Context, key string, ask func(context.Context) (T, error)) T {
	limit := 3 * time.Second
	if ctx.Value(patient{}) != nil {
		limit = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	v, _ := k.get(ctx, key, ask)
	return v
}

type patient struct{}

// patiently waits for prices: whoever chooses a size wants to see them.
func patiently(ctx context.Context) context.Context { return context.WithValue(ctx, patient{}, true) }

// keyName is what an SSH key put into an account is called.
func keyName(key string) string {
	f := strings.Fields(key)
	if len(f) > 2 {
		return "virtomir " + f[2]
	}
	return "virtomir"
}

// sameKey compares two public keys without their comments.
func sameKey(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
}

// mark is how VirtoMir's own things in a cloud are named.
const mark = "virtomir"

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K { return slices.Sorted(maps.Keys(m)) }
