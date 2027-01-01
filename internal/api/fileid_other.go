//go:build !unix

package api

func fileID(string) uint64 { return 0 }
