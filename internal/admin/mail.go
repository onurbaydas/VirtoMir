package admin

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// Mail a system keeps in files: Maildir (one file for every message: Dovecot, Courier, qmail)
// and mbox (one file for every folder). It is only read.

// Mailbox is one folder of somebody's mail that has messages in it.
type Mailbox struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"` // maildir, mbox
	Who      string `json:"who"`  // an address or a user, as the path tells it
	Folder   string `json:"folder"`
	Messages int    `json:"messages"`
	Size     int64  `json:"sizeBytes"`
}

// Message is one of a mailbox. ID finds it again: the file in a Maildir, where it is in an mbox.
type Message struct {
	ID      string    `json:"id"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Subject string    `json:"subject"`
	Date    time.Time `json:"date"`
	Size    int64     `json:"sizeBytes"`
}

// Messages are the newest of a mailbox that match a search.
type Messages struct {
	Messages []Message `json:"messages"`
	Searched int       `json:"searched"` // how many were looked at
	More     bool      `json:"more"`     // the mailbox has older ones that were not
}

const (
	maxMailboxes = 2000
	// MaxMessages are looked at in one mailbox, MaxShown of them are listed.
	MaxMessages = 20000
	MaxShown    = 300
)

// Mailboxes finds them where mail servers and mail programs on servers keep them, volumes of
// containers included.
func Mailboxes(ctx context.Context, h Host) ([]Mailbox, error) {
	out, err := sh(ctx, h, `export LC_ALL=C
for r in /var/mail /var/spool /var/vmail /var/lib /var/qmail /var/www /srv /home /root /opt /data /mail /vmail; do [ -d "$r" ] && readlink -f -- "$r"; done | sort -u | while IFS= read -r r; do
  find "$r" -maxdepth 10 \( -name overlay2 -o -name overlay -o -name node_modules -o -name .git \) -prune -o -type d -name cur -print 2>/dev/null
done | sort -u | head -n "$1" | while IFS= read -r d; do
  p=${d%/cur}; [ -d "$p/new" ] || continue
  find "$p/cur" "$p/new" -type f -exec stat -c %s {} + 2>/dev/null | awk -v p="$p" '{n++; s+=$1} END {if (n) printf "maildir\t%d\t%.0f\t", n, s}'
  printf '%s\n' "$p"
done | grep '^maildir'
{ for d in /var/mail /var/spool/mail; do [ -d "$d" ] && find "$(readlink -f "$d")" -maxdepth 1 -type f; done; for d in /home/*/mail /home/*/Mail /root/mail; do [ -d "$d" ] && find "$d" -maxdepth 3 -type f; done; } 2>/dev/null | sort -u | head -n "$1" | while IFS= read -r f; do
  [ "$(head -c 5 -- "$f" 2>/dev/null)" = "From " ] || continue
  awk '/^From .*[0-9]:[0-9][0-9]/ && (NR==1 || p=="" || p=="\r") {n++} {p=$0} END {printf "mbox\t%d\t", n}' "$f"
  printf '%s\t%s\n' "$(stat -c %s "$f")" "$f"
done; true`, strconv.Itoa(maxMailboxes))
	if err != nil {
		return nil, err
	}
	list := []Mailbox{}
	for _, l := range lines(string(out)) {
		f := strings.SplitN(l, "\t", 4)
		if len(f) < 4 || checkPath(f[3]) != nil {
			continue
		}
		m := Mailbox{Kind: f[0], Path: f[3]}
		m.Messages, _ = strconv.Atoi(f[1])
		m.Size, _ = strconv.ParseInt(f[2], 10, 64)
		m.Who, m.Folder = whose(m.Kind, m.Path)
		list = append(list, m)
	}
	slices.SortFunc(list, func(a, b Mailbox) int {
		return cmp.Or(strings.Compare(a.Who, b.Who), boolCompare(a.Folder != "", b.Folder != ""), strings.Compare(a.Folder, b.Folder))
	})
	return list, nil
}

func boolCompare(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// whose reads the owner and the folder ("" is the inbox) out of where a mailbox is.
func whose(kind, p string) (who, folder string) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	last := len(parts) - 1
	if kind == "mbox" {
		if !strings.HasPrefix(p, "/home/") && !strings.HasPrefix(p, "/root/") {
			return parts[last], ""
		}
		return userOf(parts), parts[last]
	}
	// Folders of a Maildir are .Name or .Name.Sub in it.
	if n := parts[last]; len(n) > 1 && n[0] == '.' {
		folder = strings.ReplaceAll(folderName(n[1:]), ".", " / ")
		parts = parts[:last]
	}
	for len(parts) > 1 && slices.Contains([]string{"maildir", "mail", ".maildir"}, strings.ToLower(parts[len(parts)-1])) {
		parts = parts[:len(parts)-1]
	}
	last = len(parts) - 1
	if u := userOf(parts); u != "" {
		return u, folder
	}
	if last > 0 && strings.Contains(parts[last-1], ".") && !strings.Contains(parts[last], "@") {
		return parts[last] + "@" + parts[last-1], folder
	}
	return parts[last], folder
}

func userOf(parts []string) string {
	if parts[0] == "root" {
		return "root"
	}
	if parts[0] == "home" && len(parts) == 2 || parts[0] == "home" && len(parts) > 2 && strings.EqualFold(parts[2], "mail") {
		return parts[1]
	}
	return ""
}

// folderName reads the names mail servers give to folders with letters outside ASCII
// (modified UTF-7, RFC 3501 5.1.3).
func folderName(s string) string {
	var b strings.Builder
	for {
		before, rest, ok := strings.Cut(s, "&")
		b.WriteString(before)
		if !ok {
			return b.String()
		}
		code, after, ok := strings.Cut(rest, "-")
		if !ok {
			return b.String() + "&" + rest
		}
		s = after
		if code == "" {
			b.WriteByte('&')
			continue
		}
		raw, err := base64.RawStdEncoding.DecodeString(strings.ReplaceAll(code, ",", "/"))
		if err != nil || len(raw)%2 != 0 {
			b.WriteString("&" + code + "-")
			continue
		}
		u := make([]uint16, len(raw)/2)
		for i := range u {
			u[i] = uint16(raw[2*i])<<8 | uint16(raw[2*i+1])
		}
		b.WriteString(string(utf16.Decode(u)))
	}
}

// What is printed of a message: \001, its name, and the header lines worth showing.
const headAwk = `
function head(l,  k) {
  if (l ~ /^[ \t]/) { if (keep) print substr(l, 1, 1000); return }
  k = tolower(substr(l, 1, 8)); keep = (k ~ /^(from|to|subject|date)[ \t]*:/)
  if (keep) print substr(l, 1, 1000)
}`

// MessagesOf lists the newest messages of a mailbox whose sender, receiver or subject has
// every word of search.
func MessagesOf(ctx context.Context, h Host, box, search string) (Messages, error) {
	if err := checkPath(box); err != nil {
		return Messages{}, err
	}
	var z bytes.Buffer
	err := pipe(ctx, h, `export LC_ALL=C
[ -e "$1" ] || { echo "$1 is not there." >&2; exit 44; }
if [ -d "$1" ]; then
  cd -- "$1" && [ -d cur ] && [ -d new ] || { echo "$1 is not a mailbox." >&2; exit 44; }
  l=$(mktemp) && c=$(mktemp) || exit 1; trap 'rm -f "$l" "$c"' EXIT
  find ./cur ./new -type f -exec stat -c '%Y	%s	%n' {} + 2>/dev/null | sort -rn | head -n "$(($2+1))" >"$l"
  { echo maildir; cat "$l"; echo
    cut -f3- "$l" | tr '\n' '\0' | xargs -0 awk -v z="$c" '`+headAwk+`
FNR==1 { keep=0; if (substr($0,1,2)=="\037\213") { print FILENAME >z; nextfile } printf "\001%s\n", FILENAME }
/^\r?$/ || FNR>300 { nextfile }
{ head($0) }' /dev/null
    head -n 3000 "$c" | while IFS= read -r f; do printf '\001%s\n' "$f"; gzip -dc -- "$f" 2>/dev/null | head -c 65536 | awk '`+headAwk+`
/^\r?$/ { exit }
{ head($0) }'; done; } | gzip -c
else
  [ "$(head -c 5 -- "$1")" = "From " ] || { echo "$1 is not a mailbox." >&2; exit 44; }
  { echo mbox; awk '`+headAwk+`
/^From .*[0-9]:[0-9][0-9]/ && (NR==1 || p=="" || p=="\r") { printf "\001%.0f\n", off; h=1; keep=0; off+=length($0)+1; p=$0; next }
{ off+=length($0)+1; p=$0 }
h && /^\r?$/ { h=0 }
h { head($0) }
END { printf "\001%.0f\n", off }' "$1"; } | gzip -c
fi`, &z, box, strconv.Itoa(MaxMessages))
	if err != nil {
		return Messages{}, err
	}
	r, err := gzip.NewReader(&z)
	if err != nil {
		return Messages{}, fmt.Errorf("list the messages: %w", err)
	}
	all, more, err := readMessages(r)
	if err != nil {
		return Messages{}, fmt.Errorf("list the messages: %w", err)
	}
	out := Messages{Messages: []Message{}, Searched: len(all), More: more}
	words := strings.Fields(fold(search))
	for _, m := range all {
		text := fold(m.From + "\n" + m.To + "\n" + m.Subject)
		if len(out.Messages) < MaxShown && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			out.Messages = append(out.Messages, m)
		}
	}
	return out, nil
}

// fold makes the same of upper and lower case, and of the four letters i of Turkish.
func fold(s string) string {
	return strings.ToLower(strings.NewReplacer("İ", "i", "I", "i", "ı", "i").Replace(s))
}

// readMessages reads what the script of MessagesOf prints, newest first.
func readMessages(r io.Reader) (all []Message, more bool, err error) {
	in := bufio.NewReader(r)
	line := func() (string, bool) {
		l, e := in.ReadString('\n')
		if e != nil && !errors.Is(e, io.EOF) {
			err = e
		}
		return strings.TrimRight(l, "\r\n"), e == nil || l != ""
	}
	kind, _ := line()
	at := map[string]int{}
	if kind == "maildir" {
		for {
			l, ok := line()
			f := strings.SplitN(l, "\t", 3)
			if !ok || len(f) < 3 {
				break
			}
			m := Message{ID: strings.TrimPrefix(f[2], "./")}
			sec, _ := strconv.ParseInt(f[0], 10, 64)
			m.Date = time.Unix(sec, 0).UTC()
			m.Size, _ = strconv.ParseInt(f[1], 10, 64)
			at[f[2]] = len(all)
			all = append(all, m)
		}
	}
	var starts []int64
	cur, name, value := -1, "", ""
	put := func() {
		if cur >= 0 && name != "" {
			all[cur].set(name, value)
		}
		name, value = "", ""
	}
	for {
		l, ok := line()
		if !ok {
			break
		}
		if id, is := strings.CutPrefix(l, "\x01"); is {
			put()
			if kind == "maildir" {
				cur = -1
				if i, known := at[id]; known {
					cur = i
				}
				continue
			}
			off, _ := strconv.ParseInt(id, 10, 64)
			starts = append(starts, off)
			all = append(all, Message{})
			cur = len(all) - 1
			continue
		}
		if l != "" && (l[0] == ' ' || l[0] == '\t') {
			if len(value) < 4000 {
				value += " " + strings.TrimSpace(l)
			}
			continue
		}
		put()
		n, v, _ := strings.Cut(l, ":")
		name, value = strings.ToLower(strings.TrimSpace(n)), strings.TrimSpace(v)
	}
	put()
	if err != nil {
		return nil, false, err
	}
	if kind == "mbox" && len(all) > 0 {
		all = all[:len(all)-1] // the last mark is the end of the file
		for i := range all {
			all[i].Size = starts[i+1] - starts[i]
			all[i].ID = fmt.Sprintf("%d-%d", starts[i], all[i].Size)
		}
		slices.Reverse(all)
	}
	if more = len(all) > MaxMessages; more {
		all = all[:MaxMessages]
	}
	return all, more, nil
}

func (m *Message) set(name, value string) {
	switch name {
	case "from":
		m.From = headerText(value)
	case "to":
		m.To = headerText(value)
	case "subject":
		m.Subject = headerText(value)
	case "date":
		if d, err := parseMailDate(value); err == nil {
			m.Date = d.UTC()
		}
	}
}

var commentRE = regexp.MustCompile(`\s*\([^)]*\)\s*$`)

func parseMailDate(s string) (time.Time, error) {
	s = commentRE.ReplaceAllString(s, "")
	for _, f := range []string{"Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 MST", "Mon, 2 Jan 2006 15:04 -0700"} {
		if t, err := time.Parse(f, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("not a date")
}

var wordDecoder = mime.WordDecoder{CharsetReader: func(charset string, in io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	s, ok := westernText(strings.ToLower(charset), b)
	if !ok {
		return nil, fmt.Errorf("unknown letters %q", charset)
	}
	return strings.NewReader(s), nil
}}

// headerText is a header as it is meant to be read.
func headerText(s string) string {
	if d, err := wordDecoder.DecodeHeader(s); err == nil {
		s = d
	}
	if !utf8.ValidString(s) {
		s, _ = westernText("windows-1254", []byte(s))
	}
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f }), " ")
}

// westernText reads the single-byte alphabets of western Europe and Turkey.
func westernText(charset string, b []byte) (string, bool) {
	turkish := false
	switch charset {
	case "windows-1254", "cp1254", "iso-8859-9", "latin5":
		turkish = true
	case "windows-1252", "cp1252", "iso-8859-1", "latin1":
	case "iso-8859-15":
		b = bytes.ReplaceAll(b, []byte{0xa4}, []byte{0x80}) // the euro sign
	default:
		return "", false
	}
	const upper = "€\ufffd‚ƒ„…†‡ˆ‰Š‹Œ\ufffdŽ\ufffd\ufffd‘’“”•–—˜™š›œ\ufffdžŸ"
	high := []rune(upper)
	out := make([]rune, len(b))
	for i, c := range b {
		r := rune(c)
		if c >= 0x80 && c < 0xa0 {
			r = high[c-0x80]
		} else if turkish {
			if x, ok := map[byte]rune{0xd0: 'Ğ', 0xdd: 'İ', 0xde: 'Ş', 0xf0: 'ğ', 0xfd: 'ı', 0xfe: 'ş'}[c]; ok {
				r = x
			}
		}
		out[i] = r
	}
	return string(out), true
}

var (
	maildirID = regexp.MustCompile(`^(cur|new)/[^/\x00\n]{1,255}$`)
	mboxID    = regexp.MustCompile(`^(\d{1,15})-(\d{1,15})$`)
)

// TakeMessage writes one message as an .eml file.
func TakeMessage(ctx context.Context, h Host, box, id string, w io.Writer) error {
	if err := checkPath(box); err != nil {
		return err
	}
	if m := mboxID.FindStringSubmatch(id); m != nil {
		// The line that starts it is not part of the message, nor is the > that keeps others from looking like one.
		off, _ := strconv.ParseInt(m[1], 10, 64)
		return pipe(ctx, h, `export LC_ALL=C
[ -f "$1" ] && [ "$(tail -c "+$2" -- "$1" | head -c 5)" = "From " ] || { echo "This message is not there." >&2; exit 44; }
tail -c "+$2" -- "$1" | head -c "$3" | sed -e 1d -e 's/^>\(>*From \)/\1/'`, w, box, strconv.FormatInt(off+1, 10), m[2])
	}
	if !maildirID.MatchString(id) || path.Clean(id) != id {
		return invalidf("%q is not a message", id)
	}
	return pipe(ctx, h, `f=$1/$2; [ -f "$f" ] || { echo "This message is not there." >&2; exit 44; }
if gzip -t <"$f" 2>/dev/null; then gzip -dc <"$f"; else cat <"$f"; fi`, w, box, id)
}

// TakeMailbox writes a whole mailbox: a Maildir as .tar.gz, an mbox compressed.
func TakeMailbox(ctx context.Context, h Host, box string, w io.Writer) error {
	if err := checkPath(box); err != nil {
		return err
	}
	return pipe(ctx, h, `if [ -d "$1/cur" ] && [ -d "$1/new" ]; then cd -- "$1" && tar -czf - cur new; elif [ -f "$1" ]; then gzip -c <"$1"; else echo "$1 is not a mailbox." >&2; exit 44; fi`, w, box)
}

// TakeFolder writes a folder and everything in it as .tar.gz; other file systems under it
// are left out.
func TakeFolder(ctx context.Context, h Host, p string, w io.Writer) error {
	if err := checkPath(p); err != nil {
		return err
	}
	if p = path.Clean(p); p == "/" {
		return refusedf("that is the whole system: restore the backup instead")
	}
	// GNU tar answers 1 when a file changed while it was read: the rest is fine.
	return pipe(ctx, h, `[ -d "$1" ] || { echo "$1 is not a folder." >&2; exit 44; }
x=; tar --help 2>&1 | grep -q one-file-system && x=--one-file-system
tar $x -czf - -C "$(dirname -- "$1")" -- "$(basename -- "$1")"; c=$?; [ $c -le 1 ]`, w, p)
}
