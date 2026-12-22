package offsite

// Copies nobody can delete (#85): on S3 storage with Object Lock everything a copy needs is
// locked for a number of days after each copy. What older copies share with it is locked
// again too, which the bucket's own default retention would not do.

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/s3"
)

// s3Place is the bucket and prefix of a repository on S3.
func s3Place(c Config) (cl *s3.Client, bucket, prefix string, err error) {
	rest, ok := strings.CutPrefix(c.Repository, "s3:")
	if ok && !strings.Contains(rest, "://") {
		rest = "https://" + rest
	}
	u, perr := url.Parse(rest)
	if !ok || perr != nil || u.Host == "" || c.Tool == "rclone" || c.Tool == "borg" || c.Tool == "pbs" {
		return nil, "", "", invalidf("Locking copies needs a restic or Kopia repository on S3 storage (s3:https://…).")
	}
	bucket, prefix, _ = strings.Cut(strings.Trim(u.Path, "/"), "/")
	if bucket == "" {
		return nil, "", "", invalidf("The repository names no bucket.")
	}
	if prefix != "" {
		prefix += "/"
	}
	return &s3.Client{Endpoint: u.Scheme + "://" + u.Host, Region: c.Env["AWS_DEFAULT_REGION"], AccessKey: c.Env["AWS_ACCESS_KEY_ID"],
		SecretKey: c.Env["AWS_SECRET_ACCESS_KEY"], Token: c.Env["AWS_SESSION_TOKEN"]}, bucket, prefix, nil
}

func (s *Store) checkLock(ctx context.Context, c Config) (string, error) {
	cl, bucket, _, err := s3Place(c)
	if err != nil {
		return "", err
	}
	on, err := cl.LockEnabled(ctx, bucket)
	if err != nil {
		return "", err
	}
	if !on {
		return "", refusedf("Bucket %s has no Object Lock; it is chosen when a bucket is created. Copies would not be locked.", bucket)
	}
	return "Object Lock is on: new copies are locked.", nil
}

func (s *Store) lock(ctx context.Context, c Config, id string) error {
	cl, bucket, prefix, err := s3Place(c)
	if err != nil {
		return err
	}
	until := time.Now().Add(time.Duration(c.ImmutabilityDays) * 24 * time.Hour)
	_, err = cl.Lock(ctx, bucket, prefix, until, !c.Governance, func(key string) bool {
		// restic's short-lived lock files must stay removable.
		return strings.HasPrefix(strings.TrimPrefix(key, prefix), "locks/")
	})
	if err != nil {
		return err
	}
	locks := s.locks()
	for k, t := range locks {
		if t.Before(time.Now()) {
			delete(locks, k)
		}
	}
	locks[lockKey(c, id)] = until.UTC().Truncate(time.Second)
	b, err := json.Marshal(locks)
	if err != nil {
		return err
	}
	return atomicfile.Write(s.lockFile(), b, 0o600)
}

func (s *Store) lockFile() string { return filepath.Join(filepath.Dir(s.path), "offsite-locks.json") }

// locks remembers until when each copy is locked, for the list.
func (s *Store) locks() map[string]time.Time {
	m := map[string]time.Time{}
	if b, err := os.ReadFile(s.lockFile()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func lockKey(c Config, id string) string { return maskRepository(c.Repository) + " " + id }
