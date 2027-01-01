//go:build !linux

package flows

import (
	"context"
	"errors"
	"syscall"
)

func netlinkError(code int32) error { return syscall.Errno(code) }

func dumpNetlink(context.Context) ([]Conn, error) {
	return nil, errors.New("the connection table is read on Linux only")
}
