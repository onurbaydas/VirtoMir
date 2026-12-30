// Package sealed keeps small secrets in a file encrypted with a key that lies next to it (both
// 0600): a copy of the file alone, in a backup or a ticket, gives nothing away. Whoever is root
// on this host can read both.
package sealed

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// File is one such file; the key is in <path>.key.
type File struct {
	path string
	seal cipher.AEAD
}

// Open reads the file into into. A missing one leaves into as it is; one that cannot be read
// is set aside, with an error that says so, and the File can still be written.
func Open(path string, into any) (*File, error) {
	f := &File{path: path}
	key, err := os.ReadFile(path + ".key")
	raw, ferr := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && errors.Is(ferr, os.ErrNotExist) {
		return f, nil // the key is made with the first secret
	}
	if err != nil {
		return f, err
	}
	if err := f.useKey(key); err != nil {
		return f, err
	}
	if errors.Is(ferr, os.ErrNotExist) {
		return f, nil
	}
	if ferr != nil {
		return f, ferr
	}
	n := f.seal.NonceSize()
	if len(raw) < n {
		return f, atomicfile.Quarantine(path, errors.New("too short"))
	}
	text, err := f.seal.Open(nil, raw[:n], raw[n:], nil)
	if err == nil {
		err = json.Unmarshal(text, into)
	}
	if err != nil {
		return f, atomicfile.Quarantine(path, err)
	}
	return f, nil
}

func (f *File) useKey(key []byte) error {
	b, err := aes.NewCipher(key)
	if err == nil {
		f.seal, err = cipher.NewGCM(b)
	}
	return err
}

// Save replaces the contents with v.
func (f *File) Save(v any) error {
	if f.seal == nil {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		if err := atomicfile.Write(f.path+".key", key, 0o600); err != nil {
			return err
		}
		if err := f.useKey(key); err != nil {
			return err
		}
	}
	text, err := json.Marshal(v)
	if err != nil {
		return err
	}
	nonce := make([]byte, f.seal.NonceSize())
	_, _ = rand.Read(nonce)
	return atomicfile.Write(f.path, f.seal.Seal(nonce, nonce, text, nil), 0o600)
}
