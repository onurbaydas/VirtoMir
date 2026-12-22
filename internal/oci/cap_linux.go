package oci

import (
	"encoding/binary"
	"os"

	"golang.org/x/sys/unix"
)

// setCapability gives a file its capabilities for the root user of a user namespace: a
// version 2 attribute counts only for the host's root, version 3 names the namespace's.
func setCapability(f *os.File, v []byte, shift int) error {
	if len(v) == 20 && shift > 0 {
		magic := binary.LittleEndian.Uint32(v)
		v3 := make([]byte, 24)
		copy(v3, v)
		binary.LittleEndian.PutUint32(v3, magic&0x00ffffff|0x03000000)
		binary.LittleEndian.PutUint32(v3[20:], uint32(shift))
		v = v3
	}
	return unix.Fsetxattr(int(f.Fd()), "security.capability", v, 0)
}
