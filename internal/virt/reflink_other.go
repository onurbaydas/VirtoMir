//go:build !linux

package virt

import "errors"

func reflink(string, string) error { return errors.ErrUnsupported }
func fsKind(string) string         { return "" }

// FileSystem names the file system a path is on.
func FileSystem(string) string { return "" }
