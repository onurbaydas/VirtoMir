package journal

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// wire is the least an NBD client can do.
type wire struct{ c net.Conn }

func dialWire(addr, name string) (*wire, error) {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	be := binary.BigEndian
	b := make([]byte, 18)
	if _, err := io.ReadFull(c, b); err != nil {
		return nil, err
	}
	o := be.AppendUint32(nil, 3)
	o = be.AppendUint64(o, nbdOptMagic)
	o = be.AppendUint32(o, 1)
	o = be.AppendUint32(o, uint32(len(name)))
	if _, err := c.Write(append(o, name...)); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(c, make([]byte, 10)); err != nil {
		return nil, fmt.Errorf("export refused: %w", err)
	}
	return &wire{c}, nil
}

func (w *wire) write(off int64, p []byte) error {
	be := binary.BigEndian
	b := be.AppendUint32(nil, nbdReqMagic)
	b = be.AppendUint16(b, 0)
	b = be.AppendUint16(b, 1)
	b = be.AppendUint64(b, 1)
	b = be.AppendUint64(b, uint64(off))
	b = be.AppendUint32(b, uint32(len(p)))
	if _, err := w.c.Write(append(b, p...)); err != nil {
		return err
	}
	r := make([]byte, 16)
	if _, err := io.ReadFull(w.c, r); err != nil {
		return err
	}
	if e := be.Uint32(r[4:]); e != 0 {
		return fmt.Errorf("error %d", e)
	}
	return nil
}

const fakeUUID = "11111111-2222-3333-4444-555555555555"

// fakeHost has one machine whose disks are in memory, mirrored the way QEMU does it.
type fakeHost struct {
	mu      sync.Mutex
	pool    string
	running bool
	disks   [][]byte
	mirrors map[string]*wire
	starts  int
	refuse  error
	made    map[string][][]byte
	swapped [][]byte
	changed []Extent // for interval mode, disk 0
	point   int
	// captured: it writes into an extra image.
	captured bool
	memory   []byte
	gone     bool
}

func (f *fakeHost) JournalMachine(uuid string) (Machine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if uuid != fakeUUID || f.gone {
		return Machine{}, errors.New("no such machine")
	}
	m := Machine{UUID: uuid, Name: "db", Running: f.running, XML: "<domain/>", Qcow2: true}
	for i, d := range f.disks {
		m.Disks = append(m.Disks, MachineDisk{Disk: Disk{fmt.Sprintf("vd%c", 'a'+i), int64(len(d))}, Path: f.pool})
	}
	return m, nil
}

func (f *fakeHost) StartMirror(_, disk string, t Target, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	w, err := dialWire(net.JoinHostPort(t.Host, t.Port), t.Export)
	if err != nil {
		return err
	}
	if err := w.write(0, f.disks[disk[2]-'a']); err != nil {
		return err
	}
	f.mirrors[disk] = w
	f.starts++
	return nil
}

func (f *fakeHost) MirrorState(_, disk string) (Mirror, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Mirror{Ours: f.mirrors[disk] != nil, Ready: true}, nil
}
func (f *fakeHost) MirrorRate(string, string, int64) error { return nil }
func (f *fakeHost) StopMirror(_, disk string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.mirrors[disk]; w != nil {
		_ = w.c.Close()
		delete(f.mirrors, disk)
	}
	return nil
}

func (f *fakeHost) guest(i int, off int64, p []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copy(f.disks[i][off:], p)
	d := fmt.Sprintf("vd%c", 'a'+i)
	if w := f.mirrors[d]; w != nil && w.write(off, p) != nil {
		delete(f.mirrors, d)
	}
	f.changed = append(f.changed, Extent{off, int64(len(p))})
}

func (f *fakeHost) Changes(_ context.Context, _, from string, do func(ChangeSet) error) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := f.changed
	if from == "" {
		runs = []Extent{{0, int64(len(f.disks[0]))}}
	} else if from != fmt.Sprint("cp", f.point) {
		return "", errors.New("wrong checkpoint " + from)
	}
	err := do(ChangeSet{At: time.Now(), Incremental: from != "", Each: func(_ string, data func(int64, []byte) error, _ func(int64, int64) error) error {
		for _, r := range runs {
			if err := data(r.Offset, f.disks[0][r.Offset:r.Offset+r.Length]); err != nil {
				return err
			}
		}
		return nil
	}})
	if err != nil {
		return "", err
	}
	f.changed = nil
	f.point++
	return fmt.Sprint("cp", f.point), nil
}

func (f *fakeHost) PoolFolders() (map[string]string, error) {
	return map[string]string{"second": f.pool}, nil
}

func (f *fakeHost) MakeMachine(_ context.Context, xml string, disks []Disk, n NewMachine, fill func(int, DiskWriter) error) (string, []string, error) {
	var out [][]byte
	for i, d := range disks {
		b := make([]byte, d.Size)
		if err := fill(i, func(off int64, p []byte) error { copy(b[off:], p); return nil }); err != nil {
			return "", nil, err
		}
		out = append(out, b)
	}
	f.made[n.Name] = out
	return "new", nil, nil
}

func (f *fakeHost) SwapDisks(_ context.Context, _ string, disks []Disk, create func(int, string) error) ([]Image, error) {
	dir, err := os.MkdirTemp(f.pool, "swap")
	if err != nil {
		return nil, err
	}
	for i, d := range disks {
		p := filepath.Join(dir, d.Target)
		if err := create(i, p); err != nil {
			return nil, err
		}
	}
	return []Image{{"vda", "/old", "qcow2"}}, nil
}

// Capture is every byte the first time, then what the guest wrote since.
func (f *fakeHost) Capture(ctx context.Context, _, file string, do func(ChangeSet) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	if err := os.WriteFile(file, f.disks[0], 0o600); err != nil { // the memory knows the disk
		return err
	}
	runs, whole := f.changed, !f.captured
	if whole {
		runs = []Extent{{0, int64(len(f.disks[0]))}}
	}
	f.captured, f.changed = true, nil
	return do(ChangeSet{At: time.Now(), Incremental: !whole, Each: func(_ string, data func(int64, []byte) error, _ func(int64, int64) error) error {
		for _, r := range runs {
			if err := data(r.Offset, f.disks[0][r.Offset:r.Offset+r.Length]); err != nil {
				return err
			}
		}
		return nil
	}})
}
func (f *fakeHost) Uncapture(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.captured = false
	return nil
}
func (f *fakeHost) RunOn(_ context.Context, _, file string) (notes []string, err error) {
	f.memory, err = os.ReadFile(file)
	return nil, err
}
func (f *fakeHost) PointDisks(_ string, images []Image) ([]Image, error) {
	return []Image{{"vda", "/instead-of-" + images[0].Path[1:], "qcow2"}}, nil
}

type alertLog struct {
	mu   sync.Mutex
	last error
	n    int
}

func startManager(t *testing.T, f *fakeHost, state, self string) (*Manager, *alertLog, func()) {
	t.Helper()
	m, err := OpenManager(state, self, f, slog.New(slog.DiscardHandler))
	must(t, err)
	m.tickEvery, m.beatEvery, m.backoff = 5*time.Millisecond, 20*time.Millisecond, 50*time.Millisecond
	m.Options = Options{MinFree: 1, SyncEvery: 20 * time.Millisecond}
	a := &alertLog{}
	m.Alert = func(_, _ string, err error) { a.mu.Lock(); a.last = err; a.n++; a.mu.Unlock() }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(ctx) }()
	stop := sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	eventually(t, "the manager runs", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.ctx != nil })
	return m, a, stop
}

func newFake(t *testing.T) *fakeHost {
	return &fakeHost{pool: t.TempDir(), running: true, disks: [][]byte{make([]byte, 1<<20), make([]byte, 1<<20)}, mirrors: map[string]*wire{}, made: map[string][][]byte{}}
}

func waitState(t *testing.T, m *Manager, state string) {
	t.Helper()
	eventually(t, "state "+state, func() bool { i, err := m.Get(fakeUUID); return err == nil && i.State == state })
}

var settings = Settings{Mode: Continuous, Pool: "second", KeepHours: 24, MaxGiB: 1, Enabled: true}

func fill(b byte, n int) []byte { return bytes.Repeat([]byte{b}, n) }

func TestManagerContinuous(t *testing.T) {
	f := newFake(t)
	f.guest(0, 0, fill(1, 4096))
	state := filepath.Join(t.TempDir(), "journal.json")
	m, a, stop := startManager(t, f, state, "host-a")
	if _, err := m.Put(fakeUUID, Settings{Mode: Continuous, Pool: "nowhere", KeepHours: 1, MaxGiB: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	_, err := m.Put(fakeUUID, settings)
	must(t, err)
	waitState(t, m, StateLive)
	f.guest(1, 8192, fill(2, 512))
	before, err := m.Bookmark(fakeUUID, "before the update", time.Time{})
	must(t, err)
	f.guest(0, 0, fill(3, 4096))

	_, _, err = m.MakeMachine(context.Background(), fakeUUID, before.At, NewMachine{Name: "then"}, func(string) {})
	must(t, err)
	if d := f.made["then"]; d[0][0] != 1 || d[1][8192] != 2 {
		t.Fatal("not the state of the bookmark")
	}
	_, _, err = m.MakeMachine(context.Background(), fakeUUID, time.Time{}, NewMachine{Name: "now"}, func(string) {})
	must(t, err)
	if !bytes.Equal(f.made["now"][0], f.disks[0]) {
		t.Fatal("not the newest state")
	}

	// A lost connection raises an alert, and the protection comes back on its own.
	f.mu.Lock()
	f.refuse = errors.New("no")
	_ = f.mirrors["vda"].c.Close()
	f.mu.Unlock()
	waitState(t, m, StateWaiting)
	a.mu.Lock()
	if a.last == nil {
		t.Fatal("no alert")
	}
	a.mu.Unlock()
	f.guest(1, 0, fill(9, 512)) // missed, found by the comparison
	f.mu.Lock()
	f.refuse = nil
	f.mu.Unlock()
	waitState(t, m, StateLive)
	a.mu.Lock()
	if a.last != nil {
		t.Fatal("the alert was not resolved")
	}
	a.mu.Unlock()
	if i, _ := m.Get(fakeUUID); len(i.Timeline.Spans) != 2 {
		t.Fatalf("%+v", i.Timeline.Spans)
	}

	// A backup needs the disks.
	release := m.Hold(fakeUUID)
	if n := len(f.mirrors); n != 0 {
		t.Fatal(n, "mirrors during a hold")
	}
	release()
	waitState(t, m, StateLive)

	// Going back needs the machine off.
	if _, err := m.GoBack(context.Background(), fakeUUID, before.At, func(string) {}); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.running = false
	_ = f.mirrors["vda"].c.Close()
	f.mu.Unlock()
	waitState(t, m, StateOff)
	a.mu.Lock()
	if a.last != nil {
		t.Fatal("a shutdown is no failure:", a.last)
	}
	a.mu.Unlock()
	if !toolMissing("qemu-img", "qemu-nbd") {
		_, err = m.GoBack(context.Background(), fakeUUID, before.At, func(string) {})
		must(t, err)
		must(t, m.UndoGoBack(fakeUUID))
		if i, _ := m.Get(fakeUUID); i.Undo == nil || i.Undo.Images[0].Path != "/instead-of-old" {
			t.Fatalf("%+v", i.Undo)
		}
	}

	// After a restart everything is still there.
	stop()
	m, _, _ = startManager(t, f, state, "host-a")
	if at, err := m.Moment(fakeUUID, before.At); err != nil || !at.Equal(before.At) {
		t.Fatal(at, err)
	}
	must(t, m.DropBookmark(fakeUUID, before.ID))
	must(t, m.Remove(fakeUUID, true))
	if _, err := os.Stat(filepath.Join(f.pool, folder, fakeUUID)); !os.IsNotExist(err) {
		t.Fatal("the journal is still there")
	}
}

func TestManagerNewDiskSize(t *testing.T) {
	f := newFake(t)
	f.guest(0, 0, fill(1, 4096))
	m, _, _ := startManager(t, f, filepath.Join(t.TempDir(), "j"), "host-a")
	_, err := m.Put(fakeUUID, settings)
	must(t, err)
	waitState(t, m, StateLive)
	then := time.Now()
	release := m.Hold(fakeUUID)
	f.mu.Lock()
	f.disks[0] = append(f.disks[0], make([]byte, 1<<20)...)
	f.mu.Unlock()
	release()
	waitState(t, m, StateLive)
	for at, size := range map[time.Time]int{then: 1 << 20, {}: 2 << 20} {
		_, _, err = m.MakeMachine(context.Background(), fakeUUID, at, NewMachine{Name: "x"}, func(string) {})
		must(t, err)
		if n := len(f.made["x"][0]); n != size {
			t.Fatal(n, size)
		}
	}
}

func TestManagerInterval(t *testing.T) {
	f := newFake(t)
	f.disks = f.disks[:1]
	f.guest(0, 0, fill(1, 4096))
	m, _, _ := startManager(t, f, filepath.Join(t.TempDir(), "j"), "host-a")
	s := settings
	s.Mode, s.IntervalMinutes = Interval, 1
	for i := range byte(4) {
		_, err := m.Put(fakeUUID, s) // saving the settings takes one at once
		must(t, err)
		eventually(t, "a state", func() bool {
			x, _ := m.Get(fakeUUID)
			return x.State == StateBetween && len(x.Timeline.Spans) == int(i)+1
		})
		f.guest(0, int64(i)*4096, fill(i+10, 4096))
	}
	x, _ := m.Get(fakeUUID)
	_, _, err := m.MakeMachine(context.Background(), fakeUUID, x.Timeline.Spans[2].From, NewMachine{Name: "x"}, func(string) {})
	must(t, err)
	if d := f.made["x"][0]; d[0] != 10 || d[4096] != 11 || d[8192] != 0 {
		t.Fatal(d[0], d[4096], d[8192])
	}
}

func TestTakeOver(t *testing.T) {
	f := newFake(t)
	f.guest(0, 0, fill(7, 4096))
	a, _, stop := startManager(t, f, filepath.Join(t.TempDir(), "a"), "host-a")
	_, err := a.Put(fakeUUID, settings)
	must(t, err)
	waitState(t, a, StateLive)
	g := newFake(t) // another host with the same pool
	g.pool = f.pool
	b, _, _ := startManager(t, g, filepath.Join(t.TempDir(), "b"), "host-b")
	if l, err := b.Foreign(); err != nil || len(l) != 1 || l[0].Host != "host-a" {
		t.Fatal(l, err)
	}
	if err := b.TakeOver(context.Background(), "second", fakeUUID); err == nil || !strings.Contains(err.Error(), "still writes") {
		t.Fatal(err)
	}
	stop()
	must(t, b.TakeOver(context.Background(), "second", fakeUUID))
	_, _, err = b.MakeMachine(context.Background(), fakeUUID, time.Time{}, NewMachine{Name: "db"}, func(string) {})
	must(t, err)
	if !bytes.Equal(g.made["db"][0], f.disks[0]) {
		t.Fatal("not the last state")
	}
	// The first host comes back and leaves the journal alone.
	a, _, _ = startManager(t, f, a.path, "host-a")
	waitState(t, a, StateDisabled)
}

func TestDetectCOLO(t *testing.T) {
	c, err := readCOLO([]byte(`{"QMP":{"version":{"package":"qemu-9"}}}
{"return":{}}
{"return":[{"capability":"x-colo"}],"id":"caps"}
{"return":[{"name":"colo-compare"}],"id":"types"}
{"return":[{"name":"1","values":["replication"]}],"id":"schema"}`))
	if err != nil || !c.Migration || !c.Replication || c.Proxy || c.Complete {
		t.Fatal(c, err)
	}
	tools(t, "qemu-system-x86_64")
	c, err = DetectCOLO(context.Background(), "qemu-system-x86_64")
	must(t, err)
	t.Logf("%+v", c)
}
