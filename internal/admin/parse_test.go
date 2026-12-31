package admin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// untouched is a server that must not be asked anything.
type untouched struct{ t *testing.T }

func (u untouched) Do(_ context.Context, c Cmd) (Result, error) {
	u.t.Helper()
	u.t.Errorf("a refused change reached the server: %.80q", c.Argv)
	return Result{}, nil
}
func (untouched) Carrier() []string { return []string{"ssh.service"} }

// TestRefusals: what could break out of a script, or take the way in away, never leaves here.
func TestRefusals(t *testing.T) {
	h, ctx := untouched{t}, t.Context()
	for name, err := range map[string]error{
		"unit with a command":   UnitAction(ctx, h, "nginx.service; reboot", "stop"),
		"unit like a flag":      UnitAction(ctx, h, "--root=/x.service", "stop"),
		"unknown unit action":   UnitAction(ctx, h, "nginx.service", "destroy"),
		"stopping the way in":   UnitAction(ctx, h, "ssh.service", "stop"),
		"removing sshd":         PackageJob(ctx, h, "remove", []string{"openssh-server"}, nil),
		"package like a flag":   PackageJob(ctx, h, "install", []string{"--allow-downgrades"}, nil),
		"package with a pipe":   PackageJob(ctx, h, "install", []string{"a|b"}, nil),
		"root is not deleted":   DeleteUser(ctx, h, "root", false),
		"user with a colon":     DeleteUser(ctx, h, "a:b", false),
		"device with a command": ChangeStorage(ctx, h, StorageChange{Action: "format", Device: "/dev/vdb;id", FS: "ext4"}),
		"device going up":       ChangeStorage(ctx, h, StorageChange{Action: "format", Device: "/dev/../etc/passwd", FS: "ext4"}),
		"mount over the root":   ChangeStorage(ctx, h, StorageChange{Action: "mount", Device: "/dev/vdb1", Path: "/"}),
		"mount over /etc":       ChangeStorage(ctx, h, StorageChange{Action: "mount", Device: "/dev/vdb1", Path: "/etc"}),
		"options with a space":  ChangeStorage(ctx, h, StorageChange{Action: "mount", Device: "/dev/vdb1", Path: "/srv/x", Options: "rw /etc"}),
		"path with a new line":  ChangeStorage(ctx, h, StorageChange{Action: "mount", Device: "/dev/vdb1", Path: "/srv/x\n/dev/sda / ext4"}),
		"database name":         ChangeDatabase(ctx, h, "mysql", DatabaseChange{Action: "drop", Database: "a`; DROP"}),
		"unknown engine":        ChangeDatabase(ctx, h, "oracle", DatabaseChange{Action: "create", Database: "a"}),
		"zone name":             CreateZone(ctx, h, NewZone{Name: "a.b\"; };", Server: "ns.a.b", Address: "192.0.2.1"}),
		"zone address":          CreateZone(ctx, h, NewZone{Name: "a.b", Server: "ns.a.b", Address: "here"}),
		"firewall source":       ChangeFirewall(ctx, h, FirewallChange{Action: "add", Rule: FirewallRule{Allow: true, Port: "22", Proto: "tcp", Source: "$(id)"}}),
		"firewall port":         ChangeFirewall(ctx, h, FirewallChange{Action: "add", Rule: FirewallRule{Allow: true, Port: "22;id", Proto: "tcp"}}),
		"card name":             SetNic(ctx, h, NicChange{Name: "eth0/../x", DHCP: true}),
		"card address":          SetNic(ctx, h, NicChange{Name: "eth0", Addresses: []string{"192.0.2.300/24"}}),
		"file with a relative":  SaveText(ctx, h, "etc/passwd", "", ""),
		"signal":                Signal(ctx, h, 1, "KILL"),
	} {
		if err == nil {
			t.Errorf("%s was not refused", name)
		}
	}
}

func TestStorageTree(t *testing.T) {
	s := parseStorage([]byte(`@@lsblk
{"blockdevices":[{"name":"vda","path":"/dev/vda","type":"disk","parttype":null,"size":12884901888,"pttype":"gpt","rota":false,"ro":false,"mountpoint":null,"children":[
{"name":"vda1","path":"/dev/vda1","type":"part","parttype":"4f68bce3-e8cd-4db1-96e7-fbcaf984b709","size":12750667264,"fstype":"ext4","mountpoint":"/"},
{"name":"vda14","path":"/dev/vda14","type":"part","parttype":"21686148-6449-6e6f-744e-656564454649","size":3145728}]},
{"name":"vdb","path":"/dev/vdb","type":"disk","size":"2147483648","pttype":"gpt","rota":"1","ro":"0"}]}
`))
	if len(s.Blocks) != 2 || len(s.Blocks[0].Children) != 2 {
		t.Fatalf("blocks: %+v", s.Blocks)
	}
	a, b := s.Blocks[0], s.Blocks[1]
	if a.Free < 100<<20 || a.Free > 200<<20 {
		t.Errorf("vda has %d free", a.Free)
	}
	if x := a.Children[1]; x.Kind != "boot" || !x.ReadOnly {
		t.Errorf("the partition the server starts from is offered for changes: %+v", x)
	}
	if b.Size != 2<<30 || !b.Rotates || b.Free != b.Size { // older tools print text
		t.Errorf("vdb: %+v", b)
	}
	if !strings.Contains(storageScript, "-o NAME,") {
		t.Error("lsblk answers with a flat list without NAME")
	}
}

func TestNetworkParsing(t *testing.T) {
	n := parseNetwork([]byte(`@@manager
networkd
@@addr
[{"ifname":"lo","flags":["LOOPBACK","UP"],"mtu":65536,"operstate":"UNKNOWN","addr_info":[{"family":"inet","local":"127.0.0.1","prefixlen":8,"scope":"host"}]},{"ifname":"ens2","flags":["UP"],"mtu":1500,"operstate":"UP","address":"52:54:00:00:00:01","addr_info":[{"family":"inet","local":"192.0.2.10","prefixlen":24,"scope":"global"},{"family":"inet6","local":"2001:db8::7","prefixlen":64,"scope":"global","dynamic":true}]}]
@@route
[{"dst":"default","gateway":"192.0.2.1","dev":"ens2","protocol":"static"}]
@@route6
[]
@@dns
192.0.2.53
@@search
.
@@ports
udp UNCONN 0 0 [fe80::5054:ff:fe94:622]%ens2:53 [::]:* users:(("named",pid=709,fd=32))
tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=7,fd=3))
tcp LISTEN 0 128 127.0.0.53%lo:53 0.0.0.0:*
tcp LISTEN 0 128 *:80 *:* users:(("nginx",pid=9,fd=3))
`))
	i := slices.IndexFunc(n.Nics, func(x Nic) bool { return x.Name == "ens2" })
	if i < 0 || n.Nics[i].Gateway != "192.0.2.1" || !slices.Equal(n.Nics[i].Addresses, []string{"192.0.2.10/24", "2001:db8::7/64"}) {
		t.Errorf("cards: %+v", n.Nics)
	} else if n.Nics[i].Dynamic {
		t.Error("an address the router announces is not DHCP")
	}
	got := map[string]bool{}
	for _, l := range n.Listening {
		got[l.Address+" "+l.Process] = l.Open
	}
	for k, open := range map[string]bool{"fe80::5054:ff:fe94:622 named": true, "0.0.0.0 sshd": true, "127.0.0.53 ": false, "* nginx": true} {
		if o, ok := got[k]; !ok || o != open {
			t.Errorf("listening %q: %v, all %v", k, o, got)
		}
	}
}

func TestFirewallParsing(t *testing.T) {
	for args, want := range map[string]FirewallRule{
		"allow 22/tcp":    {Allow: true, Port: "22", Proto: "tcp"},
		"deny 25":         {Port: "25"},
		"allow OpenSSH":   {Allow: true, Name: "OpenSSH"},
		"limit in 22/tcp": {Allow: true, Port: "22", Proto: "tcp"},
		"allow from 192.0.2.0/24 to any port 5432 proto tcp": {Allow: true, Port: "5432", Proto: "tcp", Source: "192.0.2.0/24"},
	} {
		r := parseUFW(args)
		if r.ID != args || r.Allow != want.Allow || r.Port != want.Port || r.Proto != want.Proto || r.Name != want.Name || r.Source != want.Source {
			t.Errorf("%s: %+v", args, r)
		}
	}
	f := parseFirewall([]byte("@@tool\nfirewalld\n@@active\nrunning\n@@zone\npublic\n@@services\nssh http\n@@fwports\n8080/tcp\n@@rich\nrule family=\"ipv4\" source address=\"192.0.2.7\" port port=\"22\" protocol=\"tcp\" drop\n@@ssh\n22\n"))
	if !f.Active || f.Default != "deny" || len(f.Rules) != 4 || f.SSH != 22 {
		t.Fatalf("firewalld: %+v", f)
	}
	if r := f.Rules[3]; r.Source != "192.0.2.7" || r.Port != "22" || r.Allow || r.Text != "" {
		t.Errorf("rich rule: %+v", r)
	}
}

func TestUpdatesParsing(t *testing.T) {
	apt := parseUpdates([]byte("@@pm\napt-get\n@@at\n1700000000\n@@auto\nsecurity\n@@list\nopenssl [3.5.4-1] (3.5.4-1+deb13u2 Debian-Security:13/stable-security [amd64])\ncurl [8.14.1-2] (8.14.1-3 Debian:13.2/stable [amd64])\n"))
	if len(apt.Packages) != 2 || !apt.Packages[0].Security || apt.Packages[1].Security || apt.Packages[0].New != "3.5.4-1+deb13u2" || apt.Automatic != "security" {
		t.Errorf("apt: %+v", apt)
	}
	dnf := parseUpdates([]byte("@@pm\ndnf\n@@list\nopenssl-libs.x86_64   1:3.5.4-2.fc44   updates\nObsoleting packages\nold.noarch 1 updates\n@@security\nFEDORA-2026-1 Important/Sec. openssl-libs-1:3.5.4-2.fc44.x86_64\n"))
	if len(dnf.Packages) != 1 || dnf.Packages[0].Name != "openssl-libs" || !dnf.Packages[0].Security {
		t.Errorf("dnf: %+v", dnf)
	}
}

func TestUnitsParsing(t *testing.T) {
	l := parseUnits([]byte("@@units\n● certbot.service loaded failed failed Certbot\nssh.service loaded active running OpenBSD Secure Shell server\ngone.service not-found inactive dead gone.service\n@@files\nssh.service enabled enabled\ncertbot.service static -\nidle.service disabled enabled\nsshd.service alias -\n"), "service", []string{"ssh.service"})
	if len(l) != 3 {
		t.Fatalf("units: %+v", l)
	}
	if c := l[0]; c.Name != "certbot.service" || c.Active != "failed" || c.Startup != "static" {
		t.Errorf("certbot: %+v", c)
	}
	if s := l[2]; !s.Carrier || s.Startup != "enabled" || s.Description != "OpenBSD Secure Shell server" {
		t.Errorf("ssh: %+v", s)
	}
}

func TestSerial(t *testing.T) {
	for text, want := range map[string]uint64{
		"@ IN SOA ns1.a. admin.a. (\n\t2026123101 ; serial\n\t3600 )": 2026123101,
		"@ SOA ns1.a. admin.a. 7 3600 900 1 1":                        7,
		"@ IN SOA ns.a. x.a. ( ; first\n ; second\n 42 1 1 1 1 )":     42,
	} {
		if n, ok := soaSerial(text); !ok || n != want {
			t.Errorf("%q: %d %v", text, n, ok)
		}
	}
	if _, ok := soaSerial("www A 192.0.2.1"); ok {
		t.Error("a zone without SOA has a serial")
	}
}

func TestQuote(t *testing.T) {
	for _, s := range []string{"plain", "it's", `$(id) "x" \`, "a\nb", ""} {
		out, err := exec.Command("sh", "-c", "printf %s "+quote(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("%q became %q %v", s, out, err)
		}
	}
}

// TestTrialPutsBack runs the restore script of a trial on real files: a changed file, a new
// one and one that was deleted are as before.
func TestTrialPutsBack(t *testing.T) {
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	write := func(n, text string) {
		if err := os.WriteFile(p(n), []byte(text), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("changed it's", "old")
	write("deleted", "still here")
	tr := trial{what: "test", paths: []string{p("changed it's"), p("new"), p("deleted")}, restore: "echo done >" + quote(p("ran"))}
	script := tr.script("printf new >" + quote(p("changed it's")) + "; echo x >" + quote(p("new")) + "; rm " + quote(p("deleted")))
	// Only the trial's own folder and systemd are stand-ins.
	script = strings.ReplaceAll(script, trialDir, p("trial"))
	script = strings.ReplaceAll(script, "/run/systemd/system", dir)
	bin := t.TempDir()
	for _, n := range []string{"systemctl", "systemd-run"} {
		if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command("sh", "-c", script)
	c.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if b, _ := os.ReadFile(p("changed it's")); string(b) != "new" {
		t.Fatalf("the change was not made: %q", b)
	}
	if out, err := exec.Command("sh", p("trial/restore.sh")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if b, _ := os.ReadFile(p("changed it's")); string(b) != "old" {
		t.Errorf("not put back: %q", b)
	}
	if b, _ := os.ReadFile(p("deleted")); string(b) != "still here" {
		t.Errorf("the deleted file is %q", b)
	}
	if _, err := os.Stat(p("new")); err == nil {
		t.Error("the new file stayed")
	}
	if _, err := os.Stat(p("ran")); err != nil {
		t.Error("the restore command did not run")
	}
	if _, err := os.Stat(p("trial")); err == nil {
		t.Error("the trial still waits")
	}
}

// TestRegistryIsSealed: a password for sudo is not readable in the state folder.
func TestRegistryIsSealed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "servers.json")
	r, err := OpenRegistry(file)
	if err != nil {
		t.Fatal(err)
	}
	e, err := r.Put(Entry{Name: "mail", Address: "192.0.2.25", User: "ops", Sudo: "a-secret-word"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Addr() != "192.0.2.25:22" {
		t.Errorf("address %s", e.Addr())
	}
	raw, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(raw), "a-secret-word") {
		t.Errorf("the password can be read in %s (%v)", file, err)
	}
	again, err := OpenRegistry(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.Find(func(x Entry) bool { return x.ID == e.ID }); !ok || got.Sudo != "a-secret-word" {
		t.Errorf("after a restart: %+v %v", got, ok)
	}
}
