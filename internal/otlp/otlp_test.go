package otlp

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExport(t *testing.T) {
	got := make(chan [2]string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Api-Token a b" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		b, _ := io.ReadAll(r.Body)
		if !json.Valid(b) {
			t.Errorf("not JSON: %s", b)
		}
		got <- [2]string{r.URL.Path, string(b)}
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	samples := func() []Sample {
		return []Sample{
			{Name: "virtomir_domain_cpu_percent", Help: "CPU", Value: 12.5, Attrs: Attrs{"name": "db"}},
			{Name: "virtomir_domain_cpu_percent", Help: "CPU", Value: 3, Attrs: Attrs{"name": "web"}},
			{Name: "virtomir_broken", Value: math.NaN()},
		}
	}
	e, err := New(srv.URL+"/", "Authorization=Api-Token%20a%20b", Attrs{"service.name": "virtomir"}, samples, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	e.Log(Record{Time: time.Unix(1, 0), Severity: 17, Body: "failed", Attrs: Attrs{"status": 409, "empty": ""}})
	e.Trace(Span{Name: "job backup", Start: time.Unix(1, 0), End: time.Unix(61, 0), Error: "no space"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	want := map[string][]string{
		"/v1/metrics": {`"unit":"%"`, `"asDouble":12.5`, `"key":"service.name"`},
		"/v1/logs":    {`"severityText":"ERROR"`, `"intValue":"409"`, `"timeUnixNano":"1000000000"`},
		"/v1/traces":  {`"name":"job backup"`, `"endTimeUnixNano":"61000000000"`, `"code":2`},
	}
	for i := range len(want) {
		if i == 1 {
			cancel() // what is queued still goes out
		}
		select {
		case m := <-got:
			for _, s := range want[m[0]] {
				if !strings.Contains(m[1], s) {
					t.Errorf("%s lacks %s: %s", m[0], s, m[1])
				}
			}
			if strings.Count(m[1], `"name":"virtomir_domain_cpu_percent"`) > 1 || strings.Contains(m[1], "broken") || strings.Contains(m[1], `"empty"`) {
				t.Errorf("%s: %s", m[0], m[1])
			}
			delete(want, m[0])
		case <-time.After(5 * time.Second):
			t.Fatalf("still missing %v", want)
		}
	}
	<-done
}

func TestNewRefusesNonsense(t *testing.T) {
	for _, tt := range [][2]string{{"collector:4318", ""}, {"grpc://collector:4317", ""}, {"http://c:4318", "secret-without-key"}} {
		_, err := New(tt[0], tt[1], nil, nil, nil)
		if err == nil || strings.Contains(err.Error(), "secret-without") {
			t.Errorf("%v: err = %v", tt, err)
		}
	}
	var off *Exporter // everything may be called on a switched-off export
	off.Log(Record{})
	off.Trace(Span{})
	off.Run(context.Background())
}
