// Package otlp pushes VirtoMir's metrics, its activity log and alerts, and traces of its API
// requests and background jobs to an OpenTelemetry collector: OTLP over HTTP with the JSON
// encoding, which every collector and OTLP backend accepts on the same port.
package otlp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// Interval is how often metrics are sent.
	Interval = 15 * time.Second
	// flushEvery is how long a log record or a span waits for company.
	flushEvery = 5 * time.Second
	queueSize  = 2048
	batchSize  = 512
)

// Attrs are key/value pairs of string, bool, int, int64 or float64.
type Attrs map[string]any

// Sample is one gauge value.
type Sample struct {
	Name, Help string
	Value      float64
	Attrs      Attrs
}

// Record is one log entry.
type Record struct {
	Time     time.Time
	Severity int // OpenTelemetry's numbers: 9 info, 13 warn, 17 error
	Body     string
	Attrs    Attrs
}

// Span is one finished operation.
type Span struct {
	Name       string
	Server     bool // a request that came in; otherwise internal work
	Start, End time.Time
	Error      string
	Attrs      Attrs
}

// Exporter sends to one collector. A nil *Exporter takes everything and does nothing.
type Exporter struct {
	endpoint string
	headers  map[string]string
	resource Attrs
	log      *slog.Logger
	client   *http.Client
	samples  func() []Sample
	logs     chan Record
	spans    chan Span
	failed   map[string]bool // what the last delivery of each kind did, to log changes only
}

// New checks the endpoint ("http://collector:4318"). headers is the value of the standard
// OTEL_EXPORTER_OTLP_HEADERS variable: "key=value,key=value" with URL-encoded values.
func New(endpoint, headers string, resource Attrs, samples func() []Sample, log *slog.Logger) (*Exporter, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf(`OpenTelemetry endpoint %q: it must look like "http://collector:4318"`, endpoint)
	}
	hs := map[string]string{}
	for _, kv := range strings.Split(headers, ",") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		dec, err := url.PathUnescape(strings.TrimSpace(v))
		if !ok || err != nil {
			return nil, errors.New("OTEL_EXPORTER_OTLP_HEADERS must be key=value pairs separated by commas") // never the value: it is a secret
		}
		hs[strings.TrimSpace(k)] = dec
	}
	return &Exporter{endpoint: strings.TrimRight(endpoint, "/"), headers: hs, resource: resource, log: log, samples: samples,
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		logs:   make(chan Record, queueSize), spans: make(chan Span, queueSize), failed: map[string]bool{}}, nil
}

// Log queues a record; when the collector is away for long, the newest are dropped.
func (e *Exporter) Log(r Record) {
	if e == nil {
		return
	}
	select {
	case e.logs <- r:
	default:
	}
}

// Trace queues a span.
func (e *Exporter) Trace(s Span) {
	if e == nil {
		return
	}
	select {
	case e.spans <- s:
	default:
	}
}

// Run sends until ctx ends, and what is still queued then.
func (e *Exporter) Run(ctx context.Context) {
	if e == nil {
		return
	}
	metrics, flush := time.NewTicker(Interval), time.NewTicker(flushEvery)
	defer metrics.Stop()
	defer flush.Stop()
	e.sendMetrics(ctx)
	for {
		select {
		case <-ctx.Done():
			last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			e.flush(last)
			return
		case <-metrics.C:
			e.sendMetrics(ctx)
		case <-flush.C:
			e.flush(ctx)
		}
	}
}

func (e *Exporter) flush(ctx context.Context) {
	for logs := drain(e.logs); len(logs) > 0; logs = drain(e.logs) {
		e.post(ctx, "logs", e.logsBody(logs))
	}
	for spans := drain(e.spans); len(spans) > 0; spans = drain(e.spans) {
		e.post(ctx, "traces", e.spansBody(spans))
	}
}

func drain[T any](c chan T) (out []T) {
	for len(out) < batchSize {
		select {
		case v := <-c:
			out = append(out, v)
		default:
			return out
		}
	}
	return out
}

func (e *Exporter) sendMetrics(ctx context.Context) {
	if s := e.samples(); len(s) > 0 {
		e.post(ctx, "metrics", e.metricsBody(s, time.Now()))
	}
}

// post sends one signal; a failure is logged once, and so is the recovery.
func (e *Exporter) post(ctx context.Context, signal string, body any) {
	err := e.try(ctx, signal, body)
	if ctx.Err() != nil {
		return
	}
	if (err != nil) != e.failed[signal] {
		e.failed[signal] = err != nil
		if err != nil {
			e.log.Warn("OpenTelemetry export", "signal", signal, "err", err)
		} else {
			e.log.Info("OpenTelemetry export works again", "signal", signal)
		}
	}
}

func (e *Exporter) try(ctx context.Context, signal string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint+"/v1/"+signal, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range e.headers {
		req.Header.Set(k, v)
	}
	res, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 512))
	if res.StatusCode >= 300 {
		return fmt.Errorf("the collector answered %s: %s", res.Status, strings.TrimSpace(string(answer)))
	}
	return nil
}

// ---- The JSON encoding of the OTLP messages -------------------------------------------

type obj = map[string]any

func (e *Exporter) wrap(resourceKey, scopeKey, itemsKey string, items []any) any {
	return obj{resourceKey: []any{obj{
		"resource": obj{"attributes": attributes(e.resource)},
		scopeKey:   []any{obj{"scope": obj{"name": "github.com/onurbaydas/virtomir"}, itemsKey: items}},
	}}}
}

func (e *Exporter) metricsBody(samples []Sample, now time.Time) any {
	var items []any
	points := map[string]*[]any{}
	for _, s := range samples {
		if math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
			continue // JSON has no such numbers
		}
		p := points[s.Name]
		if p == nil {
			p = &[]any{}
			points[s.Name] = p
			items = append(items, obj{"name": s.Name, "description": s.Help, "unit": unit(s.Name), "gauge": obj{"dataPoints": p}})
		}
		*p = append(*p, obj{"timeUnixNano": nano(now), "asDouble": s.Value, "attributes": attributes(s.Attrs)})
	}
	return e.wrap("resourceMetrics", "scopeMetrics", "metrics", items)
}

// unit follows from the Prometheus-style name, in UCUM as OpenTelemetry wants it.
func unit(name string) string {
	for _, u := range []struct{ suffix, unit string }{
		{"_bytes_per_second", "By/s"}, {"_bytes", "By"}, {"_percent", "%"}, {"_seconds", "s"}, {"_celsius", "Cel"}, {"_watts", "W"}, {"_volts", "V"},
	} {
		if strings.HasSuffix(name, u.suffix) {
			return u.unit
		}
	}
	return "1"
}

func (e *Exporter) logsBody(records []Record) any {
	items := make([]any, len(records))
	for i, r := range records {
		sev := "INFO"
		if r.Severity >= 17 {
			sev = "ERROR"
		} else if r.Severity >= 13 {
			sev = "WARN"
		}
		items[i] = obj{"timeUnixNano": nano(r.Time), "observedTimeUnixNano": nano(r.Time), "severityNumber": r.Severity,
			"severityText": sev, "body": obj{"stringValue": r.Body}, "attributes": attributes(r.Attrs)}
	}
	return e.wrap("resourceLogs", "scopeLogs", "logRecords", items)
}

func (e *Exporter) spansBody(spans []Span) any {
	items := make([]any, len(spans))
	for i, s := range spans {
		kind, status := 1, obj{}
		if s.Server {
			kind = 2
		}
		if s.Error != "" {
			status = obj{"code": 2, "message": s.Error}
		}
		items[i] = obj{"traceId": randomID(16), "spanId": randomID(8), "name": s.Name, "kind": kind,
			"startTimeUnixNano": nano(s.Start), "endTimeUnixNano": nano(s.End), "status": status, "attributes": attributes(s.Attrs)}
	}
	return e.wrap("resourceSpans", "scopeSpans", "spans", items)
}

func attributes(a Attrs) []any {
	out := make([]any, 0, len(a))
	for k, v := range a {
		var val obj
		switch v := v.(type) {
		case string:
			if v == "" {
				continue
			}
			val = obj{"stringValue": v}
		case bool:
			val = obj{"boolValue": v}
		case int:
			val = obj{"intValue": strconv.Itoa(v)} // 64-bit numbers are strings in this encoding
		case int64:
			val = obj{"intValue": strconv.FormatInt(v, 10)}
		case float64:
			val = obj{"doubleValue": v}
		default:
			val = obj{"stringValue": fmt.Sprint(v)}
		}
		out = append(out, obj{"key": k, "value": val})
	}
	return out
}

func nano(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

func randomID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
