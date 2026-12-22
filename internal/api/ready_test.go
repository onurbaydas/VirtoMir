package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/onurbaydas/virtomir/internal/activity"
)

func readyServer(t *testing.T, b Backend, dir string) *Server {
	t.Helper()
	return NewServer(Options{Backend: b, Live: &fakeLive{}, StateDir: dir, Version: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func call(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestReadyz(t *testing.T) {
	for name, tt := range map[string]struct {
		b    *fakeBackend
		dir  string
		code int
		want string
	}{
		"ready":         {&fakeBackend{}, t.TempDir(), 200, `{"ready":true,"checks":{"libvirt":true,"state":true}}`},
		"no libvirt":    {&fakeBackend{err: errors.New("dial /run/libvirt: secret detail")}, t.TempDir(), 503, `{"ready":false,"checks":{"libvirt":false,"state":true}}`},
		"no state disk": {&fakeBackend{}, filepath.Join(t.TempDir(), "gone"), 503, `{"ready":false,"checks":{"libvirt":true,"state":false}}`},
	} {
		rec := call(t, readyServer(t, tt.b, tt.dir), "GET", "/readyz", "")
		if rec.Code != tt.code || strings.TrimSpace(rec.Body.String()) != tt.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestHeartbeat(t *testing.T) {
	var pings atomic.Int32
	status := atomic.Int32{}
	status.Store(200)
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pings.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer svc.Close()
	dir, b := t.TempDir(), &fakeBackend{}
	s := readyServer(t, b, dir)

	if rec := call(t, s, "PUT", "/api/v1/heartbeat", `{"enabled":true,"url":"ftp://x"}`); rec.Code != 422 {
		t.Errorf("ftp accepted: %d", rec.Code)
	}
	status.Store(404)
	rec := call(t, s, "PUT", "/api/v1/heartbeat", `{"enabled":true,"url":"`+svc.URL+`/key"}`)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "404") || strings.Contains(rec.Body.String(), "/key") {
		t.Errorf("a wrong check: %d %s", rec.Code, rec.Body)
	}
	status.Store(200)
	if rec := call(t, s, "PUT", "/api/v1/heartbeat", `{"enabled":true,"url":"`+svc.URL+`/key"}`); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}

	// After a restart it goes on, and it stays silent while the host is not ready.
	pings.Store(0)
	s = readyServer(t, b, dir)
	s.beat(context.Background())
	if pings.Load() != 1 {
		t.Fatalf("pings = %d", pings.Load())
	}
	s = readyServer(t, &fakeBackend{err: errors.New("down")}, dir)
	s.beat(context.Background())
	if pings.Load() != 1 {
		t.Error("pinged although libvirt is down")
	}
	var h Heartbeat
	_ = json.Unmarshal(call(t, s, "GET", "/api/v1/heartbeat", "").Body.Bytes(), &h)
	if !h.Enabled || !strings.Contains(h.LastError, "not ready") {
		t.Errorf("heartbeat = %+v", h)
	}
}

func TestLogTargetSecretStaysHere(t *testing.T) {
	dir := t.TempDir()
	acts, err := activity.Open(filepath.Join(dir, "activity.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(Options{Backend: &fakeBackend{}, Live: &fakeLive{}, StateDir: dir, Activity: acts, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	const base = `"enabled":false,"format":"loki","username":"u"`
	rec := call(t, s, "PUT", "/api/v1/activity/siem", `{`+base+`,"target":"https://loki.example","secret":"s3cret"}`)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "s3cret") || !strings.Contains(rec.Body.String(), `"hasSecret":true`) {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, s, "PUT", "/api/v1/activity/siem", `{`+base+`,"target":"https://loki.example","hasSecret":true}`); rec.Code != 200 {
		t.Fatalf("unchanged secret: %d %s", rec.Code, rec.Body)
	}
	if got := acts.SIEM().Config().Secret; got != "s3cret" {
		t.Errorf("secret = %q", got)
	}
	// Another address must not be handed the stored secret.
	if rec := call(t, s, "PUT", "/api/v1/activity/siem", `{`+base+`,"target":"https://evil.example","hasSecret":true}`); rec.Code != 422 {
		t.Errorf("secret kept for another server: %d %s", rec.Code, rec.Body)
	}
}
