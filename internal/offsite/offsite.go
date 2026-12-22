// Package offsite copies backups to another place (ADR-0043): with restic, BorgBackup or
// Kopia (encrypted and deduplicated), to a Proxmox Backup Server, or with rclone as plain
// files to anything rclone knows. A copy is one backup folder, labelled with its machine, so
// it can be brought back into the backup location and restored the usual way. This file is
// what they share; each tool has a file of its own.
//
// The repository password and the storage credentials stay on the host
// (<state-dir>/offsite.json, 0600); the API only ever shows that they are set.
package offsite

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

var (
	ErrInvalid = errors.New("invalid")
	ErrRefused = errors.New("refused")
)

// classed is a sentence for the user that errors.Is matches to its class.
type classed struct {
	class error
	msg   string
}

func (e classed) Error() string        { return e.msg }
func (e classed) Is(target error) bool { return target == e.class }

func invalidf(format string, a ...any) error {
	return classed{ErrInvalid, fmt.Sprintf(format, a...)}
}

func refusedf(format string, a ...any) error {
	return classed{ErrRefused, fmt.Sprintf(format, a...)}
}

// Secret is what the API shows instead of a stored secret; sending it back keeps it.
const Secret = "••••••••"

// Config is the off-site target.
type Config struct {
	// Tool makes the copies: restic (also ""), borg, kopia, pbs or rclone.
	Tool string `json:"tool,omitempty"`
	// Repository is a restic repository: s3:https://s3.example.com/bucket/virtomir,
	// b2:bucket:virtomir, sftp:backup@host:/srv/restic, rest:https://host:8000/,
	// azure:container:/path, gs:bucket:/path, or /mnt/usb/restic.
	Repository string `json:"repository"`
	Password   string `json:"password,omitempty"`
	// Env holds the storage credentials, e.g. AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY
	// (also for S3-compatible storage), B2_ACCOUNT_ID / B2_ACCOUNT_KEY, AZURE_ACCOUNT_NAME /
	// AZURE_ACCOUNT_KEY, GOOGLE_APPLICATION_CREDENTIALS.
	Env map[string]string `json:"env,omitempty"`
	// AfterScheduled copies every backup a schedule makes, right after it.
	AfterScheduled bool `json:"afterScheduled"`
	// Retention per machine, applied after each copy; all zero keeps everything.
	KeepLast    int `json:"keepLast,omitempty"`
	KeepDaily   int `json:"keepDaily,omitempty"`
	KeepWeekly  int `json:"keepWeekly,omitempty"`
	KeepMonthly int `json:"keepMonthly,omitempty"`
	KeepYearly  int `json:"keepYearly,omitempty"`
	// ImmutabilityDays locks what a copy needs on S3 storage with Object Lock: nobody can
	// delete it for so many days, not even with this host's credentials.
	ImmutabilityDays int `json:"immutabilityDays,omitempty"`
	// Governance lets people with a special permission lift the lock; else nobody can.
	Governance bool `json:"governance,omitempty"`
	// AppendOnly: the repository refuses deletions from this host (a restic REST server or a
	// Borg repository in append-only mode), so the retention is not applied from here.
	AppendOnly bool `json:"appendOnly,omitempty"`
	// Fingerprint is the certificate of a Proxmox Backup Server without a trusted one.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Namespace is where on a Proxmox Backup Server the copies go.
	Namespace string `json:"namespace,omitempty"`
	// LimitUploadKiB caps the upload rate (KiB/s); 0 is unlimited.
	LimitUploadKiB int `json:"limitUploadKiB,omitempty"`
}

func (c Config) Configured() bool {
	return c.Repository != "" && (c.Password != "" || c.Tool == "rclone")
}

func (c Config) keeps() bool {
	return c.KeepLast+c.KeepDaily+c.KeepWeekly+c.KeepMonthly+c.KeepYearly > 0
}

var (
	envKeyRE  = regexp.MustCompile(`^(AWS|B2|AZURE|GOOGLE|OS|ST|RCLONE|RESTIC)_[A-Z0-9_]+$`)
	backupRE  = regexp.MustCompile(`^[^/\\]+/[^/\\]+$`)
	uuidTagRE = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)
)

func (c Config) validate() error {
	e, ok := engines[c.Tool]
	if !ok {
		return invalidf("Copies are made with restic, borg, kopia, pbs or rclone.")
	}
	if c.Repository != "" && !e.repository.MatchString(c.Repository) {
		return invalidf("%s", e.example)
	}
	if c.ImmutabilityDays > 0 && c.Repository != "" {
		if _, _, _, err := s3Place(c); err != nil {
			return err
		}
	}
	if c.ImmutabilityDays > 3650 {
		return invalidf("A lock of more than ten years cannot be taken back; 3650 days is the most VirtoMir sets.")
	}
	if c.Namespace != "" && !namespaceRE.MatchString(c.Namespace) {
		return invalidf("A namespace is made of letters, digits, _ - and /, like site-a/kvm.")
	}
	if c.Fingerprint != "" && !fingerprintRE.MatchString(c.Fingerprint) {
		return invalidf("The fingerprint is the SHA-256 one from the server's dashboard: 32 pairs of hex digits.")
	}
	for k := range c.Env {
		if !envKeyRE.MatchString(k) || strings.HasSuffix(k, "_COMMAND") || k == "RESTIC_REPOSITORY" || k == "RESTIC_PASSWORD" || k == "RESTIC_PASSWORD_FILE" {
			return invalidf("%s is not a storage credential VirtoMir passes on (AWS_…, B2_…, AZURE_…, GOOGLE_…, OS_…, ST_…, RCLONE_…).", k)
		}
	}
	for _, n := range []int{c.KeepLast, c.KeepDaily, c.KeepWeekly, c.KeepMonthly, c.KeepYearly, c.ImmutabilityDays, c.LimitUploadKiB} {
		if n < 0 {
			return invalidf("Numbers must not be negative.")
		}
	}
	return nil
}

// Cmd is one run of a tool; lines of its output go to OnLine as they come.
type Cmd struct {
	Prog   string
	Args   []string
	Env    []string
	Dir    string
	OnLine func(string)
}

// Exec runs a tool and returns its standard output.
type Exec func(ctx context.Context, c Cmd) ([]byte, error)

// engine is what one tool does.
type engine struct {
	prog       string
	repository *regexp.Regexp
	example    string // what a repository looks like, as an error message
	snapshotID *regexp.Regexp
	check      func(ctx context.Context, s *Store, init bool) (string, error)
	list       func(ctx context.Context, s *Store) ([]Snapshot, error)
	// upload copies the folder and returns the copy's ID.
	upload func(ctx context.Context, s *Store, u upload) (string, error)
	// forget removes a machine's copies the retention does not keep.
	forget  func(ctx context.Context, s *Store, domainUUID string) error
	restore func(ctx context.Context, s *Store, sn Snapshot, target string) error
}

var engines map[string]engine

func init() { // the engines' functions look the table up themselves
	engines = map[string]engine{"": resticEngine, "restic": resticEngine, "borg": borgEngine, "kopia": kopiaEngine, "pbs": pbsEngine, "rclone": rcloneEngine}
}

// label says whose copy it is; Borg, Kopia and Proxmox Backup Server keep it as a comment.
type label struct {
	UUID   string `json:"machine"`
	Name   string `json:"name"`
	Backup string `json:"backup"`
	Host   string `json:"host"`
	Size   uint64 `json:"size,omitempty"`
}

type upload struct {
	path   string
	label  label
	when   time.Time
	report func(string)
}

func (l label) String() string {
	b, _ := json.Marshal(l)
	return string(b)
}

func labelOf(comment string) (label, bool) {
	var l label
	err := json.Unmarshal([]byte(comment), &l)
	return l, err == nil && l.UUID != "" && l.Backup != ""
}

// Store holds the configuration and runs the tools.
type Store struct {
	path     string
	cacheDir string
	host     string
	exec     Exec
	look     func(string) (string, error)

	mu  sync.Mutex
	cfg Config
	// one tool at a time: the repository is locked anyway, and uploads compete for the link
	busy sync.Mutex
}

// Open loads <path>. host names this host in the snapshots.
func Open(path, cacheDir, host string) (*Store, error) {
	s := &Store{path: path, cacheDir: cacheDir, host: host, exec: execTool, look: exec.LookPath}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s.cfg); err != nil {
		// The file holds the repository password, without which no off-site copy can be
		// read: it is moved aside, never written over by the next save.
		s.cfg = Config{}
		return s, atomicfile.Quarantine(path, err)
	}
	return s, nil
}

// Config returns the configuration with secrets replaced by Secret.
func (s *Store) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	if c.Password != "" {
		c.Password = Secret
	}
	c.Repository = maskRepository(c.Repository)
	c.Env = map[string]string{}
	for k := range s.cfg.Env {
		c.Env[k] = Secret
	}
	return c
}

// repoPassword is the password of a repository address with credentials in it
// (rest:https://user:password@host/, s3:https://key:secret@host/bucket).
var repoPassword = regexp.MustCompile(`(://[^/:@]+:)([^/@]+)@`)

// maskRepository hides the password inside a repository address, as Config does for the
// other secrets; sending the masked address back keeps the stored one.
func maskRepository(repo string) string {
	return repoPassword.ReplaceAllString(repo, "${1}"+Secret+"@")
}

// SetConfig stores a configuration. Secrets sent back as Secret keep their value; an env
// key left out is removed.
func (s *Store) SetConfig(c Config) error {
	if err := c.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Password == Secret {
		c.Password = s.cfg.Password
	}
	if c.Repository == maskRepository(s.cfg.Repository) {
		c.Repository = s.cfg.Repository
	}
	env := map[string]string{}
	for k, v := range c.Env {
		if v == Secret {
			v = s.cfg.Env[k]
		}
		env[k] = v
	}
	c.Env = env
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	if err := atomicfile.Write(s.path, b, 0o600); err != nil {
		return err
	}
	s.cfg = c
	return nil
}

func (s *Store) current() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	c.Env = maps.Clone(s.cfg.Env)
	return c
}

// AfterScheduled reports whether scheduled backups are copied.
func (s *Store) AfterScheduled() bool {
	c := s.current()
	return c.Configured() && c.AfterScheduled
}

// Status is the tool's presence and the state of the repository.
type Status struct {
	Tool       string `json:"tool"`
	Version    string `json:"version,omitempty"` // "" if not installed
	Configured bool   `json:"configured"`
	// Key: there is an encryption key on this host that should be kept elsewhere too.
	Key bool `json:"key"`
}

func (s *Store) Status(ctx context.Context) Status {
	c := s.current()
	e := engines[c.Tool]
	st := Status{Tool: cmp.Or(c.Tool, "restic"), Configured: c.Configured()}
	if _, err := os.Stat(s.keyFile()); c.Tool == "pbs" && err == nil {
		st.Key = true
	}
	if _, err := s.look(e.prog); err != nil {
		return st
	}
	arg := "version"
	if e.prog == "borg" || e.prog == "kopia" {
		arg = "--version"
	}
	st.Version = e.prog
	if out, err := s.exec(ctx, Cmd{Prog: e.prog, Args: []string{arg}}); err == nil {
		if v, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n"); v != "" {
			st.Version = v
		}
	}
	return st
}

// run starts the configured tool, one at a time.
func (s *Store) run(ctx context.Context, cmd Cmd) ([]byte, error) {
	c := s.current()
	if !c.Configured() {
		return nil, refusedf("Set up an off-site repository first (Backups → Off-site).")
	}
	cmd.Prog = engines[c.Tool].prog
	if _, err := s.look(cmd.Prog); err != nil {
		return nil, refusedf("%s is not installed on this host.", cmd.Prog)
	}
	for _, k := range slices.Sorted(maps.Keys(c.Env)) {
		cmd.Env = append(cmd.Env, k+"="+c.Env[k])
	}
	s.busy.Lock()
	defer s.busy.Unlock()
	return s.exec(ctx, cmd)
}

// Check opens the repository; with init, a missing repository is created.
func (s *Store) Check(ctx context.Context, init bool) (string, error) {
	c := s.current()
	if !c.Configured() {
		return "", refusedf("Set up an off-site repository first (Backups → Off-site).")
	}
	msg, err := engines[c.Tool].check(ctx, s, init)
	if err == nil && c.ImmutabilityDays > 0 {
		var more string
		if more, err = s.checkLock(ctx, c); err == nil {
			msg += " " + more
		}
	}
	return msg, err
}

// Snapshot is one off-site copy of a backup.
type Snapshot struct {
	ID         string    `json:"id"`
	ShortID    string    `json:"shortId"`
	Time       time.Time `json:"time"`
	Host       string    `json:"host"`
	Machine    string    `json:"machine"`    // name at the time of the backup
	DomainUUID string    `json:"domainUuid"` // machine:<uuid> tag
	Backup     string    `json:"backup"`     // the backup's ID: <machine folder>/<timestamp>
	Path       string    `json:"path"`       // where it was on the host
	SizeBytes  uint64    `json:"sizeBytes,omitempty"`
	// LockedUntil: nobody can delete it before.
	LockedUntil *time.Time `json:"lockedUntil,omitempty"`
	// Verified is what a Proxmox Backup Server says of its last check: ok or failed.
	Verified string `json:"verified,omitempty"`
}

// Snapshots lists the off-site copies, newest first.
func (s *Store) Snapshots(ctx context.Context) ([]Snapshot, error) {
	c := s.current()
	list, err := engines[c.Tool].list(ctx, s)
	if err != nil {
		return nil, err
	}
	locks := s.locks()
	for i, sn := range list {
		if t, ok := locks[lockKey(c, sn.ID)]; ok && t.After(time.Now()) {
			list[i].LockedUntil = &t
		}
	}
	slices.SortFunc(list, func(a, b Snapshot) int { return b.Time.Compare(a.Time) })
	if list == nil {
		list = []Snapshot{}
	}
	return list, nil
}

// Upload copies the backup folder <dir>/<backupID> and applies the retention for its
// machine. It returns the new snapshot's short ID.
func (s *Store) Upload(ctx context.Context, dir, backupID, domainUUID, machine string, report func(string)) (string, error) {
	if !backupRE.MatchString(backupID) || strings.Contains(backupID, "..") {
		return "", invalidf("No such backup %q.", backupID)
	}
	if !uuidTagRE.MatchString(domainUUID) {
		return "", invalidf("Bad machine ID %q.", domainUUID)
	}
	path := filepath.Join(dir, filepath.FromSlash(backupID))
	if _, err := os.Stat(filepath.Join(path, "manifest.json")); err != nil {
		return "", invalidf("No such backup %q.", backupID)
	}
	c := s.current()
	e := engines[c.Tool]
	if report == nil {
		report = func(string) {}
	}
	l := label{UUID: domainUUID, Name: machine, Backup: backupID, Host: s.host, Size: folderSize(path)}
	report("Copying off-site…")
	id, err := e.upload(ctx, s, upload{path: path, label: l, when: time.Now(), report: report})
	if err != nil {
		return "", err
	}
	short := id
	if len(short) > 8 && e.prog != "proxmox-backup-client" {
		short = short[:8]
	}
	if c.ImmutabilityDays > 0 {
		report("Locking the copy…")
		if err := s.lock(ctx, c, id); err != nil {
			return short, fmt.Errorf("copied as %s, but it is not locked: %w", short, err)
		}
	}
	if c.keeps() && !c.AppendOnly {
		report("Applying the off-site retention…")
		if err := e.forget(ctx, s, domainUUID); err != nil {
			return short, fmt.Errorf("copied as %s, but the retention failed: %w", short, err)
		}
	}
	return short, nil
}

func folderSize(dir string) (n uint64) {
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += uint64(i.Size())
			}
		}
		return nil
	})
	return n
}

// beyond is which of one machine's copies a retention lets go, for the tools that do not
// decide that themselves. The newest copy of each kept day, week, month or year stays.
func (c Config) beyond(list []Snapshot) []Snapshot {
	list = slices.Clone(list)
	slices.SortFunc(list, func(a, b Snapshot) int { return b.Time.Compare(a.Time) })
	keep := map[string]bool{}
	for _, rule := range []struct {
		n      int
		period func(time.Time) string
	}{
		{c.KeepLast, nil},
		{c.KeepDaily, func(t time.Time) string { return t.Format("2006-01-02") }},
		{c.KeepWeekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprint(y, "-", w) }},
		{c.KeepMonthly, func(t time.Time) string { return t.Format("2006-01") }},
		{c.KeepYearly, func(t time.Time) string { return t.Format("2006") }},
	} {
		seen := map[string]bool{}
		for i, sn := range list {
			p := strconv.Itoa(i)
			if rule.period != nil {
				p = rule.period(sn.Time.Local())
			}
			if len(seen) < rule.n && !seen[p] {
				seen[p], keep[sn.ID] = true, true
			}
		}
	}
	return slices.DeleteFunc(list, func(sn Snapshot) bool { return keep[sn.ID] })
}

// ownCopies are the copies of one machine made by this host.
func (s *Store) ownCopies(ctx context.Context, domainUUID string) ([]Snapshot, error) {
	list, err := engines[s.current().Tool].list(ctx, s)
	return slices.DeleteFunc(list, func(sn Snapshot) bool { return sn.DomainUUID != domainUUID || sn.Host != s.host }), err
}

// Restore brings a copy back into <dir> under its backup ID, so it appears among the
// local backups (and can be restored as a machine from there).
func (s *Store) Restore(ctx context.Context, dir, snapshotID string, report func(string)) (string, error) {
	e := engines[s.current().Tool]
	if !e.snapshotID.MatchString(snapshotID) {
		return "", invalidf("Bad snapshot ID.")
	}
	list, err := s.Snapshots(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(list, func(sn Snapshot) bool { return sn.ID == snapshotID || sn.ShortID == snapshotID })
	if i < 0 {
		return "", invalidf("No off-site copy %s.", snapshotID)
	}
	sn := list[i]
	if !backupRE.MatchString(sn.Backup) || strings.Contains(sn.Backup, "..") {
		return "", refusedf("Copy %s was not made by VirtoMir.", sn.ShortID)
	}
	target := filepath.Join(dir, filepath.FromSlash(sn.Backup))
	if _, err := os.Stat(target); err == nil {
		return "", refusedf("Backup %s is already in the backup location.", sn.Backup)
	}
	if report != nil {
		report("Downloading " + sn.Backup + "…")
	}
	if err := e.restore(ctx, s, sn, target); err != nil {
		_ = os.RemoveAll(target)
		return "", err
	}
	if _, err := os.Stat(filepath.Join(target, "manifest.json")); err != nil {
		_ = os.RemoveAll(target)
		return "", fmt.Errorf("the copy came back without its manifest")
	}
	return sn.Backup, nil
}

// execTool runs the real program.
func execTool(ctx context.Context, c Cmd) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Prog, c.Args...)
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Dir = c.Dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	sc := bufio.NewScanner(io.TeeReader(stdout, &buf))
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		if c.OnLine != nil {
			c.OnLine(sc.Text())
		}
	}
	if err := cmd.Wait(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndex(msg, "Fatal: "); i >= 0 {
			msg = msg[i:]
		}
		return buf.Bytes(), fmt.Errorf("%s %s: %s", c.Prog, c.Args[0], firstLine(msg, err.Error()))
	}
	return buf.Bytes(), nil
}

func firstLine(s, fallback string) string {
	if s == "" {
		return fallback
	}
	if len(s) > 600 {
		s = s[:600] + "…"
	}
	return s
}
