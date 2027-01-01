package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/otlp"
)

// The OpenTelemetry export (-otel-endpoint): the values of /api/v1/metrics, every entry of the
// activity log, alerts, and how long API requests and background jobs took.

// EnableOTel starts the export until ctx ends; call it before Handler serves requests.
// headers is the value of OTEL_EXPORTER_OTLP_HEADERS.
func (s *Server) EnableOTel(ctx context.Context, endpoint, headers string) (done <-chan struct{}, err error) {
	e, err := otlp.New(endpoint, headers, otlp.Attrs{"service.name": "virtomir", "service.version": s.version, "host.name": s.hostName},
		func() []otlp.Sample { return s.collectMetrics().samples }, s.log)
	if err != nil {
		return nil, err
	}
	s.otel = e
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		e.Run(ctx)
	}()
	return finished, nil
}

// trace measures each API request. Streams and consoles stay open for as long as somebody
// looks at them, so their length says nothing: they are left out.
func (s *Server) trace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.otel == nil || !strings.HasPrefix(r.URL.Path, "/api/") || r.Header.Get("Upgrade") != "" || r.URL.Path == "/api/v1/stream" {
			next.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		sp := otlp.Span{Server: true, Start: start, End: time.Now(), Attrs: otlp.Attrs{
			"http.request.method": r.Method, "url.path": r.URL.Path, "http.response.status_code": rec.status}}
		_, route, _ := strings.Cut(r.Pattern, " ") // set by the mux: few names, not one per machine
		if route == "" {
			route = "/api/"
		}
		sp.Name, sp.Attrs["http.route"] = r.Method+" "+route, route
		if rec.status >= 500 {
			sp.Error = rec.errorMessage()
			if sp.Error == "" {
				sp.Error = http.StatusText(rec.status)
			}
		}
		s.otel.Trace(sp)
	})
}

func (s *Server) traceChange(e activity.Entry) {
	sev := 9
	if !e.OK() {
		sev = 17
	}
	s.otel.Log(otlp.Record{Time: time.Now(), Severity: sev, Body: e.Summary(), Attrs: otlp.Attrs{
		"event.name": "virtomir.activity", "user.name": e.User, "client.address": e.Remote, "virtomir.token": e.Token,
		"http.request.method": e.Method, "url.path": e.Path, "http.response.status_code": e.Status, "error.message": e.Error}})
}

// JobFinished turns a background job (backup, migration, clone …) into a trace.
func (s *Server) JobFinished(j jobs.Job) {
	end := time.Now()
	if j.Finished != nil {
		end = *j.Finished
	}
	sp := otlp.Span{Name: "job " + j.Kind, Start: j.Started, End: end, Attrs: otlp.Attrs{"virtomir.job.id": j.ID, "virtomir.job.title": j.Title}}
	if j.State == jobs.Failed {
		sp.Error = j.Message
	}
	s.otel.Trace(sp)
}

// AlertChanged sends an alert that opened or resolved as a log record, and starts the
// workflows that wait for it.
func (s *Server) AlertChanged(ev alerts.Event) {
	a, sev := ev.Alert, 13
	if s.workflows != nil && ev.Type == alerts.Firing {
		s.workflows.Alert(string(a.Kind), a.SubjectID, a.Subject, a.Message)
	}
	switch {
	case a.Resolved != nil:
		sev = 9
	case a.Severity == alerts.Critical:
		sev = 17
	}
	s.otel.Log(otlp.Record{Time: time.Now(), Severity: sev, Body: a.Message, Attrs: otlp.Attrs{
		"event.name": "virtomir.alert", "virtomir.alert.event": string(ev.Type), "virtomir.alert.severity": string(a.Severity)}})
}
