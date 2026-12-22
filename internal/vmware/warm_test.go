package vmware

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
	"libvirt.org/go/libvirtxml"
)

// fakeSource is a machine that writes while it is copied.
type fakeSource struct {
	disk     []byte
	frozen   []byte
	writes   [][2]int64 // what the machine writes before each later snapshot: start, length
	round    int
	calls    []string
	failRead atomic.Int32 // this many reads fail
	downAt   time.Time
	stuck    bool
}

func (f *fakeSource) note(s string)                 { f.calls = append(f.calls, s) }
func (f *fakeSource) track(context.Context) error   { f.note("track"); return nil }
func (f *fakeSource) untrack(context.Context) error { f.note("untrack"); return nil }
func (f *fakeSource) start(context.Context) error   { f.note("start"); return nil }
func (f *fakeSource) definition() libvirtxml.Domain {
	return definitionOf(testVM, &types.VirtualMachineConfigInfo{Firmware: "efi"})
}
func (f *fakeSource) list() []sourceDisk {
	return []sourceDisk{{key: 2000, size: int64(len(f.disk)), changeID: string(rune('0' + f.round)), bus: "scsi"}}
}
func (f *fakeSource) disks(context.Context) ([]sourceDisk, error) {
	f.frozen = f.disk
	return f.list(), nil
}
func (f *fakeSource) shutdown(context.Context) error {
	f.note("shutdown")
	f.downAt = time.Now()
	if f.stuck {
		return refusedf("web01 did not shut down")
	}
	return nil
}
func (f *fakeSource) snapshot(context.Context) ([]sourceDisk, func(context.Context) error, error) {
	f.round++
	if n := f.round - 2; n >= 0 && n < len(f.writes) {
		w := f.writes[n]
		_, _ = rand.Read(f.disk[w[0] : w[0]+w[1]])
	}
	f.frozen = slices.Clone(f.disk)
	f.note("snapshot")
	return f.list(), func(context.Context) error { f.note("release"); return nil }, nil
}
func (f *fakeSource) changed(_ context.Context, d sourceDisk, since string) ([]extent, error) {
	if since == "*" {
		return nil, errors.New("this datastore cannot tell")
	}
	if want := string(rune('0' + f.round - 1)); since != want {
		return nil, errors.New("change ID " + since + ", want " + want)
	}
	if n := f.round - 2; n < len(f.writes) {
		return []extent{{f.writes[n][0], f.writes[n][1]}}, nil
	}
	return nil, nil
}
func (f *fakeSource) read(_ context.Context, _ sourceDisk, e extent) (io.ReadCloser, error) {
	if f.failRead.Add(-1) >= 0 {
		return nil, errors.New("connection reset")
	}
	return io.NopCloser(bytes.NewReader(f.frozen[e.start : e.start+e.length])), nil
}

func newFakeSource() *fakeSource {
	f := &fakeSource{disk: make([]byte, 80<<20), writes: [][2]int64{{3 << 20, 5000}, {40<<20 + 7, 2 << 20}, {79 << 20, 1 << 20}}}
	_, _ = rand.Read(f.disk[1<<20 : 2<<20])
	return f
}

func TestWarmCopyEndsWithTheSameDisk(t *testing.T) {
	defer func(d time.Duration) { warmPoll = d }(warmPoll)
	warmPoll = time.Millisecond
	f := newFakeSource()
	f.failRead.Store(2) // a connection breaks: tried again
	c := &copier{src: f, dir: t.TempDir(), report: func(string) {}}
	if err := c.warm(t.Context(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	c.close()
	got, err := os.ReadFile(c.path(2000))
	if err != nil || !bytes.Equal(got, f.disk) {
		t.Fatalf("the copy differs (%v)", err)
	}
	log := strings.Join(f.calls, " ")
	if !strings.HasSuffix(log, "release shutdown snapshot release") || strings.Count(log, "snapshot") != strings.Count(log, "release") || !c.stopped {
		t.Errorf("order: %s", log)
	}
}

func TestWarmWaitsForTheChosenTime(t *testing.T) {
	defer func(d time.Duration) { warmPause = d }(warmPause)
	warmPause = 20 * time.Millisecond
	f := newFakeSource()
	c := &copier{src: f, dir: t.TempDir(), report: func(string) {}}
	at := time.Now().Add(700 * time.Millisecond)
	if err := c.warm(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	if f.downAt.Before(at) || f.round < 2 {
		t.Errorf("took over %v early, after %d rounds", at.Sub(f.downAt), f.round)
	}
	c.close()
}

func TestAFailedWarmMigrationStartsTheMachineAgain(t *testing.T) {
	pool := t.TempDir()
	run := func(f *fakeSource, exec Exec) error {
		conv := &Converter{exec: exec, look: foundLook, open: func(context.Context, Connection, VM) (source, func(), error) { return f, func() {}, nil }}
		vm := testVM
		vm.PowerState = "on"
		_, err := conv.Convert(t.Context(), vCenterConn, vm, ConvertOpts{PoolPath: pool, Name: "web"}, nil)
		return err
	}
	var args []string
	var doc string
	f := newFakeSource()
	err := run(f, func(_ context.Context, _, a []string, _ func(string)) ([]byte, error) {
		args = a
		raw, _ := os.ReadFile(a[len(a)-1])
		doc = string(raw)
		return nil, errors.New("virt-v2v: error: no operating system")
	})
	if err == nil || !strings.Contains(err.Error(), "runs in VMware again") || f.calls[len(f.calls)-1] != "start" || !slices.Contains(f.calls, "untrack") {
		t.Errorf("%v, %v", err, f.calls)
	}
	if strings.Join(args[:2], " ") != "-i libvirtxml" || slices.Contains(args, "--password-file") {
		t.Errorf("virt-v2v got %v", args)
	}
	for _, want := range []string{"disk-2000.raw", `dev="sda" bus="scsi"`, `type="pflash"`, `network="`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the definition lacks %s:\n%s", want, doc)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(pool, ".virtomir-warm-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	f = newFakeSource()
	f.stuck = true
	if err := run(f, nil); err == nil || !strings.Contains(err.Error(), "did not shut down") {
		t.Errorf("a guest that does not go down: %v", err)
	}
}

func TestJoin(t *testing.T) {
	got := join([]extent{{100 << 20, 10}, {0, 10}, {20, 10}, {30, 70 << 20}, {200 << 20, 5}}, 200<<20)
	want := []extent{{0, 32 << 20}, {32 << 20, 32 << 20}, {64 << 20, 6<<20 + 30}, {100 << 20, 10}}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestWhyOff(t *testing.T) {
	disk := func(mode string) *mo.VirtualMachine {
		d := &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Backing: &types.VirtualDiskFlatVer2BackingInfo{DiskMode: mode}}}
		m := &mo.VirtualMachine{Capability: types.VirtualMachineCapability{ChangeTrackingSupported: true}, Config: &types.VirtualMachineConfigInfo{}}
		m.Config.Hardware.Device = []types.BaseVirtualDevice{d}
		return m
	}
	if why := whyOff(disk("persistent")); why != "" {
		t.Errorf("an ordinary machine: %s", why)
	}
	if why := whyOff(disk("independent_persistent")); !strings.Contains(why, "independent") {
		t.Errorf("independent disk: %q", why)
	}
	m := disk("persistent")
	m.Snapshot = &types.VirtualMachineSnapshotInfo{RootSnapshotList: []types.VirtualMachineSnapshotTree{{}}}
	if why := whyOff(m); !strings.Contains(why, "snapshots") {
		t.Errorf("snapshots: %q", why)
	}
	m = disk("persistent")
	m.Guest = &types.GuestInfo{ToolsRunningStatus: "guestToolsNotRunning"}
	if why := whyOff(m); !strings.Contains(why, "Tools") {
		t.Errorf("no tools: %q", why)
	}
}

func TestLetter(t *testing.T) {
	if letter(0)+letter(25)+letter(26)+letter(53) != "azaabb" {
		t.Error(letter(26), letter(53))
	}
}
