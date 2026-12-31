//go:build !linux

package engines

import (
	"errors"
	"os/exec"
)

func StartPTY(*exec.Cmd) (Terminal, error) { return nil, errors.New("terminals need Linux") }
