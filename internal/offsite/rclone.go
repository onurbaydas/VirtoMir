package offsite

// rclone: plain files on Google Drive, OneDrive, Dropbox, SharePoint and everything else rclone
// knows. A copy is the folder <machine's UUID>/<backup ID>; its manifest is sent last, so a
// folder with a manifest is whole. rclone does not encrypt: a "crypt" remote does.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var rcloneEngine = engine{
	prog:       "rclone",
	repository: regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+@ -]*:\S*$|^/\S+$`),
	example:    "An rclone target is given as remote:folder, with a remote from this host's rclone config (rclone config, as root) or from RCLONE_CONFIG_… variables.",
	snapshotID: regexp.MustCompile(`^[0-9a-fA-F-]{36}/[^/\\]+/[^/\\]+$`),
	check:      rcloneCheck, list: rcloneList, upload: rcloneUpload, forget: rcloneForget, restore: rcloneRestore,
}

// at is a path below the target.
func (c Config) at(p string) string {
	if strings.HasSuffix(c.Repository, ":") || strings.HasSuffix(c.Repository, "/") {
		return c.Repository + p
	}
	return c.Repository + "/" + p
}

func (s *Store) rclone(ctx context.Context, args ...string) ([]byte, error) {
	return s.run(ctx, Cmd{Args: args})
}

func rcloneCheck(ctx context.Context, s *Store, init bool) (string, error) {
	c := s.current()
	_, err := s.rclone(ctx, "lsjson", "--max-depth", "1", c.Repository)
	if err == nil {
		return "The target is reachable.", nil
	}
	switch msg := err.Error(); {
	case strings.Contains(msg, "didn't find section in config file"):
		return "", refusedf("rclone on this host knows no remote of that name; set it up as root with: rclone config")
	case strings.Contains(msg, "directory not found") && init:
		if _, err := s.rclone(ctx, "mkdir", c.Repository); err != nil {
			return "", err
		}
		return "The folder was created.", nil
	case strings.Contains(msg, "directory not found"):
		return "", refusedf("The folder is not there yet; create it with \"Create repository\".")
	}
	return "", err
}

func rcloneList(ctx context.Context, s *Store) ([]Snapshot, error) {
	out, err := s.rclone(ctx, "lsjson", "--recursive", "--files-only", "--no-mimetype", s.current().Repository)
	if err != nil {
		return nil, err
	}
	var files []struct {
		Path    string
		Size    int64
		ModTime time.Time
	}
	if err := json.Unmarshal(out, &files); err != nil {
		return nil, fmt.Errorf("rclone lsjson: %w", err)
	}
	sizes, whole := map[string]uint64{}, map[string]time.Time{}
	for _, f := range files {
		p := strings.SplitN(f.Path, "/", 4)
		if len(p) < 4 {
			continue
		}
		id := strings.Join(p[:3], "/")
		sizes[id] += uint64(max(f.Size, 0))
		if p[3] == "manifest.json" {
			whole[id] = f.ModTime
		}
	}
	var list []Snapshot
	for id, when := range whole {
		p := strings.Split(id, "/")
		if !uuidTagRE.MatchString(p[0]) {
			continue
		}
		if t, err := time.ParseInLocation("20060102-150405", p[2][:min(15, len(p[2]))], time.Local); err == nil {
			when = t
		}
		name := p[1]
		if i := strings.LastIndex(name, "-"); i > 0 {
			name = name[:i]
		}
		list = append(list, Snapshot{ID: id, ShortID: when.Format("0102-1504"), Time: when, Host: s.host, Machine: name, DomainUUID: p[0], Backup: p[1] + "/" + p[2], SizeBytes: sizes[id]})
	}
	return list, nil
}

func rcloneUpload(ctx context.Context, s *Store, u upload) (string, error) {
	c := s.current()
	id := u.label.UUID + "/" + u.label.Backup
	args := []string{"copy", u.path, c.at(id), "--exclude", "/manifest.json"}
	if c.LimitUploadKiB > 0 {
		args = append(args, "--bwlimit", strconv.Itoa(c.LimitUploadKiB)+"Ki")
	}
	if _, err := s.rclone(ctx, args...); err != nil {
		return "", err
	}
	_, err := s.rclone(ctx, "copy", u.path, c.at(id), "--include", "/manifest.json")
	return id, err
}

func rcloneForget(ctx context.Context, s *Store, uuid string) error {
	list, err := s.ownCopies(ctx, uuid)
	if err != nil {
		return err
	}
	c := s.current()
	for _, sn := range c.beyond(list) {
		if _, err := s.rclone(ctx, "purge", c.at(sn.ID)); err != nil {
			return err
		}
	}
	return nil
}

func rcloneRestore(ctx context.Context, s *Store, sn Snapshot, target string) error {
	_, err := s.rclone(ctx, "copy", s.current().at(sn.ID), target)
	return err
}
