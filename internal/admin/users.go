package admin

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// User is an account of a server.
type User struct {
	Name   string   `json:"name"`
	UID    int      `json:"uid"`
	Group  string   `json:"group"`
	Groups []string `json:"groups"`
	About  string   `json:"about"`
	Home   string   `json:"home"`
	Shell  string   `json:"shell"`
	// System accounts belong to software.
	System bool `json:"system"`
	Admin  bool `json:"admin"` // may become root through sudo or wheel
	// Password: set, none or locked.
	Password string    `json:"password"`
	Expires  time.Time `json:"expires,omitzero"`
	Last     string    `json:"last,omitempty"`
	Keys     int       `json:"keys"`
}

// Group is a group of accounts.
type Group struct {
	Name    string   `json:"name"`
	GID     int      `json:"gid"`
	Members []string `json:"members"`
	System  bool     `json:"system"`
}

// Accounts lists users and groups.
func Accounts(ctx context.Context, h Host) ([]User, []Group, []string, error) {
	out, err := sh(ctx, h, `echo @@passwd; cat /etc/passwd; echo @@group; cat /etc/group; echo @@shadow; awk -F: '{s="set"; if($2==""||$2=="*"||$2=="!"||$2=="!!"||$2=="!*")s="none"; else if($2 ~ /^!/)s="locked"; print $1":"s":"$8}' /etc/shadow
echo @@min; awk '$1=="UID_MIN"{print $2}' /etc/login.defs 2>/dev/null
echo @@last; { lastlog2 2>/dev/null || lastlog 2>/dev/null; } | tail -n +2 | grep -v 'Never logged in'
echo @@shells; grep '^/' /etc/shells 2>/dev/null
echo @@keys; while IFS=: read -r n _ _ _ _ d _; do f="$d/.ssh/authorized_keys"; [ -f "$f" ] && echo "$n $(grep -cE '^[^#[:space:]]' "$f")"; done </etc/passwd; true`)
	if err != nil {
		return nil, nil, nil, err
	}
	us, gs, shells := parseAccounts(out)
	return us, gs, shells, nil
}

func parseAccounts(out []byte) ([]User, []Group, []string) {
	s := sections(out)
	least, err := strconv.Atoi(strings.TrimSpace(s["min"]))
	if err != nil {
		least = 1000
	}
	system := func(id int) bool { return id != 0 && id < least || id >= 60000 }
	groups := []Group{}
	names := map[int]string{}
	for _, l := range lines(s["group"]) {
		f := strings.Split(l, ":")
		if len(f) < 4 {
			continue
		}
		g := Group{Name: f[0], Members: strings.FieldsFunc(f[3], func(r rune) bool { return r == ',' })}
		if g.Members == nil {
			g.Members = []string{}
		}
		g.GID, _ = strconv.Atoi(f[2])
		g.System = system(g.GID) || g.GID == 0
		names[g.GID] = g.Name
		groups = append(groups, g)
	}
	shadow, keys, last := map[string][]string{}, map[string]int{}, map[string]string{}
	for _, l := range lines(s["shadow"]) {
		f := strings.Split(l, ":")
		shadow[f[0]] = f
	}
	for _, l := range lines(s["keys"]) {
		n, c, _ := strings.Cut(l, " ")
		keys[n], _ = strconv.Atoi(c)
	}
	for _, l := range lines(s["last"]) {
		if f := strings.Fields(l); len(f) > 1 {
			last[f[0]] = strings.Join(f[1:], " ")
		}
	}
	users := []User{}
	for _, l := range lines(s["passwd"]) {
		f := strings.Split(l, ":")
		if len(f) < 7 {
			continue
		}
		u := User{Name: f[0], About: strings.TrimRight(f[4], ","), Home: f[5], Shell: f[6], Groups: []string{}, Password: "none", Keys: keys[f[0]], Last: last[f[0]]}
		u.UID, _ = strconv.Atoi(f[2])
		gid, _ := strconv.Atoi(f[3])
		u.Group, u.System = names[gid], system(u.UID)
		for _, g := range groups {
			if slices.Contains(g.Members, u.Name) {
				u.Groups = append(u.Groups, g.Name)
			}
		}
		u.Admin = u.UID == 0 || slices.ContainsFunc(append([]string{u.Group}, u.Groups...), func(g string) bool { return g == "sudo" || g == "wheel" })
		if sh := shadow[u.Name]; len(sh) > 2 {
			u.Password = sh[1]
			if d, err := strconv.ParseInt(sh[2], 10, 64); err == nil {
				u.Expires = time.Unix(d*86400, 0).UTC()
			}
		}
		users = append(users, u)
	}
	slices.SortStableFunc(users, func(a, b User) int {
		if a.System != b.System {
			if a.System {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return users, groups, lines(s["shells"])
}

// UserChange creates a user or changes one; nil fields stay.
type UserChange struct {
	Name     string    `json:"name"`
	About    *string   `json:"about,omitempty"`
	Shell    *string   `json:"shell,omitempty"`
	Home     string    `json:"home,omitempty"`     // only for a new one
	System   bool      `json:"system,omitempty"`   // only for a new one
	Groups   *[]string `json:"groups,omitempty"`   // besides the user's own
	Admin    *bool     `json:"admin,omitempty"`    // sudo or wheel, whichever the server uses
	Password string    `json:"password,omitempty"` // empty: stays
	Locked   *bool     `json:"locked,omitempty"`
	Expires  *string   `json:"expires,omitempty"` // 2027-01-31; "": never
}

var (
	userRE = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)
	dateRE = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
)

func checkUser(n string) error {
	if !userRE.MatchString(n) {
		return invalidf("%q cannot be a name: small letters, digits, dashes and underscores, a letter first", n)
	}
	return nil
}

func opt(s *string) (given, value string) {
	if s == nil {
		return "", ""
	}
	return "1", *s
}

func optBool(b *bool) string {
	if b == nil {
		return ""
	}
	return strconv.FormatBool(*b)
}

// SaveUser creates (create) or changes a user. A new one that cannot be finished is taken
// away again.
func SaveUser(ctx context.Context, h Host, c UserChange, create bool) error {
	if err := checkUser(c.Name); err != nil {
		return err
	}
	if c.About != nil && strings.ContainsAny(*c.About, ":\n\r") || c.Shell != nil && checkPath(*c.Shell) != nil || c.Home != "" && (checkPath(c.Home) != nil || strings.Contains(c.Home, ":")) {
		return invalidf("the description, home folder and shell have no colons, and paths start at the root")
	}
	if c.Expires != nil && *c.Expires != "" && !dateRE.MatchString(*c.Expires) {
		return invalidf("the last day looks like 2027-01-31")
	}
	if strings.ContainsAny(c.Password, "\n\r\x00") {
		return invalidf("the password is one line")
	}
	gset, glist := "", ""
	if c.Groups != nil {
		for _, g := range *c.Groups {
			if !ownerRE.MatchString(g) || strings.Contains(g, ":") {
				return invalidf("%q is not a group", g)
			}
		}
		gset, glist = "1", strings.Join(*c.Groups, ",")
	}
	if c.Name == "root" && (c.Locked != nil && *c.Locked || c.Admin != nil || c.Groups != nil) {
		return refusedf("root keeps its rights: without it nobody could repair this server")
	}
	aset, about := opt(c.About)
	sset, shell := opt(c.Shell)
	eset, expires := opt(c.Expires)
	_, err := run(ctx, h, []byte(c.Password), `n=$1; create=$2; adm=wheel; getent group sudo >/dev/null 2>&1 && adm=sudo
id=$(id -u "$n" 2>/dev/null)
if [ "${11}" = true ] && ! getent group $adm >/dev/null 2>&1; then # openSUSE has neither group
  groupadd -r $adm || exit 1
  if [ -d /etc/sudoers.d ]; then printf 'Defaults:%%wheel !targetpw\n%%wheel ALL=(ALL:ALL) ALL\n' >/etc/sudoers.d/virtomir-wheel; chmod 440 /etc/sudoers.d/virtomir-wheel; visudo -cq || { rm -f /etc/sudoers.d/virtomir-wheel; exit 1; }; fi
fi
if [ "$create" = true ]; then
  [ -z "$id" ] || { echo "$n is already a user." >&2; exit 1; }
  m=-m; s=; [ "$3" = true ] && { m=-M; s=-r; }
  if [ -n "$4" ]; then useradd $m $s -d "$4" -- "$n" || exit 1; else useradd $m $s -- "$n" || exit 1; fi
  if [ -z "$7" ]; then for b in /bin/bash /bin/sh; do [ -x $b ] && { usermod -s $b -- "$n"; break; }; done; fi
elif [ -z "$id" ]; then echo "This server has no user $n." >&2; exit 44; fi
change() {
  [ -z "$5" ] || usermod -c "$6" -- "$n" || return 1
  [ -z "$7" ] || { [ -x "$8" ] || { echo "$8 is not a program on this server." >&2; return 1; }; usermod -s "$8" -- "$n" || return 1; }
  [ -z "$9" ] || usermod -G "${10}" -- "$n" || return 1
  case ${11} in true) usermod -aG $adm -- "$n" || return 1 ;; false) if id -nG "$n" | tr ' ' '\n' | grep -qx $adm; then gpasswd -d "$n" $adm >/dev/null || return 1; fi ;; esac
  p=$(cat); [ -z "$p" ] || printf '%s:%s\n' "$n" "$p" | chpasswd || return 1
  case ${12} in true) usermod -L -- "$n" || return 1 ;; false) usermod -U -- "$n" || return 1 ;; esac
  [ -z "${13}" ] || usermod -e "${14}" -- "$n" || return 1
}
if ! change "$@"; then [ "$create" != true ] || userdel -r -- "$n" >/dev/null 2>&1; exit 1; fi`,
		c.Name, strconv.FormatBool(create), strconv.FormatBool(c.System), c.Home, aset, about, sset, shell, gset, glist, optBool(c.Admin), optBool(c.Locked), eset, expires)
	return err
}

// DeleteUser removes an account, and with files its home folder and mail.
func DeleteUser(ctx context.Context, h Host, name string, files bool) error {
	if err := checkUser(name); err != nil {
		return err
	}
	if name == "root" {
		return refusedf("a server cannot be without root")
	}
	_, err := sh(ctx, h, `id -u "$1" >/dev/null 2>&1 || { echo "This server has no user $1." >&2; exit 44; }
if pgrep -u "$1" >/dev/null 2>&1; then echo "$1 is signed in or has programs running: end them first." >&2; exit 1; fi
if [ "$2" = true ]; then userdel -r -- "$1" 2>/dev/null || ! id -u "$1" >/dev/null 2>&1; else userdel -- "$1"; fi`, name, strconv.FormatBool(files))
	return err
}

// SaveGroup creates a group or sets the members of one.
func SaveGroup(ctx context.Context, h Host, name string, members []string, create bool) error {
	if err := checkUser(name); err != nil {
		return err
	}
	for _, m := range members {
		if err := checkUser(m); err != nil {
			return err
		}
	}
	_, err := sh(ctx, h, `if [ "$2" = true ]; then groupadd -- "$1" || exit 1; else getent group "$1" >/dev/null || { echo "This server has no group $1." >&2; exit 44; }; fi
gpasswd -M "$3" "$1" >/dev/null`, name, strconv.FormatBool(create), strings.Join(members, ","))
	return err
}

// DeleteGroup removes a group nobody has as their own.
func DeleteGroup(ctx context.Context, h Host, name string) error {
	if err := checkUser(name); err != nil {
		return err
	}
	if slices.Contains([]string{"root", "sudo", "wheel"}, name) {
		return refusedf("the group %s belongs to the system", name)
	}
	_, err := sh(ctx, h, `groupdel -- "$1"`, name)
	return err
}

// Keys are the lines of a user's authorized_keys.
func Keys(ctx context.Context, h Host, user string) ([]string, error) {
	if err := checkUser(user); err != nil {
		return nil, err
	}
	out, err := sh(ctx, h, homeOf+`cat "$d/.ssh/authorized_keys" 2>/dev/null; true`, user)
	return slices.DeleteFunc(lines(string(out)), func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "#") }), err
}

const homeOf = `d=$(getent passwd "$1" | cut -d: -f6); [ -n "$d" ] || { echo "This server has no user $1." >&2; exit 44; }
`

var keyRE = regexp.MustCompile(`^(ssh-(ed25519|rsa|dss)|ecdsa-sha2-nistp(256|384|521)|sk-(ssh-ed25519|ecdsa-sha2-nistp256)@openssh\.com) [A-Za-z0-9+/=]+( [^\n\r]*)?$`)

// SetKey adds a public key to a user, or takes one away.
func SetKey(ctx context.Context, h Host, user, key string, add bool) error {
	if err := checkUser(user); err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	if strings.ContainsAny(key, "\n\r") || key == "" || add && !keyRE.MatchString(key) {
		return invalidf("that is not a public key: it starts with ssh-ed25519, ssh-rsa or ecdsa-sha2 and is one line")
	}
	_, err := sh(ctx, h, homeOf+`[ -d "$d" ] || { echo "$1 has no home folder." >&2; exit 1; }
f="$d/.ssh/authorized_keys"
if [ "$3" = true ]; then
  if [ ! -d "$d/.ssh" ]; then mkdir -m 700 "$d/.ssh" && chown "$1:" "$d/.ssh" || exit 1; fi
  [ -e "$f" ] || { : >"$f"; chmod 600 "$f"; chown "$1:" "$f"; }
  grep -qxF -- "$2" "$f" || { [ -z "$(tail -c1 "$f")" ] || echo >>"$f"; printf '%s\n' "$2" >>"$f"; }
  command -v restorecon >/dev/null 2>&1 && restorecon -R "$d/.ssh" >/dev/null 2>&1; true
elif [ -f "$f" ]; then t=$(mktemp); grep -vxF -- "$2" "$f" >"$t"; [ $? -le 1 ] || { rm -f "$t"; exit 1; }; cat "$t" >"$f"; rm -f "$t"; fi`, user, key, strconv.FormatBool(add))
	return err
}

// ---- cron ----------------------------------------------------------------------------------

// CronTab is a table of scheduled commands: a user's, or a file of the system's.
type CronTab struct {
	Owner string `json:"owner,omitempty"` // of a user's table
	Path  string `json:"path,omitempty"`  // of a system file, changed with the editor
	Text  string `json:"text"`
	Jobs  int    `json:"jobs"`
}

// CronTabs lists them.
func CronTabs(ctx context.Context, h Host) ([]CronTab, bool, error) {
	out, err := sh(ctx, h, `command -v crontab >/dev/null 2>&1 && echo yes
for d in /var/spool/cron/crontabs /var/spool/cron/tabs /var/spool/cron; do [ -d "$d" ] || continue; for f in "$d"/*; do [ -f "$f" ] || continue; echo "@@u:$(basename "$f")"; crontab -l -u "$(basename "$f")" 2>/dev/null; done; done
for f in /etc/crontab /etc/cron.d/*; do [ -f "$f" ] || continue; echo "@@f:$f"; head -c 100000 "$f"; echo; done; true`)
	if err != nil {
		return nil, false, err
	}
	s := sections(out)
	list := []CronTab{}
	for k, text := range s {
		kind, name, ok := strings.Cut(k, ":")
		if !ok {
			continue
		}
		c := CronTab{Text: text}
		if kind == "u" {
			c.Owner = name
		} else {
			c.Path = name
		}
		for _, l := range lines(text) {
			l = strings.TrimSpace(l)
			if !strings.HasPrefix(l, "#") && (strings.HasPrefix(l, "@") || len(strings.Fields(l)) > 5) {
				c.Jobs++
			}
		}
		list = append(list, c)
	}
	slices.SortFunc(list, func(a, b CronTab) int { return strings.Compare(a.Path+a.Owner, b.Path+b.Owner) })
	return list, strings.TrimSpace(s[""]) == "yes", nil
}

// SaveCron replaces a user's table; cron itself refuses one it cannot read.
func SaveCron(ctx context.Context, h Host, user, text string) error {
	if err := checkUser(user); err != nil {
		return err
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_, err := run(ctx, h, []byte(text), `id -u "$1" >/dev/null 2>&1 || { echo "This server has no user $1." >&2; exit 44; }
command -v crontab >/dev/null 2>&1 || { echo "cron is not installed: make a systemd timer, or install cron." >&2; exit 1; }
t=$(mktemp); cat >"$t"; chown "$1" "$t"; if [ -s "$t" ]; then crontab -u "$1" "$t"; else crontab -r -u "$1" 2>/dev/null; true; fi; r=$?; rm -f "$t"; exit $r`, user)
	return err
}

// Timer runs a command on systemd's calendar.
type Timer struct {
	Name     string `json:"name"`
	Calendar string `json:"calendar"` // daily, Mon *-*-* 03:00, …
	Command  string `json:"command"`
	User     string `json:"user,omitempty"`
	About    string `json:"about,omitempty"`
	Missed   bool   `json:"missed"` // made up for after a time switched off
}

var timerRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,60}$`)

// SaveTimer writes the service and the timer and starts it.
func SaveTimer(ctx context.Context, h Host, t Timer) error {
	switch {
	case !timerRE.MatchString(t.Name):
		return invalidf("the name takes small letters, digits, dashes and underscores")
	case strings.TrimSpace(t.Command) == "" || strings.ContainsAny(t.Command, "\n\r"):
		return invalidf("the command is one line")
	case t.Calendar == "" || strings.ContainsAny(t.Calendar, "\n\r"):
		return invalidf("say when it runs")
	case strings.ContainsAny(t.About, "\n\r"):
		return invalidf("the description is one line")
	case t.User != "" && checkUser(t.User) != nil:
		return checkUser(t.User)
	}
	about := t.About
	if about == "" {
		about = t.Name
	}
	about = strings.ReplaceAll(about, "%", "%%")
	// The command goes to a shell as one word of the unit's: % and $ are systemd's own there.
	cmd := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(t.Command)
	svc := "[Unit]\nDescription=" + about + "\n\n[Service]\nType=oneshot\n"
	if t.User != "" {
		svc += "User=" + t.User + "\n"
	}
	svc += "ExecStart=/bin/sh -c \"" + cmd + "\"\n"
	tim := "[Unit]\nDescription=" + about + "\n\n[Timer]\nOnCalendar=" + t.Calendar + "\nPersistent=" + strconv.FormatBool(t.Missed) + "\n\n[Install]\nWantedBy=timers.target\n"
	if _, err := sh(ctx, h, needSystemd+`why=$(systemd-analyze calendar -- "$1" 2>&1) || { echo "That is not a time systemd knows: $why" >&2; exit 1; }
[ -z "$3" ] || id -u "$3" >/dev/null 2>&1 || { echo "This server has no user $3." >&2; exit 1; }
for x in service timer; do p=$(systemctl show --value -p FragmentPath -- "$2.$x"); case $p in ''|"/etc/systemd/system/$2.$x") ;; *) echo "$2.$x belongs to a package: take another name." >&2; exit 1 ;; esac; done`, t.Calendar, t.Name, t.User); err != nil {
		return err
	}
	if err := SaveUnit(ctx, h, t.Name+".service", svc, false); err != nil {
		return err
	}
	if err := SaveUnit(ctx, h, t.Name+".timer", tim, false); err != nil {
		return err
	}
	_, err := sh(ctx, h, `systemctl enable "$1.timer" && systemctl restart "$1.timer"`, t.Name)
	return err
}
