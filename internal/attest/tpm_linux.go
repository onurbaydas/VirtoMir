package attest

import (
	"github.com/google/go-tpm/tpm2/transport"
	"github.com/google/go-tpm/tpm2/transport/linuxtpm"
)

// ThisHost is the chip of this computer, through the kernel's resource manager.
func ThisHost() *Prover {
	return &Prover{
		Open:    func() (transport.TPMCloser, error) { return linuxtpm.Open("/dev/tpmrm0") },
		LogFile: "/sys/kernel/security/tpm0/binary_bios_measurements",
	}
}
