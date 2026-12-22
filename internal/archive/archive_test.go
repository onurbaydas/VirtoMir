package archive

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func quiet(int64) {}

func build(t *testing.T, disk []byte, size int64, ex []Extent) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{Name: "web", Disks: []Disk{{Target: "vda", File: "disks/vda.raw", SizeBytes: size}}}
	r := io.NewSectionReader(bytes.NewReader(disk), 0, int64(len(disk)))
	for _, err := range []error{w.Manifest(m), w.File(DomainName, []byte("<domain/>")), w.Disk("disks/vda.raw", size, ex, r, quiet), w.File("tpm/x", []byte("after")), w.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func TestRoundTrip(t *testing.T) {
	disk := make([]byte, 8<<20)
	_, _ = rand.Read(disk[1<<20 : 1<<20+70000])
	_, _ = rand.Read(disk[5<<20 : 5<<20+512])
	ex := []Extent{{1 << 20, 70000}, {5 << 20, 512}}
	raw := build(t, disk, int64(len(disk)), ex)
	if len(raw) > 80000 {
		t.Errorf("holes were stored: %d bytes", len(raw))
	}
	a, err := NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if n, b, d, err := a.Next(); n != DomainName || string(b) != "<domain/>" || d != nil || err != nil {
		t.Fatal(n, b, err)
	}
	_, _, d, err := a.Next()
	if err != nil || d == nil || d.Target != "vda" {
		t.Fatal(d, err)
	}
	if got, err := io.ReadAll(a); err != nil || !bytes.Equal(got, disk) {
		t.Fatal("the disk differs", err)
	}
	if n, b, _, err := a.Next(); n != "tpm/x" || string(b) != "after" || err != nil {
		t.Fatal(n, err)
	}
	if _, _, _, err := a.Next(); err != io.EOF {
		t.Fatal(err)
	}

	// Cut off or changed on the way: never taken for whole.
	for name, broken := range map[string][]byte{"cut": raw[:len(raw)-20], "changed": append(append(bytes.Clone(raw[:len(raw)/2]), raw[len(raw)/2]^1), raw[len(raw)/2+1:]...)} {
		a, err := NewReader(bytes.NewReader(broken))
		for err == nil {
			var d *Disk
			if _, _, d, err = a.Next(); d != nil && err == nil {
				_, err = io.Copy(io.Discard, a)
			}
		}
		if !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := NewReader(bytes.NewReader([]byte("PK\x03\x04 something else"))); !errors.Is(err, ErrFormat) {
		t.Error(err)
	}
}

// GNU tar must be able to open it, also with a hole at the end, no data, and a big map.
func TestGNUTar(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("needs tar")
	}
	frag := make([]byte, 24<<20)
	var many []Extent
	for i := int64(0); i < 24<<20; i += 1024 {
		frag[i] = byte(i/1024) | 1
		many = append(many, Extent{i, 512})
	}
	if n := len(Coalesce(many)); n > maxExtents {
		t.Fatal(n)
	}
	for name, c := range map[string]struct {
		disk []byte
		ex   []Extent
	}{"empty": {make([]byte, 1<<20), nil}, "full": {frag, []Extent{{0, 24 << 20}}}, "fragmented": {frag, many},
		"about the most extents": {frag, many[:maxExtents-1]}} {
		disk := bytes.Clone(c.disk)
		if name == "about the most extents" {
			clear(disk[(maxExtents-1)*1024:])
		}
		raw := build(t, disk, int64(len(disk)), c.ex)
		a, err := NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, _ = a.Next()
		if _, _, _, err := a.Next(); err != nil {
			t.Fatal(name, err)
		}
		if got, err := io.ReadAll(a); err != nil || !bytes.Equal(got, disk) {
			t.Errorf("%s: differs in Go (%v)", name, err)
		}
		dir := t.TempDir()
		plain := exec.Command("zstd", "-dc")
		if plain.Err != nil {
			continue
		}
		plain.Stdin = bytes.NewReader(raw)
		body, err := plain.Output()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("tar", "-xf", "-", "-C", dir)
		cmd.Stdin = bytes.NewReader(body)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: tar: %v %s", name, err, out)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "disks/vda.raw")); err != nil || !bytes.Equal(got, disk) {
			t.Errorf("%s: differs in tar (%v)", name, err)
		}
	}
}
