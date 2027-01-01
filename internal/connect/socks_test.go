package connect

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/admin"
)

func TestExit(t *testing.T) {
	good := NewExit{Server: "ssh-aaaaaaaa", Port: 1080, Allow: []string{"10.86.0.7/24", "fd00::/64"}}
	e, err := good.exit()
	if err != nil {
		t.Fatal(err)
	}
	if s := e.script(); !strings.Contains(s, "PORT = 1080\nALLOW = [\"10.86.0.0/24\", \"fd00::/64\"]\nINSIDE = False\n") {
		t.Error(s[:200])
	}
	if _, err := exec.LookPath("python3"); err == nil {
		cmd := exec.Command("python3", "-c", "import ast, sys; ast.parse(sys.stdin.read())")
		cmd.Stdin = strings.NewReader(e.script())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	}
	for what, f := range map[string]func(*NewExit){
		"server": func(x *NewExit) { x.Server = "x" }, "port": func(x *NewExit) { x.Port = 0 },
		"nobody": func(x *NewExit) { x.Allow = nil }, "everybody": func(x *NewExit) { x.Allow = []string{"0.0.0.0/0"} },
		"half of everybody": func(x *NewExit) { x.Allow = []string{"128.0.0.0/1"} }, "text": func(x *NewExit) { x.Allow = []string{"10.0.0.0/8 }"} },
	} {
		x := good
		if f(&x); x.Check() == nil {
			t.Errorf("%s was taken", what)
		}
	}
}

func TestExitLife(t *testing.T) {
	a := "ssh-aaaaaaaa"
	f := fakes{a: {}}
	m, ctx := manager(t, f), t.Context()
	x := NewExit{Server: a, Port: 22100, Allow: []string{"10.86.0.0/24"}}
	if err := m.SaveExit(ctx, x, io.Discard); err == nil {
		t.Error("took a port that is in use")
	}
	x.Port = 1080
	if err := m.SaveExit(ctx, x, io.Discard); err != nil || len(m.State().Exits) != 1 || !strings.Contains(f[a].in[0], "10.86.0.0/24") {
		t.Fatal(err)
	}
	f[a].broken = "try"
	if err := m.DeleteExit(ctx, a, false, io.Discard); err == nil || len(m.State().Exits) != 1 {
		t.Error("forgotten while the server has it")
	}
	if err := m.DeleteExit(ctx, a, true, io.Discard); err != nil || len(m.State().Exits) != 0 {
		t.Error(err)
	}
}

// TestLiveExit needs two podman containers with systemd, the second with curl:
// VIRTOMIR_LIVE_EXIT="<way out> <client>". The client also serves as the inside.
func TestLiveExit(t *testing.T) {
	n := strings.Fields(os.Getenv("VIRTOMIR_LIVE_EXIT"))
	if len(n) != 2 {
		t.Skip("VIRTOMIR_LIVE_EXIT is not set")
	}
	const a = "ssh-aaaaaaaa"
	ctx := t.Context()
	do := func(i int, s string, args ...string) string {
		t.Helper()
		out, err := admin.Script(ctx, podHost{n[i]}, nil, s, args...)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return strings.TrimSpace(string(out))
	}
	ip := func(i int) string {
		return do(i, `ip -4 -o addr show dev eth0 | awk '{split($4,a,"/"); print a[1]; exit}'`)
	}
	out, client := ip(0), ip(1)
	do(1, `systemctl stop inside 2>/dev/null; systemctl reset-failed 2>/dev/null; systemd-run -q --unit=inside systemd-socket-activate -l 8081 --inetd -a /bin/printf 'HTTP/1.0 200 OK\r\n\r\ninside'`)
	get := func(url string) string {
		return do(1, `curl -s -m 8 -o /dev/null -w '%{http_code}' --socks5-hostname "$1:1080" "$2"; true`, out, url)
	}
	m := must(Open("", Options{Servers: podServers{a: {n[0]}}}))
	var said bytes.Buffer
	x := NewExit{Server: a, Port: 1080, Allow: []string{client}}
	save := func() {
		t.Helper()
		if err := m.SaveExit(ctx, x, &said); err != nil {
			t.Fatalf("%v\n%s", err, said.String())
		}
	}
	save()
	if got := get("http://example.com/"); got != "200" {
		t.Errorf("the internet: %s\n%s", got, do(0, `journalctl -u virtomir-socks -n 15 --no-pager -o cat`))
	}
	if got := do(1, `curl -s -m 8 -o /dev/null -w '%{http_code}' -x "http://$1:1080" https://example.com/; true`, out); got != "200" {
		t.Errorf("HTTP CONNECT: %s", got)
	}
	inside := "http://" + client + ":8081/"
	for _, u := range []string{inside, "http://127.0.0.1:1080/", "http://localhost:1080/", "http://" + out + ":1080/", "http://169.254.169.254/", "http://[::ffff:127.0.0.1]:1080/", "http://0.0.0.0:1080/"} {
		if got := get(u); got != "000" {
			t.Errorf("%s was reached: %s", u, got)
		}
	}
	if got := do(0, `ps -o user= -p "$(systemctl show -P MainPID virtomir-socks)"`); got != "nobody" {
		t.Errorf("it runs as %s", got)
	}
	if st, err := m.ExitUp(ctx, a); err != nil || !st.Running || len(st.Addresses) == 0 {
		t.Errorf("%+v %v", st, err)
	}
	x.Inside = true
	save()
	if got := get(inside); got != "200" {
		t.Errorf("inside: %s", got)
	}
	if got := get("http://" + out + ":1080/"); got != "000" {
		t.Errorf("the server itself: %s", got)
	}
	x.Allow = []string{"192.0.2.0/24"}
	save()
	if got := get("http://example.com/"); got != "000" {
		t.Errorf("one who may not: %s", got)
	}
	if err := m.DeleteExit(ctx, a, false, &said); err != nil {
		t.Fatal(err)
	}
	if left := do(0, `ls /etc/virtomir-socks* /etc/systemd/system/virtomir-socks* /run/virtomir-socks 2>/dev/null; ss -Htln 'sport = :1080'; true`); left != "" {
		t.Errorf("left: %s", left)
	}
	do(1, `systemctl stop inside`)
}
