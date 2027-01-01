package diskkeys

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	recoveryFormat = "virtomir-disk-keys-1"
	recoveryRounds = 600_000
	// MinPassword is the least a recovery file is protected with.
	MinPassword = 12
)

// Recovery is a recovery file: keys encrypted with a password (PBKDF2-SHA256, AES-256-GCM).
type Recovery struct {
	Format string    `json:"format"`
	Made   time.Time `json:"made"`
	Note   string    `json:"note"`
	Rounds int       `json:"rounds"`
	Salt   []byte    `json:"salt"`
	Nonce  []byte    `json:"nonce"`
	Data   []byte    `json:"data"`
}

// RecoveredKey is one key in it.
type RecoveredKey struct {
	ID          string `json:"id"`
	Use         string `json:"use"`
	Machine     string `json:"machine"`
	MachineName string `json:"machineName"`
	Target      string `json:"target"`
	// Passphrases of the LUKS header, the newest first.
	Passphrases []string `json:"passphrases"`
}

func recoverySeal(password string, salt []byte, rounds int) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Export writes the keys (all of them without ids) into a recovery file. One that cannot be
// read makes it fail: a file that silently lacks a key is worse than none.
func (s *Store) Export(ctx context.Context, password string, ids []string) (Recovery, error) {
	if len(password) < MinPassword {
		return Recovery{}, invalidf("the password of the recovery file needs at least %d characters", MinPassword)
	}
	var list []RecoveredKey
	var done []string
	for _, k := range s.Bundle().Keys {
		if k.State == Destroyed || len(ids) > 0 && !slices.Contains(ids, k.ID) {
			continue
		}
		rk := RecoveredKey{ID: k.ID, Use: k.Use, Machine: k.Machine, MachineName: k.MachineName, Target: k.Target}
		all := append([]Material{k.Now}, k.Old...)
		if k.Next != nil {
			all = append(all, *k.Next)
		}
		for _, m := range all {
			b, err := s.read(ctx, m)
			if err != nil {
				return Recovery{}, err
			}
			rk.Passphrases = append(rk.Passphrases, string(b))
		}
		list, done = append(list, rk), append(done, k.ID)
	}
	if len(list) == 0 {
		return Recovery{}, invalidf("there are no keys to export")
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return Recovery{}, err
	}
	r := Recovery{Format: recoveryFormat, Made: s.now(), Rounds: recoveryRounds, Salt: make([]byte, 16),
		Note: "Keys of encrypted machine disks. Keep this file and its password apart from the disks and the backups."}
	_, _ = rand.Read(r.Salt)
	seal, err := recoverySeal(password, r.Salt, r.Rounds)
	if err != nil {
		return Recovery{}, err
	}
	r.Nonce = make([]byte, seal.NonceSize())
	_, _ = rand.Read(r.Nonce)
	r.Data = seal.Seal(nil, r.Nonce, raw, []byte(recoveryFormat))
	for _, id := range done {
		if err := s.update(id, func(k *Key) error { k.Exported = r.Made; return nil }); err != nil {
			return Recovery{}, err
		}
	}
	return r, nil
}

// Read opens a recovery file.
func (r Recovery) Read(password string) ([]RecoveredKey, error) {
	if r.Format != recoveryFormat || r.Rounds < 100_000 || r.Rounds > 10_000_000 || len(r.Salt) < 16 {
		return nil, invalidf("this is not a recovery file of disk keys")
	}
	seal, err := recoverySeal(password, r.Salt, r.Rounds)
	if err != nil {
		return nil, err
	}
	if len(r.Nonce) != seal.NonceSize() {
		return nil, invalidf("this is not a recovery file of disk keys")
	}
	raw, err := seal.Open(nil, r.Nonce, r.Data, []byte(recoveryFormat))
	if err != nil {
		return nil, invalidf("the password is wrong, or the file is damaged")
	}
	var out []RecoveredKey
	return out, json.Unmarshal(raw, &out)
}

// Import takes keys this host does not have, or no longer has, from a recovery file and keeps
// them in service. It answers how many it took.
func (s *Store) Import(ctx context.Context, r Recovery, password, service string) (int, error) {
	list, err := r.Read(password)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, rk := range list {
		id := strings.ToLower(rk.ID)
		if !idRE.MatchString(id) || len(rk.Passphrases) == 0 {
			return n, invalidf("the recovery file has an entry that is no key")
		}
		old, err := s.key(id)
		if err == nil && old.State != Destroyed {
			continue
		}
		var all []Material
		for _, p := range rk.Passphrases {
			m, err := s.put(ctx, service, id, []byte(p))
			if err != nil {
				return n, err
			}
			all = append(all, m)
		}
		now := s.now()
		k := Key{ID: id, Use: rk.Use, Machine: rk.Machine, MachineName: rk.MachineName, Target: rk.Target, State: Active, Created: now, Changed: now, Exported: r.Made,
			Version: old.Version + 1, Now: all[0], Old: all[1:]}
		if err := s.change(func(d *file) error { d.Keys[id] = k; return nil }); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
