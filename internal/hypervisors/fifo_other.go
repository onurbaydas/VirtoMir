//go:build !unix

package hypervisors

import (
	"errors"
	"os"
)

func mkfifo(string) error { return errors.ErrUnsupported }

func openFIFO(string) (*os.File, error) { return nil, errors.ErrUnsupported }
