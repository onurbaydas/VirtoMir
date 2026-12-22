package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func (f *fakeBackend) GuestReadFile(_ context.Context, uuid, path string, w io.Writer) error {
	f.call("read " + uuid + " " + path)
	switch path {
	case "/empty":
		return nil
	case "/breaks":
		_, _ = w.Write([]byte("half"))
		return errors.New("the agent went away")
	case "/etc/hosts":
		_, err := w.Write([]byte("127.0.0.1 localhost\n"))
		return err
	}
	return &virt.OperationError{Message: "No such file"}
}

func (f *fakeBackend) GuestWriteFile(_ context.Context, uuid, path string, r io.Reader, overwrite bool) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if path == "/there" && !overwrite {
		return virt.ErrGuestFileExists
	}
	f.call("write " + uuid + " " + path + " " + string(b))
	return nil
}

func TestGuestFilesAPI(t *testing.T) {
	n := newTestNode(t, "alpha", nil)
	admin, op, view := n.signIn(t, "onur"), n.signIn(t, "op"), n.signIn(t, "view")
	const files = "/api/v1/domains/u1/guest/files?path="
	for _, b := range []*browser{op, view} {
		if resp, _ := b.req("GET", files+"/etc/shadow", ""); resp.StatusCode != http.StatusForbidden {
			t.Errorf("not an admin, reads: %d", resp.StatusCode)
		}
		if resp, _ := b.req("PUT", files+"/x", "x"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("not an admin, writes: %d", resp.StatusCode)
		}
	}
	resp, body := admin.req("GET", files+"/etc/hosts", "")
	if resp.StatusCode != http.StatusOK || body != "127.0.0.1 localhost\n" || !strings.Contains(resp.Header.Get("Content-Disposition"), "filename=hosts") {
		t.Errorf("download: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if resp, body := admin.req("GET", files+"/empty", ""); resp.StatusCode != http.StatusOK || body != "" {
		t.Errorf("empty file: %d %q", resp.StatusCode, body)
	}
	if resp, _ := admin.req("GET", files+"/none", ""); resp.StatusCode < 400 {
		t.Errorf("missing file: %d", resp.StatusCode)
	}
	// A download that breaks off must not look whole.
	req, _ := http.NewRequest("GET", admin.base+files+"/breaks", nil)
	req.AddCookie(admin.cookie)
	if resp, err := admin.c.Do(req); err == nil {
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil {
			t.Error("half a file was answered as a whole one")
		}
	}

	if resp, body := admin.req("PUT", files+"/there", "new"); resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"code":"exists"`) {
		t.Errorf("overwrites unasked: %d %s", resp.StatusCode, body)
	}
	if resp, _ := admin.req("PUT", files+"/there&overwrite=true", "new"); resp.StatusCode != http.StatusNoContent {
		t.Errorf("overwrite: %d", resp.StatusCode)
	}
	admin.req("POST", "/api/v1/domains/u1/guest/exec", `{"argv":["/bin/sh","-c","echo a b"]}`)
	var details []string
	for _, e := range n.api.activity.List(100, activity.Filter{}) {
		details = append(details, e.Method+" "+e.Detail)
	}
	all := strings.Join(details, "\n")
	for _, want := range []string{"GET /etc/hosts", "PUT /there", `POST /bin/sh -c "echo a b"`} {
		if !strings.Contains(all, want) {
			t.Errorf("activity log lacks %q:\n%s", want, all)
		}
	}

	n.api.guestExecOff = true
	for _, c := range [][3]string{{"GET", files + "/etc/hosts", ""}, {"PUT", files + "/x", "x"}, {"POST", "/api/v1/domains/u1/guest/exec", `{"argv":["/bin/true"]}`}} {
		if resp, _ := admin.req(c[0], c[1], c[2]); resp.StatusCode != http.StatusForbidden {
			t.Errorf("turned off, yet %s %s: %d", c[0], c[1], resp.StatusCode)
		}
	}
}

// What a member runs for itself holds secrets (a join token); what it passes on for a user is
// recorded in full.
func TestMemberWork(t *testing.T) {
	r, _ := http.NewRequest("POST", "/", nil)
	if memberWork(r) {
		t.Error("a user's own request")
	}
	r.Header.Set("Authorization", cluster.AuthScheme+"x")
	if !memberWork(r) {
		t.Error("a member's own request")
	}
	r.Header.Set(cluster.HeaderVia, "hv-01")
	if memberWork(r) {
		t.Error("a user's request passed on")
	}
}
