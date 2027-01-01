package envs

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

type rawConn = syscall.RawConn

const netnsDir = "/run/netns"

// inNetns runs f on a thread inside the named namespace. Sockets f opens stay there for as
// long as they live; f must not start goroutines that open more.
func inNetns(name string, f func() error) error {
	return inNetnsFile(filepath.Join(netnsDir, name), f)
}

func inNetnsFile(path string, f func() error) error {
	target, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("the copy's network is not up: %w", err)
	}
	defer target.Close()
	done := make(chan error, 1)
	go func() {
		// Never unlocked: Go ends the thread with this goroutine, so none is left behind in
		// the wrong network.
		runtime.LockOSThread()
		if err := unix.Setns(int(target.Fd()), unix.CLONE_NEWNET); err != nil {
			done <- fmt.Errorf("enter the copy's network: %w", err)
			return
		}
		done <- f()
	}()
	return <-done
}
