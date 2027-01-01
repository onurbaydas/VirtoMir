package connect

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

func TestTailnetCheck(t *testing.T) {
	ok := NewTailnet{Server: "ssh-aaaaaaaa", Control: "https://headscale.example.com/", Key: "hskey-auth-abcdef_123-x", Routes: []string{"192.168.5.0/24"}}
	if x, err := ok.tailnet(); err != nil || x.Control != "https://headscale.example.com" {
		t.Errorf("%+v %v", x, err)
	}
	for what, f := range map[string]func(*NewTailnet){
		"server":   func(x *NewTailnet) { x.Server = "-x" },
		"scheme":   func(x *NewTailnet) { x.Control = "file:///etc/passwd" },
		"no host":  func(x *NewTailnet) { x.Control = "https://" },
		"query":    func(x *NewTailnet) { x.Control = "https://a.b/?x=1" },
		"shell":    func(x *NewTailnet) { x.Control = "https://a.b/$(id)" },
		"key":      func(x *NewTailnet) { x.Key = "--accept-routes" },
		"key line": func(x *NewTailnet) { x.Key = "tskey-auth-abc\nid" },
		"all":      func(x *NewTailnet) { x.Routes = []string{"0.0.0.0/0"} },
		"itself":   func(x *NewTailnet) { x.Routes = []string{"100.100.0.0/16"} },
	} {
		x := ok
		f(&x)
		if x.Check() == nil {
			t.Errorf("%s was taken", what)
		}
	}
}

func TestReadTailnet(t *testing.T) {
	st := readTailnet(map[string]string{
		"status": `{"BackendState":"Running","AuthURL":"","CurrentTailnet":{"Name":"example.org"},"Health":["no DNS"],
"Self":{"HostName":"srv","DNSName":"srv-1.tail.ts.net.","TailscaleIPs":["100.64.0.1"],"AllowedIPs":["100.64.0.1/32","10.1.0.0/24"]},
"Peer":{"a":{"HostName":"Phone","OS":"iOS","TailscaleIPs":["100.64.0.3"],"Online":false,"LastSeen":"2027-01-01T08:00:00Z","RxBytes":5},
"b":{"HostName":"b","DNSName":"","Online":true,"CurAddr":"192.0.2.1:41641","PrimaryRoutes":["10.9.0.0/24"],"LastSeen":"0001-01-01T00:00:00Z"}}}`,
		"prefs": `{"ControlURL":"https://controlplane.tailscale.com","RouteAll":true,"AdvertiseRoutes":["10.1.0.0/24","10.2.0.0/24","0.0.0.0/0","::/0"]}`})
	if st.Host != "srv-1" || st.Name != "example.org" || st.control != "" || !st.accept || !st.exit || len(st.offered) != 2 {
		t.Errorf("%+v", st)
	}
	if !slices.Equal(st.Waiting, []string{"10.2.0.0/24", "0.0.0.0/0", "::/0"}) || len(st.Peers) != 2 || st.Peers[0].Seen == "" || !st.Peers[1].Direct || st.Peers[1].Seen != "" {
		t.Errorf("%+v", st)
	}
	if st := readTailnet(map[string]string{"status": `{"BackendState":"NeedsLogin","AuthURL":"javascript:alert(1)"}`}); st.SignIn != "" {
		t.Error(st.SignIn)
	}
	if st := readTailnet(map[string]string{}); st.State != "Stopped" {
		t.Errorf("%+v", st)
	}
}

func TestTailnetLife(t *testing.T) {
	a := "ssh-aaaaaaaa"
	f := fakes{a: {}}
	m, ctx := manager(t, f), t.Context()
	x := NewTailnet{Server: a, Key: "tskey-auth-abcdefgh", Routes: []string{"192.0.2.0/24"}}
	if err := m.SaveTailnet(ctx, x, io.Discard); err != nil {
		t.Fatal(err)
	}
	if b := strings.Join(f[a].in, ""); b != "tskey-auth-abcdefgh\n" {
		t.Errorf("%q", b)
	}
	if st := m.State().Tailnets; len(st) != 1 {
		t.Errorf("%+v", st)
	}
	f[a].broken = "try"
	if err := m.LeaveTailnet(ctx, a, false, io.Discard); err == nil || len(m.State().Tailnets) != 1 {
		t.Error("forgotten while the server is in it")
	}
	if err := m.LeaveTailnet(ctx, a, true, io.Discard); err != nil || len(m.State().Tailnets) != 0 {
		t.Error(err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestLiveTailnet lets two podman containers with systemd and /dev/net/tun into a tailnet of a
// Headscale in a third: VIRTOMIR_LIVE_TAILNET="<container> <container> <headscale container>",
// with a user of number 1, at http://<headscale container>:8080.
func TestLiveTailnet(t *testing.T) {
	n := strings.Fields(os.Getenv("VIRTOMIR_LIVE_TAILNET"))
	if len(n) != 3 {
		t.Skip("VIRTOMIR_LIVE_TAILNET is not set")
	}
	ctx, srv := t.Context(), podServers{"ssh-aaaaaaaa": {n[0]}, "ssh-bbbbbbbb": {n[1]}}
	hs := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("podman", append([]string{"exec", n[2], "headscale"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, h := range srv {
		if _, err := admin.Script(ctx, h, nil, `ip link del lan 2>/dev/null; ip link add lan type dummy; ip link set lan up`); err != nil {
			t.Fatal(err)
		}
	}
	_ = must(admin.Script(ctx, srv["ssh-aaaaaaaa"], nil, `ip addr add 10.61.0.1/24 dev lan`))
	m := must(Open("", Options{Servers: srv}))
	var said bytes.Buffer
	save := func(x NewTailnet) {
		t.Helper()
		x.Control = "http://" + n[2] + ":8080"
		if err := m.SaveTailnet(ctx, x, &said); err != nil {
			t.Fatalf("%v\n%s", err, said.String())
		}
	}
	up := func(s string) TailnetState { t.Helper(); return must(m.TailnetUp(ctx, s)) }
	l := strings.Split(hs("preauthkeys", "create", "--user", "1", "--reusable"), "\n")
	save(NewTailnet{Server: "ssh-aaaaaaaa", Key: strings.TrimSpace(l[len(l)-1]), Routes: []string{"10.61.0.0/24"}})
	a := up("ssh-aaaaaaaa")
	if a.State != "Running" || len(a.Addresses) == 0 || !slices.Equal(a.Waiting, []string{"10.61.0.0/24"}) {
		t.Fatalf("%+v", a)
	}
	save(NewTailnet{Server: "ssh-bbbbbbbb"})
	b := up("ssh-bbbbbbbb")
	if b.State == "Running" || !strings.HasPrefix(b.SignIn, "http://"+n[2]+":8080/register/") {
		t.Fatalf("%+v", b)
	}
	t.Log(b.SignIn[:40])
	id := b.SignIn[strings.LastIndex(b.SignIn, "/")+1:]
	if out, err := exec.Command("podman", "exec", n[2], "headscale", "auth", "register", "--auth-id", id, "--user", "test").CombinedOutput(); err != nil {
		hs("nodes", "register", "--key", id, "--user", "test")
		t.Logf("%s", out)
	}
	time.Sleep(4 * time.Second)
	if b = up("ssh-bbbbbbbb"); b.State != "Running" || b.SignIn != "" || len(b.Peers) != 1 || !b.Peers[0].Online {
		t.Fatalf("%+v", b)
	}
	ping := func(to string) bool {
		return exec.Command("podman", "exec", n[1], "ping", "-c", "3", "-W", "2", to).Run() == nil
	}
	found := false
	for i := 0; i < 8 && !found; i++ { // the two look for a way to each other first
		found = ping(a.Addresses[0])
	}
	if !found {
		t.Error("the other server is not reached")
	}
	if ping("10.61.0.1") {
		t.Error("its network is reached without approval")
	}
	hs("nodes", "approve-routes", "--identifier", "1", // the first of a fresh Headscale
		"--routes", "10.61.0.0/24")
	save(NewTailnet{Server: "ssh-bbbbbbbb", Accept: true})
	time.Sleep(3 * time.Second)
	if !ping("10.61.0.1") {
		t.Error("its network is not reached")
	}
	if a = up("ssh-aaaaaaaa"); len(a.Waiting) != 0 {
		t.Errorf("%+v", a)
	}
	for s := range srv {
		if err := m.LeaveTailnet(ctx, s, false, &said); err != nil {
			t.Error(err)
		}
		if out := must(admin.Script(ctx, srv[s], nil, `ls /etc/sysctl.d/*virtomir* 2>/dev/null; systemctl is-active tailscaled; true`)); strings.TrimSpace(string(out)) != "inactive" {
			t.Errorf("left: %s", out)
		}
	}
	t.Logf("%s", said.String()[max(0, said.Len()-600):])
}
