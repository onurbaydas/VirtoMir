package offsite

// restic: any restic repository, on S3 and S3-compatible storage, Backblaze B2, Azure, Google
// Cloud Storage, SFTP, a REST server or a directory. A copy is a snapshot with tags.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var resticEngine = engine{
	prog:       "restic",
	repository: regexp.MustCompile(`^(s3|b2|sftp|rest|azure|gs|swift|rclone):\S+$|^/\S*$`),
	example:    "The repository is a restic location like s3:https://s3.example.com/bucket/virtomir, b2:bucket:path, sftp:user@host:/path, rest:https://host:8000/ or an absolute path.",
	snapshotID: regexp.MustCompile(`^[0-9a-f]{8,64}$`),
	check:      resticCheck, list: resticList, upload: resticUpload, forget: resticForget, restore: resticRestore,
}

func (s *Store) restic(ctx context.Context, onLine func(string), args ...string) ([]byte, error) {
	c := s.current()
	return s.run(ctx, Cmd{Args: args, OnLine: onLine, Env: []string{"RESTIC_REPOSITORY=" + c.Repository, "RESTIC_PASSWORD=" + c.Password, "RESTIC_CACHE_DIR=" + s.cacheDir}})
}

func resticCheck(ctx context.Context, s *Store, init bool) (string, error) {
	_, err := s.restic(ctx, nil, "cat", "config", "--no-lock")
	if err == nil {
		return "The repository is reachable and the password is right.", nil
	}
	missing := strings.Contains(err.Error(), "Is there a repository at the following location?") ||
		strings.Contains(err.Error(), "repository does not exist") || strings.Contains(err.Error(), "unable to open config file")
	switch {
	case missing && init:
		if _, err := s.restic(ctx, nil, "init"); err != nil {
			return "", err
		}
		return "A new, encrypted repository was created.", nil
	case missing:
		return "", refusedf("There is no restic repository there yet; create one with \"Create repository\".")
	case strings.Contains(err.Error(), "wrong password"):
		return "", refusedf("The repository exists, but the password does not open it.")
	}
	return "", err
}

type resticSnapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Paths    []string  `json:"paths"`
	Tags     []string  `json:"tags"`
	Summary  *struct {
		TotalBytesProcessed uint64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

func resticList(ctx context.Context, s *Store) ([]Snapshot, error) {
	out, err := s.restic(ctx, nil, "snapshots", "--json", "--no-lock", "--tag", "virtomir")
	if err != nil {
		return nil, err
	}
	var raw []resticSnapshot
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("restic snapshots: %w", err)
	}
	list := make([]Snapshot, 0, len(raw))
	for _, r := range raw {
		sn := Snapshot{ID: r.ID, ShortID: r.ShortID, Time: r.Time, Host: r.Hostname}
		if len(r.Paths) > 0 {
			sn.Path = r.Paths[0]
		}
		if r.Summary != nil {
			sn.SizeBytes = r.Summary.TotalBytesProcessed
		}
		for _, t := range r.Tags {
			k, v, _ := strings.Cut(t, ":")
			switch k {
			case "machine":
				sn.DomainUUID = v
			case "name":
				sn.Machine = v
			case "backup":
				sn.Backup = v
			}
		}
		list = append(list, sn)
	}
	return list, nil
}

func resticUpload(ctx context.Context, s *Store, u upload) (string, error) {
	c := s.current()
	args := []string{"backup", "--json", "--host", s.host, "--tag", "virtomir", "--tag", "machine:" + u.label.UUID,
		"--tag", "backup:" + u.label.Backup, "--tag", "name:" + tagSafe(u.label.Name)}
	if c.LimitUploadKiB > 0 {
		args = append(args, "--limit-upload", strconv.Itoa(c.LimitUploadKiB))
	}
	args = append(args, u.path)
	snap := ""
	last := -1
	_, err := s.restic(ctx, func(line string) {
		var m struct {
			Type     string  `json:"message_type"`
			Percent  float64 `json:"percent_done"`
			Snapshot string  `json:"snapshot_id"`
		}
		if json.Unmarshal([]byte(line), &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			if p := int(m.Percent * 100); p != last {
				last = p
				u.report(fmt.Sprintf("Copying off-site… %d%%", p))
			}
		case "summary":
			snap = m.Snapshot
		}
	}, args...)
	return snap, err
}

// tagSafe: restic separates tags with commas.
func tagSafe(s string) string { return strings.NewReplacer(",", "_", " ", "_").Replace(s) }

// resticForget applies the retention to one machine's copies from this host and prunes.
func resticForget(ctx context.Context, s *Store, domainUUID string) error {
	c := s.current()
	args := []string{"forget", "--tag", "virtomir,machine:" + domainUUID, "--host", s.host, "--group-by", "host", "--prune"}
	for _, k := range []struct {
		flag string
		n    int
	}{{"--keep-last", c.KeepLast}, {"--keep-daily", c.KeepDaily}, {"--keep-weekly", c.KeepWeekly}, {"--keep-monthly", c.KeepMonthly}, {"--keep-yearly", c.KeepYearly}} {
		if k.n > 0 {
			args = append(args, k.flag, strconv.Itoa(k.n))
		}
	}
	_, err := s.restic(ctx, nil, args...)
	return err
}

func resticRestore(ctx context.Context, s *Store, sn Snapshot, target string) error {
	if sn.Path == "" {
		return refusedf("Copy %s was not made by VirtoMir.", sn.ShortID)
	}
	// <snapshot>:<path> restores the folder's contents straight into the target.
	_, err := s.restic(ctx, nil, "restore", sn.ID+":"+sn.Path, "--target", target)
	return err
}
