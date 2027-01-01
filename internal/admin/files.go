package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// File is an entry of a folder.
type File struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Type    string    `json:"type"` // file, folder, link, other
	Size    int64     `json:"sizeBytes"`
	Mode    string    `json:"mode"` // octal, like 0644
	Owner   string    `json:"owner"`
	Group   string    `json:"group"`
	Changed time.Time `json:"changed"`
	Target  string    `json:"target,omitempty"`
	// Folder: a link that leads to a folder.
	Folder bool `json:"folder"`
}

func checkPath(p string) error {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\n") || len(p) > 4000 || !utf8.ValidString(p) {
		return invalidf("a path starts at the root, like /etc/hosts")
	}
	return nil
}

// kept are the folders a system does not live without; they are not moved, deleted or given
// to somebody else as a whole.
var kept = []string{"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64", "/opt", "/proc", "/root", "/run", "/sbin", "/srv", "/sys", "/tmp", "/usr", "/usr/bin", "/usr/lib", "/usr/lib64", "/usr/sbin", "/usr/share", "/var", "/var/lib", "/var/log", "/var/spool", "/boot/efi", "/etc/systemd", "/etc/ssh"}

func changeable(paths ...string) error {
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return err
		}
		if c := path.Clean(p); slices.Contains(kept, c) {
			return refusedf("%s belongs to the system: open it and choose what is inside", c)
		}
	}
	return nil
}

// Folder lists a folder.
func Folder(ctx context.Context, h Host, dir string) ([]File, error) {
	if err := checkPath(dir); err != nil {
		return nil, err
	}
	dir = path.Clean(dir)
	if w, ok := h.(Windows); ok {
		return w.folder(ctx, dir)
	}
	// stat names a file with a line break in several lines; such a one is left out.
	out, err := sh(ctx, h, `cd -- "$1" 2>/dev/null || { [ -e "$1" ] && { echo "$1 is not a folder, or may not be opened." >&2; exit 1; }; echo "$1 is not there." >&2; exit 44; }
find . -mindepth 1 -maxdepth 1 -exec stat -c '@%F	%s	%a	%U	%G	%Y	%n' {} + 2>/dev/null | head -5000
echo @@links; find . -mindepth 1 -maxdepth 1 -type l 2>/dev/null | head -2000 | while IFS= read -r l; do d=; [ -d "$l" ] && d=d; printf '%s\t%s\t%s\n' "$l" "$d" "$(readlink -- "$l")"; done; true`, dir)
	if err != nil {
		return nil, err
	}
	s := sections(out)
	type link struct {
		dir    bool
		target string
	}
	links := map[string]link{}
	for _, l := range lines(s["links"]) {
		if f := strings.SplitN(l, "\t", 3); len(f) == 3 {
			links[strings.TrimPrefix(f[0], "./")] = link{f[1] == "d", f[2]}
		}
	}
	list := []File{}
	for _, l := range lines(s[""]) {
		f := strings.SplitN(l, "\t", 7)
		if len(f) < 7 || f[0] == "" || f[0][0] != '@' {
			continue
		}
		name := strings.TrimPrefix(f[6], "./")
		e := File{Name: name, Path: path.Join(dir, name), Owner: f[3], Group: f[4], Mode: strings.Repeat("0", max(0, 4-len(f[2]))) + f[2], Type: "other"}
		e.Size, _ = strconv.ParseInt(f[1], 10, 64)
		at, _ := strconv.ParseInt(f[5], 10, 64)
		e.Changed = time.Unix(at, 0).UTC()
		switch {
		case strings.HasPrefix(f[0], "@regular"):
			e.Type = "file"
		case f[0] == "@directory":
			e.Type, e.Folder = "folder", true
		case f[0] == "@symbolic link":
			e.Type, e.Target, e.Folder = "link", links[name].target, links[name].dir
		}
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b File) int {
		if a.Folder != b.Folder {
			if a.Folder {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return list, nil
}

// MaxText is the largest file the editor opens.
const MaxText = 1 << 20

// Text is a file for the editor. Hash is what it has to be still when it is saved.
type Text struct {
	Path    string    `json:"path"`
	Content string    `json:"content"`
	Hash    string    `json:"hash"`
	Exists  bool      `json:"exists"`
	Mode    string    `json:"mode"`
	Owner   string    `json:"owner"`
	Changed time.Time `json:"changed,omitzero"`
	// Check names what looks the file over before a change counts (nginx -t, visudo -c …).
	Check string `json:"check,omitempty"`
	// Units use the file: they can be reloaded after a change.
	Units    []string `json:"units"`
	Versions []string `json:"versions"`
}

func hashOf(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// ReadText opens a file for the editor; one that is not there yet is empty.
func ReadText(ctx context.Context, h Host, p string) (Text, error) {
	if err := checkPath(p); err != nil {
		return Text{}, err
	}
	p = path.Clean(p)
	out, err := sh(ctx, h, `if [ -d "$1" ]; then echo "$1 is a folder." >&2; exit 1; fi
if [ ! -e "$1" ]; then echo new; exit 0; fi
[ -f "$1" ] || { echo "$1 is not a regular file." >&2; exit 1; }
n=$(stat -Lc %s -- "$1"); [ "$n" -le "$2" ] || { echo "$1 is too large for the editor ($n bytes): download it instead." >&2; exit 1; }
stat -Lc '%a %U:%G %Y' -- "$1"; cat -- "$1"`, p, strconv.Itoa(MaxText))
	if err != nil {
		return Text{}, err
	}
	t := Text{Path: p, Units: []string{}, Versions: []string{}}
	head, body, _ := strings.Cut(string(out), "\n")
	if head != "new" {
		if !utf8.ValidString(body) || strings.Contains(body, "\x00") {
			return Text{}, refusedf("%s is not a text file: download it instead", p)
		}
		f := append(strings.Fields(head), "", "", "")
		at, _ := strconv.ParseInt(f[2], 10, 64)
		t.Exists, t.Content, t.Hash, t.Mode, t.Owner, t.Changed = true, body, hashOf([]byte(body)), f[0], f[1], time.Unix(at, 0).UTC()
	}
	if c := checkerOf(p); c != nil {
		t.Check, t.Units = c.says, c.units
	}
	if vs, err := Versions(ctx, h, p); err == nil {
		t.Versions = vs
	}
	return t, nil
}

// checker looks a configuration over with the program it is for.
type checker struct {
	match  *regexp.Regexp
	says   string // the command, as people know it
	script string // $1 is the file; fails with a reason
	units  []string
}

var checkers = []checker{
	{regexp.MustCompile(`^/etc/sudoers($|\.d/)`), "visudo -c", `visudo -cq && visudo -cf "$1"`, nil},
	{regexp.MustCompile(`^/etc/ssh/sshd_config($|\.d/)`), "sshd -t", `mkdir -p /run/sshd; "$(command -v sshd)" -t`, []string{"ssh.service", "sshd.service"}},
	{regexp.MustCompile(`^/etc/nginx/`), "nginx -t", `nginx -t -q`, []string{"nginx.service"}},
	{regexp.MustCompile(`^/etc/(apache2|httpd)/`), "apachectl configtest", `if command -v apache2ctl >/dev/null; then apache2ctl configtest; else apachectl configtest; fi`, []string{"apache2.service", "httpd.service"}},
	{regexp.MustCompile(`^/etc/caddy/Caddyfile$`), "caddy validate", `caddy validate --adapter caddyfile --config "$1"`, []string{"caddy.service"}},
	{regexp.MustCompile(`^/etc/haproxy/haproxy\.cfg$`), "haproxy -c", `haproxy -c -q -f "$1"`, []string{"haproxy.service"}},
	{regexp.MustCompile(`^/etc/php/.*/fpm/|^/etc/php-fpm`), "php-fpm -t", `f=$(ls /usr/sbin/php-fpm* 2>/dev/null | head -1); [ -z "$f" ] || "$f" -t`, []string{"php-fpm.service"}},
	{regexp.MustCompile(`^/etc/(my\.cnf|mysql/|my\.cnf\.d/)`), "mysqld --validate-config", `if command -v mariadbd >/dev/null; then mariadbd --help --verbose >/dev/null; elif command -v mysqld >/dev/null; then mysqld --validate-config; fi`, []string{"mariadb.service", "mysql.service", "mysqld.service"}},
	{regexp.MustCompile(`^/etc/samba/smb\.conf$`), "testparm -s", `testparm -s "$1" >/dev/null`, []string{"smbd.service", "smb.service"}},
	{regexp.MustCompile(`^/etc/exports($|\.d/)`), "exportfs -r", `exportfs -r`, []string{"nfs-server.service"}},
	{regexp.MustCompile(`^/etc/(bind/|named\.conf|named/)`), "named-checkconf", `named-checkconf`, []string{"named.service", "bind9.service"}},
	{regexp.MustCompile(`^/etc/dnsmasq\.(conf$|d/)`), "dnsmasq --test", `dnsmasq --test`, []string{"dnsmasq.service"}},
	{regexp.MustCompile(`^/etc/(dhcp/dhcpd\.conf$|dhcpd\.conf$)`), "dhcpd -t", `dhcpd -t -q -cf "$1"`, []string{"isc-dhcp-server.service", "dhcpd.service"}},
	{regexp.MustCompile(`^/etc/squid/`), "squid -k parse", `squid -k parse`, []string{"squid.service"}},
	{regexp.MustCompile(`^/etc/postfix/`), "postfix check", `postfix check`, []string{"postfix.service"}},
	{regexp.MustCompile(`^/etc/dovecot/`), "doveconf -n", `doveconf -n >/dev/null`, []string{"dovecot.service"}},
	{regexp.MustCompile(`^/etc/fail2ban/`), "fail2ban-client -t", `fail2ban-client -t`, []string{"fail2ban.service"}},
	{regexp.MustCompile(`^/etc/fstab$`), "findmnt --verify", `findmnt --verify --tab-file "$1"`, nil},
	{regexp.MustCompile(`^/etc/nftables\.conf$|^/etc/nftables/`), "nft -c", `nft -c -f "$1"`, []string{"nftables.service"}},
	{regexp.MustCompile(`^/etc/chrony(\.conf$|/)`), "chronyd -p", `chronyd -p >/dev/null`, []string{"chrony.service", "chronyd.service"}},
	{regexp.MustCompile(`^/etc/(crontab$|cron\.d/)`), "crontab -T", `! crontab -h 2>&1 | grep -q -- ' -T' || crontab -T "$1"`, nil},
	{regexp.MustCompile(`^/etc/sysctl(\.conf$|\.d/)`), "sysctl -p", `sysctl -q -p "$1"`, nil},
	{regexp.MustCompile(`^/etc/netplan/`), "netplan generate", `netplan generate`, nil},
	{regexp.MustCompile(`^/etc/redis`), "", ``, []string{"redis-server.service", "redis.service"}},
	{regexp.MustCompile(`^/etc/postgresql/|^/var/lib/pgsql/.*\.conf$`), "", ``, []string{"postgresql.service"}},
	{regexp.MustCompile(`\.ya?ml$|\.json$`), "", ``, nil},
}

func checkerOf(p string) *checker {
	for i := range checkers {
		if checkers[i].match.MatchString(p) {
			c := checkers[i]
			if c.units == nil {
				c.units = []string{}
			}
			return &c
		}
	}
	return nil
}

// versionsDir keeps, on the server itself, what a file was before each change from here.
const versionsDir = "/var/lib/virtomir-admin/versions"

const maxVersions = 30

// SaveText replaces a file. Hash is of the content it replaces ("" for a new file): one that
// somebody else changed meanwhile is not overwritten. The old content is kept as a version,
// owner and permissions stay, and where the software can check its configuration, one it does
// not take is put back at once.
func SaveText(ctx context.Context, h Host, p, content, hash string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	if len(content) > MaxText {
		return invalidf("the file is too large for the editor")
	}
	p = path.Clean(p)
	check := ""
	if c := checkerOf(p); c != nil {
		check = c.script
	}
	_, err := run(ctx, h, []byte(content), `f=$1; want=$2
if [ -L "$f" ]; then f=$(readlink -f -- "$f") || { echo "$1 leads nowhere." >&2; exit 1; }; fi
new=$(mktemp) || exit 1; cat >"$new"
if [ -e "$f" ]; then
  [ -f "$f" ] || { echo "$f is not a regular file." >&2; exit 1; }
  is=$(sha256sum <"$f" | cut -d' ' -f1)
  [ "$is" = "$want" ] || { echo "$1 was changed on the server since it was opened." >&2; rm -f "$new"; exit 45; }
  umask 077; v="$3$f"; mkdir -p "$v" && old="$v/$(date +%Y%m%dT%H%M%S)" && cp -p -- "$f" "$old" || { echo "The old version cannot be kept, so nothing was changed." >&2; exit 1; }
  ls -1 "$v" | head -n -"$4" | while IFS= read -r x; do rm -f -- "$v/$x"; done
  t=$(mktemp -- "$f.XXXXXX") && cp -p -- "$f" "$t" && cat "$new" >"$t" && mv -f -- "$t" "$f" || { why=$?; rm -f "$t" "$new"; echo "$1 cannot be written." >&2; exit $why; }
else
  [ -z "$want" ] || { echo "$1 is no longer on the server." >&2; rm -f "$new"; exit 45; }
  old=; umask 022; cat "$new" >"$f" || { rm -f "$new"; exit 1; }
fi
rm -f "$new"
command -v restorecon >/dev/null 2>&1 && restorecon "$f" >/dev/null 2>&1
check() { `+orTrue(check)+`
}
if ! why=$(check "$f" 2>&1); then
  if [ -n "$old" ]; then t=$(mktemp -- "$f.XXXXXX") && cp -p -- "$old" "$t" && mv -f -- "$t" "$f" && rm -f -- "$old"; else rm -f -- "$f"; fi
  command -v restorecon >/dev/null 2>&1 && restorecon "$f" >/dev/null 2>&1
  echo "Not saved, the old version is in place. The check says:" >&2; printf '%s\n' "$why" | tail -5 >&2; exit 1
fi`, p, hash, versionsDir, strconv.Itoa(maxVersions))
	return err
}

func orTrue(s string) string {
	if s == "" {
		return "true"
	}
	return s
}

var versionRE = regexp.MustCompile(`^\d{8}T\d{6}$`)

// Versions are the earlier contents that are kept, the newest first.
func Versions(ctx context.Context, h Host, p string) ([]string, error) {
	if err := checkPath(p); err != nil {
		return nil, err
	}
	out, err := sh(ctx, h, `f=$(readlink -f -- "$2" || echo "$2"); ls -1r "$1$f" 2>/dev/null | head -100; true`, versionsDir, path.Clean(p))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(lines(string(out)), func(s string) bool { return !versionRE.MatchString(s) }), nil
}

// Version is the content of an earlier version.
func Version(ctx context.Context, h Host, p, v string) (string, error) {
	if err := checkPath(p); err != nil {
		return "", err
	}
	if !versionRE.MatchString(v) {
		return "", invalidf("that is not a version")
	}
	out, err := sh(ctx, h, `f=$(readlink -f -- "$2" || echo "$2"); [ -f "$1$f/$3" ] || { echo "This version is no longer kept." >&2; exit 44; }; cat -- "$1$f/$3"`, versionsDir, path.Clean(p), v)
	return string(out), err
}

// FileChange is something done to files and folders.
type FileChange struct {
	Action string   `json:"action"` // folder, delete, move, copy, mode, pack, unpack
	Paths  []string `json:"paths"`
	To     string   `json:"to,omitempty"`
	Mode   string   `json:"mode,omitempty"`
	Owner  string   `json:"owner,omitempty"`
	Deep   bool     `json:"deep,omitempty"` // mode and owner of everything inside, too
}

var (
	modeRE  = regexp.MustCompile(`^[0-7]{3,4}$`)
	ownerRE = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63})?$`)
)

// Change does it; nothing that is there is overwritten.
func Change(ctx context.Context, h Host, c FileChange) error {
	if len(c.Paths) == 0 || len(c.Paths) > 500 {
		return invalidf("choose the files")
	}
	for _, p := range c.Paths {
		if err := checkPath(p); err != nil {
			return err
		}
	}
	script, args := "", []string{}
	switch c.Action {
	case "folder":
		script = `for p; do [ ! -e "$p" ] || { echo "$p is already there." >&2; exit 1; }; mkdir -p -- "$p" || exit 1; done`
	case "delete":
		if err := changeable(c.Paths...); err != nil {
			return err
		}
		// A mount inside is somebody else's data: --one-file-system leaves it alone.
		script = `for p; do r=$(readlink -f -- "$(dirname -- "$p")")/$(basename -- "$p"); if mountpoint -q -- "$r" 2>/dev/null; then echo "$p is a mounted file system: unmount it first." >&2; exit 1; fi; rm -rf --one-file-system -- "$p" || exit 1; done`
	case "move", "copy":
		if err := checkPath(c.To); err != nil {
			return err
		}
		if c.Action == "move" {
			if err := changeable(c.Paths...); err != nil {
				return err
			}
		}
		args = []string{c.Action, c.To}
		script = `a=$1; to=$2; shift 2
[ $# = 1 ] || [ -d "$to" ] || { echo "$to is not a folder." >&2; exit 1; }
for p; do d=$to; [ -d "$to" ] && d=${to%/}/$(basename -- "$p"); if [ -e "$d" ] || [ -L "$d" ]; then echo "$d is already there." >&2; exit 1; fi
if [ "$a" = move ]; then mv -n -- "$p" "$d" || exit 1; else cp -a -- "$p" "$d" || exit 1; fi; done`
	case "mode":
		if err := changeable(c.Paths...); err != nil {
			return err
		}
		if c.Mode == "" && c.Owner == "" || c.Mode != "" && !modeRE.MatchString(c.Mode) || c.Owner != "" && !ownerRE.MatchString(c.Owner) {
			return invalidf("permissions look like 0644, an owner like www-data:www-data")
		}
		args = []string{c.Mode, c.Owner, strconv.FormatBool(c.Deep)}
		// Inside a folder, files do not become executable because the folder has to be.
		script = `m=$1; o=$2; r=; [ "$3" = true ] && r=-R; shift 3
if [ -n "$o" ]; then chown -h $r -- "$o" "$@" || exit 1; fi
[ -z "$m" ] && exit 0
if [ -z "$r" ]; then chmod -- "$m" "$@"; else for p; do find "$p" -type d -exec chmod -- "$m" {} + || exit 1; find "$p" -type f -exec chmod -- "$(printf '%o' $((0$m & ~0111)))" {} + || exit 1; done; fi`
	case "pack":
		if err := checkPath(c.To); err != nil {
			return err
		}
		if !strings.HasSuffix(c.To, ".tar.gz") {
			return invalidf("the archive's name ends with .tar.gz")
		}
		dir := path.Dir(path.Clean(c.Paths[0]))
		args = []string{c.To, dir}
		for i, p := range c.Paths {
			if path.Dir(path.Clean(p)) != dir {
				return invalidf("the files to pack are in one folder")
			}
			c.Paths[i] = "./" + path.Base(p)
		}
		script = needTar + `to=$1; cd -- "$2" || exit 1; shift 2; [ ! -e "$to" ] || { echo "$to is already there." >&2; exit 1; }; tar -czf "$to" -- "$@"`
	case "unpack":
		if err := checkPath(c.To); err != nil {
			return err
		}
		args = []string{c.To}
		script = needTar + `to=$1; shift; mkdir -p -- "$to" || exit 1
for p; do case $p in
*.zip) command -v unzip >/dev/null || { echo "unzip is not installed on this server." >&2; exit 1; }; unzip -qn -- "$p" -d "$to" || exit 1 ;;
*.tar|*.tar.*|*.tgz|*.txz|*.tzst|*.tbz2) tar -xkf "$p" -C "$to" --no-same-owner || exit 1 ;;
*) echo "$p is not an archive (zip, tar, tar.gz, tar.xz, tar.zst)." >&2; exit 1 ;; esac; done`
	default:
		return invalidf("files know folder, delete, move, copy, mode, pack and unpack, not %q", c.Action)
	}
	_, err := sh(ctx, h, script, append(args, c.Paths...)...)
	return err
}

const needTar = `command -v tar >/dev/null 2>&1 || { echo "tar is not installed on this server." >&2; exit 1; }
`

// chunk is how much of a file travels in one call.
const chunk = 1 << 20

// pipe hands what a script prints over as it comes; a guest agent cannot, so there the script
// ends first and its output is fetched.
func pipe(ctx context.Context, h Host, script string, w io.Writer, args ...string) error {
	if s, ok := h.(Streamer); ok {
		var said tail
		code, err := s.Stream(ctx, scriptCmd(nil, script, args), w, &said)
		if err == nil && code != 0 {
			err = failed(Result{Err: said.b, Code: code})
		}
		return err
	}
	out, err := sh(ctx, h, `umask 077; VM_OUT=$(mktemp /var/tmp/virtomir.XXXXXX) || exit 1; ( `+script+`
) >"$VM_OUT"; c=$?; [ $c = 0 ] || { rm -f "$VM_OUT"; exit $c; }; echo "$VM_OUT"`, args...)
	if err != nil {
		return err
	}
	f := strings.TrimSpace(string(out))
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		_, _ = sh(c, h, `rm -f -- "$1"`, f)
	}()
	return Download(ctx, h, f, w)
}

// Download writes a file to w.
func Download(ctx context.Context, h Host, p string, w io.Writer) error {
	if err := checkPath(p); err != nil {
		return err
	}
	const look = `[ -f "$1" ] || { echo "$1 is not a file that can be downloaded." >&2; exit 44; }; `
	if _, ok := h.(Streamer); ok {
		return pipe(ctx, h, look+`exec cat -- "$1"`, w, p)
	}
	for off := int64(0); ; off += chunk {
		b, err := sh(ctx, h, look+`tail -c "+$2" -- "$1" | head -c "$3"`, p, strconv.FormatInt(off+1, 10), strconv.Itoa(chunk))
		if err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
		if len(b) < chunk {
			return nil
		}
	}
}

// Upload writes r to a file; it only takes its name once it is whole.
func Upload(ctx context.Context, h Host, p string, r io.Reader, overwrite bool) error {
	if err := checkPath(p); err != nil {
		return err
	}
	out, err := sh(ctx, h, `d=$(dirname -- "$1"); [ -d "$d" ] || { echo "$d is not there." >&2; exit 44; }
[ ! -d "$1" ] || { echo "$1 is a folder." >&2; exit 1; }
[ "$2" = true ] || [ ! -e "$1" ] || { echo "$1 is already there." >&2; exit 45; }
mktemp -- "$d/.upload.XXXXXX"`, p, strconv.FormatBool(overwrite))
	if err != nil {
		return err
	}
	tmp := strings.TrimSpace(string(out))
	drop := func(err error) error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		_, _ = sh(c, h, `rm -f -- "$1"`, tmp)
		return err
	}
	buf := make([]byte, chunk)
	for {
		n, rerr := io.ReadFull(r, buf)
		if n > 0 {
			if _, err := run(ctx, h, buf[:n], `cat >>"$1"`, tmp); err != nil {
				return drop(err)
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			return drop(rerr)
		}
	}
	if _, err := sh(ctx, h, `if [ -e "$2" ]; then chmod --reference="$2" -- "$1"; chown --reference="$2" -- "$1"; else chmod 644 -- "$1"; fi; mv -f -- "$1" "$2" || exit 1; command -v restorecon >/dev/null 2>&1 && restorecon -- "$2" >/dev/null 2>&1; true`, tmp, p); err != nil {
		return drop(err)
	}
	return nil
}
