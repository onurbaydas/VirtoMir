package imports

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Unpack writes the machine folders of a zip or tar (plain, gzip or zstd) into dir. Only plain
// files and folders are taken. room is asked now and then whether to go on.
func Unpack(r io.Reader, dir string, room func() error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	u := &unpacker{root: root, room: room}
	b := bufio.NewReaderSize(r, 1<<20)
	head, _ := b.Peek(262)
	switch {
	case len(head) > 4 && string(head[:4]) == "PK\x03\x04":
		return u.zip(b)
	case len(head) > 2 && head[0] == 0x1f && head[1] == 0x8b:
		z, err := gzip.NewReader(b)
		if err != nil {
			return invalidf("The file is damaged: %v", err)
		}
		return u.tar(z)
	case len(head) > 4 && string(head[:4]) == "\x28\xb5\x2f\xfd":
		z, err := zstd.NewReader(b)
		if err != nil {
			return invalidf("The file is damaged: %v", err)
		}
		defer z.Close()
		return u.tar(z)
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		return u.tar(b)
	}
	return invalidf("The file is not a zip or tar archive. Pack the machine's folder as a zip (on a Mac: Compress).")
}

type unpacker struct {
	root  *os.Root
	room  func() error
	files int
}

// file writes one entry; empty blocks become holes.
func (u *unpacker) file(name string, r io.Reader) error {
	name = path.Clean(strings.ReplaceAll(name, `\`, "/"))
	if !filepath.IsLocal(name) {
		return invalidf("The archive holds a file outside its own folder (%s).", name)
	}
	if first, _, _ := strings.Cut(name, "/"); first == "__MACOSX" || path.Base(name) == ".DS_Store" {
		return nil
	}
	if u.files++; u.files > 100000 {
		return invalidf("The archive holds too many files.")
	}
	if d := path.Dir(name); d != "." {
		if err := u.root.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	f, err := u.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for at := int64(0); ; {
		n := 0
		var err error
		for n < len(buf) && err == nil { // not ReadFull: it says the same of a short end and a cut one
			var k int
			k, err = r.Read(buf[n:])
			n += k
		}
		if n > 0 && !allZero(buf[:n]) {
			if _, err := f.WriteAt(buf[:n], at); err != nil {
				return err
			}
		}
		at += int64(n)
		if errors.Is(err, io.EOF) {
			return f.Truncate(at)
		}
		if err != nil {
			return invalidf("The upload broke off or is damaged: %v", err)
		}
		if at%(256<<20) == 0 {
			if err := u.room(); err != nil {
				return err
			}
		}
	}
}

func (u *unpacker) tar(r io.Reader) error {
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return invalidf("The upload broke off or is damaged: %v", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := u.file(h.Name, t); err != nil {
			return err
		}
	}
}

// zip needs the whole file first: what it holds is listed at its end.
func (u *unpacker) zip(r io.Reader) error {
	const spool = ".upload.zip"
	if err := u.file(spool, r); err != nil {
		return err
	}
	defer u.root.Remove(spool) //nolint:errcheck // the folder goes too
	f, err := u.root.Open(spool)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	z, err := zip.NewReader(f, st.Size())
	if err != nil {
		return invalidf("The upload broke off or is damaged: %v", err)
	}
	for _, e := range z.File {
		if !e.Mode().IsRegular() {
			continue
		}
		c, err := e.Open()
		if err != nil {
			return invalidf("%s in the archive cannot be read: %v", e.Name, err)
		}
		err = u.file(e.Name, c)
		_ = c.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
