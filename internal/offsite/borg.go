package offsite

// BorgBackup: a repository over SSH (BorgBase, Hetzner Storage Box, a NAS) or in a directory.
// A copy is an archive named virtomir-<machine's UUID>-<time>, its label in the comment.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var borgEngine = engine{
	prog:       "borg",
	repository: regexp.MustCompile(`^(ssh://)?[A-Za-z0-9._-]+@[A-Za-z0-9.\[\]:-]+[:/]\S+$|^/\S+$`),
	example:    "A Borg repository looks like ssh://user@host:23/./virtomir, user@host:/srv/borg/virtomir or an absolute path.",
	snapshotID: regexp.MustCompile(`^virtomir-[0-9a-fA-F-]{36}-[0-9]{8}T[0-9]{6}$`),
	check:      borgCheck, list: borgList, upload: borgUpload, forget: borgForget, restore: borgRestore,
}

func (s *Store) borg(ctx context.Context, dir string, args ...string) ([]byte, error) {
	c := s.current()
	return s.run(ctx, Cmd{Args: args, Dir: dir, Env: []string{
		"BORG_REPO=" + c.Repository, "BORG_PASSPHRASE=" + c.Password, "BORG_BASE_DIR=" + s.cacheDir,
		"BORG_RSH=ssh -oBatchMode=yes", "BORG_RELOCATED_REPO_ACCESS_IS_OK=yes", "BORG_EXIT_CODES=modern", "LC_ALL=C.UTF-8",
	}})
}

func borgCheck(ctx context.Context, s *Store, init bool) (string, error) {
	_, err := s.borg(ctx, "", "list", "--short", "--last", "1")
	if err == nil {
		return "The repository is reachable and the password is right.", nil
	}
	missing := strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "is not a valid repository")
	switch {
	case missing && init:
		args := []string{"init", "--encryption", "repokey-blake2", "--make-parent-dirs"}
		if s.current().AppendOnly {
			args = append(args, "--append-only")
		}
		if _, err := s.borg(ctx, "", args...); err != nil {
			return "", err
		}
		return "A new, encrypted repository was created.", nil
	case missing:
		return "", refusedf("There is no Borg repository there yet; create one with \"Create repository\".")
	case strings.Contains(err.Error(), "passphrase supplied"):
		return "", refusedf("The repository exists, but the password does not open it.")
	}
	return "", err
}

func borgList(ctx context.Context, s *Store) ([]Snapshot, error) {
	out, err := s.borg(ctx, "", "list", "--json", "--glob-archives", "virtomir-*", "--format", "{name}{comment}{start}")
	if err != nil {
		return nil, err
	}
	var raw struct {
		Archives []struct{ Name, Comment, Start string }
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("borg list: %w", err)
	}
	var list []Snapshot
	for _, a := range raw.Archives {
		l, ok := labelOf(a.Comment)
		if !ok || !engines["borg"].snapshotID.MatchString(a.Name) {
			continue
		}
		// The name's time is UTC; Borg writes local time without saying which.
		when, _ := time.Parse("20060102T150405", a.Name[strings.LastIndex(a.Name, "-")+1:])
		list = append(list, Snapshot{ID: a.Name, ShortID: when.Local().Format("0102-1504"), Time: when, Host: l.Host, Machine: l.Name, DomainUUID: l.UUID, Backup: l.Backup, SizeBytes: l.Size})
	}
	return list, nil
}

func borgUpload(ctx context.Context, s *Store, u upload) (string, error) {
	name := "virtomir-" + u.label.UUID + "-" + u.when.UTC().Format("20060102T150405")
	// Disk images: chunks of a fixed size at fixed places find what did not change, and the
	// files cache cannot help because every backup is a new file.
	comment := strings.NewReplacer("{", "{{", "}", "}}").Replace(u.label.String()) // Borg fills in {placeholders}
	args := []string{"create", "--comment", comment, "--files-cache", "disabled", "--chunker-params", "fixed,4194304", "--compression", "auto,zstd"}
	if n := s.current().LimitUploadKiB; n > 0 {
		args = append(args, "--upload-ratelimit", strconv.Itoa(n))
	}
	_, err := s.borg(ctx, u.path, append(args, "::"+name, ".")...)
	return name, err
}

func borgForget(ctx context.Context, s *Store, uuid string) error {
	c := s.current()
	args := []string{"prune", "--glob-archives", "virtomir-" + uuid + "-*"}
	for _, k := range []struct {
		flag string
		n    int
	}{{"--keep-last", c.KeepLast}, {"--keep-daily", c.KeepDaily}, {"--keep-weekly", c.KeepWeekly}, {"--keep-monthly", c.KeepMonthly}, {"--keep-yearly", c.KeepYearly}} {
		if k.n > 0 {
			args = append(args, k.flag, strconv.Itoa(k.n))
		}
	}
	if _, err := s.borg(ctx, "", args...); err != nil {
		return err
	}
	_, err := s.borg(ctx, "", "compact") // gives the space back
	return err
}

func borgRestore(ctx context.Context, s *Store, sn Snapshot, target string) error {
	if err := os.MkdirAll(target, 0o750); err != nil {
		return err
	}
	_, err := s.borg(ctx, target, "extract", "--sparse", "::"+sn.ID)
	return err
}
