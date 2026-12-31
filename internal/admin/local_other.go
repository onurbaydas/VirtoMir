//go:build !linux

package admin

import (
	"context"
	"errors"
	"io"
)

func sandboxed() bool { return false }

func unitArgv(argv []string, _ ...string) []string { return argv }

func streamUnit(context.Context, Cmd, io.Writer, io.Writer) (int, error) {
	return 0, errors.New("only on Linux")
}
