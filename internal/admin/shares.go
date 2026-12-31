package admin

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Share is a folder that others mount: over Samba by its name, over NFS by its path.
type Share struct {
	Kind string `json:"kind"` // samba, nfs
	Name string `json:"name,omitempty"`
	Path string `json:"path"`
	// Clients are networks or addresses (NFS), empty: everybody.
	Clients []string `json:"clients"`
	// Users who may (Samba); empty: every user with a Samba password.
	Users    []string `json:"users"`
	Guests   bool     `json:"guests"` // Samba: without signing in
	ReadOnly bool     `json:"readOnly"`
	Comment  string   `json:"comment,omitempty"`
	// Root of a client stays root (NFS).
	Root bool `json:"root"`
}

// Shares are all of them, and who has a password for Samba.
type Shares struct {
	Shares     []Share  `json:"shares"`
	SambaUsers []string `json:"sambaUsers"`
	Samba      bool     `json:"samba"`
	NFS        bool     `json:"nfs"`
	Clients    []string `json:"clients"` // who is connected now
}

// SharesOf reads both servers' shares.
func SharesOf(ctx context.Context, h Host) (Shares, error) {
	out, err := sh(ctx, h, `echo @@samba; if command -v testparm >/dev/null 2>&1; then echo '#yes'; testparm -s 2>/dev/null; fi
echo @@users; command -v pdbedit >/dev/null 2>&1 && pdbedit -L 2>/dev/null | cut -d: -f1
echo @@nfs; if command -v exportfs >/dev/null 2>&1; then echo '#yes'; cat /etc/exports /etc/exports.d/*.exports 2>/dev/null; fi
echo @@clients; command -v smbstatus >/dev/null 2>&1 && smbstatus -b 2>/dev/null | awk 'f&&NF{print "samba " $2 " " $4} /^---/{f=1}'; ls /proc/fs/nfsd/clients 2>/dev/null | while read -r c; do sed -n 's/^address: "\(.*\)"/nfs \1/p' "/proc/fs/nfsd/clients/$c/info"; done; true`)
	if err != nil {
		return Shares{}, err
	}
	s := sections(out)
	r := Shares{Shares: []Share{}, SambaUsers: lines(s["users"]), Clients: lines(s["clients"]), Samba: strings.HasPrefix(s["samba"], "#yes"), NFS: strings.HasPrefix(s["nfs"], "#yes")}
	var cur *Share
	flush := func() {
		if cur != nil && cur.Path != "" && !slices.Contains([]string{"global", "homes", "printers", "print$"}, cur.Name) {
			r.Shares = append(r.Shares, *cur)
		}
	}
	for _, l := range lines(s["samba"]) {
		l = strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(l, "["); ok {
			flush()
			cur = &Share{Kind: "samba", Name: strings.TrimSuffix(n, "]"), ReadOnly: true, Users: []string{}, Clients: []string{}}
			continue
		}
		k, v, ok := strings.Cut(l, " = ")
		if !ok || cur == nil {
			continue
		}
		switch strings.ToLower(k) {
		case "path":
			cur.Path = v
		case "comment":
			cur.Comment = v
		case "read only":
			cur.ReadOnly = v == "Yes"
		case "guest ok":
			cur.Guests = v == "Yes"
		case "valid users":
			cur.Users = strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' })
		case "hosts allow":
			cur.Clients = strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' })
		}
	}
	flush()
	for _, l := range lines(s["nfs"]) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "#") {
			continue
		}
		p, rest := l, ""
		if q, ok := strings.CutPrefix(l, `"`); ok {
			p, rest, _ = strings.Cut(q, `"`)
		} else if i := strings.IndexAny(l, " \t"); i > 0 {
			p, rest = l[:i], l[i:]
		}
		x := Share{Kind: "nfs", Path: unescape(p), Clients: []string{}, Users: []string{}, ReadOnly: true}
		for _, c := range strings.Fields(rest) {
			who, o, _ := strings.Cut(strings.TrimSuffix(c, ")"), "(")
			opts := strings.Split(o, ",")
			if slices.Contains(opts, "rw") {
				x.ReadOnly = false
			}
			if slices.Contains(opts, "no_root_squash") {
				x.Root = true
			}
			if who != "*" && who != "" {
				x.Clients = append(x.Clients, who)
			}
		}
		r.Shares = append(r.Shares, x)
	}
	return r, nil
}

var shareRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,60}$`)

func (s Share) check() error {
	if err := checkPath(s.Path); err != nil {
		return err
	}
	if strings.ContainsAny(s.Path, "\"\n\t\\%") || slices.Contains(systemPaths, s.Path) {
		return invalidf("%s cannot be shared", s.Path)
	}
	for _, c := range s.Clients {
		_, e1 := netip.ParsePrefix(c)
		_, e2 := netip.ParseAddr(c)
		if e1 != nil && e2 != nil && !domainRE.MatchString(c) {
			return invalidf("%q is not a network, an address or a name", c)
		}
	}
	for _, u := range s.Users {
		if !regexp.MustCompile(`^[@+]?[A-Za-z0-9_][A-Za-z0-9_.\\-]{0,63}$`).MatchString(u) {
			return invalidf("%q is not a user", u)
		}
	}
	switch s.Kind {
	case "samba":
		if !shareRE.MatchString(s.Name) || slices.Contains([]string{"global", "homes", "printers", "print$"}, strings.ToLower(s.Name)) {
			return invalidf("the name of a share has letters, digits, spaces and dashes")
		}
		if strings.ContainsAny(s.Comment, "\r\n") {
			return invalidf("the comment is one line")
		}
	case "nfs":
		if len(s.Clients) == 0 && !s.ReadOnly && s.Root {
			return refusedf("everybody could write as root: name the clients")
		}
	default:
		return invalidf("a share is samba or nfs")
	}
	return nil
}

// putShare replaces the share in its server's file; with text empty it goes. The server's own
// check decides, and a file it does not take is put back.
const putShare = `text=$(mktemp); cat >"$text"; new=$(mktemp)
if [ "$1" = samba ]; then f=$(readlink -f /etc/samba/smb.conf); [ -f "$f" ] || { echo "Samba is not installed on this server." >&2; exit 1; }
awk -v n="$2" 'BEGIN{n=tolower(n)} /^[ \t]*\[/{s=$0; gsub(/^[ \t]*\[|\][ \t]*$/,"",s); skip=(tolower(s)==n)} !skip{print}' "$f" >"$new" || exit 1; cat "$text" >>"$new"
testparm -s "$new" >/dev/null 2>"$text" || { echo "Not saved. Samba says:" >&2; tail -4 "$text" >&2; rm -f "$new" "$text"; exit 1; }
else command -v exportfs >/dev/null || { echo "The NFS server is not installed on this server." >&2; exit 1; }; f=/etc/exports; touch $f
awk -v p="$2" '{l=$0; sub(/^[ \t]+/,"",l); k=l; if (k~/^"/){k=substr(k,2); sub(/".*/,"",k)} else sub(/[ \t].*/,"",k); gsub(/\\040/," ",k)} k!=p{print}' $f >"$new" || exit 1; cat "$text" >>"$new"; fi
v=` + versionsDir + `$f; umask 077; mkdir -p "$v"; old="$v/$(date +%Y%m%dT%H%M%S)"; cp -p "$f" "$old"; umask 022; cat "$new" >"$f"; rm -f "$new" "$text"
if [ "$1" = nfs ]; then why=$(exportfs -ra 2>&1) || { cat "$old" >"$f"; exportfs -ra 2>/dev/null; echo "Not saved. NFS says:" >&2; echo "$why" >&2; exit 1; }; systemctl enable --now nfs-server >/dev/null 2>&1; exit 0; fi
for u in smbd smb; do [ "$(systemctl show --value -p LoadState $u 2>/dev/null)" = loaded ] && { systemctl enable $u >/dev/null 2>&1; systemctl is-active -q $u && systemctl reload $u || systemctl start $u; }; done; true
`

// SaveShare adds or changes a share; the folder is made when it is missing.
func SaveShare(ctx context.Context, h Host, s Share) error {
	if err := s.check(); err != nil {
		return err
	}
	yn := map[bool]string{true: "yes", false: "no"}
	text, key := "", s.Path
	if s.Kind == "samba" {
		key = s.Name
		text = "[" + s.Name + "]\n   path = " + s.Path + "\n   browseable = yes\n   read only = " + yn[s.ReadOnly] + "\n   guest ok = " + yn[s.Guests] + "\n"
		if s.Comment != "" {
			text += "   comment = " + s.Comment + "\n"
		}
		if len(s.Users) > 0 {
			text += "   valid users = " + strings.Join(s.Users, " ") + "\n"
		}
		if len(s.Clients) > 0 {
			text += "   hosts allow = " + strings.Join(s.Clients, " ") + "\n"
		}
	} else {
		o := "(" + map[bool]string{true: "ro", false: "rw"}[s.ReadOnly] + ",sync,no_subtree_check" + map[bool]string{true: ",no_root_squash"}[s.Root] + ")"
		cs := s.Clients
		if len(cs) == 0 {
			cs = []string{"*"}
		}
		text = `"` + s.Path + `"`
		for _, c := range cs {
			text += " " + c + o
		}
		text += "\n"
	}
	_, err := run(ctx, h, []byte(text), `[ -d "$3" ] || mkdir -p -- "$3" || exit 1
if [ "$1" = samba ] && [ "$(getenforce 2>/dev/null)" = Enforcing ]; then case $3 in /home/*) setsebool -P samba_enable_home_dirs 1 ;; *) command -v semanage >/dev/null && { semanage fcontext -a -t samba_share_t "$3(/.*)?" 2>/dev/null; restorecon -R "$3"; } ;; esac; fi
`+putShare, s.Kind, key, s.Path)
	return err
}

// DeleteShare stops sharing; the folder stays.
func DeleteShare(ctx context.Context, h Host, kind, key string) error {
	if kind != "samba" && kind != "nfs" || key == "" || strings.ContainsAny(key, "\n\\") {
		return invalidf("a share is samba or nfs")
	}
	_, err := sh(ctx, h, putShare, kind, key)
	return err
}

// SambaPassword gives a user of the system a password for Samba; an empty one takes it away.
func SambaPassword(ctx context.Context, h Host, user, password string) error {
	if !userRE.MatchString(user) || strings.ContainsAny(password, "\r\n") {
		return invalidf("choose a user of the system, and a password of one line")
	}
	if password == "" {
		_, err := sh(ctx, h, `smbpasswd -x "$1" >&2`, user)
		return err
	}
	_, err := run(ctx, h, []byte(password+"\n"+password+"\n"), `command -v smbpasswd >/dev/null || { echo "Samba is not installed on this server." >&2; exit 1; }; id "$1" >/dev/null 2>&1 || { echo "There is no user $1." >&2; exit 44; }; smbpasswd -s -a "$1" >&2 && smbpasswd -e "$1" >&2`, user)
	return err
}
