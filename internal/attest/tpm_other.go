//go:build !linux

package attest

import (
	"os"

	"github.com/google/go-tpm/tpm2/transport"
)

// ThisHost has no chip: the daemon runs on Linux only.
func ThisHost() *Prover {
	return &Prover{Open: func() (transport.TPMCloser, error) { return nil, os.ErrNotExist }}
}
