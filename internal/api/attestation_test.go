package api

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-tpm/tpm2"
	"github.com/google/go-tpm/tpm2/transport"
	"github.com/google/go-tpm/tpm2/transport/linuxudstpm"

	"github.com/onurbaydas/virtomir/internal/attest"
)

// attestNode gives a node a software TPM; its second result measures something into it.
func attestNode(t *testing.T, n *testNode) func(pcr int, what string) {
	t.Helper()
	bin, err := exec.LookPath("swtpm")
	if err != nil {
		t.Skip("swtpm is not installed")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "s")
	cmd := exec.Command(bin, "socket", "--tpm2", "--tpmstate", "dir="+dir, "--server", "type=unixio,path="+sock,
		"--ctrl", "type=unixio,path="+sock+"c", "--flags", "not-need-init,startup-clear")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for range 100 {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	a, err := newAttestAPI(n.api, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	open := func() (transport.TPMCloser, error) { return linuxudstpm.Open(sock) }
	a.prover = &attest.Prover{Open: open}
	n.api.attest = a
	n.srv.Config.Handler = n.api.Handler()
	measure := func(pcr int, what string) {
		t.Helper()
		tpm, err := open()
		if err != nil {
			t.Fatal(err)
		}
		defer tpm.Close()
		sum := sha256.Sum256([]byte(what))
		if _, err := (tpm2.PCRExtend{
			PCRHandle: tpm2.AuthHandle{Handle: tpm2.TPMHandle(pcr), Auth: tpm2.PasswordAuth(nil)},
			Digests:   tpm2.TPMLDigestValues{Digests: []tpm2.TPMTHA{{HashAlg: tpm2.TPMAlgSHA256, Digest: sum[:]}}},
		}).Execute(tpm); err != nil {
			t.Fatal(err)
		}
	}
	measure(4, "boot loader")
	return measure
}

func TestHostsProveTheirStart(t *testing.T) {
	a, b, c := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil), newTestNode(t, "gamma", nil)
	joinNodes(t, a, b)
	joinNodes(t, a, c)
	attestNode(t, a)
	measure := attestNode(t, b)
	attestNode(t, c)
	admin := a.signIn(t, "onur")
	look := func(s *browser) map[string]attest.Status {
		t.Helper()
		res, body := s.req("POST", "/api/v1/attestation/check", "{}")
		if res.StatusCode != http.StatusOK {
			t.Fatal(res.StatusCode, body)
		}
		var v Attestation
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		if v.TPM == "" || v.Alone {
			t.Fatalf("%+v", v)
		}
		out := map[string]attest.Status{}
		for _, h := range v.Hosts {
			out[h.Name] = h
		}
		return out
	}
	got := look(admin)
	if len(got) != 2 || got["beta"].State != attest.Trusted || got["gamma"].State != attest.Trusted {
		t.Fatalf("%+v", got)
	}
	onC := c.signIn(t, "onur")
	look(onC)

	measure(9, "another kernel")
	s := look(admin)["beta"]
	if s.State != attest.Changed || len(s.Parts) != 1 || s.Parts[0] != attest.Kernel {
		t.Fatalf("%+v", s)
	}
	accept, _ := json.Marshal(AcceptStart{TPM: s.TPM, Digest: s.Digest})
	path := "/api/v1/attestation/hosts/" + s.ID + "/accept"

	// Nobody but an admin, not with something else than what runs, and not the host itself.
	if code, _ := a.signIn(t, "op").req("POST", path, string(accept)); code.StatusCode != http.StatusForbidden {
		t.Fatal("an operator accepted:", code.StatusCode)
	}
	if code, _ := admin.req("POST", path, `{"tpm":"`+s.TPM+`","digest":"00"}`); code.StatusCode != http.StatusConflict {
		t.Fatal("something else was accepted:", code.StatusCode)
	}
	onB := b.signIn(t, "onur")
	if code, body := onB.req("POST", "/api/v1/hosts/"+a.store.SelfID()+"/attestation/hosts/"+s.ID+"/accept", string(accept)); code.StatusCode != http.StatusForbidden {
		t.Fatal("the host accepted itself through another:", code.StatusCode, body)
	}
	if code, _ := onB.req("POST", path, string(accept)); code.StatusCode != http.StatusNotFound {
		t.Fatal("the host accepted itself:", code.StatusCode)
	}

	code, body := admin.req("POST", path, string(accept))
	if code.StatusCode != http.StatusOK || strings.Contains(body, `"error"`) || !strings.Contains(body, "gamma") {
		t.Fatal(code.StatusCode, body)
	}
	if s := look(admin)["beta"]; s.State != attest.Trusted {
		t.Fatalf("%+v", s)
	}
	if s := look(onC)["beta"]; s.State != attest.Trusted {
		t.Fatalf("the other member did not hear of it: %+v", s)
	}

	// The TPM disappears: that is not the same as never having had one.
	b.api.attest.prover = &attest.Prover{Open: func() (transport.TPMCloser, error) { return nil, os.ErrNotExist }}
	if s := look(admin)["beta"]; s.State != attest.Failed {
		t.Fatalf("%+v", s)
	}
	// And a host that is switched off is only unreachable.
	b.srv.Close()
	if s := look(admin)["beta"]; s.State != attest.Unreachable {
		t.Fatalf("%+v", s)
	}
}

func TestAttestMachineWithoutReport(t *testing.T) {
	n := newTestNode(t, "alpha", nil)
	attestNode(t, n)
	code, body := n.signIn(t, "onur").req("POST", "/api/v1/domains/u/attestation", "{}")
	if code.StatusCode != http.StatusNotImplemented {
		t.Fatal(code.StatusCode, body)
	}
}
