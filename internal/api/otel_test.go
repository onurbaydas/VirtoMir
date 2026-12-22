package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestRequestsBecomeTraces(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	col := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.Path] += string(b)
		mu.Unlock()
	}))
	defer col.Close()
	s := newTestServer(&fakeBackend{}, &fakeLive{})
	ctx, cancel := context.WithCancel(context.Background())
	done, err := s.EnableOTel(ctx, col.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	for _, r := range [][2]string{{"GET", "/api/v1/domains/abc?token=x"}, {"POST", "/api/v1/domains/abc/actions/start"}, {"GET", "/api/v1/nothing"}} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(r[0], r[1], nil))
	}
	cancel()
	<-done
	for path, want := range map[string][]string{
		"/v1/traces": {`"name":"GET /api/v1/domains/{uuid}"`, `"name":"GET /api/"`, `"stringValue":"/api/v1/domains/abc"`},
		"/v1/logs":   {`"virtomir.activity"`, `POST /api/v1/domains/abc/actions/start by dev`},
	} {
		for _, w := range want {
			if !strings.Contains(got[path], w) {
				t.Errorf("%s lacks %s:\n%s", path, w, got[path])
			}
		}
	}
	if strings.Contains(got["/v1/traces"], "token=") {
		t.Error("a query string left the host")
	}
}
