package admin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// shHost runs the scripts on this machine, as the user of the test.
type shHost struct{}

func (shHost) Carrier() []string { return nil }
func (shHost) Do(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(c.In), &out, &errb
	err := cmd.Run()
	if e := (*exec.ExitError)(nil); errors.As(err, &e) {
		err = nil
	}
	return Result{Out: out.Bytes(), Err: errb.Bytes(), Code: cmd.ProcessState.ExitCode()}, err
}

const mail1 = "Return-Path: <a@b>\r\nFrom: =?UTF-8?Q?Ay=C5=9Fe?= <ayse@example.com>\r\nTo: ali@example.com\r\nSubject: =?ISO-8859-9?Q?G=FCnayd=FDn?=\r\n the second line\r\nDate: Fri, 1 Jan 2027 09:00:00 +0300 (+03)\r\n\r\nSubject: not this one\r\nhello\r\n"

func TestMaildir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for Linux")
	}
	box := filepath.Join(t.TempDir(), "it's a box")
	for _, d := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(box, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var z bytes.Buffer
	g := gzip.NewWriter(&z)
	g.Write([]byte("From: cron@example.com\nSubject: packed\n\nbody\n"))
	g.Close()
	old := "1700000000.M1P2.host,S=10,W=11:2,S"
	for name, b := range map[string][]byte{"new/1800000000.M1.host": []byte(mail1), "cur/" + old: []byte("From: x@example.com\nno header\n"), "cur/17.z": z.Bytes()} {
		if err := os.WriteFile(filepath.Join(box, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Unix(1700000000, 0)
	if err := os.Chtimes(filepath.Join(box, "cur", old), at, at); err != nil {
		t.Fatal(err)
	}
	got, err := MessagesOf(t.Context(), shHost{}, box, "")
	if err != nil || len(got.Messages) != 3 || got.More || got.Messages[2].ID != "cur/"+old || !got.Messages[2].Date.Equal(at) {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = MessagesOf(t.Context(), shHost{}, box, "GÜNAYDIN ayşe")
	if err != nil || len(got.Messages) != 1 || got.Searched != 3 {
		t.Fatalf("search: %+v %v", got, err)
	}
	if m := got.Messages[0]; m.From != "Ayşe <ayse@example.com>" || m.Subject != "Günaydın the second line" || m.Date.Hour() != 6 || m.Size != int64(len(mail1)) {
		t.Errorf("%+v", m)
	}
	for id, want := range map[string]string{got.Messages[0].ID: mail1, "cur/17.z": "From: cron@example.com\nSubject: packed\n\nbody\n"} {
		var b bytes.Buffer
		if err := TakeMessage(t.Context(), shHost{}, box, id, &b); err != nil || b.String() != want {
			t.Errorf("%s: %q %v", id, b.String(), err)
		}
	}
	for _, id := range []string{"", "tmp/x", "cur/../x", "cur/..", "/etc/passwd"} {
		if err := TakeMessage(t.Context(), shHost{}, box, id, io.Discard); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", id, err)
		}
	}
	if err := TakeMessage(t.Context(), shHost{}, box, "cur/gone", io.Discard); !errors.Is(err, ErrNotFound) {
		t.Errorf("a message that is not there: %v", err)
	}
	for what, take := range map[string]func(io.Writer) error{
		"mailbox": func(w io.Writer) error { return TakeMailbox(t.Context(), shHost{}, box, w) },
		"folder":  func(w io.Writer) error { return TakeFolder(t.Context(), shHost{}, box, w) },
	} {
		var b bytes.Buffer
		if err := take(&b); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if n := filesIn(t, &b); n != 3 {
			t.Errorf("%s: %d files", what, n)
		}
	}
	if _, err := MessagesOf(t.Context(), shHost{}, t.TempDir(), ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("a folder without mail: %v", err)
	}
}

func filesIn(t *testing.T, r io.Reader) (n int) {
	t.Helper()
	z, err := gzip.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	for a := tar.NewReader(z); ; {
		h, err := a.Next()
		if errors.Is(err, io.EOF) {
			return n
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			n++
		}
	}
}

func TestMbox(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for Linux")
	}
	box := filepath.Join(t.TempDir(), "ali")
	first := "From: a@example.com\nSubject: first\n\nFrom here it is not a new one\n>From nor here\n\n"
	second := "From: b@example.com\nSubject: ikinci şey\nDate: 2 Jan 2027 10:00:00 +0000\n\nbye\n"
	if err := os.WriteFile(box, []byte("From a@example.com Fri Jan  1 09:00:00 2027\n"+first+"From b@example.com Sat Jan  2 10:00:00 2027\n"+second), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := MessagesOf(t.Context(), shHost{}, box, "")
	if err != nil || len(got.Messages) != 2 || got.Messages[0].Subject != "ikinci şey" || got.Messages[1].Subject != "first" {
		t.Fatalf("%+v %v", got, err)
	}
	for i, want := range []string{second, strings.Replace(first, ">From", "From", 1)} {
		var b bytes.Buffer
		if err := TakeMessage(t.Context(), shHost{}, box, got.Messages[i].ID, &b); err != nil || b.String() != want {
			t.Errorf("%d: %q %v", i, b.String(), err)
		}
	}
	if err := TakeMessage(t.Context(), shHost{}, box, "3-10", io.Discard); !errors.Is(err, ErrNotFound) {
		t.Errorf("the middle of a message: %v", err)
	}
}

func TestWhose(t *testing.T) {
	for _, c := range [][4]string{
		{"maildir", "/var/vmail/example.com/ali", "ali@example.com", ""},
		{"maildir", "/var/vmail/example.com/ali/Maildir/.G&APY-nderilmi&AV8-.2026", "ali@example.com", "Gönderilmiş / 2026"},
		{"maildir", "/var/vmail/ali@example.com/.Sent", "ali@example.com", "Sent"},
		{"maildir", "/home/ayse/Maildir", "ayse", ""},
		{"maildir", "/home/ayse/Maildir/.R&D", "ayse", "R&D"},
		{"maildir", "/root/Maildir", "root", ""},
		{"mbox", "/var/spool/mail/ali", "ali", ""},
		{"mbox", "/home/ali/mail/sent", "ali", "sent"},
	} {
		if who, folder := whose(c[0], c[1]); who != c[2] || folder != c[3] {
			t.Errorf("%s: %q %q", c[1], who, folder)
		}
	}
}

func TestWindowsPath(t *testing.T) {
	for p, want := range map[string]string{"/C:/Users/Ali Can/a.txt": `C:\Users\Ali Can\a.txt`, "/C:": `C:\`, "/D:/x/../y": `D:\y`, "/etc/hosts": "", "/C:x": "", "/C:/a:b": "", "C:/x": ""} {
		if got, err := WindowsPath(p); got != want || (err != nil) != (want == "") {
			t.Errorf("%s: %q %v", p, got, err)
		}
	}
}

// TestLiveMailboxes looks for the mail of a podman container, as root:
// VIRTOMIR_LIVE_MAIL=<container> with /var/vmail/example.com/ali, /var/mail/veli made by the test.
func TestLiveMailboxes(t *testing.T) {
	name := os.Getenv("VIRTOMIR_LIVE_MAIL")
	if name == "" {
		t.Skip("VIRTOMIR_LIVE_MAIL is not set")
	}
	h := podHost{name}
	if _, err := sh(t.Context(), h, `b=/var/vmail/example.com/ali; mkdir -p $b/cur $b/new $b/tmp $b/.Sent/cur $b/.Sent/new $b/.Empty/cur $b/.Empty/new /var/mail
printf 'From: a@example.com\nSubject: one\n\nx\n' >"$b/new/1.a,S=3:2,S"; printf 'From: a@example.com\nSubject: packed\n\nx\n' | gzip >"$b/cur/2.a"
printf 'Subject: sent\n\nx\n' >$b/.Sent/cur/3
printf 'From a Fri Jan  1 09:00:00 2027\nFrom: a@example.com\nSubject: first\n\nx\n\nFrom b Sat Jan  2 10:00:00 2027\nFrom: b@example.com\nSubject: second\n\ny\n' >/var/mail/veli`); err != nil {
		t.Fatal(err)
	}
	boxes, err := Mailboxes(t.Context(), h)
	if err != nil || len(boxes) != 3 {
		t.Fatalf("%+v %v", boxes, err)
	}
	for _, b := range boxes {
		t.Logf("%+v", b)
		got, err := MessagesOf(t.Context(), h, b.Path, "")
		if err != nil || len(got.Messages) != b.Messages {
			t.Fatalf("%s: %+v %v", b.Path, got, err)
		}
		for _, m := range got.Messages {
			var w bytes.Buffer
			if err := TakeMessage(t.Context(), h, b.Path, m.ID, &w); err != nil || m.Subject == "" || !strings.Contains(w.String(), "Subject: "+m.Subject+"\n") {
				t.Errorf("%+v: %q %v", m, w.String(), err)
			}
		}
		if err := TakeMailbox(t.Context(), h, b.Path, io.Discard); err != nil {
			t.Error(err)
		}
	}
	var w bytes.Buffer
	if err := TakeFolder(t.Context(), h, "/var/vmail", &w); err != nil {
		t.Error(err)
	} else if n := filesIn(t, &w); n != 3 {
		t.Errorf("%d files", n)
	}
}
