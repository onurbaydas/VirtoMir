package nvmet

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/onurbaydas/virtomir/internal/storageeff"
)

func export(path, addr string) Export {
	return Export{ID: uuid.NewString(), Name: "data", Pool: "p", Volume: "v", Path: path, SizeBytes: 64 << 20, Address: addr, Port: 4420,
		Guests: []Guest{{NQN: "nqn.2014-08.org.nvmexpress:uuid:" + uuid.NewString(), Secret: NewSecret()}}}
}

func TestCheck(t *testing.T) {
	if e := export("/a", "10.0.0.1"); e.Check() != nil {
		t.Fatal(e.Check())
	}
	for what, change := range map[string]func(*Export){
		"every network": func(e *Export) { e.Address = "0.0.0.0" },
		"no address":    func(e *Export) { e.Address = "host" },
		"a path":        func(e *Export) { e.Path = "pool/image" },
		"nobody":        func(e *Export) { e.Guests = nil },
		"twice":         func(e *Export) { e.Guests = append(e.Guests, e.Guests[0]) },
		"a way out":     func(e *Export) { e.Guests[0].NQN = "nqn.2014-08.org:../../x" },
		"no secret":     func(e *Export) { e.Guests[0].Secret = "" },
		"half a secret": func(e *Export) { e.Guests[0].Secret = e.Guests[0].Secret[:20] + "AAAA" + e.Guests[0].Secret[24:] },
		"a name":        func(e *Export) { e.Name = "../x" },
	} {
		e := export("/a", "10.0.0.1")
		change(&e)
		if err := e.Check(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestNothingIsKeptOfWhatFailed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.json")
	k, err := Open(file, &Kernel{Root: filepath.Join(t.TempDir(), "nowhere")})
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Add(export(file, "10.0.0.1")); err == nil {
		t.Fatal("offered without a kernel")
	}
	if len(k.List()) != 0 || len(k.Users()) != 0 {
		t.Fatal(k.List())
	}
	if k, err = Open(file, nil); err != nil || len(k.List()) != 0 {
		t.Fatal(k, err)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
}

// TestLive offers a file with this computer's kernel, connects to it and takes it away again.
// It needs root and an address of this computer: VIRTOMIR_LIVE_NVMET=10.0.2.15. Use a machine
// that may break.
func TestLive(t *testing.T) {
	addr := os.Getenv("VIRTOMIR_LIVE_NVMET")
	if addr == "" {
		t.Skip("set VIRTOMIR_LIVE_NVMET")
	}
	run := storageeff.Exec{}
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.raw")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 64<<20); err != nil {
		t.Fatal(err)
	}
	kernel := &Kernel{Root: Root, Prepare: func() error {
		_, err := run.Run(t.Context(), "modprobe", "-a", "nvmet", "nvmet-tcp")
		return err
	}}
	file := filepath.Join(dir, "exports.json")
	k, err := Open(file, kernel)
	if err != nil {
		t.Fatal(err)
	}
	me, _, err := storageeff.Identity()
	if err != nil {
		t.Fatal(err)
	}
	e := export(path, addr)
	good := e.Guests[0].Secret
	e.Guests[0].NQN = me
	if err := k.Add(e); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Remove(e.ID) })
	if !k.Live(e) {
		t.Fatal("not live")
	}
	if st, err := os.Stat(filepath.Join(Root, "hosts", me, "dhchap_key")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("everybody here can read the secret: %v %v", st.Mode(), err)
	}
	store, _ := storageeff.Open("")
	target := storageeff.Target{Portal: addr, NQN: e.NQN(), Secret: NewSecret()}
	if err := storageeff.Connect(t.Context(), run, store, target); err == nil {
		t.Fatal("a wrong secret was good enough")
	} else {
		t.Log("wrong secret:", err)
	}
	target.Secret = good
	if err := storageeff.Connect(t.Context(), run, store, target); err != nil {
		t.Fatal(err)
	}
	var dev string
	for range 50 {
		found, _ := filepath.Glob("/dev/disk/by-id/nvme-uuid." + e.ID)
		if len(found) > 0 {
			dev = found[0]
			break
		}
		_, _ = run.Run(t.Context(), "sleep", "0.1")
	}
	if dev == "" {
		t.Fatal("no disk appeared")
	}
	if out, err := run.Run(t.Context(), "sh", "-c", "echo hello | dd of="+dev+" oflag=direct conv=sync bs=4096 2>&1"); err != nil {
		t.Fatal(string(out), err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(raw), "hello") {
		t.Fatal("what was written did not arrive")
	}

	// The kernel forgets (as after a restart), the file does not.
	if err := kernel.Withdraw(e); err != nil {
		t.Fatal(err)
	}
	if k.Live(e) {
		t.Fatal("still live")
	}
	if k, err = Open(file, kernel); err != nil {
		t.Fatal(err)
	}
	if errs := k.Restore(); len(errs) > 0 || !k.Live(e) {
		t.Fatal(errs)
	}
	if errs := k.Restore(); len(errs) > 0 { // and once more changes nothing
		t.Fatal(errs)
	}
	// The connection finds the disk again by itself.
	back := false
	for range 200 {
		if out, err := run.Run(t.Context(), "timeout", "2", "dd", "if="+dev, "bs=4096", "count=1", "iflag=direct"); err == nil && strings.HasPrefix(string(out), "hello") {
			back = true
			break
		}
		_, _ = run.Run(t.Context(), "sleep", "0.1")
	}
	if !back {
		t.Error("the connection did not come back")
	}
	states, _ := filepath.Glob("/sys/class/nvme/nvme*/delete_controller")
	for _, s := range states {
		if nqn, _ := os.ReadFile(filepath.Join(filepath.Dir(s), "subsysnqn")); strings.TrimSpace(string(nqn)) == e.NQN() {
			_ = os.WriteFile(s, []byte("1"), 0)
		}
	}
	if err := k.Remove(e.ID); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"hosts", "subsystems", "ports"} {
		if left := kernel.names(what); len(left) > 0 {
			t.Errorf("left in %s: %v", what, left)
		}
	}
}
