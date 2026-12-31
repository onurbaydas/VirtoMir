package hypervisors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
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

// TestXCPngScreen: the host of the machine has to show its own certificate, not just one the
// pool knows, before the session goes there.
func TestXCPngScreen(t *testing.T) {
	print, certOf, master := "", "", "OpaqueRef:h1"
	var connects atomic.Int32
	s := serve(t, func(s *service, w http.ResponseWriter, r *http.Request, body string) {
		var q struct {
			Method string `json:"method"`
			ID     any    `json:"id"`
		}
		_ = json.Unmarshal([]byte(body), &q)
		result := any("OpaqueRef:1")
		switch q.Method {
		case "VM.get_record":
			result = map[string]any{"power_state": "Running", "resident_on": "OpaqueRef:h2", "consoles": []string{"OpaqueRef:c"}}
		case "console.get_record":
			result = map[string]any{"protocol": "rfb", "location": "https://" + r.Host + "/console?uuid=1"}
		case "pool.get_all_records":
			result = map[string]any{"OpaqueRef:p": map[string]any{"master": master}}
		case "Certificate.get_all_records":
			result = map[string]any{"OpaqueRef:x": map[string]any{"host": certOf, "fingerprint": print}}
		}
		give(w, map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	})
	api := s.Config.Handler
	s.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			api.ServeHTTP(w, r)
			return
		}
		connects.Add(1)
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_, _ = fmt.Fprint(c, "HTTP/1.1 200 OK\r\n\r\nRFB 003.008\n")
	})
	x, ctx := newXCPng(remoteOf(s, XCPng)), t.Context()
	const id = "11111111-2222-3333-4444-555555555555"
	open := func() error {
		sc, err := x.Screen(ctx, id)
		if err != nil {
			return err
		}
		defer sc.Conn.Close()
		b := make([]byte, 12)
		if _, err := io.ReadFull(sc.Conn, b); err != nil || string(b) != "RFB 003.008\n" {
			t.Errorf("screen says %q, %v", b, err)
		}
		return nil
	}
	set := func(p, of, m string) { s.mu.Lock(); print, certOf, master = p, of, m; s.mu.Unlock() }

	for _, c := range []struct{ what, print, of, master string }{
		{"a certificate the pool does not know", "00:11", "OpaqueRef:h2", "OpaqueRef:h1"},
		{"the certificate of another host of the pool", Fingerprinted(s.Server), "OpaqueRef:h1", "OpaqueRef:h1"},
	} {
		set(c.print, c.of, c.master)
		if err := open(); err == nil {
			t.Error("accepted ", c.what)
		}
	}
	if n := connects.Load(); n != 0 {
		t.Errorf("the session went out %d times", n)
	}
	set(Fingerprinted(s.Server), "OpaqueRef:h2", "OpaqueRef:h1") // its own
	must(t, open())
	set("", "", "OpaqueRef:h2") // the master, recognised when it was added
	must(t, open())
}
