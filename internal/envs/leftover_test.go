package envs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestEndLeftover(t *testing.T) {
	proc := t.TempDir()
	start := func(cmdline string) chan error {
		c := exec.Command("sleep", "30")
		if err := c.Start(); err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { _ = c.Process.Kill() })
		d := filepath.Join(proc, strconv.Itoa(c.Process.Pid))
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "cmdline"), []byte(cmdline), 0o644); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- c.Wait() }()
		return done
	}
	ours := start("dnsmasq\x00--conf-file=/s/envs/0badcafe.conf\x00")
	other := start("/usr/sbin/dnsmasq\x00--conf-file=/var/lib/libvirt/dnsmasq/default.conf\x00")
	endLeftover(proc, "/s/envs/0badcafe.conf")
	select {
	case <-ours:
	case <-time.After(5 * time.Second):
		t.Error("the leftover still runs")
	}
	select {
	case <-other:
		t.Error("another dnsmasq was ended")
	case <-time.After(100 * time.Millisecond):
	}
}
