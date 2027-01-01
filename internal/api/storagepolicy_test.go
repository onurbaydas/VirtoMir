package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/history"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// cryptBackend is a host with one machine whose disk can be encrypted.
type cryptBackend struct {
	*fakeBackend
	place   virt.DiskPlace
	err     error
	touched bool
	removed string
	twin    *virt.DiskPlace // a machine restored from a backup: it has the same key
	rekeyed []string
}

func (b *cryptBackend) DiskPlaces() ([]virt.DiskPlace, error) {
	if b.twin != nil {
		return []virt.DiskPlace{*b.twin, b.place}, nil
	}
	return []virt.DiskPlace{b.place}, nil
}
func (b *cryptBackend) SetDiskQoSLive(_, _ string, _ virt.DiskIoTune) error { return nil }
func (b *cryptBackend) SetDiskQoS(_, _ string, q virt.DiskIoTune) error {
	b.place.IoTune = &q
	return nil
}
func (b *cryptBackend) CryptDisk(_ context.Context, _, _, _, keyID string, _ func(string)) (virt.OldDisk, error) {
	if b.err != nil {
		return virt.OldDisk{}, b.err
	}
	old := virt.OldDisk{Path: b.place.Path, Format: "qcow2", KeyID: b.place.KeyID, New: "/p/new.qcow2"}
	b.place.Path, b.place.KeyID = old.New, keyID
	return old, nil
}
func (b *cryptBackend) RestoreDiskImage(_, _ string, o virt.OldDisk) error {
	b.place.Path, b.place.KeyID = o.Path, o.KeyID
	return nil
}
func (b *cryptBackend) RemoveOldImage(f string) error { b.removed = f; return nil }
func (b *cryptBackend) RekeyDisk(_ context.Context, uuid, _ string, _, _ []byte) (bool, error) {
	b.rekeyed = append(b.rekeyed, uuid)
	return b.touched, b.err
}
func (b *cryptBackend) LoadDiskKey(context.Context, string) error { return nil }
func (b *cryptBackend) DropIdleDiskKeys(map[string]bool) error    { return nil }
func (b *cryptBackend) BackupKeys(virt.BackupDir, string) ([]string, error) {
	return nil, nil
}

type rulesTest struct {
	t   *testing.T
	a   *StorageRules
	b   *cryptBackend
	mux *routeMux
}

func newRulesTest(t *testing.T) *rulesTest {
	t.Helper()
	b := &cryptBackend{fakeBackend: &fakeBackend{pools: []virt.Pool{{Name: "fast", Type: "dir", Active: true, AvailableBytes: 1 << 40}, {Name: "slow", Type: "dir", Active: true, AvailableBytes: 1 << 40}}},
		place: virt.DiskPlace{Machine: "aaaa", Name: "web1", Target: "vda", Path: "/p/web1.qcow2", Pool: "slow", Format: "qcow2", CapacityBytes: 1 << 30}}
	log := slog.New(slog.DiscardHandler)
	old := virt.DiskKeys
	t.Cleanup(func() { virt.DiskKeys = old })
	a, err := OpenStorageRules(t.TempDir(), b, history.New(), log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{backend: b, live: &fakeLive{}, jobs: jobs.New(ctx), log: log}
	t.Cleanup(func() { cancel(); s.jobs.Wait(5 * time.Second) })
	a.attach(s)
	r := &rulesTest{t: t, a: a, b: b, mux: newRouteMux()}
	a.routes(r.mux)
	return r
}

func (r *rulesTest) do(want int, method, path, body string) map[string]any {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	if w.Code != want {
		r.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func (r *rulesTest) job(body map[string]any) jobs.Job {
	r.t.Helper()
	for range 500 {
		if j, _ := r.a.s.jobs.Get(body["id"].(string)); j.State != jobs.Running {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("the job does not end")
	return jobs.Job{}
}

func TestStorageRuleLife(t *testing.T) {
	r := newRulesTest(t)
	r.do(http.StatusUnprocessableEntity, "POST", "/api/v1/storage/rules", `{"name":"nothing"}`)
	id := r.do(200, "POST", "/api/v1/storage/rules", `{"name":"gold","pools":["fast"],"maxIops":500}`)["id"].(string)
	r.do(404, "PUT", "/api/v1/storage/rules-assigned", `{"machine":"bbbb","rule":"`+id+`"}`)
	r.do(404, "PUT", "/api/v1/storage/rules-assigned", `{"machine":"aaaa","rule":"nope"}`)
	r.do(204, "PUT", "/api/v1/storage/rules-assigned", `{"machine":"AAAA","rule":"`+id+`"}`)
	v := r.a.view(t, r)
	if len(v.Verdicts) != 1 || len(v.Verdicts[0].Violations) != 2 {
		t.Fatalf("%+v", v.Verdicts)
	}
	r.do(204, "POST", "/api/v1/storage/rules-fix", `{"machine":"aaaa","target":"vda","kind":"limit"}`)
	if r.b.place.IoTune == nil || r.b.place.IoTune.TotalIopsSec != 500 {
		t.Errorf("limit %+v", r.b.place.IoTune)
	}
	r.do(409, "POST", "/api/v1/storage/rules-fix", `{"machine":"aaaa","target":"vda","kind":"limit"}`)
	r.do(204, "DELETE", "/api/v1/storage/rules/"+id, "")
	if v := r.a.view(t, r); len(v.Assignments) != 0 || len(v.Verdicts) != 0 {
		t.Error("the deleted rule is still assigned")
	}
	r.do(422, "PUT", "/api/v1/storage/rules-settings", `{"tiering":{"mode":"auto"}}`)
}

func (a *StorageRules) view(t *testing.T, r *rulesTest) StorageRulesView {
	t.Helper()
	raw, _ := json.Marshal(r.do(200, "GET", "/api/v1/storage/rules", ""))
	var v StorageRulesView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEncryptMachineDisk(t *testing.T) {
	r := newRulesTest(t)
	const path = "/api/v1/domains/aaaa/encryption"
	r.b.place.Running = true
	r.do(409, "POST", path, `{"target":"vda","encrypt":true}`)
	r.b.place.Running = false

	// A failed copy leaves no usable key behind.
	r.b.err = errors.New("disk full")
	if j := r.job(r.do(202, "POST", path, `{"target":"vda","encrypt":true}`)); j.State != jobs.Failed || r.a.Keys.List()[0].State != "destroyed" {
		t.Errorf("%+v %+v", j, r.a.Keys.List())
	}
	r.b.err = nil
	if j := r.job(r.do(202, "POST", path, `{"target":"vda","encrypt":true}`)); j.State != jobs.Succeeded {
		t.Fatal(j.Message)
	}
	id := r.b.place.KeyID
	pass, err := r.a.Keys.DiskKey(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, "/api/v1/disk-keys"} {
		raw, _ := json.Marshal(r.do(200, "GET", p, ""))
		if strings.Contains(string(raw), string(pass)) || !strings.Contains(string(raw), id) {
			t.Errorf("%s: %s", p, raw)
		}
	}

	// The earlier image stays until the machine ran from the new one.
	r.do(409, "DELETE", path+"/vda/old", "")
	r.b.place.Running = true
	r.a.tidy(context.Background())
	r.do(204, "DELETE", path+"/vda/old", "")
	if r.b.removed != "/p/web1.qcow2" {
		t.Errorf("removed %q", r.b.removed)
	}
	r.do(409, "POST", "/api/v1/disk-keys/keys/"+id+"/destroy", `{"name":"web1"}`) // it runs from that disk
}

func TestChangeAndDestroyKey(t *testing.T) {
	r := newRulesTest(t)
	r.job(r.do(202, "POST", "/api/v1/domains/aaaa/encryption", `{"target":"vda","encrypt":true}`))
	key := "/api/v1/disk-keys/keys/" + r.b.place.KeyID
	r.b.err = errors.New("has snapshots")
	if j := r.job(r.do(202, "POST", key+"/renew", "")); j.State != jobs.Failed {
		t.Error(j)
	}
	if k := r.a.Keys.List()[0]; k.Unfinished {
		t.Error("a change that never began locks the disk")
	}
	r.b.touched = true
	r.job(r.do(202, "POST", key+"/renew", ""))
	if k := r.a.Keys.List()[0]; !k.Unfinished {
		t.Error("an interrupted change is not noted")
	}
	r.b.err = nil
	if j := r.job(r.do(202, "POST", key+"/renew", "")); j.State != jobs.Succeeded {
		t.Error(j.Message)
	}
	r.do(204, "PUT", key, `{"locked":true}`)
	if _, err := r.a.Keys.DiskKey(context.Background(), r.b.place.KeyID); err == nil {
		t.Error("a locked key was given out")
	}
	r.do(204, "PUT", key, `{"locked":false}`)
	r.do(422, "POST", "/api/v1/disk-keys/export", `{"password":"short"}`)
	r.do(200, "POST", "/api/v1/disk-keys/export", `{"password":"long enough for this"}`)
	r.do(422, "POST", key+"/destroy", `{"name":"other"}`)
	twin := r.b.place
	twin.Machine, twin.Name, twin.Running = "bbbb", "web1-restored", true
	r.b.twin, r.b.rekeyed = &twin, nil
	r.do(409, "POST", key+"/renew", "")
	twin.Running = false
	if j := r.job(r.do(202, "POST", key+"/renew", "")); j.State != jobs.Succeeded || len(r.b.rekeyed) != 2 {
		t.Errorf("%s: every disk of the key has to get the new one, got %v", j.Message, r.b.rekeyed)
	}
	r.do(409, "POST", key+"/destroy", `{"name":"web1"}`) // the restored machine would be lost too
	r.b.twin = nil
	r.do(204, "POST", key+"/destroy", `{"name":"web1"}`)
	if r.a.Keys.List()[0].State != "destroyed" {
		t.Error("the key is still there")
	}
}
