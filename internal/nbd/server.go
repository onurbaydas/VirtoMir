package nbd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Serve exports one image on a UNIX socket with qemu-nbd until stop is called. Only root can
// reach the socket. writable exports take writes; the caller has checked the image.
func Serve(ctx context.Context, path, format string, writable bool) (socket string, stop func() error, err error) {
	dir, err := os.MkdirTemp("", "virtomir-nbd-") // mode 0700
	if err != nil {
		return "", nil, err
	}
	socket = filepath.Join(dir, "s")
	args := []string{"--persistent", "--shared=4", "-f", format, "-k", socket, "-x", "disk"}
	if writable {
		args = append(args, "--discard=unmap")
	} else {
		args = append(args, "--read-only", "--allocation-depth")
	}
	cmd := exec.Command("qemu-nbd", append(args, "--", path)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop = func() error {
		defer os.RemoveAll(dir)
		_ = cmd.Process.Signal(syscall.SIGTERM) // flushes and closes the image
		select {
		case err := <-done:
			if err != nil && stderr.Len() > 0 {
				return fmt.Errorf("qemu-nbd: %s", strings.TrimSpace(stderr.String()))
			}
			return nil
		case <-time.After(2 * time.Minute):
			_ = cmd.Process.Kill()
			return errors.New("qemu-nbd did not finish writing the image")
		}
	}
	for t := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if c, err := net.Dial("unix", socket); err == nil {
			_ = c.Close()
			return socket, stop, nil
		}
		select {
		case <-done:
			_ = os.RemoveAll(dir)
			return "", nil, fmt.Errorf("open %s: %s", path, strings.TrimSpace(strings.TrimPrefix(stderr.String(), "qemu-nbd: ")))
		default:
		}
		if ctx.Err() != nil || time.Since(t) > 20*time.Second {
			_ = stop()
			return "", nil, errors.Join(fmt.Errorf("open %s: qemu-nbd did not answer", path), ctx.Err())
		}
	}
}
