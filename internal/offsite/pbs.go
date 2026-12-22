package offsite

// Proxmox Backup Server, through proxmox-backup-client. A copy is a snapshot vm/<UUID>/<time>
// with the backup folder as virtomir.pxar (deduplicated in chunks cut by content, so only
// what changed is sent) and the definition as a blob; its label is the snapshot's comment.
// With an encryption key, which is made here and never leaves this host by itself, the
// server cannot read the copies.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	namespaceRE   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*(/[A-Za-z0-9_][A-Za-z0-9_-]*){0,6}$`)
	fingerprintRE = regexp.MustCompile(`^[0-9a-fA-F]{2}(:?[0-9a-fA-F]{2}){31}$`)
)

var pbsEngine = engine{
	prog:       "proxmox-backup-client",
	repository: regexp.MustCompile(`^[^@\s!:/]+@[a-z0-9_-]+(![A-Za-z0-9_-]+)?@[A-Za-z0-9.\[\]:-]+:[A-Za-z0-9_][A-Za-z0-9._-]*$`),
	example:    "A Proxmox Backup Server is given as user@realm!token@host:datastore, for example backup@pbs!virtomir@pbs.example.com:store1.",
	snapshotID: regexp.MustCompile(`^vm/[0-9a-fA-F-]{36}/[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`),
	check:      pbsCheck, list: pbsList, upload: pbsUpload, forget: pbsForget, restore: pbsRestore,
}

func (s *Store) keyFile() string { return filepath.Join(filepath.Dir(s.path), "pbs-key.json") }

// Key is the encryption key for a safe place: without it the copies cannot be read.
func (s *Store) Key() ([]byte, error) {
	b, err := os.ReadFile(s.keyFile())
	if os.IsNotExist(err) {
		return nil, refusedf("There is no encryption key yet; it is made when the target is created.")
	}
	return b, err
}

func (s *Store) pbs(ctx context.Context, dir string, onLine func(string), args ...string) ([]byte, error) {
	c := s.current()
	env := []string{"PBS_REPOSITORY=" + c.Repository, "PBS_PASSWORD=" + c.Password, "XDG_CACHE_HOME=" + s.cacheDir}
	if c.Fingerprint != "" {
		env = append(env, "PBS_FINGERPRINT="+colons(c.Fingerprint))
	}
	if c.Namespace != "" {
		args = append(args, "--ns", c.Namespace)
	}
	return s.run(ctx, Cmd{Args: args, Env: env, Dir: dir, OnLine: onLine})
}

// colons is the way Proxmox writes a fingerprint.
func colons(fp string) string {
	fp = strings.ToLower(strings.ReplaceAll(fp, ":", ""))
	var b strings.Builder
	for i := 0; i < len(fp); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(fp[i:min(i+2, len(fp))])
	}
	return b.String()
}

func pbsCheck(ctx context.Context, s *Store, init bool) (string, error) {
	if _, err := s.pbs(ctx, "", nil, "snapshot", "list", "--output-format", "json"); err != nil {
		switch msg := err.Error(); {
		case strings.Contains(msg, "certificate validation failed") || strings.Contains(msg, "fingerprint"):
			return "", refusedf("The server's certificate is not trusted: copy the fingerprint from its dashboard (Show Fingerprint).")
		case strings.Contains(msg, "authentication failed") || strings.Contains(msg, "permission check failed"):
			return "", refusedf("The server refuses the token: it needs the role DatastoreBackup on the datastore.")
		}
		return "", err
	}
	_, missing := os.Stat(s.keyFile())
	switch {
	case missing == nil:
		return "The datastore is reachable. Copies are encrypted with this host's key.", nil
	case init:
		if _, err := s.run(ctx, Cmd{Args: []string{"key", "create", s.keyFile(), "--kdf", "none"}}); err != nil {
			return "", err
		}
		if err := os.Chmod(s.keyFile(), 0o600); err != nil {
			return "", err
		}
		return "The datastore is reachable and an encryption key was made. Download the key and keep it somewhere else too.", nil
	}
	return "The datastore is reachable. Copies are not encrypted; \"Create repository\" makes a key.", nil
}

func pbsList(ctx context.Context, s *Store) ([]Snapshot, error) {
	out, err := s.pbs(ctx, "", nil, "snapshot", "list", "--output-format", "json")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Type         string `json:"backup-type"`
		ID           string `json:"backup-id"`
		Time         int64  `json:"backup-time"`
		Comment      string `json:"comment"`
		Size         uint64 `json:"size"`
		Verification struct {
			State string `json:"state"`
		} `json:"verification"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("proxmox-backup-client snapshot list: %w", err)
	}
	var list []Snapshot
	for _, r := range raw {
		l, ok := labelOf(r.Comment)
		if !ok || r.Type != "vm" || !strings.EqualFold(r.ID, l.UUID) {
			continue // not one of ours, or not finished
		}
		when := time.Unix(r.Time, 0)
		list = append(list, Snapshot{ID: "vm/" + r.ID + "/" + when.UTC().Format("2006-01-02T15:04:05Z"), ShortID: when.Format("0102-1504"), Time: when,
			Host: l.Host, Machine: l.Name, DomainUUID: l.UUID, Backup: l.Backup, SizeBytes: r.Size, Verified: r.Verification.State})
	}
	return list, nil
}

func pbsUpload(ctx context.Context, s *Store, u upload) (string, error) {
	when := u.when.Truncate(time.Second)
	id := "vm/" + u.label.UUID + "/" + when.UTC().Format("2006-01-02T15:04:05Z")
	args := []string{"backup", "virtomir.pxar:" + u.path}
	if _, err := os.Stat(filepath.Join(u.path, "domain.xml")); err == nil {
		args = append(args, "domain.conf:"+filepath.Join(u.path, "domain.xml"))
	}
	args = append(args, "--backup-type", "vm", "--backup-id", u.label.UUID, "--backup-time", strconv.FormatInt(when.Unix(), 10))
	if _, err := os.Stat(s.keyFile()); err == nil {
		args = append(args, "--keyfile", s.keyFile(), "--crypt-mode", "encrypt")
	} else {
		args = append(args, "--crypt-mode", "none")
	}
	if n := s.current().LimitUploadKiB; n > 0 {
		args = append(args, "--rate", strconv.Itoa(n)+"KiB")
	}
	if _, err := s.pbs(ctx, "", nil, args...); err != nil {
		return "", err
	}
	_, err := s.pbs(ctx, "", nil, "snapshot", "notes", "update", id, u.label.String())
	return id, err
}

func pbsForget(ctx context.Context, s *Store, uuid string) error {
	c := s.current()
	args := []string{"prune", "vm/" + uuid}
	for _, k := range []struct {
		flag string
		n    int
	}{{"--keep-last", c.KeepLast}, {"--keep-daily", c.KeepDaily}, {"--keep-weekly", c.KeepWeekly}, {"--keep-monthly", c.KeepMonthly}, {"--keep-yearly", c.KeepYearly}} {
		if k.n > 0 {
			args = append(args, k.flag, strconv.Itoa(k.n))
		}
	}
	_, err := s.pbs(ctx, "", nil, args...)
	return err
}

func pbsRestore(ctx context.Context, s *Store, sn Snapshot, target string) error {
	args := []string{"restore", sn.ID, "virtomir.pxar", target}
	if _, err := os.Stat(s.keyFile()); err == nil {
		args = append(args, "--keyfile", s.keyFile())
	}
	_, err := s.pbs(ctx, "", nil, args...)
	return err
}
