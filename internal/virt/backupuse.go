package virt

// Backups that something reads right now: a machine that runs from one (instant.go), a proof,
// or the last clean backup before a suspicious one (internal/instant). A small file next to the
// backup's folder says so: <machine folder>/<stamp>.in-use.<key>.json. It is outside the backup
// itself, outlives a restart of VirtoMir, and is seen by every host that shares the backup
// location. DeleteBackup and PruneBackups leave such a backup alone; the backups an incremental
// one builds on are protected by the chain rule (backup_incr.go).

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// BackupUse says who needs a backup.
type BackupUse struct {
	Key  string    `json:"key"`
	What string    `json:"what"` // for people: "web-instant runs from it"
	Host string    `json:"host"`
	From time.Time `json:"from"`
}

const useInfix = ".in-use."

var useKeyRE = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// HoldBackup marks backup id as used under key until ReleaseBackup.
func (c *Client) HoldBackup(dir BackupDir, id, key, what string) error {
	if !useKeyRE.MatchString(key) {
		return invalidf("Bad key %q.", key)
	}
	_, p, err := c.locateBackup(dir, id)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	raw, _ := json.MarshalIndent(BackupUse{Key: key, What: what, Host: host, From: time.Now().UTC()}, "", "  ")
	backupNames.Lock()
	defer backupNames.Unlock()
	if err := atomicfile.Write(p+useInfix+key+".json", raw, 0o640); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(p, manifestName)); err != nil { // deleted meanwhile
		_ = os.Remove(p + useInfix + key + ".json")
		return invalidf("The backup %s was just deleted.", id)
	}
	return nil
}

// ReleaseBackup takes the mark away; one that is not there is fine.
func (c *Client) ReleaseBackup(dir BackupDir, id, key string) error {
	if !useKeyRE.MatchString(key) {
		return invalidf("Bad key %q.", key)
	}
	_, p, err := c.locateBackup(dir, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(p + useInfix + key + ".json"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// BackupUses lists who needs backup id. A mark that cannot be read counts: nobody deletes what
// may be in use.
func BackupUses(dir BackupDir, id string) []BackupUse {
	p := filepath.Join(string(dir), filepath.FromSlash(id))
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		return nil
	}
	var out []BackupUse
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), filepath.Base(p)+useInfix)
		if !ok || !strings.HasSuffix(rest, ".json") {
			continue
		}
		u := BackupUse{Key: strings.TrimSuffix(rest, ".json"), What: "it is in use"}
		if raw, err := os.ReadFile(filepath.Join(filepath.Dir(p), e.Name())); err == nil {
			_ = json.Unmarshal(raw, &u)
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b BackupUse) int { return a.From.Compare(b.From) })
	return out
}

// refuseUsed is the refusal of deleting a backup somebody needs, or nil.
func refuseUsed(dir BackupDir, id string) error {
	if uses := BackupUses(dir, id); len(uses) > 0 {
		at := ""
		if uses[0].Host != "" {
			at = " (host " + uses[0].Host + ")"
		}
		return refusedf("The backup %s cannot be deleted now: %s%s.", id, uses[0].What, at)
	}
	return nil
}

// keepUsed takes the backups somebody needs off the list of those to drop.
func (c *Client) keepUsed(dir BackupDir, drop map[string]bool) {
	for id := range drop {
		if loc, _, err := c.locateBackup(dir, id); err == nil && len(BackupUses(loc, id)) > 0 {
			delete(drop, id)
		}
	}
}
