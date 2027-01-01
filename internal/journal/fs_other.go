//go:build !linux

package journal

import "os"

func punch(f *os.File, off, n int64) error { return writeZeros(f, off, n) }

func dataRuns(_ *os.File, size int64) ([]Extent, error) { return []Extent{{0, size}}, nil }

func freeBytes(string) (int64, bool) { return 0, false }

func sameDevice(string, string) bool { return false }

func usedBytes(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}
