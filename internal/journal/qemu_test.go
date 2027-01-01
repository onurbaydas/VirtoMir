package journal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tools(t *testing.T, names ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("short")
	}
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			t.Skip(n, "is not installed")
		}
	}
}

func toolMissing(names ...string) bool {
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			return true
		}
	}
	return false
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v: %s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

func listen(t *testing.T) *Server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	s := Serve(l)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type qemu struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Scanner
}

func (q *qemu) do(cmd string, args any) json.RawMessage {
	q.t.Helper()
	b, _ := json.Marshal(map[string]any{"execute": cmd, "arguments": args})
	if _, err := q.in.Write(append(b, '\n')); err != nil {
		q.t.Fatal(err)
	}
	for q.out.Scan() {
		var r struct {
			Return json.RawMessage
			Error  *struct{ Desc string }
		}
		_ = json.Unmarshal(q.out.Bytes(), &r)
		if r.Error != nil {
			q.t.Fatalf("%s: %s", cmd, r.Error.Desc)
		}
		if r.Return != nil {
			return r.Return
		}
	}
	q.t.Fatalf("%s: QEMU is gone: %v", cmd, q.out.Err())
	return nil
}

// io is a write of the guest: it goes through the disk's device, so through the mirror.
func (q *qemu) io(dev, line string) {
	q.t.Helper()
	var out string
	_ = json.Unmarshal(q.do("human-monitor-command", map[string]any{"command-line": fmt.Sprintf("qemu-io -d /machine/peripheral/%s/virtio-backend \"%s\"", dev, line)}), &out)
	if strings.Contains(strings.ToLower(out), "error") || strings.Contains(out, "failed") {
		q.t.Fatalf("the guest's %q failed: %s", line, out)
	}
}

func startQEMU(t *testing.T, disks ...string) *qemu {
	t.Helper()
	args := []string{"-S", "-no-user-config", "-nodefaults", "-display", "none", "-machine", "q35,accel=tcg", "-m", "64", "-qmp", "stdio"}
	for i, d := range disks {
		args = append(args, "-blockdev", fmt.Sprintf(`{"driver":"qcow2","node-name":"d%d","discard":"unmap","file":{"driver":"file","filename":%q}}`, i, d),
			"-device", fmt.Sprintf("virtio-blk-pci,drive=d%d,id=vd%d", i, i))
	}
	cmd := exec.Command("qemu-system-x86_64", args...)
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	cmd.Stderr = os.Stderr
	must(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	q := &qemu{t, in, bufio.NewScanner(out)}
	q.out.Buffer(nil, 4<<20)
	q.out.Scan()
	q.do("qmp_capabilities", map[string]any{})
	return q
}

func (q *qemu) mirror(i int, addr net.Addr, export string) {
	q.t.Helper()
	host, port, _ := net.SplitHostPort(addr.String())
	q.do("blockdev-add", map[string]any{"driver": "nbd", "node-name": "j" + export[len(export)-8:], "export": export, "discard": "unmap",
		"server": map[string]any{"type": "inet", "host": host, "port": port}})
	q.do("blockdev-mirror", map[string]any{"job-id": fmt.Sprintf("m%d", i), "device": fmt.Sprintf("d%d", i), "target": "j" + export[len(export)-8:],
		"sync": "full", "copy-mode": "write-blocking", "auto-dismiss": true})
}

func (q *qemu) jobs() (ready, all int) {
	var l []struct{ Ready bool }
	_ = json.Unmarshal(q.do("query-block-jobs", map[string]any{}), &l)
	for _, x := range l {
		if x.Ready {
			ready++
		}
	}
	return ready, len(l)
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

// A real QEMU mirrors two disks here in write-blocking mode, loses the journal, and comes back.
func TestRealQEMUMirror(t *testing.T) {
	tools(t, "qemu-system-x86_64", "qemu-img")
	dir := t.TempDir()
	images := []string{filepath.Join(dir, "a.qcow2"), filepath.Join(dir, "b.qcow2")}
	const size = 32 << 20
	for _, p := range images {
		run(t, "qemu-img", "create", "-q", "-f", "qcow2", p, fmt.Sprint(size))
	}
	q := startQEMU(t, images...)
	want := [][]byte{make([]byte, size), make([]byte, size)}
	rng := rand.New(rand.NewPCG(8, 9))
	write := func(n int) {
		for range n {
			d, b := rng.IntN(2), byte(1+rng.IntN(255))
			l := 512 * (1 + rng.IntN(300))
			off := rng.IntN((size-l)/512) * 512
			if rng.IntN(5) == 0 {
				q.io(fmt.Sprintf("vd%d", d), fmt.Sprintf("write -z %d %d", off, l))
				b = 0
			} else {
				q.io(fmt.Sprintf("vd%d", d), fmt.Sprintf("write -P %d %d %d", b, off, l))
			}
			copy(want[d][off:], bytes.Repeat([]byte{b}, l))
		}
	}
	write(60)
	j, err := Create(filepath.Join(dir, "j"), []Disk{{"vda", size}, {"vdb", size}}, Options{SegmentBytes: 1 << 20})
	must(t, err)
	defer j.Close()
	s := listen(t)
	attach := func() (*Run, []string) {
		r, err := j.Begin(true)
		must(t, err)
		var names []string
		for i := range 2 {
			names = append(names, s.Offer(r.Export(i, func() { r.Lost("the machine let go") })))
			q.mirror(i, s.Addr(), names[i])
		}
		write(20) // the guest does not wait for the copy
		eventually(t, "the mirrors are ready", func() bool { n, _ := q.jobs(); return n == 2 })
		must(t, r.Ready(time.Now()))
		return r, names
	}
	r, names := attach()
	type shot struct {
		at    time.Time
		disks [][]byte
	}
	var shots []shot
	for range 8 {
		write(15)
		shots = append(shots, shot{time.Now(), [][]byte{bytes.Clone(want[0]), bytes.Clone(want[1])}})
		time.Sleep(3 * time.Millisecond)
	}
	for _, x := range shots {
		same(t, j, x.at, x.disks)
	}

	// The journal goes away: the guest's writes go on without an error.
	s.Withdraw(names[0])
	write(10)
	<-r.Ended()
	s.Withdraw(names[1])
	start := time.Now()
	write(10)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatal("the guest waited", d)
	}
	eventually(t, "QEMU has given up the mirrors", func() bool { _, n := q.jobs(); return n == 0 })

	before := j.Status().LogBytes
	_, names = attach()
	if grown := j.Status().LogBytes - before; grown > 16<<20 {
		t.Fatalf("coming back added %d bytes", grown)
	}
	write(15)
	same(t, j, time.Now(), want)
	for _, x := range shots {
		same(t, j, x.at, x.disks)
	}

	// The same through QEMU's own eyes.
	v, err := j.View(must2(j.At(shots[3].at)).Seq)
	must(t, err)
	defer v.Close()
	raw := filepath.Join(dir, "want.raw")
	must(t, os.WriteFile(raw, shots[3].disks[1], 0o600))
	run(t, "qemu-img", "compare", "-f", "raw", "-F", "raw", raw, fmt.Sprintf("nbd://%s/%s", s.Addr(), s.Offer(v.Export(1))))
	_ = names
}

func TestExportFile(t *testing.T) {
	tools(t, "qemu-img", "qemu-nbd", "qemu-io")
	dir := t.TempDir()
	j, err := Create(filepath.Join(dir, "j"), []Disk{{"vda", 64 << 20}}, Options{})
	must(t, err)
	defer j.Close()
	s := listen(t)
	r, err := j.Begin(true)
	must(t, err)
	name := s.Offer(r.Export(0, func() {}))
	uri := fmt.Sprintf("nbd://%s/%s", s.Addr(), name)
	run(t, "qemu-io", "-f", "raw", "-c", "write -P 7 1M 3M", "-c", "write -z 2M 64k", "-c", "flush", uri)
	must(t, r.Ready(time.Now()))
	m, err := j.At(time.Now())
	must(t, err)
	v, err := j.View(m.Seq)
	must(t, err)
	defer v.Close()
	want := make([]byte, 64<<20)
	copy(want[1<<20:], bytes.Repeat([]byte{7}, 3<<20))
	clear(want[2<<20 : 2<<20+64<<10])
	must(t, os.WriteFile(filepath.Join(dir, "want"), want, 0o600))
	for _, format := range []string{"qcow2", "raw"} {
		p := filepath.Join(dir, "out."+format)
		must(t, v.WriteFile(context.Background(), 0, p, format, nil))
		run(t, "qemu-img", "compare", "-f", "raw", "-F", format, filepath.Join(dir, "want"), p)
		if u := usedBytes(p); u > 8<<20 {
			t.Fatal(format, "is not sparse:", u)
		}
	}
	if err := v.WriteFile(context.Background(), 0, filepath.Join(dir, "out.raw"), "raw", nil); err == nil {
		t.Fatal("an existing file was overwritten")
	}
}
