package connect

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/admin"
)

func guarded() Proxy {
	return Proxy{ID: "0a1b2c3d", Server: "host", Engine: "nginx", Domains: []string{"shop.example.com"}, HTTPS: "none", Backends: []Backend{{Address: "127.0.0.1", Port: 8099}},
		Guard: guardBlock, Fine: []Exempt{{Rule: 941100}, {Rule: 942100, Path: "/search"}}}
}

func TestGuard(t *testing.T) {
	p := guarded()
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
	golden(t, "nginx-guard.conf", p.Nginx(true))
	golden(t, "nginx.guard", p.GuardRules())
	if f := string(p.nginxFiles(false)); strings.Contains(f, "@@guard") {
		t.Error("a site that waits for its certificate has the firewall already")
	}
	for what, change := range map[string]func(*Proxy){
		"mode":   func(p *Proxy) { p.Guard = "on" },
		"caddy":  func(p *Proxy) { p.Engine = "caddy" },
		"rule":   func(p *Proxy) { p.Fine = []Exempt{{Rule: 1}} },
		"sum":    func(p *Proxy) { p.Fine = []Exempt{{Rule: 949110}} },
		"path":   func(p *Proxy) { p.Fine = []Exempt{{Rule: 942100, Path: `/a" "id:1`}} },
		"double": func(p *Proxy) { p.Fine = []Exempt{{Rule: 942100}, {Rule: 942100}} },
	} {
		p := guarded()
		change(&p)
		if err := p.Check(); !errors.Is(err, admin.ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
	p = guarded()
	p.Guard = ""
	if err := p.Check(); err != nil || p.Fine != nil {
		t.Errorf("off: %v %v", err, p.Fine)
	}
}

func TestReadCaught(t *testing.T) {
	log := `half a line"}}
{"transaction":{"client_ip":"203.0.113.9","time_stamp":"Fri Jan  1 09:00:00 2027","request":{"method":"GET","uri":"/search?q=secret"},"messages":[{"message":"SQL Injection","details":{"ruleId":"942100","data":"found 1=1"}},{"message":"SQL Injection","details":{"ruleId":"942100","data":"again"}},{"message":"Inbound Anomaly Score Exceeded","details":{"ruleId":"949110","data":""}}]}}
{"transaction":{"client_ip":"203.0.113.10","time_stamp":"Fri Jan  1 10:00:00 2027","request":{"method":"GET","uri":"/search"},"messages":[{"message":"SQL Injection","details":{"ruleId":"942100","data":"x\u0001y"}},{"message":"Host header is a numeric IP address","details":{"ruleId":"920350","data":"1.2.3.4"}}]}}
{"transaction":{"client_ip":"203.0.113.10","time_stamp":"Fri Jan  1 10:00:00 2027","request":{"uri":"/"},"messages":[]}}
`
	c := readCaught([]byte(log), "+0300")
	if c.Requests != 2 || c.Stopped != 1 || len(c.Catches) != 2 || c.Since.Hour() != 6 {
		t.Fatalf("%+v", c)
	}
	if x := c.Catches[0]; x.Rule != 942100 || x.Times != 2 || x.Stopped != 1 || x.Example != "x y" || len(x.Paths) != 1 || x.Paths[0] != "/search" || len(x.From) != 2 || x.Last.Hour() != 7 {
		t.Errorf("%+v", x)
	}
}

type podHost struct{ name string }

func (podHost) Carrier() []string { return nil }
func (p podHost) Do(ctx context.Context, c admin.Cmd) (admin.Result, error) {
	cmd := exec.CommandContext(ctx, "podman", append([]string{"exec", "-i", "-u", "0", p.name}, c.Argv...)...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(c.In), &out, &errb
	err := cmd.Run()
	if e := (*exec.ExitError)(nil); errors.As(err, &e) {
		err = nil
	}
	return admin.Result{Out: out.Bytes(), Err: errb.Bytes(), Code: cmd.ProcessState.ExitCode()}, err
}

// TestLiveGuard puts the firewall into a real Nginx of a fresh podman container:
// VIRTOMIR_LIVE_GUARD=<container>, with nginx and curl in it and a stand-in for systemctl
// where there is none.
func TestLiveGuard(t *testing.T) {
	name := os.Getenv("VIRTOMIR_LIVE_GUARD")
	if name == "" {
		t.Skip("VIRTOMIR_LIVE_GUARD is not set")
	}
	h, m := podHost{name}, &Manager{}
	var said bytes.Buffer
	for range 2 { // the second time everything is there
		if err := m.ensureGuard(t.Context(), h, &said); err != nil {
			t.Fatalf("%v\n%s", err, said.String())
		}
	}
	if n := strings.Count(said.String(), "Installing the web"); n > 1 {
		t.Errorf("installed %d times", n)
	}
	// Behind it: another site of the same Nginx that answers everything.
	if _, err := admin.Script(t.Context(), h, nil, `printf 'server { listen 127.0.0.1:8099; location / { return 200 "fine\n"; } }\n' >/etc/nginx/conf.d/behind.conf`); err != nil {
		t.Fatal(err)
	}
	p := guarded()
	put := func() {
		t.Helper()
		if _, err := admin.Script(t.Context(), h, p.nginxFiles(true), nginxScript, "", "force", p.name(), ""); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(want string, args ...string) {
		t.Helper()
		out, err := admin.Script(t.Context(), h, nil, `curl -s -o /dev/null -w '%{http_code}' --resolve shop.example.com:80:127.0.0.1 "$@"`, args...)
		if err != nil || string(out) != want {
			t.Errorf("%v: %s, want %s (%v)", args, out, want, err)
		}
	}
	const site = "http://shop.example.com"
	inject := func(path string) []string {
		return []string{"--data-urlencode", "q=1' OR '1'='1' UNION SELECT password FROM users-- -", "-G", site + path}
	}
	p.Fine = nil
	put()
	ask("200", site+"/")
	ask("200", "-X", "DELETE", site+"/items/3")
	ask("200", "-H", "content-type: application/json", "-d", `{"name":"Ayşe","note":"see you at 9"}`, site+"/items")
	ask("403", inject("/list")...)
	ask("403", "-H", "content-type: application/json", "-d", `{"q":"1' OR '1'='1' UNION SELECT password FROM users-- -"}`, site+"/items")
	ask("403", site+"/?f=../../../../etc/passwd")
	caught := func() Caught {
		t.Helper()
		out, err := admin.Script(t.Context(), h, nil, `cat "$1"`, guardLog+"0a1b2c3d.json")
		if err != nil {
			t.Fatal(err)
		}
		return readCaught(out, "+0000")
	}
	c := caught()
	if c.Stopped != 3 || c.Since.IsZero() {
		t.Errorf("stopped %d of %d", c.Stopped, c.Requests)
	}
	for _, x := range c.Catches {
		t.Logf("%+v", x)
		if x.Stopped > 0 && strings.Contains(strings.Join(x.Paths, " "), "/list") {
			p.Fine = append(p.Fine, Exempt{x.Rule, "/list"})
		}
	}
	put()
	ask("200", inject("/list")...)
	ask("403", inject("/other")...)
	p.Fine, p.Guard = nil, guardWatch
	put()
	before := caught().Stopped
	ask("200", inject("/list")...)
	if n := caught().Stopped; n != before+1 {
		t.Errorf("while it watches: %d after %d", n, before)
	}
	p.Guard = ""
	put()
	out, _ := admin.Script(t.Context(), h, nil, `ls /etc/nginx/*.guard /var/log/nginx/virtomir-guard* 2>/dev/null; true`)
	if len(bytes.TrimSpace(out)) > 0 {
		t.Errorf("left: %s", out)
	}
}
