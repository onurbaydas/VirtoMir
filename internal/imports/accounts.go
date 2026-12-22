package imports

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// SecretMask is what the API shows instead of a stored secret; sending it back keeps it.
const SecretMask = "••••••••"

// Accounts are the cloud accounts saved on this host. The file is encrypted with a key that
// lies next to it (both 0600): a copy of the file alone, in a backup or a ticket, gives
// nothing away. Whoever is root on this host can read both.
type Accounts struct {
	path string
	seal cipher.AEAD
	mu   sync.Mutex
	list []Cloud
}

// OpenAccounts reads path; a missing file is an empty list.
func OpenAccounts(path string) (*Accounts, error) {
	a := &Accounts{path: path}
	key, err := os.ReadFile(path + ".key")
	raw, ferr := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && errors.Is(ferr, os.ErrNotExist) {
		return a, nil // the key is made with the first account
	}
	if err != nil {
		return a, err
	}
	if err := a.useKey(key); err != nil {
		return a, err
	}
	if errors.Is(ferr, os.ErrNotExist) {
		return a, nil
	}
	if ferr != nil {
		return a, ferr
	}
	n := a.seal.NonceSize()
	if len(raw) < n {
		return a, atomicfile.Quarantine(path, errors.New("too short"))
	}
	text, err := a.seal.Open(nil, raw[:n], raw[n:], nil)
	if err == nil {
		err = json.Unmarshal(text, &a.list)
	}
	if err != nil {
		a.list = nil
		return a, atomicfile.Quarantine(path, err)
	}
	return a, nil
}

func (a *Accounts) useKey(key []byte) error {
	b, err := aes.NewCipher(key)
	if err == nil {
		a.seal, err = cipher.NewGCM(b)
	}
	return err
}

// List returns the accounts without their secrets.
func (a *Accounts) List() []Cloud {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := append([]Cloud{}, a.list...)
	for i := range out {
		out[i].Secret = SecretMask
	}
	return out
}

// Get returns one with its secret.
func (a *Accounts) Get(name string) (Cloud, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := slices.IndexFunc(a.list, func(c Cloud) bool { return c.Name == name })
	if i < 0 {
		return Cloud{}, false
	}
	return a.list[i], true
}

var accountName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,62}$`)

// Complete checks an account and puts the stored secret in where SecretMask stands.
func (a *Accounts) Complete(c Cloud) (Cloud, error) {
	for _, p := range []*string{&c.Name, &c.Region, &c.ID, &c.Tenant, &c.Project, &c.Group, &c.Bucket, &c.Fingerprint} {
		*p = strings.TrimSpace(*p)
	}
	if !accountName.MatchString(c.Name) {
		return c, invalidf("Give the account a short name (letters, digits, spaces, . _ -).")
	}
	if c.Secret == SecretMask {
		old, ok := a.Get(c.Name)
		if !ok || old.Kind != c.Kind || old.ID != c.ID || old.Tenant != c.Tenant {
			return c, invalidf("Enter the secret again: the account changed.")
		}
		c.Secret = old.Secret
	}
	return c, c.Check()
}

// Put adds or replaces a completed account.
func (a *Accounts) Put(c Cloud) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(a.list), func(o Cloud) bool { return o.Name == c.Name })
	next = append(next, c)
	slices.SortFunc(next, func(a, b Cloud) int { return strings.Compare(a.Name, b.Name) })
	return a.save(next)
}

// Delete forgets one; false when there is none by that name.
func (a *Accounts) Delete(name string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(a.list), func(o Cloud) bool { return o.Name == name })
	if len(next) == len(a.list) {
		return false, nil
	}
	return true, a.save(next)
}

func (a *Accounts) save(next []Cloud) error {
	if a.seal == nil {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		if err := atomicfile.Write(a.path+".key", key, 0o600); err != nil {
			return err
		}
		if err := a.useKey(key); err != nil {
			return err
		}
	}
	text, err := json.Marshal(next)
	if err != nil {
		return err
	}
	nonce := make([]byte, a.seal.NonceSize())
	_, _ = rand.Read(nonce)
	if err := atomicfile.Write(a.path, a.seal.Seal(nonce, nonce, text, nil), 0o600); err != nil {
		return err
	}
	a.list = next
	return nil
}
