//go:build !linux

package ctinit

import "os"

// Main exists only in Linux containers.
func Main() { os.Exit(1) }
