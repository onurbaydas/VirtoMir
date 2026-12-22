package activity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var start = Entry{Time: time.Unix(1_800_000_000, 0), User: "ada", Remote: "10.0.0.9", Method: "POST",
	Path: "/api/v1/domains/4f1c/actions/start", Status: 200}

func TestDescribe(t *testing.T) {
	for _, tt := range []struct{ method, path, action, machine string }{
		{"POST", "/api/v1/domains/4f1c/actions/start", "domains.start", "4f1c"},
		{"POST", "/api/v1/hosts/n2/domains/4f1c/actions/reboot", "domains.reboot", "4f1c"},
		{"DELETE", "/api/v1/networks/lan", "networks.delete", ""},
		{"POST", "/api/v1/domains", "domains.create", ""},
		{"AUTO", "/api/v1/update", "update.auto", ""},
	} {
		if a, m := describe(tt.method, tt.path); a != tt.action || m != tt.machine {
			t.Errorf("%s %s = %q, %q", tt.method, tt.path, a, m)
		}
	}
}

// deliver sends the entries through a real forwarder and waits for the result.
func deliver(t *testing.T, cfg SIEMConfig, done <-chan struct{}, entries ...Entry) *Forwarder {
	t.Helper()
	f := NewForwarder(cfg)
	t.Cleanup(f.Close)
	for _, e := range entries {
		f.Send(e)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("nothing arrived; last error %q", f.Config().LastError)
	}
	return f
}

func TestLoki(t *testing.T) {
	type push struct {
		Streams []struct {
			Stream map[string]string
			Values [][2]string
		}
	}
	got, done := push{}, make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loki/api/v1/push" || r.Header.Get("Authorization") != "Bearer s3cret" {
			t.Errorf("%s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
		close(done)
	}))
	defer srv.Close()
	deliver(t, SIEMConfig{Enabled: true, Format: FormatLoki, Target: srv.URL, Hostname: "hv-01", Secret: "s3cret"}, done, start)
	if len(got.Streams) != 1 {
		t.Fatalf("streams = %+v", got.Streams)
	}
	st := got.Streams[0]
	if st.Stream["host"] != "hv-01" || st.Stream["user"] != "ada" || st.Stream["action"] != "domains.start" || st.Stream["machine"] != "4f1c" {
		t.Errorf("labels = %v", st.Stream)
	}
	if st.Values[0][0] != "1800000000000000000" || !strings.Contains(st.Values[0][1], `"status":200`) {
		t.Errorf("value = %v", st.Values[0])
	}
}

func TestLokiKeepsEntriesOfOneStreamTogether(t *testing.T) {
	other := start
	other.User = "bob"
	raw, err := lokiPush([]Entry{start, other, start}, SIEMConfig{Tag: "virtomir", Hostname: "hv-01"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Streams []struct{ Values [][2]string }
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Streams) != 2 || len(got.Streams[0].Values) != 2 {
		t.Errorf("streams = %+v", got.Streams)
	}
}

func TestElasticsearch(t *testing.T) {
	var paths []string
	var bulk []byte
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		paths = append(paths, r.Method+" "+r.URL.Path)
		if u, p, ok := r.BasicAuth(); !ok || u != "elastic" || p != "pw" {
			t.Error("no basic auth")
		}
		if r.URL.Path == "/_bulk" {
			bulk = body
			_, _ = io.WriteString(w, `{"errors":false,"items":[]}`)
			close(done)
			return
		}
		_, _ = io.WriteString(w, `{"acknowledged":true}`)
	}))
	defer srv.Close()
	deliver(t, SIEMConfig{Enabled: true, Format: FormatElastic, Target: srv.URL + "/", Hostname: "hv-01", Username: "elastic", Secret: "pw"}, done, start)
	if strings.Join(paths, ",") != "PUT /_index_template/virtomir-virtomir-activity,POST /_bulk" {
		t.Errorf("requests = %v", paths)
	}
	lines := bytes.Split(bytes.TrimSpace(bulk), []byte("\n"))
	if len(lines) != 2 || string(lines[0]) != `{"create":{"_index":"virtomir-activity"}}` || !bytes.Contains(lines[1], []byte(`"@timestamp":"2027-01-15T08:00:00Z"`)) {
		t.Errorf("bulk = %s", bulk)
	}
}

func TestBulkError(t *testing.T) {
	err := bulkError([]byte(`{"errors":true,"items":[{"create":{"status":201}},{"create":{"error":{"reason":"field [status] of the wrong type"}}}]}`))
	if err == nil || !strings.Contains(err.Error(), "wrong type") {
		t.Errorf("err = %v", err)
	}
	if bulkError([]byte("<html>")) == nil {
		t.Error("a login page was taken for success")
	}
}

func TestRefusedDeliveryIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no org id", http.StatusUnauthorized)
	}))
	defer srv.Close()
	f := NewForwarder(SIEMConfig{Enabled: true, Format: FormatLoki, Target: srv.URL})
	defer f.Close()
	f.Send(start)
	for i := 0; i < 100 && f.Config().LastError == ""; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if got := f.Config().LastError; got != "loki answered 401 Unauthorized: no org id" {
		t.Errorf("last error = %q", got)
	}
}

func TestGELFOverTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var msg map[string]any
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		raw, err := bufio.NewReader(c).ReadBytes(0)
		if err != nil {
			t.Errorf("no null byte at the end: %v", err)
			return
		}
		if err := json.Unmarshal(raw[:len(raw)-1], &msg); err != nil {
			t.Error(err)
		}
	}()
	failed := start
	failed.Status, failed.Error = 409, "already running"
	deliver(t, SIEMConfig{Enabled: true, Format: FormatGELF, Target: "tcp://" + ln.Addr().String(), Hostname: "hv-01"}, done, failed)
	if msg["version"] != "1.1" || msg["host"] != "hv-01" || msg["level"] != 3.0 || msg["_machine"] != "4f1c" || msg["_error"] != "already running" {
		t.Errorf("message = %v", msg)
	}
}

func TestTargetsAreChecked(t *testing.T) {
	for _, c := range []SIEMConfig{
		{Format: FormatLoki, Target: "udp://loki:3100"},
		{Format: FormatLoki, Target: "https://user:pw@loki:3100"},
		{Format: FormatElastic, Target: "https://es:9200", Index: "Upper/Case"},
		{Format: FormatGELF, Target: "https://graylog:12201"},
		{Format: "splunk", Target: "udp://x:1"},
	} {
		c.Enabled = true
		if c.Validate() == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	for _, c := range []SIEMConfig{
		{Format: FormatLoki, Target: "https://loki.example"},
		{Format: FormatElastic, Target: "https://es:9200", Index: "logs-virtomir-prod"},
		{Format: FormatGELF, Target: "udp://graylog:12201"},
	} {
		c.Enabled = true
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
