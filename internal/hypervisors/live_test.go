package hypervisors

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLive takes one machine through its whole life on the real hypervisors of this host:
//
//	VIRTOMIR_HYPERVISORS=incus,qemu go test -run TestLive -v ./internal/hypervisors
//
// "qemu" exercises the libvirt code that Cloud Hypervisor, Xen and bhyve share. It makes and
// removes a machine called virtomir-test; everything else is left alone. The first image of the
// hypervisor's list is used (with Incus: one that is already there).
func TestLive(t *testing.T) {
	ids := os.Getenv("VIRTOMIR_HYPERVISORS")
	if ids == "" {
		t.Skip("set VIRTOMIR_HYPERVISORS to test the hypervisors of this host")
	}
	log := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	if d := os.Getenv("VIRTOMIR_STATE_DIR"); d != "" {
		dir = d
	}
	m, err := Open(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range strings.Split(ids, ",") {
		t.Run(id, func(t *testing.T) {
			var h Hypervisor = newLibvirt("qemu", "qemu", "", m.sys, log)
			if id != "qemu" {
				if h, err = m.Get(id); err != nil {
					t.Fatal(err)
				}
			}
			live(t, h)
		})
	}
}

func live(t *testing.T, h Hypervisor) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	info := h.Info(ctx)
	if info.State != "running" || info.Version == "" {
		t.Fatalf("info = %+v", info)
	}
	o, err := h.Options(ctx)
	must("options", err)
	first := func(cs []Choice) string {
		if len(cs) == 0 {
			return ""
		}
		return cs[0].Value
	}
	const name = "virtomir-test"
	id, err := h.Create(ctx, Spec{Name: name, Type: first(o.Types), Image: first(o.Images), Kernel: first(o.Kernels), VCPUs: 1, MemoryMiB: 256,
		Network: first(o.Networks), Storage: first(o.Storages), Group: first(o.Groups), Start: true}, func(s string) { t.Log(s) })
	if id != "" {
		defer func() {
			c := context.Background()
			_ = h.Action(c, id, "poweroff")
			_ = h.Delete(c, id)
		}()
	}
	must("create", err)
	state := func(want string) Detail {
		t.Helper()
		var d Detail
		for range 100 {
			d, err = h.Machine(ctx, id)
			must("machine", err)
			if d.State == want {
				return d
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("state = %s, want %s", d.State, want)
		return d
	}
	d := state("running")
	if d.VCPUs != 1 || d.MemoryMiB != 256 || len(d.Disks) == 0 || len(d.NICs) == 0 || d.Definition == "" {
		t.Errorf("detail = %+v", d)
	}
	list, err := h.Machines(ctx)
	must("list", err)
	if !slices.ContainsFunc(list, func(m Machine) bool { return m.ID == id }) {
		t.Errorf("%s is not in the list %+v", id, list)
	}
	if h.Delete(ctx, id) == nil {
		t.Error("a running machine was deleted")
	}

	if d.Console {
		term, err := h.Console(ctx, id)
		must("console", err)
		must("resize", term.Resize(100, 30))
		_, err = term.Write([]byte("echo $((40+2))x; stty size\n"))
		must("type", err)
		if d.Type == "container" {
			got := make(chan string, 1)
			go func() {
				var all strings.Builder
				b := make([]byte, 4096)
				for !strings.Contains(all.String(), "42x") || !strings.Contains(all.String(), "30 100") {
					n, err := term.Read(b)
					all.Write(b[:n])
					if err != nil {
						break
					}
				}
				got <- all.String()
			}()
			select {
			case s := <-got:
				if !strings.Contains(s, "42x") || !strings.Contains(s, "30 100") {
					t.Errorf("console said %q", s)
				}
			case <-time.After(10 * time.Second):
				t.Error("the console stays silent")
			}
		}
		must("close", term.Close())
		done := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, term); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("a closed console still blocks")
		}
	}

	if slices.Contains(d.Actions, "pause") {
		must("pause", h.Action(ctx, id, "pause"))
		state("paused")
		must("resume", h.Action(ctx, id, "resume"))
		state("running")
	}
	must("power off", h.Action(ctx, id, "poweroff"))
	state("stopped")
	if d.CanSnapshot {
		must("snapshot", h.Snapshot(ctx, id, "take", "before"))
		if d, _ = h.Machine(ctx, id); len(d.Snapshots) != 1 || d.Snapshots[0].Name != "before" {
			t.Errorf("snapshots = %+v", d.Snapshots)
		}
		must("restore", h.Snapshot(ctx, id, "restore", "before"))
		must("delete the snapshot", h.Snapshot(ctx, id, "delete", "before"))
	}
	must("start", h.Action(ctx, id, "start"))
	state("running")
	must("power off", h.Action(ctx, id, "poweroff"))
	state("stopped")
	must("delete", h.Delete(ctx, id))
	if _, err := h.Machine(ctx, id); err == nil {
		t.Error("it is still there")
	}
}
