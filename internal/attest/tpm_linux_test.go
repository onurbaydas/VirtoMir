package attest

import (
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-tpm/tpm2"
	"github.com/google/go-tpm/tpm2/transport"
	"github.com/google/go-tpm/tpm2/transport/linuxudstpm"
)

// chip is a software TPM of its own.
func chip(t *testing.T) *Prover {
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
	return &Prover{Open: func() (transport.TPMCloser, error) { return linuxudstpm.Open(sock) }}
}

func (p *Prover) extend(t *testing.T, pcr int, what string) {
	t.Helper()
	tpm, err := p.Open()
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

func ask(t *testing.T, p *Prover) (Identity, Challenge, []byte, Evidence) {
	t.Helper()
	i, err := p.Identity()
	if err != nil {
		t.Fatal(err)
	}
	c, secret, err := NewChallenge(i)
	if err != nil {
		t.Fatal(err)
	}
	e, err := p.Prove(c)
	if err != nil {
		t.Fatal(err)
	}
	return i, c, secret, e
}

func TestHostProvesItsStart(t *testing.T) {
	p := chip(t)
	p.extend(t, 4, "boot loader")
	i, c, secret, e := ask(t, p)
	first, err := Verify(i, c, secret, e)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Measured() {
		t.Fatal("nothing measured")
	}
	p.extend(t, 9, "another kernel")
	i2, c2, secret2, e2 := ask(t, p)
	second, err := Verify(i2, c2, secret2, e2)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Changed(first); len(got) != 1 || got[0] != Kernel || first.Digest() == second.Digest() {
		t.Fatalf("changed: %v", got)
	}
	if i.Fingerprint() != i2.Fingerprint() {
		t.Fatal("the chip has another name now")
	}

	// Everything that could be made up is noticed.
	bad := func(what string, i Identity, c Challenge, secret []byte, e Evidence) {
		t.Helper()
		if _, err := Verify(i, c, secret, e); !errors.Is(err, ErrFalse) {
			t.Errorf("%s: %v", what, err)
		}
	}
	bad("an old answer", i2, c2, secret2, e)
	old := e
	old.Proof = secret2
	bad("an old statement", i2, c2, secret2, old)
	lie := e2
	lie.PCRs = map[int][]byte{}
	for n, v := range e2.PCRs {
		lie.PCRs[n] = v
	}
	lie.PCRs[9] = e.PCRs[9]
	bad("registers of before", i2, c2, secret2, lie)
	delete(lie.PCRs, 9)
	bad("a register left out", i2, c2, secret2, lie)
	forged := e2
	forged.Quote = append([]byte{}, e2.Quote...)
	forged.Quote[len(forged.Quote)-1] ^= 1
	bad("a changed statement", i2, c2, secret2, forged)
	bad("no secret", i2, c2, nil, e2)

	// Another chip cannot answer for this one.
	other := chip(t)
	if _, err := other.Prove(c2); err == nil {
		t.Fatal("another chip opened the challenge")
	}
	oi, oc, osecret, oe := ask(t, other)
	if oi.Fingerprint() == i.Fingerprint() {
		t.Fatal("two chips, one name")
	}
	mixed := i
	mixed.AK = oi.AK
	bad("a key of another chip", mixed, oc, osecret, e2)
	if _, err := Verify(oi, oc, osecret, oe); err != nil {
		t.Fatal(err)
	}
}

func TestNoTPM(t *testing.T) {
	p := &Prover{Open: func() (transport.TPMCloser, error) { return nil, os.ErrNotExist }}
	if _, err := p.Identity(); !errors.Is(err, ErrNoTPM) {
		t.Fatal(err)
	}
}

// TestLiveTPM asks the TPM of the computer it runs on and prints what it says.
func TestLiveTPM(t *testing.T) {
	if os.Getenv("VIRTOMIR_LIVE_TPM") == "" {
		t.Skip("set VIRTOMIR_LIVE_TPM=1 (needs root)")
	}
	start := time.Now()
	i, c, secret, e := ask(t, ThisHost())
	s, err := Verify(i, c, secret, e)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%v, maker %q, measured %v, log of %d bytes, state %s", time.Since(start), i.Maker(), s.Measured(), len(e.Log), s.Digest())
	for _, l := range s.Lines {
		t.Logf("%-9s %s", l.Part, l.Text)
	}
}
