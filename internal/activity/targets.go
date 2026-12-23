package activity

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Where the activity log can be forwarded to (SIEMConfig.Format).
const (
	FormatSyslog  = "syslog"        // RFC 5424 over udp://, tcp:// or tls:// (also "")
	FormatGELF    = "gelf"          // Graylog, over udp://, tcp:// or tls://
	FormatLoki    = "loki"          // Grafana Loki's push API over http(s)://
	FormatElastic = "elasticsearch" // Elasticsearch / OpenSearch bulk API over http(s)://
)

// batchSize is how many waiting entries go to an HTTP target in one request.
const batchSize = 200

// indexName is what Elasticsearch accepts as an index name, narrowed to plain names.
var indexName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,100}$`)

func (c SIEMConfig) format() string {
	if c.Format == "" {
		return FormatSyslog
	}
	return c.Format
}

func (c SIEMConfig) overHTTP() bool {
	return c.format() == FormatLoki || c.format() == FormatElastic
}

// validateHTTP checks a Loki or Elasticsearch target.
func (c SIEMConfig) validateHTTP() error {
	u, err := url.Parse(c.Target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("target must look like https://host:3100 (Loki) or https://host:9200 (Elasticsearch)")
	}
	if u.User != nil {
		return errors.New("put the user name and password in their own fields, not in the address")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("target must be just the server's address")
	}
	if c.format() == FormatElastic && c.Index != "" && !indexName.MatchString(c.Index) {
		return errors.New("the index name may have small letters, digits, dots, dashes and underscores")
	}
	return nil
}

// fields is an entry as flat, searchable values: what every structured target stores.
type fields struct {
	Time    time.Time `json:"@timestamp"`
	Host    string    `json:"host"`
	User    string    `json:"user"`
	Token   string    `json:"token,omitempty"`
	Remote  string    `json:"remote,omitempty"`
	Action  string    `json:"action"`
	Machine string    `json:"machine,omitempty"`
	Method  string    `json:"method"`
	Path    string    `json:"path"`
	Status  int       `json:"status"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error,omitempty"`
	Message string    `json:"message"`
}

func entryFields(e Entry, host string) fields {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	action, machine := describe(e.Method, e.Path)
	return fields{Time: e.Time.UTC(), Host: host, User: e.User, Token: e.Token, Remote: e.Remote, Action: action,
		Machine: machine, Method: e.Method, Path: e.Path, Status: e.Status, OK: e.OK(), Error: e.Error, Message: e.Summary()}
}

// Summary is the entry as one readable line.
func (e Entry) Summary() string {
	msg := fmt.Sprintf("%s %s by %s: %d", e.Method, e.Path, e.User, e.Status)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if e.Error != "" {
		msg += fmt.Sprintf(" (%s)", e.Error)
	}
	return msg
}

// describe names what a request did in few distinct values ("domains.start",
// "networks.delete"), so it can be a Loki label, and the machine it was done to.
func describe(method, path string) (action, machine string) {
	p := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/v1/"), "/"), "/")
	if len(p) > 2 && p[0] == "hosts" { // forwarded to another member
		p = p[2:]
	}
	if p[0] == "domains" && len(p) > 1 {
		machine = p[1]
	}
	for i, s := range p {
		if s == "actions" && i+1 < len(p) {
			return p[0] + "." + p[i+1], machine
		}
	}
	verb := map[string]string{"POST": "create", "PUT": "change", "PATCH": "change", "DELETE": "delete"}[method]
	if verb == "" {
		verb = strings.ToLower(method)
	}
	return p[0] + "." + verb, machine
}

// gelfMessage is one entry as GELF 1.1.
func gelfMessage(e Entry, cfg SIEMConfig) ([]byte, error) {
	f := entryFields(e, cfg.Hostname)
	level := 6
	if !f.OK {
		level = 3
	}
	m := map[string]any{"version": "1.1", "host": f.Host, "short_message": f.Message,
		"timestamp": float64(f.Time.UnixMilli()) / 1000, "level": level, "_app": cfg.Tag,
		"_user": f.User, "_action": f.Action, "_method": f.Method, "_path": f.Path, "_status": f.Status}
	for k, v := range map[string]string{"_token": f.Token, "_remote": f.Remote, "_machine": f.Machine, "_error": f.Error} {
		if v != "" {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

// lokiPush is the body for Loki's /loki/api/v1/push: one stream per set of labels.
func lokiPush(entries []Entry, cfg SIEMConfig) ([]byte, error) {
	type stream struct {
		Stream map[string]string `json:"stream"`
		Values [][2]string       `json:"values"`
	}
	var streams []*stream
	byLabels := map[string]*stream{}
	for _, e := range entries {
		f := entryFields(e, cfg.Hostname)
		labels := map[string]string{"job": cfg.Tag, "host": f.Host, "user": f.User, "action": f.Action}
		if f.Machine != "" {
			labels["machine"] = f.Machine
		}
		line, err := json.Marshal(f)
		if err != nil {
			return nil, err
		}
		key := strings.Join([]string{f.User, f.Action, f.Machine}, "\x00")
		st := byLabels[key]
		if st == nil {
			st = &stream{Stream: labels}
			byLabels[key], streams = st, append(streams, st)
		}
		st.Values = append(st.Values, [2]string{strconv.FormatInt(f.Time.UnixNano(), 10), string(line)})
	}
	return json.Marshal(map[string]any{"streams": streams})
}

// elasticBulk is the NDJSON body for the bulk API. "create" works for a plain index and for
// a data stream.
func elasticBulk(entries []Entry, cfg SIEMConfig) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, e := range entries {
		if err := enc.Encode(map[string]any{"create": map[string]string{"_index": cfg.Index}}); err != nil {
			return nil, err
		}
		if err := enc.Encode(entryFields(e, cfg.Hostname)); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// elasticTemplate maps the fields so users, machines and actions can be filtered on.
func elasticTemplate(index string) ([]byte, error) {
	keyword := map[string]string{"type": "keyword"}
	props := map[string]any{"@timestamp": map[string]string{"type": "date"}, "status": map[string]string{"type": "integer"},
		"ok": map[string]string{"type": "boolean"}, "error": map[string]string{"type": "text"}, "message": map[string]string{"type": "text"}}
	for _, k := range []string{"host", "user", "token", "remote", "action", "machine", "method", "path"} {
		props[k] = keyword
	}
	return json.Marshal(map[string]any{"index_patterns": []string{index}, "priority": 200,
		"template": map[string]any{"mappings": map[string]any{"properties": props}}})
}

// httpTarget sends to Loki or Elasticsearch. It keeps its connection between deliveries.
type httpTarget struct {
	client   *http.Client
	template string // the index whose template was installed
}

func newHTTPTarget(cfg SIEMConfig) *httpTarget {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: cfg.TLSInsecure, MinVersion: tls.VersionTLS12} //nolint:gosec // the admin's explicit choice
	return &httpTarget{client: &http.Client{Transport: tr, Timeout: 10 * time.Second,
		// A redirect would carry the credentials somewhere the admin did not name.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (t *httpTarget) do(cfg SIEMConfig, method, path, contentType string, body []byte) ([]byte, error) {
	base := strings.TrimRight(cfg.Target, "/")
	if err := webaddr.Base(base); err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	switch {
	case cfg.Username != "":
		req.SetBasicAuth(cfg.Username, cfg.Secret)
	case cfg.Secret != "" && cfg.format() == FormatElastic:
		req.Header.Set("Authorization", "ApiKey "+cfg.Secret)
	case cfg.Secret != "":
		req.Header.Set("Authorization", "Bearer "+cfg.Secret)
	}
	res, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("%s answered %s: %s", cfg.format(), res.Status, firstLine(answer))
	}
	return answer, nil
}

func (t *httpTarget) send(entries []Entry, cfg SIEMConfig) error {
	if cfg.format() == FormatLoki {
		body, err := lokiPush(entries, cfg)
		if err != nil {
			return err
		}
		_, err = t.do(cfg, http.MethodPost, "/loki/api/v1/push", "application/json", body)
		return err
	}
	if t.template != cfg.Index {
		body, err := elasticTemplate(cfg.Index)
		if err != nil {
			return err
		}
		if _, err := t.do(cfg, http.MethodPut, "/_index_template/virtomir-"+cfg.Index, "application/json", body); err != nil {
			return fmt.Errorf("index template: %w", err)
		}
		t.template = cfg.Index
	}
	body, err := elasticBulk(entries, cfg)
	if err != nil {
		return err
	}
	answer, err := t.do(cfg, http.MethodPost, "/_bulk", "application/x-ndjson", body)
	if err != nil {
		return err
	}
	return bulkError(answer)
}

// bulkError finds the first refused entry: the bulk API answers 200 even then.
func bulkError(answer []byte) error {
	var res struct {
		Errors bool `json:"errors"`
		Items  []map[string]struct {
			Error struct {
				Reason string `json:"reason"`
			} `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(answer, &res); err != nil {
		return fmt.Errorf("elasticsearch answered something else: %s", firstLine(answer))
	}
	if !res.Errors {
		return nil
	}
	for _, it := range res.Items {
		for _, r := range it {
			if r.Error.Reason != "" {
				return fmt.Errorf("elasticsearch refused an entry: %s", r.Error.Reason)
			}
		}
	}
	return errors.New("elasticsearch refused an entry")
}

func firstLine(b []byte) string {
	s, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// checkHostPort: a socket target needs both.
func checkHostPort(u *url.URL, target string) error {
	if host, port, err := net.SplitHostPort(u.Host); err != nil || host == "" || port == "" {
		return fmt.Errorf("target %q needs a host and a port", target)
	}
	return nil
}
