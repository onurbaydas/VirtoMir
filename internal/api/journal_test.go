package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/journal"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const journalVM = "22222222-2222-2222-2222-222222222222"

// journalHost is a host with one machine whose whole state is read again each time.
type journalHost struct {
	*fakeBackend
	pool  string
	state []byte
	made  []byte
	spec  journal.NewMachine
}

func (h *journalHost) JournalMachine(uuid string) (journal.Machine, error) {
	if uuid != journalVM {
		return journal.Machine{}, virt.ErrNotFound
	}
	return journal.Machine{UUID: uuid, Name: "db", Running: true, XML: "<domain/>", Qcow2: true,
		Disks: []journal.MachineDisk{{Disk: journal.Disk{Target: "vda", Size: int64(len(h.state))}, Path: h.pool + "/db.qcow2", Used: 1 << 20}}}, nil
}
func (h *journalHost) PoolFolders() (map[string]string, error) {
	return map[string]string{"vault": h.pool}, nil
}
func (h *journalHost) StartMirror(string, string, journal.Target, int64) error {
	return errors.New("not here")
}
func (h *journalHost) MirrorState(string, string) (journal.Mirror, error) {
	return journal.Mirror{}, nil
}
func (h *journalHost) MirrorRate(string, string, int64) error { return nil }
func (h *journalHost) StopMirror(string, string) error        { return nil }
func (h *journalHost) Changes(_ context.Context, _, _ string, f func(journal.ChangeSet) error) (string, error) {
	return "", f(journal.ChangeSet{At: time.Now(), Each: func(_ string, data func(int64, []byte) error, _ func(off, n int64) error) error {
		return data(0, h.state)
	}})
}
func (h *journalHost) MakeMachine(_ context.Context, _ string, disks []journal.Disk, n journal.NewMachine, fill func(int, journal.DiskWriter) error) (string, []string, error) {
	h.spec, h.made = n, make([]byte, disks[0].Size)
	return "33333333-3333-3333-3333-333333333333", nil, fill(0, func(off int64, p []byte) error { copy(h.made[off:], p); return nil })
}
func (h *journalHost) SwapDisks(context.Context, string, []journal.Disk, func(int, string) error) ([]journal.Image, error) {
	return nil, errors.New("not here")
}
func (h *journalHost) Capture(context.Context, string, string, func(journal.ChangeSet) error) error {
	return errors.New("not here")
}
func (h *journalHost) Uncapture(context.Context, string) error { return nil }
func (h *journalHost) RunOn(context.Context, string, string) ([]string, error) {
	return nil, errors.New("not here")
}
func (h *journalHost) PointDisks(string, []journal.Image) ([]journal.Image, error) {
	return nil, errors.New("not here")
}

func TestJournalRoutes(t *testing.T) {
	h := &journalHost{fakeBackend: &fakeBackend{}, pool: t.TempDir(), state: []byte(strings.Repeat("state one ", 410)[:4096])}
	s := newTestServer(h, &fakeLive{})
	a, err := newJournalAPI(s, t.TempDir())
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	defer func() { stop(); <-done }()
	mux := newRouteMux()
	a.routes(mux)
	req := func(method, path, body string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "onur", Role: auth.Admin}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	base := "/api/v1/domains/" + journalVM + "/journal"
	var v JournalView
	read := func() {
		t.Helper()
		code, body := req("GET", base, "")
		v = JournalView{}
		if code != 200 || json.Unmarshal([]byte(body), &v) != nil {
			t.Fatalf("view: %d %s", code, body)
		}
	}
	if read(); v.Protected || !v.Interval || len(v.Pools) != 1 || v.DiskBytes != 1<<20 {
		t.Fatalf("before: %+v", v)
	}
	settings := `{"mode":"interval","pool":"vault","keepHours":24,"maxGiB":10,"intervalMinutes":5,"enabled":true}`
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/api/v1/domains/99999999-9999-9999-9999-999999999999/journal", "", http.StatusNotFound},
		{"PUT", base, strings.Replace(settings, "vault", "nowhere", 1), http.StatusUnprocessableEntity},
		{"PUT", base, strings.Replace(settings, "24", "0", 1), http.StatusUnprocessableEntity},
		{"DELETE", base, "", http.StatusNotFound},
		{"POST", base + "/bookmarks", `{"name":"x"}`, http.StatusNotFound},
		{"POST", base + "/back", `{"at":"2026-01-01T00:00:00Z"}`, http.StatusNotFound},
		{"GET", "/api/v1/journals/foreign", "", 200},
		{"PUT", base, settings, 200},
		{"POST", base + "/back", `{}`, http.StatusUnprocessableEntity},
		{"POST", base + "/undo", "", http.StatusConflict},
		{"POST", base + "/run", `{"pool":"vault"}`, http.StatusConflict},
		{"POST", base + "/run", `{"sourceOff":true}`, http.StatusConflict},
		{"POST", base + "/machine", `{"name":"db-old","keepIdentity":true}`, http.StatusConflict},
	} {
		if code, body := req(c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s %s: %d %s, want %d", c.method, c.path, c.body, code, body, c.want)
		}
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if read(); v.Protected && len(v.Journal.Timeline.Spans) > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("no state kept: %+v", v.Journal)
		}
	}
	if code, body := req("POST", base+"/back", `{"at":"2020-01-01T00:00:00Z"}`); code != http.StatusConflict {
		t.Errorf("before the journal: %d %s", code, body)
	}
	code, body := req("POST", base+"/machine", `{"name":"db-old","pool":"vault","disconnected":true}`)
	var j struct{ ID string }
	if code != http.StatusAccepted || json.Unmarshal([]byte(body), &j) != nil {
		t.Fatalf("machine: %d %s", code, body)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		job, ok := s.jobs.Get(j.ID)
		if ok && job.State == "succeeded" {
			break
		}
		if !ok || job.State == "failed" || time.Now().After(end) {
			t.Fatalf("job: %+v", job)
		}
	}
	if string(h.made) != string(h.state) || !h.spec.Disconnected {
		t.Error("the new machine is not that state")
	}
	if code, body := req("DELETE", base+"?data=true", ""); code != http.StatusNoContent {
		t.Errorf("delete: %d %s", code, body)
	}
	if code, body := req("GET", "/api/v1/journals", ""); code != 200 || !strings.Contains(body, `"journals":[]`) {
		t.Errorf("list: %d %s", code, body)
	}
}

func TestJournalNeedsDisks(t *testing.T) {
	if a, err := newJournalAPI(newTestServer(&fakeBackend{}, &fakeLive{}), t.TempDir()); a != nil || err != nil {
		t.Fatal(a, err)
	}
}
