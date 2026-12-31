package admin

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The tests here change disks, networks and servers of a real machine that may be thrown
// away: it is signed in to over SSH and has three empty disks (vdb, vdc, vdd).
//
//	VIRTOMIR_LIVE_SSH=user:password@127.0.0.1:2222 go test -run TestLiveMachine ./internal/admin
func liveSSH(t *testing.T) *Remote {
	at := os.Getenv("VIRTOMIR_LIVE_SSH")
	if at == "" {
		t.Skip("VIRTOMIR_LIVE_SSH names no machine to change")
	}
	who, addr, _ := strings.Cut(at, "@")
	user, pw, _ := strings.Cut(who, ":")
	r := &Remote{Addr: addr, User: user, Sudo: pw, Config: func(_, user string) (*ssh.ClientConfig, error) {
		return &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.Password(pw)}, HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil }, Timeout: 10 * time.Second}, nil
	}}
	t.Cleanup(func() { r.Close() })
	return r
}

type checks struct{ *testing.T }

func (c checks) ok(what string, err error) bool {
	c.Helper()
	if err != nil {
		c.Errorf("%s: %v", what, err)
	}
	return err == nil
}

func (c checks) no(what string, err error, want string) {
	c.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		c.Errorf("%s: got %v, want %q", what, err, want)
	}
}

func (c checks) software(h Host, ids ...string) {
	c.Helper()
	for _, id := range ids {
		ps, err := PackagesOf(c.Context(), h, id)
		if !c.ok(id, err) {
			continue
		}
		var log bytes.Buffer
		if err := PrepareSoftware(c.Context(), h, id, &log); err != nil {
			c.Errorf("prepare %s: %v\n%s", id, err, log.String())
		}
		if err := PackageJob(c.Context(), h, "install", ps, &log); err != nil {
			c.Errorf("install %s: %v\n%s", id, err, log.String())
			continue
		}
		c.ok("start "+id, StartSoftware(c.Context(), h, id))
	}
}

func TestLiveMachineStorage(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	if st, err := StorageOf(ctx, h); err == nil && !slices.Contains(st.Tools, "lsblk") {
		c.ok("lsblk", PackageJob(ctx, h, "install", []string{"lsblk"}, io.Discard)) // what the page offers on Alpine
	}
	do := func(s StorageChange) error { return ChangeStorage(ctx, h, s) }
	s, err := StorageOf(ctx, h)
	c.ok("storage", err)
	if len(s.Blocks) < 4 || len(s.Mounts) == 0 {
		t.Fatalf("storage: %+v", s)
	}
	c.no("the system's disk", do(StorageChange{Action: "format", Device: "/dev/vda", FS: "ext4", Erase: true}), "")
	c.no("the root", do(StorageChange{Action: "unmount", Path: "/"}), "needs")
	c.ok("partition", do(StorageChange{Action: "partition", Device: "/dev/vdb", Size: 500}))
	c.ok("format", do(StorageChange{Action: "format", Device: "/dev/vdb1", FS: "ext4", Label: "t1", Erase: true}))
	c.no("format again", do(StorageChange{Action: "format", Device: "/dev/vdb1", FS: "ext4"}), "")
	c.ok("mount", do(StorageChange{Action: "mount", Device: "/dev/vdb1", Path: "/srv/live one", Boot: true}))
	c.no("format mounted", do(StorageChange{Action: "format", Device: "/dev/vdb1", FS: "ext4", Erase: true}), "")
	c.ok("grow", do(StorageChange{Action: "grow", Device: "/dev/vdb1"}))
	s, _ = StorageOf(ctx, h)
	if i := slices.IndexFunc(s.Mounts, func(m Mount) bool { return m.Path == "/srv/live one" }); i < 0 || !s.Mounts[i].Boot || !s.Mounts[i].Mounted || s.Mounts[i].Total < 1500<<20 {
		t.Errorf("mounts: %+v", s.Mounts)
	}
	c.ok("unmount", do(StorageChange{Action: "unmount", Path: "/srv/live one"}))
	c.ok("unpartition", do(StorageChange{Action: "unpartition", Device: "/dev/vdb1", Erase: true}))
	c.ok("swap file", do(StorageChange{Action: "swapfile", Path: "/swap-live", Size: 128}))
	s, _ = StorageOf(ctx, h)
	if !slices.ContainsFunc(s.Swap, func(m Mount) bool { return m.Source == "/swap-live" }) {
		t.Errorf("swap: %+v", s.Swap)
	}
	c.ok("swap off", do(StorageChange{Action: "swapoff", Device: "/swap-live"}))

	c.ok("lvm, mdadm", PackageJob(ctx, h, "install", []string{"lvm2", "mdadm"}, io.Discard))
	c.ok("vgcreate", do(StorageChange{Action: "vgcreate", Group: "live", Devices: []string{"/dev/vdb"}, Erase: true}))
	c.ok("vgextend", do(StorageChange{Action: "vgextend", Group: "live", Devices: []string{"/dev/vdc"}, Erase: true}))
	c.no("a disk of LVM", do(StorageChange{Action: "format", Device: "/dev/vdb", FS: "ext4", Erase: true}), "")
	c.ok("lvcreate", do(StorageChange{Action: "lvcreate", Group: "live", Name: "data", Size: 600, FS: "ext4"}))
	c.ok("mount lv", do(StorageChange{Action: "mount", Device: "/dev/live/data", Path: "/srv/lv"}))
	c.ok("lvgrow", do(StorageChange{Action: "lvgrow", Device: "/dev/live/data", Size: 200}))
	c.ok("lvsnapshot", do(StorageChange{Action: "lvsnapshot", Device: "/dev/live/data", Name: "snap", Size: 100}))
	s, _ = StorageOf(ctx, h)
	if len(s.Groups) != 1 || len(s.Groups[0].Disks) != 2 || len(s.Groups[0].Volumes) != 2 || !slices.ContainsFunc(s.Groups[0].Volumes, func(v LogicalVolume) bool { return v.Name == "snap" && v.Origin == "data" }) {
		t.Errorf("groups: %+v", s.Groups)
	}
	c.no("remove a mounted volume", do(StorageChange{Action: "lvremove", Device: "/dev/live/data", Erase: true}), "")
	c.ok("unmount lv", do(StorageChange{Action: "unmount", Path: "/srv/lv"}))
	c.ok("snapshot gone", do(StorageChange{Action: "lvremove", Device: "/dev/live/snap", Erase: true}))
	c.ok("lv gone", do(StorageChange{Action: "lvremove", Device: "/dev/live/data", Erase: true}))
	c.ok("vg gone", do(StorageChange{Action: "vgremove", Group: "live"}))

	c.ok("raid", do(StorageChange{Action: "mdcreate", Level: "raid1", Devices: []string{"/dev/vdb", "/dev/vdc"}, Erase: true}))
	s, _ = StorageOf(ctx, h)
	if len(s.Arrays) != 1 || s.Arrays[0].Level != "raid1" || len(s.Arrays[0].Members) != 2 {
		t.Fatalf("arrays: %+v", s.Arrays)
	}
	md := "/dev/" + strings.TrimPrefix(s.Arrays[0].Name, "/dev/")
	c.ok("raid add", do(StorageChange{Action: "mdadd", Device: md, Devices: []string{"/dev/vdd"}, Erase: true}))
	c.ok("raid stop", do(StorageChange{Action: "mdstop", Device: md, Erase: true}))
	if out, err := sh(ctx, h, `lsblk -rno NAME,FSTYPE /dev/vdb /dev/vdc /dev/vdd; grep -c live /etc/fstab; true`); err != nil || strings.Contains(string(out), "_") {
		t.Errorf("left over: %s %v", out, err)
	}
	if _, err = Quotas(ctx, h); err != nil && !strings.Contains(err.Error(), "not installed") {
		t.Errorf("quotas: %v", err)
	}
}

func TestLiveMachineSecurity(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	c.ok("openssl", PackageJob(ctx, h, "install", []string{"openssl"}, io.Discard))
	fs, err := Scan(ctx, h)
	c.ok("scan", err)
	for _, f := range fs {
		t.Logf("%s %s %q", f.Level, f.ID, f.Detail)
	}
	if len(fs) < 10 {
		t.Errorf("only %d findings", len(fs))
	}
	m, err := MACOf(ctx, h)
	c.ok("mac", err)
	t.Logf("mac %s %s, %d booleans, %d profiles, %d denials", m.Kind, m.Mode, len(m.Booleans), len(m.Profiles), len(m.Denials))
	if m.Kind == "selinux" {
		c.ok("boolean", SetMAC(ctx, h, MACChange{"httpd_can_network_connect", "on"}))
	}
	c.software(h, "fail2ban")
	if _, err := Jails(ctx, h); err != nil {
		t.Errorf("jails: %v", err)
	}
	js, _ := Jails(ctx, h)
	t.Logf("jails %+v", js)
	if len(js) > 0 {
		c.ok("ban", Ban(ctx, h, js[0].Name, "203.0.113.7", true))
		if js, _ = Jails(ctx, h); !slices.Contains(js[0].Banned, "203.0.113.7") {
			t.Errorf("not banned: %+v", js)
		}
		c.ok("unban", Ban(ctx, h, js[0].Name, "203.0.113.7", false))
	}
	c.ok("own certificate", GetCertificate(ctx, h, NewCertificate{Domains: []string{"live.example"}, How: "self"}))
	cs, err := Certificates(ctx, h)
	c.ok("certificates", err)
	if !slices.ContainsFunc(cs, func(x Certificate) bool {
		return slices.Contains(x.Names, "live.example") && x.SelfSigned && x.Days > 300 && x.Key != ""
	}) {
		t.Errorf("certificates: %+v", cs)
	}

	// SSH: a change is a trial until it is kept.
	was, err := SSHOf(ctx, h)
	c.ok("ssh", err)
	t.Logf("%+v", was)
	set := was
	set.MaxTries = 4
	c.ok("set ssh", SetSSH(ctx, h, set))
	tr, err := TrialOf(ctx, h)
	c.ok("trial", err)
	if !tr.Pending || tr.Seconds < 30 {
		t.Errorf("trial: %+v", tr)
	}
	c.no("two at once", SetSSH(ctx, h, set), "")
	c.ok("undo", EndTrial(ctx, h, false))
	if now, _ := SSHOf(ctx, h); now.MaxTries != was.MaxTries {
		t.Errorf("not undone: %+v", now)
	}
	c.ok("again", SetSSH(ctx, h, set))
	c.ok("keep", EndTrial(ctx, h, true))
	if now, _ := SSHOf(ctx, h); now.MaxTries != 4 {
		t.Errorf("not kept: %+v", now)
	}

	// The firewall.
	f, err := FirewallOf(ctx, h)
	c.ok("firewall", err)
	if f.Tool == "" || f.Tool == "nftables" {
		c.software(h, "firewall")
		f, _ = FirewallOf(ctx, h)
	}
	t.Logf("firewall %s active %v ssh %d", f.Tool, f.Active, f.SSH)
	if !f.Active {
		c.ok("on", ChangeFirewall(ctx, h, FirewallChange{Action: "on"}))
		c.ok("keep", EndTrial(ctx, h, true))
	}
	c.ok("rule", ChangeFirewall(ctx, h, FirewallChange{Action: "add", Rule: FirewallRule{Allow: true, Port: "8080", Proto: "tcp"}}))
	c.ok("keep", EndTrial(ctx, h, true))
	c.ok("rule from", ChangeFirewall(ctx, h, FirewallChange{Action: "add", Rule: FirewallRule{Allow: false, Port: "9000-9010", Proto: "udp", Source: "192.0.2.0/24"}}))
	c.ok("keep", EndTrial(ctx, h, true))
	f, err = FirewallOf(ctx, h)
	c.ok("firewall", err)
	if !f.Active {
		t.Error("the firewall is off")
	}
	n := 0
	for _, r := range f.Rules {
		t.Logf("%+v", r)
		if r.Port == "8080" || strings.HasPrefix(r.Port, "9000") {
			n++
			c.ok("delete", ChangeFirewall(ctx, h, FirewallChange{Action: "delete", Rule: r}))
			c.ok("keep", EndTrial(ctx, h, true))
		}
	}
	if n < 2 {
		t.Errorf("%d of the rules are there", n)
	}
	c.ok("off", ChangeFirewall(ctx, h, FirewallChange{Action: "off"}))
	c.ok("keep", EndTrial(ctx, h, true))
}

func TestLiveMachineDatabases(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	c.software(h, "mariadb", "postgresql", "redis")
	for _, e := range []string{"mysql", "postgresql"} {
		do := func(x DatabaseChange) error { return ChangeDatabase(ctx, h, e, x) }
		if d, err := DatabasesOf(ctx, h, e); err != nil || d.Version == "" {
			t.Errorf("%s: %+v %v", e, d, err)
			continue
		}
		_ = do(DatabaseChange{Action: "drop", Database: "live"})
		_ = do(DatabaseChange{Action: "dropuser", User: "ada"})
		c.ok(e+" create", do(DatabaseChange{Action: "create", Database: "live"}))
		c.ok(e+" user", do(DatabaseChange{Action: "user", User: "ada", Database: "live", Password: "it's a secret"}))
		c.ok(e+" password", do(DatabaseChange{Action: "password", User: "ada", Password: "another'secret"}))
		_, err := Query(ctx, h, e, "live", "CREATE TABLE t (a int, b varchar(20)); INSERT INTO t VALUES (1, 'x,\ty'), (2, NULL);")
		c.ok(e+" write", err)
		r, err := Query(ctx, h, e, "live", "SELECT a, b FROM t ORDER BY a")
		c.ok(e+" read", err)
		if len(r.Rows) != 2 || r.Rows[0][1] != "x,\ty" || len(r.Columns) != 2 {
			t.Errorf("%s rows: %+v", e, r)
		}
		_, err = Query(ctx, h, e, "live", "SELECT nonsense")
		c.no(e+" wrong", err, "nonsense")
		var dump bytes.Buffer
		c.ok(e+" dump", Dump(ctx, h, e, "live", &dump))
		if dump.Len() < 200 {
			t.Errorf("%s: a dump of %d bytes", e, dump.Len())
		}
		_, err = run(ctx, h, dump.Bytes(), `cat >/root/live.dump`)
		c.ok("upload", err)
		_, err = Query(ctx, h, e, "live", "DROP TABLE t")
		c.ok(e+" drop table", err)
		c.ok(e+" restore", Restore(ctx, h, e, "live", "/root/live.dump"))
		if r, err = Query(ctx, h, e, "live", "SELECT count(*) FROM t"); err != nil || len(r.Rows) != 1 || r.Rows[0][0] != "2" {
			t.Errorf("%s after the restore: %+v %v", e, r, err)
		}
		d, err := DatabasesOf(ctx, h, e)
		c.ok(e, err)
		if !slices.ContainsFunc(d.Databases, func(x Database) bool { return x.Name == "live" && x.Tables == 1 }) || !slices.ContainsFunc(d.Users, func(u DBUser) bool { return u.Name == "ada" }) {
			t.Errorf("%s: %+v", e, d)
		}
		c.ok(e+" drop", do(DatabaseChange{Action: "drop", Database: "live"}))
		c.ok(e+" drop user", do(DatabaseChange{Action: "dropuser", User: "ada"}))
	}
	_, err := Query(ctx, h, "redis", "", "SET live 1")
	c.ok("redis set", err)
	r, err := Query(ctx, h, "redis", "", "GET live")
	c.ok("redis get", err)
	if !strings.Contains(r.Text, "1") {
		t.Errorf("redis: %+v", r)
	}
	if d, err := DatabasesOf(ctx, h, "redis"); err != nil || len(d.Databases) == 0 {
		t.Errorf("redis: %+v %v", d, err)
	}
}

func TestLiveMachineServices(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	c.software(h, "samba", "nfs", "wireguard", "bind", "postfix")
	c.ok("samba share", SaveShare(ctx, h, Share{Kind: "samba", Name: "live", Path: "/srv/live share", Users: []string{"ops"}}))
	c.ok("samba password", SambaPassword(ctx, h, "ops", "a secret"))
	c.ok("nfs share", SaveShare(ctx, h, Share{Kind: "nfs", Path: "/srv/live-nfs", Clients: []string{"192.0.2.0/24", "10.0.0.5"}, ReadOnly: true}))
	s, err := SharesOf(ctx, h)
	c.ok("shares", err)
	if !s.Samba || !s.NFS || !slices.Contains(s.SambaUsers, "ops") || !slices.ContainsFunc(s.Shares, func(x Share) bool { return x.Kind == "samba" && x.Name == "live" && x.Path == "/srv/live share" }) ||
		!slices.ContainsFunc(s.Shares, func(x Share) bool {
			return x.Kind == "nfs" && x.Path == "/srv/live-nfs" && len(x.Clients) == 2 && x.ReadOnly
		}) {
		t.Errorf("shares: %+v", s)
	}
	c.ok("samba gone", DeleteShare(ctx, h, "samba", "live"))
	c.ok("nfs gone", DeleteShare(ctx, h, "nfs", "/srv/live-nfs"))

	_, _ = sh(ctx, h, `systemctl disable --now wg-quick@wglive; rm -f /etc/wireguard/wglive.conf`)
	c.ok("tunnel", CreateTunnel(ctx, h, NewTunnel{Name: "wglive", Address: "10.77.0.1/24", Port: 51999, Internet: true}))
	conf, err := AddPeer(ctx, h, "wglive", NewPeer{Name: "phone", Endpoint: "vpn.example.com"})
	c.ok("peer", err)
	if !strings.Contains(conf, "PrivateKey") || !strings.Contains(conf, "vpn.example.com:51999") || !strings.Contains(conf, "10.77.0.2/32") {
		t.Errorf("the device gets %s", conf)
	}
	ts, err := Tunnels(ctx, h)
	c.ok("tunnels", err)
	if len(ts) != 1 || !ts[0].Active || len(ts[0].Peers) != 1 || ts[0].Peers[0].Name != "phone" {
		t.Errorf("tunnels: %+v", ts)
	} else {
		c.ok("peer gone", RemovePeer(ctx, h, "wglive", ts[0].Peers[0].PublicKey))
	}

	_ = DeleteZone(ctx, h, "live.example")
	const bindConf = `cat "$(ls /etc/bind/named.conf.local /etc/named.conf /etc/bind/named.conf 2>/dev/null | head -1)" | grep -v '^$'`
	was, err := sh(ctx, h, bindConf)
	c.ok("configuration of BIND", err)
	c.ok("zone", CreateZone(ctx, h, NewZone{Name: "live.example", Server: "ns1.live.example", Address: "192.0.2.10", Email: "admin@live.example"}))
	zs, err := DNSZones(ctx, h)
	c.ok("zones", err)
	i := slices.IndexFunc(zs, func(z Zone) bool { return z.Name == "live.example" })
	if i < 0 {
		t.Errorf("zones: %+v", zs)
	} else {
		x, err := ReadText(ctx, h, zs[i].File)
		c.ok("zone file", err)
		c.ok("save zone", SaveZone(ctx, h, "live.example", x.Content+"www A 192.0.2.11\n", x.Hash))
		c.no("bad zone", SaveZone(ctx, h, "live.example", x.Content+"www A nonsense\n", ""), "")
		time.Sleep(time.Second)
		if out, err := sh(ctx, h, `python3 - <<'P'
import socket,struct
q=b'\x12\x34\x01\x00\x00\x01'+b'\0'*6+b'\x03www\x04live\x07example\0\0\x01\0\x01'
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM);s.settimeout(3);s.sendto(q,('127.0.0.1',53));r=s.recv(512);print('.'.join(map(str,r[r.index(b'\xc0\x0c')+12:][:4])))
P`); err != nil || strings.TrimSpace(string(out)) != "192.0.2.11" {
			t.Errorf("the name server answers %q %v", out, err)
		}
	}
	c.ok("zone gone", DeleteZone(ctx, h, "live.example"))
	if now, _ := sh(ctx, h, bindConf); string(now) != string(was) || len(was) == 0 {
		t.Errorf("the configuration of BIND was\n%s\nand is\n%s", was, now)
	}
	if zs, _ = DNSZones(ctx, h); slices.ContainsFunc(zs, func(z Zone) bool { return z.Name == "live.example" }) {
		t.Errorf("zones: %+v", zs)
	}
	m, err := MailOf(ctx, h)
	c.ok("mail", err)
	if m.Settings["myhostname"] == "" {
		t.Errorf("mail: %+v", m)
	}
	c.ok("set mail", SetMail(ctx, h, map[string]string{"message_size_limit": "20480000"}))
	if m, _ = MailOf(ctx, h); m.Settings["message_size_limit"] != "20480000" {
		t.Errorf("mail: %+v", m.Settings)
	}
	c.ok("flush", MailQueue(ctx, h, "flush", ""))
}

func TestLiveMachineContainers(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	engine := "docker"
	if l, err := Softwares(ctx, h); c.ok("software", err) && slices.ContainsFunc(l, func(x SoftwareState) bool { return x.ID == engine && !x.Offered && !x.Installed }) {
		engine = "podman"
	}
	c.software(h, engine)
	_, has, err := Projects(ctx, h)
	c.ok("projects", err)
	if !has {
		t.Fatal("no Compose after installing " + engine)
	}
	c.no("bad file", NewProject(ctx, h, "live", "services: 5"), "")
	c.ok("project", NewProject(ctx, h, "live", "services:\n  web:\n    image: docker.io/library/busybox:stable\n    command: sleep 1000\n"))
	ps, _, err := Projects(ctx, h)
	c.ok("projects", err)
	i := slices.IndexFunc(ps, func(p Project) bool { return p.Name == "live" })
	if i < 0 {
		t.Fatalf("projects: %+v", ps)
	}
	for _, a := range []string{"up", "update", "stop", "up", "restart"} {
		var log bytes.Buffer
		if err := ProjectJob(ctx, h, ps[i], a, &log); err != nil {
			t.Errorf("%s: %v\n%s", a, err, log.String())
		}
	}
	ps, _, _ = Projects(ctx, h)
	t.Logf("%+v", ps)
	if i = slices.IndexFunc(ps, func(p Project) bool { return p.Name == "live" }); i < 0 || !strings.Contains(ps[i].Status, "running") {
		t.Errorf("not running: %+v", ps)
	}
	n, err := NewerImages(ctx, h)
	c.ok("newer", err)
	t.Logf("newer %v", n)
	c.ok("delete", ProjectJob(ctx, h, ps[i], "delete", io.Discard))
}

// TestLiveMachineNetwork cuts the machine off on purpose: it has to come back by itself.
func TestLiveMachineNetwork(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	n, err := Networking(ctx, h)
	c.ok("network", err)
	i := slices.IndexFunc(n.Nics, func(x Nic) bool { return x.Gateway != "" })
	if i < 0 || n.Manager == "" || len(n.Listening) == 0 || len(n.Routes) == 0 {
		t.Fatalf("network: %+v", n)
	}
	card := n.Nics[i]
	t.Logf("%s %+v dns %v", n.Manager, card, n.DNS)
	addr := card.Addresses[slices.IndexFunc(card.Addresses, func(a string) bool { return !strings.Contains(a, ":") })]
	good := NicChange{Name: card.Name, Addresses: []string{addr}, Gateway: card.Gateway, DNS: []string{card.Gateway}}
	c.ok("static", SetNic(ctx, h, good))
	time.Sleep(3 * time.Second)
	h.Close()
	if n, err = Networking(ctx, h); err != nil || n.Nics[slices.IndexFunc(n.Nics, func(x Nic) bool { return x.Name == card.Name })].Dynamic {
		t.Fatalf("not static: %+v %v", n, err)
	}
	c.ok("keep", EndTrial(ctx, h, true))
	c.ok("vlan", SetNic(ctx, h, NicChange{Name: "vlive", Kind: "vlan", Parent: card.Name, VLAN: 77, Addresses: []string{"10.77.7.1/24"}}))
	c.ok("keep", EndTrial(ctx, h, true))
	n, _ = Networking(ctx, h)
	if j := slices.IndexFunc(n.Nics, func(x Nic) bool { return x.Name == "vlive" }); j < 0 || n.Nics[j].Kind != "vlan" || !slices.Contains(n.Nics[j].Addresses, "10.77.7.1/24") {
		t.Errorf("no VLAN: %+v", n.Nics)
	}
	c.ok("vlan gone", SetNic(ctx, h, NicChange{Name: "vlive", Kind: "vlan", Remove: true}))
	c.ok("keep", EndTrial(ctx, h, true))

	bad := good
	bad.Addresses, bad.Gateway = []string{"203.0.113.5/24"}, "203.0.113.1"
	short, cancel := context.WithTimeout(ctx, 20*time.Second)
	t.Logf("cut off: %v", SetNic(short, h, bad))
	cancel()
	start := time.Now()
	for {
		h.Close()
		try, cancel := context.WithTimeout(ctx, 5*time.Second)
		n, err := Networking(try, h)
		cancel()
		if err == nil && slices.ContainsFunc(n.Nics, func(x Nic) bool { return slices.Contains(x.Addresses, addr) }) {
			break
		}
		if time.Since(start) > 3*time.Minute {
			t.Fatal("the machine did not come back")
		}
		time.Sleep(3 * time.Second)
	}
	t.Logf("back after %s", time.Since(start).Round(time.Second))
	c.ok("dhcp again", SetNic(ctx, h, NicChange{Name: card.Name, DHCP: true}))
	time.Sleep(4 * time.Second)
	h.Close()
	c.ok("keep", EndTrial(ctx, h, true))
}

// TestLiveMachineBasics asks everything that needs no software of its own.
func TestLiveMachineBasics(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	y, err := Look(ctx, h)
	c.ok("look", err)
	t.Logf("%+v", y)
	if y.OS == "" || y.Kernel == "" || y.CPUs == 0 || y.MemTotal == 0 || y.Packages == "" || y.Boot.IsZero() || len(y.Disks) == 0 || len(y.Addresses) == 0 {
		t.Error("look misses something")
	}
	us, err := Units(ctx, h, "service")
	c.ok("services", err)
	i := slices.IndexFunc(us, func(u Unit) bool { return slices.Contains([]string{"sshd.service", "ssh.service"}, u.Name) })
	if len(us) < 10 || i < 0 || us[i].Active != "active" {
		t.Errorf("%d services, SSH at %d", len(us), i)
	} else {
		d, err := UnitOf(ctx, h, us[i].Name)
		c.ok("a service", err)
		t.Logf("%+v", d)
		c.no("SSH is kept", UnitAction(ctx, h, us[i].Name, "stop"), "reaches this server")
	}
	j := slices.IndexFunc(us, func(u Unit) bool {
		return slices.Contains([]string{"cron.service", "crond.service", "chronyd.service", "systemd-timesyncd.service"}, u.Name) && u.Active == "active"
	})
	if j < 0 {
		t.Error("no service to try")
	} else {
		n := us[j].Name
		for _, x := range []struct{ do, active string }{{"stop", "inactive"}, {"start", "active"}, {"restart", "active"}} {
			c.ok(x.do+" "+n, UnitAction(ctx, h, n, x.do))
			if d, err := UnitOf(ctx, h, n); err != nil || d.Active != x.active {
				t.Errorf("after %s: %s %v", x.do, d.Active, err)
			}
		}
		c.ok("disable", UnitAction(ctx, h, n, "disable"))
		if d, _ := UnitOf(ctx, h, n); d.Startup != "disabled" {
			t.Errorf("after disable: %s", d.Startup)
		}
		c.ok("enable", UnitAction(ctx, h, n, "enable"))
	}
	ps, err := Processes(ctx, h)
	c.ok("processes", err)
	if len(ps) < 10 {
		t.Errorf("%d processes", len(ps))
	}
	l, err := Journal(ctx, h, LogQuery{Priority: -1, Lines: 20})
	c.ok("log", err)
	if len(l.Entries) == 0 {
		t.Error("the log is empty")
	} else {
		t.Logf("%+v", l.Entries[len(l.Entries)-1])
	}
	lf, err := LogFiles(ctx, h)
	c.ok("log files", err)
	t.Logf("%d log files", len(lf))

	u, err := Waiting(ctx, h, true)
	c.ok("updates", err)
	t.Logf("%s: %d updates, automatic %q", u.Manager, len(u.Packages), u.Automatic)
	in, err := Installed(ctx, h)
	if c.ok("installed", err); len(in) < 20 || in[0].Version == "" {
		t.Errorf("%d packages", len(in))
	}
	f, err := Search(ctx, h, "tree")
	c.ok("search", err)
	if !slices.ContainsFunc(f, func(p Package) bool { return p.Name == "tree" }) {
		t.Errorf("found %d", len(f))
	}
	var log bytes.Buffer
	c.ok("install", PackageJob(ctx, h, "install", []string{"tree"}, &log))
	c.ok("it runs", func() error { _, err := sh(ctx, h, "tree --version"); return err }())
	c.ok("remove", PackageJob(ctx, h, "remove", []string{"tree"}, &log))
	if PackageJob(ctx, h, "install", []string{"no-such-package-4711"}, &log) == nil {
		t.Error("a package that does not exist was installed")
	}
	if rs, err := Repos(ctx, h); err != nil || len(rs) == 0 {
		t.Errorf("repositories: %+v %v", rs, err)
	}

	_ = DeleteUser(ctx, h, "liveada", true)
	c.ok("user", SaveUser(ctx, h, UserChange{Name: "liveada", Password: "a Secret 4711"}, true))
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDw7OExXlD9MMenitlbRlHRTYRRIh4zeVJZzYrd0ufwE live"
	c.ok("key", SetKey(ctx, h, "liveada", key, true))
	if ks, err := Keys(ctx, h, "liveada"); err != nil || len(ks) != 1 {
		t.Errorf("keys: %v %v", ks, err)
	}
	as, gs, _, err := Accounts(ctx, h)
	c.ok("accounts", err)
	if len(gs) == 0 || !slices.ContainsFunc(as, func(a User) bool { return a.Name == "liveada" }) {
		t.Error("the user is not there")
	}
	if err := SaveCron(ctx, h, "liveada", "5 4 * * * true\n"); err != nil && strings.Contains(err.Error(), "cron is not installed") {
		t.Log("no cron here")
	} else if ts, _, err2 := CronTabs(ctx, h); err != nil || err2 != nil || !slices.ContainsFunc(ts, func(x CronTab) bool { return strings.Contains(x.Text, "5 4 * * *") }) {
		t.Errorf("cron: %+v %v %v", ts, err, err2)
	}
	c.ok("user gone", DeleteUser(ctx, h, "liveada", true))

	_, _ = sh(ctx, h, `rm -f "/root/live one.txt"`)
	c.ok("save", SaveText(ctx, h, "/root/live one.txt", "hello\n", ""))
	if x, err := ReadText(ctx, h, "/root/live one.txt"); err != nil || x.Content != "hello\n" {
		t.Errorf("text: %+v %v", x, err)
	}
	if fs, err := Folder(ctx, h, "/root"); err != nil || !slices.ContainsFunc(fs, func(x File) bool { return x.Name == "live one.txt" }) {
		t.Errorf("folder: %+v %v", fs, err)
	}
	so, err := Softwares(ctx, h)
	c.ok("software", err)
	for _, x := range so {
		if !x.Offered {
			t.Logf("not offered: %s", x.ID)
		}
	}
}

func TestLiveMachineMongo(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	c.software(h, "mongodb")
	time.Sleep(3 * time.Second)
	do := func(x DatabaseChange) error { return ChangeDatabase(ctx, h, "mongodb", x) }
	_ = do(DatabaseChange{Action: "dropuser", User: "ada"})
	c.no("create", do(DatabaseChange{Action: "create", Database: "live"}), "by itself")
	r, err := Query(ctx, h, "mongodb", "live", `db.t.insertMany([{a:1,b:"x"},{a:2}]); db.t.countDocuments()`)
	c.ok("write", err)
	t.Logf("%+v", r)
	c.ok("user", do(DatabaseChange{Action: "user", User: "ada", Database: "live", Password: `it's "a" secret`}))
	c.ok("password", do(DatabaseChange{Action: "password", User: "ada", Password: "another'secret"}))
	c.no("the user again", do(DatabaseChange{Action: "user", User: "ada", Database: "live", Password: "x-secret-x"}), "already")
	d, err := DatabasesOf(ctx, h, "mongodb")
	c.ok("databases", err)
	t.Logf("%+v", d)
	if d.Version == "" || !slices.ContainsFunc(d.Databases, func(x Database) bool { return x.Name == "live" }) || !slices.ContainsFunc(d.Users, func(u DBUser) bool { return u.Name == "ada" && len(u.Rights) == 1 }) {
		t.Error("MongoDB misses something")
	}
	_, err = Query(ctx, h, "mongodb", "live", "nonsense(")
	c.no("wrong", err, "SyntaxError")
	var dump bytes.Buffer
	c.ok("dump", Dump(ctx, h, "mongodb", "live", &dump))
	_, err = run(ctx, h, dump.Bytes(), `cat >/root/live.dump`)
	c.ok("upload", err)
	c.ok("drop", do(DatabaseChange{Action: "drop", Database: "live"}))
	c.ok("restore", Restore(ctx, h, "mongodb", "live", "/root/live.dump"))
	if r, err = Query(ctx, h, "mongodb", "live", "print('n=' + db.t.countDocuments())"); err != nil || !strings.Contains(r.Text, "n=2") {
		t.Errorf("after the restore: %+v %v", r, err)
	}
	c.ok("drop", do(DatabaseChange{Action: "drop", Database: "live"}))
	c.ok("drop user", do(DatabaseChange{Action: "dropuser", User: "ada"}))
}

func TestLiveMachineDirectory(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	c.software(h, "openldap")
	if out, err := sh(ctx, h, `i=0; until ss -Htln | grep ':389 '; do [ $i -lt 10 ] || exit 1; i=$((i+1)); sleep 1; done; command -v ldapsearch >/dev/null || { echo namingContexts; exit 0; }; ldapsearch -x -H ldap://127.0.0.1 -s base -b '' namingContexts 2>&1`); err != nil || !strings.Contains(string(out), "namingContexts") {
		t.Errorf("OpenLDAP answers %q %v", out, err)
	}
	if out, _ := sh(ctx, h, `ldapwhoami -x -H ldap://127.0.0.1 -D cn=Manager,dc=my-domain,dc=com -w secret 2>&1`); strings.Contains(string(out), "dn:") {
		t.Error("OpenLDAP takes the password of its example")
	}
	_, _ = sh(ctx, h, `systemctl disable --now slapd`)       // Samba AD brings its own on the same port
	_, _ = sh(ctx, h, `systemctl disable --now named bind9`) // and its own DNS
	if l, err := Softwares(ctx, h); err == nil && slices.ContainsFunc(l, func(x SoftwareState) bool { return x.ID == "samba-ad" && !x.Offered }) {
		t.Log("Samba AD is not offered here")
		return
	}
	c.software(h, "samba-ad")
	_, _ = sh(ctx, h, `systemctl stop samba-ad-dc samba 2>/dev/null; rm -rf /var/lib/samba/private/* /var/lib/samba/sysvol /etc/samba/smb.conf; true`)
	c.no("a weak domain", ChangeDomain(ctx, h, DomainChange{Action: "provision", Realm: "one", Password: "Live-Secret-4711"}), "looks like")
	c.ok("provision", ChangeDomain(ctx, h, DomainChange{Action: "provision", Realm: "ad.live.example", Password: "Live-Secret-4711"}))
	time.Sleep(4 * time.Second)
	do := func(a, n, g, p string) {
		c.ok(a, ChangeDomain(ctx, h, DomainChange{Action: a, Name: n, Group: g, Password: p}))
	}
	do("user", "ada", "", "Live-Secret-4712")
	do("group", "makers", "", "")
	do("member", "ada", "makers", "")
	do("disable", "ada", "", "")
	do("enable", "ada", "", "")
	do("password", "ada", "", "Live-Secret-4713")
	d, err := DomainOf(ctx, h)
	c.ok("domain", err)
	t.Logf("%+v", d)
	if !strings.EqualFold(d.Realm, "ad.live.example") || !slices.Contains(d.List, DirectoryUser{Name: "ada"}) || !slices.Contains(d.List, DirectoryUser{Name: "makers", Group: true}) {
		t.Error("the domain misses something")
	}
	if out, err := sh(ctx, h, `sleep 2; smbclient -L 127.0.0.1 -U ada%Live-Secret-4713 2>&1 || ldapsearch -x -H ldap://127.0.0.1 -s base -b '' 2>&1`); err != nil || !strings.Contains(string(out), "sysvol") && !strings.Contains(string(out), "dn:") {
		t.Errorf("signing in: %q %v", out, err)
	}
	do("unmember", "ada", "makers", "")
	do("deletegroup", "makers", "", "")
	do("deleteuser", "ada", "", "")
}

// TestLiveMachineCertificate gets one from an ACME server of its own (Pebble, whose program the
// environment names): certbot is told in cli.ini to ask there instead of Let's Encrypt.
func TestLiveMachineCertificate(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	pebble, err := os.ReadFile(os.Getenv("VIRTOMIR_LIVE_PEBBLE"))
	if err != nil {
		t.Skip("VIRTOMIR_LIVE_PEBBLE names no program")
	}
	c.software(h, "certbot", "nginx")
	_, err = run(ctx, h, pebble, `rm -rf /etc/letsencrypt/accounts; rm -f /usr/local/bin/pebble; cat >/usr/local/bin/pebble; chmod 755 /usr/local/bin/pebble; mkdir -p /etc/pebble /etc/letsencrypt; cd /etc/pebble
openssl req -x509 -newkey rsa:2048 -nodes -days 9 -subj /CN=localhost -addext subjectAltName=DNS:localhost,IP:127.0.0.1 -keyout k.pem -out c.pem 2>/dev/null
echo '{"pebble":{"listenAddress":"127.0.0.1:14000","managementListenAddress":"127.0.0.1:15000","certificate":"/etc/pebble/c.pem","privateKey":"/etc/pebble/k.pem","httpPort":80,"tlsPort":443,"ocspResponderURL":"","externalAccountBindingRequired":false}}' >c.json
grep -q live.test /etc/hosts || echo '127.0.0.1 live.test www.live.test' >>/etc/hosts
printf 'server = https://127.0.0.1:14000/dir\nno-verify-ssl = true\n' >/etc/letsencrypt/cli.ini
export PEBBLE_VA_NOSLEEP=1 PEBBLE_WFE_NONCEREJECT=0; pkill pebble; sleep 1; setsid /usr/local/bin/pebble -config /etc/pebble/c.json </dev/null >/var/log/pebble.log 2>&1 & sleep 3; pgrep -f /usr/local/bin/pebble`)
	if !c.ok("pebble", err) {
		return
	}
	_ = CertificateAction(ctx, h, "live.test", "delete")
	_ = SiteAction(ctx, h, "livetest", "delete")
	c.ok("a site", SaveSite(ctx, h, Site{Name: "livetest", Domains: []string{"live.test", "www.live.test"}, Kind: "files", Target: "/var/www/livetest", Port: 80}))
	c.ok("webroot", GetCertificate(ctx, h, NewCertificate{Domains: []string{"live.test", "www.live.test"}, Email: "admin@live.test", How: "webroot", Webroot: "/var/www/livetest"}))
	get := func() *Certificate {
		cs, err := Certificates(ctx, h)
		c.ok("certificates", err)
		if i := slices.IndexFunc(cs, func(x Certificate) bool { return x.Certbot == "live.test" }); i >= 0 {
			return &cs[i]
		}
		return nil
	}
	x := get()
	if x == nil || len(x.Names) != 2 || x.Days < 1 || x.SelfSigned {
		t.Fatalf("certificate: %+v", x)
	}
	t.Logf("%+v", x)
	c.ok("https", SaveSite(ctx, h, Site{Name: "livetest", Domains: []string{"live.test", "www.live.test"}, Kind: "files", Target: "/var/www/livetest", Port: 443, Certificate: x.Path, Key: x.Key}))
	served := func() string {
		out, err := sh(ctx, h, `sleep 1; echo | openssl s_client -connect 127.0.0.1:443 -servername live.test 2>/dev/null | openssl x509 -noout -serial`)
		c.ok("https answers", err)
		return string(out)
	}
	before := served()
	c.ok("renew", CertificateAction(ctx, h, "live.test", "renew"))
	if after := served(); after == before || after == "" {
		t.Errorf("after renewing, Nginx still serves %s", after)
	}
	c.no("in use", CertificateAction(ctx, h, "live.test", "delete"), "")
	c.ok("site gone", SiteAction(ctx, h, "livetest", "delete"))
	c.ok("certificate gone", CertificateAction(ctx, h, "live.test", "delete"))
	_, _ = sh(ctx, h, `systemctl stop nginx`)
	c.ok("standalone", GetCertificate(ctx, h, NewCertificate{Domains: []string{"live.test"}, Email: "admin@live.test", How: "standalone"}))
	if get() == nil {
		t.Error("no certificate")
	}
	c.ok("certificate gone", CertificateAction(ctx, h, "live.test", "delete"))
	_, _ = sh(ctx, h, `pkill pebble; rm -f /etc/letsencrypt/cli.ini`)
}

// TestLiveMachineOneUpdate installs the first update that waits, alone.
func TestLiveMachineOneUpdate(t *testing.T) {
	h, c, ctx := liveSSH(t), checks{t}, t.Context()
	u, err := Waiting(ctx, h, true)
	c.ok("updates", err)
	if len(u.Packages) == 0 {
		t.Skip("everything is up to date")
	}
	p := u.Packages[len(u.Packages)-1]
	t.Logf("%s: %+v", u.Manager, p)
	c.ok("update "+p.Name, PackageJob(ctx, h, "upgrade", []string{p.Name}, io.Discard))
	u, err = Waiting(ctx, h, false)
	c.ok("updates again", err)
	if slices.ContainsFunc(u.Packages, func(x Package) bool { return x.Name == p.Name }) {
		t.Errorf("%s still waits", p.Name)
	}
}
