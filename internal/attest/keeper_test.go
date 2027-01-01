package attest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf16"
)

func fake(tpm string, pcr4 byte, lines ...Line) (Identity, State) {
	s := State{PCRs: map[int]string{}, Lines: lines}
	for _, n := range judged {
		s.PCRs[n] = "aa"
	}
	s.PCRs[4] = string([]byte{'0' + pcr4, '0'})
	return Identity{EK: []byte(tpm)}, s
}

func TestKeeper(t *testing.T) {
	file := filepath.Join(t.TempDir(), "attest.json")
	k, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	judge := func(i Identity, s State, err error) Status {
		k.mu.Lock()
		defer k.mu.Unlock()
		st := k.judge("h", i, s, err)
		k.last["h"] = st
		return st
	}
	want := func(s Status, state string) Status {
		t.Helper()
		if s.State != state {
			t.Fatalf("state %s (%s), want %s", s.State, s.Why, state)
		}
		return s
	}
	want(judge(Identity{}, State{}, ErrNoTPM), None)
	want(judge(Identity{}, State{}, ErrRefused), Unreachable) // may be an older version
	i, one := fake("a", 1, Line{Loader, "old", ""}, Line{Keys, "Secure Boot: on", ""})
	if s := want(judge(i, one, nil), Trusted); s.SecureBoot != "on" {
		t.Fatalf("%+v", s)
	}
	want(judge(Identity{}, State{}, ErrNoTPM), Failed) // it had one
	want(judge(Identity{}, State{}, ErrRefused), Failed)
	want(judge(Identity{}, State{}, context.DeadlineExceeded), Unreachable)
	_, two := fake("a", 2, Line{Loader, "new", ""}, Line{Keys, "Secure Boot: on", ""})
	s := want(judge(i, two, nil), Changed)
	if !slices.Equal(s.Parts, []string{Loader}) || len(s.New) != 1 || s.New[0].Text != "new" || len(s.Gone) != 1 {
		t.Fatalf("%+v", s)
	}
	// Only what was seen last can be accepted.
	if err := k.Accept("h", s.TPM, one.Digest(), "me"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := k.Accept("h", s.TPM, s.Digest, "me"); err != nil {
		t.Fatal(err)
	}
	if k.Statuses([]string{"h"})[0].State != Trusted {
		t.Fatal("still shown as changed")
	}
	// Both count now, and after a restart too.
	if k, err = Open(file); err != nil {
		t.Fatal(err)
	}
	want(judge(i, one, nil), Trusted)
	want(judge(i, two, nil), Trusted)
	j, same := fake("b", 1)
	s = want(judge(j, same, nil), Other)
	if err := k.Accept("h", s.TPM, s.Digest, "me"); err != nil {
		t.Fatal(err)
	}
	want(judge(i, one, nil), Other)
	k.Forget(nil)
	want(judge(i, one, nil), Trusted)

	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file); err == nil {
		t.Fatal("a broken file must not mean starting over")
	}
}

func TestMachines(t *testing.T) {
	k, _ := Open(filepath.Join(t.TempDir(), "a"))
	a, b := Proven{Kind: "TDX", Parts: map[string]string{Firmware: "1", Kernel: "1"}}, Proven{Kind: "TDX", Parts: map[string]string{Firmware: "1", Kernel: "2"}}
	if s, err := k.Machine("m", a, nil); err != nil || !s.First || s.State != Trusted {
		t.Fatal(s, err)
	}
	if s, _ := k.Machine("m", b, nil); s.State != Changed || !slices.Equal(s.Parts, []string{Kernel}) {
		t.Fatal(s)
	}
	if s, err := k.Machine("m", b, falsef("x")); err != nil || s.State != Failed {
		t.Fatal(s, err)
	}
	if _, err := k.Machine("m", b, ErrNoReport); err == nil {
		t.Fatal("no answer is no verdict")
	}
	if err := k.AcceptMachine("m", b); err != nil {
		t.Fatal(err)
	}
	if s, _ := k.Machine("m", b, nil); s.State != Trusted {
		t.Fatal(s)
	}
}

// logOf writes a firmware log.
type logOf struct {
	bytes.Buffer
	pcrs map[int][]byte
}

func le(v any) []byte { b, _ := binary.Append(nil, binary.LittleEndian, v); return b }

func utf(s string) []byte { return le(utf16.Encode([]rune(s))) }

func newLog() *logOf {
	l := &logOf{pcrs: map[int][]byte{}}
	head := slices.Concat([]byte("Spec ID Event03\x00"), le(uint32(0)), []byte{0, 2, 0, 2}, le(uint32(2)),
		le([]uint16{4, 20, 11, 32}), []byte{0})
	l.Write(slices.Concat(le([]uint32{0, 3}), make([]byte, 20), le(uint32(len(head))), head))
	return l
}

func (l *logOf) add(pcr int, typ uint32, data []byte) {
	d := sha256.Sum256(data)
	l.Write(slices.Concat(le([]uint32{uint32(pcr), typ, 2}), le(uint16(4)), make([]byte, 20), le(uint16(11)), d[:], le(uint32(len(data))), data))
	old := l.pcrs[pcr]
	if old == nil {
		old = make([]byte, 32)
	}
	n := sha256.Sum256(append(slices.Clone(old), d[:]...))
	l.pcrs[pcr] = n[:]
}

func TestLog(t *testing.T) {
	l := newLog()
	name := utf("SecureBoot")
	l.add(7, 0x80000001, slices.Concat(make([]byte, 16), le(uint64(10)), le(uint64(1)), name, []byte{1}))
	path := utf("\\EFI\\debian\\shimx64.efi\x00")
	node := slices.Concat([]byte{4, 4}, le(uint16(4+len(path))), path, []byte{0x7f, 0xff, 4, 0})
	l.add(4, 0x80000003, slices.Concat(make([]byte, 24), le(uint64(len(node))), node))
	l.add(8, 0xd, []byte("grub_cmd: set timeout=0\x00"))
	l.add(8, 0xd, []byte("kernel_cmdline: /vmlinuz quiet\x00"))
	l.add(9, 0xd, []byte("/vmlinuz\x1b[31m\x00"))
	look := func() (out []string) {
		for _, x := range explain(l.Bytes(), l.pcrs) {
			if len(x.Sum) != 12 {
				t.Errorf("%+v", x)
			}
			out = append(out, x.Part+" "+x.Text)
		}
		return out
	}
	want := []string{"keys Secure Boot: on", `loader \EFI\debian\shimx64.efi`, "kernel kernel_cmdline: /vmlinuz quiet", "kernel /vmlinuz[31m"}
	if got := look(); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	// Linux measured its command line and first file system after the log was closed.
	cmd := sha256.Sum256(utf("BOOT_IMAGE=/vmlinuz quiet"))
	initrd := sha256.Sum256([]byte("/vmlinuz\x1b[31m\x00"))
	logged := l.pcrs[9]
	l.pcrs[9] = extend(extend(logged, cmd[:]), initrd[:])
	if got := look(); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	// Entries that do not add up to the signed register are not shown.
	l.pcrs[9] = extend(logged, cmd[:31])
	if got := look(); !slices.Equal(got, want[:3]) {
		t.Fatalf("%q", got)
	}
	// Half a log is none.
	for n := range l.Len() {
		explain(l.Bytes()[:n], l.pcrs)
	}
}

func FuzzLog(f *testing.F) {
	l := newLog()
	l.add(4, 0x80000003, make([]byte, 40))
	f.Add(l.Bytes())
	f.Fuzz(func(_ *testing.T, b []byte) {
		explain(b, map[int][]byte{})
		program(b)
		say(entry{typ: 0x80000001, data: b})
	})
}
