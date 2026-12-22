package nbd

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAgainstQEMU(t *testing.T) {
	if _, err := exec.LookPath("qemu-nbd"); err != nil {
		t.Skip("needs qemu-nbd")
	}
	img := filepath.Join(t.TempDir(), "d.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2", img, "5G").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	ctx := context.Background()
	sock, stop, err := Serve(ctx, img, "qcow2", true)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Dial(ctx, sock, "disk", Allocation)
	if err != nil {
		t.Fatal(err)
	}
	if c.Size() != 5<<30 || c.ReadOnly() {
		t.Fatalf("%d %v", c.Size(), c.ReadOnly())
	}
	data := bytes.Repeat([]byte("virtomir"), 3<<20) // 24 MiB: more than one request
	const at = 4<<30 + 1<<20
	if _, err := c.WriteAt(data, at); err != nil {
		t.Fatal(err)
	}
	if err := c.Zero(at+1<<20, 1<<20); err != nil {
		t.Fatal(err)
	}
	clear(data[1<<20 : 2<<20])
	if err := c.Flush(); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(data))
	if _, err := c.ReadAt(got, at); err != nil || !bytes.Equal(got, data) {
		t.Fatal("read back differs", err)
	}
	if _, err := c.ReadAt(got, 5<<30-1); err == nil {
		t.Fatal("read past the end")
	}
	ex, err := c.Extents(Allocation, 0, c.Size())
	if err != nil {
		t.Fatal(err)
	}
	var end, used int64
	for _, e := range ex {
		if e.Offset != end {
			t.Fatalf("a gap in %+v", ex)
		}
		end += e.Length
		if !e.Zero() {
			used += e.Length
		}
	}
	if end != c.Size() || used != 23<<20 {
		t.Fatalf("%d of %d bytes hold data: %+v", used, end, ex)
	}
	_ = c.Close()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// Read only, and the name of an export that is not there.
	if sock, stop, err = Serve(ctx, img, "qcow2", false); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stop() }()
	if c, err = Dial(ctx, sock, "disk"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.WriteAt(data[:512], 0); err == nil || !c.ReadOnly() {
		t.Fatal("a read-only export took a write")
	}
	if _, err := c.ReadAt(got, at); err != nil || !bytes.Equal(got, data) {
		t.Fatal("read after a refused write, without structured replies", err)
	}
	if _, err := Dial(ctx, sock, "other"); err == nil {
		t.Fatal("opened an export that does not exist")
	}
	if _, _, err := Serve(ctx, img+".no", "qcow2", false); err == nil {
		t.Fatal("served a missing image")
	}
}
