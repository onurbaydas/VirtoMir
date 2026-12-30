package hypervisors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestXCPngUpload: XAPI answers 200 before it reads the disk, and may give up in the middle.
func TestXCPngUpload(t *testing.T) {
	disk := bytes.Repeat([]byte("virtomir"), 3<<20/8)
	var got bytes.Buffer
	breaks, status := false, "pending"
	s := serve(t, func(_ *service, w http.ResponseWriter, r *http.Request, body string) {
		var q struct {
			Method string `json:"method"`
			ID     any    `json:"id"`
		}
		_ = json.Unmarshal([]byte(body), &q)
		result := any("OpaqueRef:1")
		switch q.Method {
		case "task.create":
			status = "pending"
		case "task.get_record":
			result = map[string]any{"status": status, "progress": 0, "result": "", "error_info": []string{"SR_FULL"}}
		}
		give(w, map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	})
	api := s.Config.Handler
	s.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/import_raw_vdi" {
			api.ServeHTTP(w, r)
			return
		}
		if r.URL.Query().Get("task_id") == "" {
			t.Error("no task")
		}
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_, _ = fmt.Fprint(c, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n")
		time.Sleep(50 * time.Millisecond)
		got.Reset()
		if breaks {
			_, _ = io.CopyN(&got, rw, 1000)
			s.mu.Lock()
			status = "failure"
			s.mu.Unlock()
			return
		}
		_, _ = io.CopyN(&got, rw, r.ContentLength)
		s.mu.Lock()
		status = "success"
		s.mu.Unlock()
	})
	x, ctx := newXCPng(remoteOf(s, XCPng)), t.Context()
	se, err := x.sess.get(ctx)
	must(t, err)
	must(t, x.upload(ctx, se, "OpaqueRef:v", bytes.NewReader(disk), int64(len(disk))))
	if !bytes.Equal(got.Bytes(), disk) {
		t.Errorf("%d of %d bytes arrived", got.Len(), len(disk))
	}
	breaks = true
	if err := x.upload(ctx, se, "OpaqueRef:v", bytes.NewReader(disk), int64(len(disk))); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "full") {
		t.Errorf("half a disk is a success: %v", err)
	}
}
