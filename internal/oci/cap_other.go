//go:build !linux

package oci

import "os"

func setCapability(*os.File, []byte, int) error { return nil }
