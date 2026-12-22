package offsite

// Kopia: a repository on S3, Backblaze B2, SFTP, an rclone remote or in a directory. A copy is
// a snapshot whose description is its label.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var kopiaEngine = engine{
	prog:       "kopia",
	repository: regexp.MustCompile(`^s3:https?://[^/\s]+/[^/\s]+(/\S*)?$|^b2:[^:\s]+(:\S*)?$|^sftp:[^@\s]+@[^:\s]+:/\S+$|^rclone:\S+:\S*$|^/\S+$`),
	example:    "A Kopia repository is given as s3:https://s3.example.com/bucket/virtomir, b2:bucket:path, sftp:user@host:/path, rclone:remote:path or an absolute path.",
	snapshotID: regexp.MustCompile(`^[0-9a-f]{16,64}$`),
	check:      kopiaCheck, list: kopiaList, upload: kopiaUpload, forget: kopiaForget, restore: kopiaRestore,
}

// kopiaPlace is where the repository is, as Kopia's own arguments.
func kopiaPlace(repo string) []string {
	kind, rest, _ := strings.Cut(repo, ":")
	switch kind {
	case "s3":
		u, _ := url.Parse(rest)
		bucket, prefix, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
		args := []string{"s3", "--endpoint", u.Host, "--bucket", bucket}
		if prefix != "" {
			args = append(args, "--prefix", prefix+"/")
		}
		if u.Scheme == "http" {
			args = append(args, "--disable-tls")
		}
		return args
	case "b2":
		bucket, prefix, _ := strings.Cut(rest, ":")
		args := []string{"b2", "--bucket", bucket}
		if prefix != "" {
			args = append(args, "--prefix", strings.Trim(prefix, "/")+"/")
		}
		return args
	case "sftp":
		user, rest, _ := strings.Cut(rest, "@")
		host, path, _ := strings.Cut(rest, ":")
		return []string{"sftp", "--external", "--username", user, "--host", host, "--path", path, "--ssh-args", "-oBatchMode=yes"}
	case "rclone":
		return []string{"rclone", "--remote-path", rest}
	}
	return []string{"filesystem", "--path", repo}
}

func (s *Store) kopia(ctx context.Context, args ...string) ([]byte, error) {
	c := s.current()
	env := []string{"KOPIA_PASSWORD=" + c.Password, "KOPIA_CONFIG_PATH=" + filepath.Join(s.cacheDir, "kopia.config"),
		"KOPIA_CACHE_DIRECTORY=" + filepath.Join(s.cacheDir, "kopia"), "KOPIA_LOG_DIR=" + filepath.Join(s.cacheDir, "kopia-logs"), "KOPIA_CHECK_FOR_UPDATES=false"}
	// Kopia's names for what restic calls B2_ACCOUNT_ID and B2_ACCOUNT_KEY.
	if c.Env["B2_KEY_ID"] == "" && c.Env["B2_ACCOUNT_ID"] != "" {
		env = append(env, "B2_KEY_ID="+c.Env["B2_ACCOUNT_ID"], "B2_KEY="+c.Env["B2_ACCOUNT_KEY"])
	}
	return s.run(ctx, Cmd{Args: args, Env: env})
}

// connect opens the repository; Kopia remembers it in a file of its own, which is written
// anew each time so that it always is the configured one.
func (s *Store) kopiaConnect(ctx context.Context, verb string, more ...string) error {
	args := append([]string{"repository", verb}, kopiaPlace(s.current().Repository)...)
	_, err := s.kopia(ctx, append(append(args, "--override-hostname", s.host, "--override-username", "virtomir"), more...)...)
	return err
}

func kopiaCheck(ctx context.Context, s *Store, init bool) (string, error) {
	err := s.kopiaConnect(ctx, "connect")
	if err == nil {
		return "The repository is reachable and the password is right.", nil
	}
	missing := strings.Contains(err.Error(), "not initialized") || strings.Contains(err.Error(), "no such file or directory")
	switch {
	case missing && init:
		var more []string
		c := s.current()
		if c.ImmutabilityDays > 0 {
			mode := "COMPLIANCE"
			if c.Governance {
				mode = "GOVERNANCE"
			}
			more = []string{"--retention-mode", mode, "--retention-period", strconv.Itoa(c.ImmutabilityDays*24) + "h"}
		}
		if err := s.kopiaConnect(ctx, "create", more...); err != nil {
			return "", err
		}
		return "A new, encrypted repository was created.", nil
	case missing:
		return "", refusedf("There is no Kopia repository there yet; create one with \"Create repository\".")
	case strings.Contains(err.Error(), "invalid repository password"):
		return "", refusedf("The repository exists, but the password does not open it.")
	}
	return "", err
}

func kopiaList(ctx context.Context, s *Store) ([]Snapshot, error) {
	if err := s.kopiaConnect(ctx, "connect"); err != nil {
		return nil, err
	}
	out, err := s.kopia(ctx, "snapshot", "list", "--all", "--json")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID          string
		Description string
		StartTime   time.Time
		Incomplete  string
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("kopia snapshot list: %w", err)
	}
	var list []Snapshot
	for _, r := range raw {
		l, ok := labelOf(r.Description)
		if !ok || r.Incomplete != "" {
			continue
		}
		list = append(list, Snapshot{ID: r.ID, ShortID: r.ID[:min(8, len(r.ID))], Time: r.StartTime, Host: l.Host, Machine: l.Name, DomainUUID: l.UUID, Backup: l.Backup, SizeBytes: l.Size})
	}
	return list, nil
}

func kopiaUpload(ctx context.Context, s *Store, u upload) (string, error) {
	if err := s.kopiaConnect(ctx, "connect"); err != nil {
		return "", err
	}
	if n := s.current().LimitUploadKiB; n > 0 {
		if _, err := s.kopia(ctx, "repository", "throttle", "set", "--upload-bytes-per-second", strconv.Itoa(n*1024)); err != nil {
			return "", err
		}
	}
	out, err := s.kopia(ctx, "snapshot", "create", u.path, "--description", u.label.String(), "--json", "--no-progress")
	if err != nil {
		return "", err
	}
	var r struct{ ID string }
	if err := json.Unmarshal(out, &r); err != nil || r.ID == "" {
		return "", fmt.Errorf("kopia did not say which snapshot it made")
	}
	return r.ID, nil
}

// kopiaForget decides itself: Kopia's own retention looks at one folder, and every backup is
// a folder of its own.
func kopiaForget(ctx context.Context, s *Store, uuid string) error {
	list, err := s.ownCopies(ctx, uuid)
	if err != nil {
		return err
	}
	gone := s.current().beyond(list)
	if len(gone) == 0 {
		return nil
	}
	args := []string{"snapshot", "delete", "--delete"}
	for _, sn := range gone {
		args = append(args, sn.ID)
	}
	if _, err = s.kopia(ctx, args...); err == nil {
		_, err = s.kopia(ctx, "maintenance", "run")
	}
	return err
}

func kopiaRestore(ctx context.Context, s *Store, sn Snapshot, target string) error {
	if err := s.kopiaConnect(ctx, "connect"); err != nil {
		return err
	}
	_, err := s.kopia(ctx, "snapshot", "restore", sn.ID, target)
	return err
}
