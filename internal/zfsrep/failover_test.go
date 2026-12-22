package zfsrep

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const machineXML = `<domain type='kvm'><name>web</name><uuid>11111111-2222-3333-4444-555555555555</uuid>
<os><type>hvm</type><loader type='pflash'>/x</loader><nvram template='/t'>/var/lib/libvirt/qemu/nvram/web.fd</nvram></os>
<devices>
<disk type='block' device='disk'><source dev='/dev/zvol/tank/vms/web'/><target dev='vda'/></disk>
<disk type='file' device='disk'><source file='/images/data.qcow2'/><target dev='vdb'/></disk>
<disk type='file' device='cdrom'><source file='/iso/debian.iso'/><target dev='sda'/></disk>
</devices></domain>`

func TestDescribeAndDefinition(t *testing.T) {
	f := newFake()
	m, _ := open(t, f)
	st, err := m.Put(Spec{SourcePool: "tank/vms", SourceVolume: "web", TargetHost: "root@backup", TargetPool: "dr", IntervalMinutes: 5, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := Describe(machineXML, m.List(), "root@backup"); err != nil || ok {
		t.Errorf("a copy that was never made counts: %v %v", ok, err)
	}
	syncOnce(t, m, st.Spec.ID)
	disks, missing, ok, err := Describe(machineXML, m.List(), "root@backup")
	if err != nil || !ok || len(disks) != 1 || disks[0].Dev != "vda" || disks[0].Synced.IsZero() || len(missing) != 1 || missing[0] != "vdb" {
		t.Fatalf("%+v %v %v %v", disks, missing, ok, err)
	}
	if _, _, ok, _ := Describe(machineXML, m.List(), "root@elsewhere"); ok {
		t.Error("another host's copies")
	}
	doc, err := Replica{XML: machineXML, Disks: disks}.Definition()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc, "/dev/zvol/"+st.Spec.Target()) || strings.Contains(doc, "debian.iso") || strings.Contains(doc, "nvram/web.fd") {
		t.Errorf("the definition here:\n%s", doc)
	}
}

// propZFS is a target whose dataset has the active mark.
type propZFS struct {
	*fakeZFS
	active string
	calls  []string
}

func (p *propZFS) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	p.calls = append(p.calls, line)
	if strings.Contains(line, " get ") {
		return []byte(p.active + "\n"), nil
	}
	if strings.HasPrefix(line, "zfs set") || strings.HasPrefix(line, "zfs inherit") {
		return nil, nil
	}
	return p.fakeZFS.Run(ctx, name, args...)
}

// A copy a machine runs on is never written over by the next pass.
func TestNoPassOverARunningCopy(t *testing.T) {
	z := &propZFS{fakeZFS: newFake(), active: "-"}
	m, err := Open(filepath.Join(t.TempDir(), "z.json"), z, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := m.Put(Spec{SourcePool: "tank/vms", SourceVolume: "web", TargetHost: "root@backup", TargetPool: "dr", IntervalMinutes: 5, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	if s := syncOnce(t, m, st.Spec.ID); s.Error != "" {
		t.Fatal(s.Error)
	}
	z.active, now = "11111111-2222-3333-4444-555555555555", now.Add(5*time.Minute)
	if s := syncOnce(t, m, st.Spec.ID); s.Error == "" || len(z.pipes) != 1 {
		t.Errorf("sent over the running disk: %+v %v", s, z.pipes)
	}
	r := Replica{UUID: "u", Disks: []ReplicaDisk{{Dataset: "dr/web"}}}
	z.calls = nil
	if err := m.SetActive(t.Context(), r, true); err != nil || z.calls[0] != "zfs set virtomir:active=u dr/web" {
		t.Errorf("%v %v", err, z.calls)
	}
	if err := m.SetActive(t.Context(), r, false); err != nil || z.calls[1] != "zfs inherit virtomir:active dr/web" {
		t.Errorf("%v %v", err, z.calls)
	}
	r.Disks[0].Dataset = "dr/web; reboot"
	if err := m.SetActive(t.Context(), r, true); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func TestReplicas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replicas.json")
	rs, err := OpenReplicas(path)
	if err != nil {
		t.Fatal(err)
	}
	r := Replica{UUID: "u", Name: "web", XML: machineXML}
	if err := rs.Put(r); err != nil {
		t.Fatal(err)
	}
	if l := rs.List(); len(l) != 1 || l[0].XML != "" {
		t.Errorf("the list shows definitions: %+v", l)
	}
	started := r
	started.Started = time.Now()
	if err := rs.Put(started); err != nil {
		t.Fatal(err)
	}
	if err := rs.Put(r); !errors.Is(err, ErrBusy) {
		t.Errorf("the source took a started machine back: %v", err)
	}
	if rs, err = OpenReplicas(path); err != nil {
		t.Fatal(err)
	}
	if x, err := rs.Get("u"); err != nil || x.Started.IsZero() || x.XML == "" {
		t.Errorf("after a restart: %+v %v", x, err)
	}
	if err := rs.Drop("u"); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Get("u"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}
