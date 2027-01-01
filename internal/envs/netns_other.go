//go:build !linux

package envs

import (
	"errors"
	"syscall"
)

type rawConn = syscall.RawConn

func inNetns(string, func() error) error { return errors.ErrUnsupported }
