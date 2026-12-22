package virt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/rand"
	"strings"
	"testing"
)

// fakeAgent keeps files like a guest would and takes at most 50 kB per write.
type fakeAgent struct {
	files map[string][]byte
	open  map[int64]*struct {
		path string
		pos  int
	}
	next int64
	full bool // the guest's disk is full: closing fails
}

func (f *fakeAgent) call(cmd string) (string, error) {
	var c struct {
		Execute   string
		Arguments struct {
			Path, Mode string
			Handle     int64
			Count      int
			Data       string `json:"buf-b64"`
		}
	}
	if err := json.Unmarshal([]byte(cmd), &c); err != nil {
		return "", err
	}
	a := c.Arguments
	reply := func(v any) (string, error) {
		b, err := json.Marshal(map[string]any{"return": v})
		return string(b), err
	}
	switch c.Execute {
	case "guest-file-open":
		if _, ok := f.files[a.Path]; !ok && a.Mode == "rb" {
			return "", errors.New("No such file or directory")
		}
		if a.Mode == "wb" {
			f.files[a.Path] = nil
		}
		f.next++
		f.open[f.next] = &struct {
			path string
			pos  int
		}{path: a.Path}
		return reply(f.next)
	case "guest-file-read":
		h := f.open[a.Handle]
		data := f.files[h.path][h.pos:]
		data = data[:min(len(data), a.Count)]
		h.pos += len(data)
		return reply(map[string]any{"count": len(data), "buf-b64": base64.StdEncoding.EncodeToString(data), "eof": h.pos == len(f.files[h.path])})
	case "guest-file-write":
		h := f.open[a.Handle]
		data, _ := base64.StdEncoding.DecodeString(a.Data)
		data = data[:min(len(data), 50_000)]
		f.files[h.path] = append(f.files[h.path], data...)
		return reply(map[string]any{"count": len(data), "eof": false})
	case "guest-file-close":
		delete(f.open, a.Handle)
		if f.full {
			return "", errors.New("No space left on device")
		}
		return reply(map[string]any{})
	}
	return "", errors.New("CommandNotFound")
}

func TestGuestFiles(t *testing.T) {
	f := &fakeAgent{files: map[string][]byte{}, open: map[int64]*struct {
		path string
		pos  int
	}{}}
	call, ctx := agentCall(f.call), context.Background()
	for _, size := range []int{0, 1, guestWriteChunk, 2*guestReadChunk + 12345} {
		data := make([]byte, size)
		rand.New(rand.NewSource(int64(size))).Read(data)
		if err := call.writeFile(ctx, "/tmp/x", bytes.NewReader(data), true); err != nil {
			t.Fatal(err)
		}
		var back bytes.Buffer
		if err := call.readFile(ctx, "/tmp/x", &back); err != nil || !bytes.Equal(back.Bytes(), data) {
			t.Fatalf("%d bytes came back as %d: %v", size, back.Len(), err)
		}
	}
	before := f.files["/tmp/x"]
	if err := call.writeFile(ctx, "/tmp/x", strings.NewReader("new"), false); !errors.Is(err, ErrGuestFileExists) || !bytes.Equal(f.files["/tmp/x"], before) {
		t.Errorf("replaced a file without being told to: %v", err)
	}
	if err := call.readFile(ctx, "/none", &bytes.Buffer{}); err == nil {
		t.Error("read a file that is not there")
	}
	if len(f.open) != 0 {
		t.Errorf("%d handles left open in the guest", len(f.open))
	}
	f.full = true
	if err := call.writeFile(ctx, "/tmp/y", strings.NewReader("new"), false); err == nil || !strings.Contains(err.Error(), "only in part") {
		t.Errorf("full disk: %v", err)
	}
}

func TestCheckGuestPath(t *testing.T) {
	for p, ok := range map[string]bool{"/etc/hosts": true, `C:\x.txt`: true, "C:/x": true, "": false, "etc/hosts": false, "/etc/": false, "/a\nb": false, `C:\`: false} {
		if (checkGuestPath(p) == nil) != ok {
			t.Errorf("%q: want ok=%v", p, ok)
		}
	}
	if err := agentError("m", errors.New("Command guest-exec has been disabled")); !strings.Contains(err.Error(), "block-rpcs") {
		t.Error(err)
	}
	err := agentError("m", errors.New("internal error: unable to execute QEMU agent command 'guest-file-open': failed to open file '/x' (mode: 'rb'): No such file or directory"))
	if err.Error() != "m answered: failed to open file '/x' (mode: 'rb'): No such file or directory" {
		t.Error(err)
	}
}
