package admin

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLive changes a real system, one that may be thrown away: a container with systemd.
//
//	podman run -d --name vm --systemd=always <image with systemd, openssh, cron, sudo, nginx>
//	VIRTOMIR_LIVE_ADMIN="podman exec -i vm" go test -run TestLive ./internal/admin
func TestLive(t *testing.T) {
	via := strings.Fields(os.Getenv("VIRTOMIR_LIVE_ADMIN"))
	if len(via) == 0 {
		t.Skip("VIRTOMIR_LIVE_ADMIN names no system to change")
	}
	h := inside{via}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	ok := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	no := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", what, err, want)
		}
	}

	y, err := Look(ctx, h)
	ok("look", err)
	if y.OS == "" || y.Kernel == "" || y.CPUs == 0 || y.MemTotal == 0 || !y.Systemd || y.Packages == "" || y.Boot.IsZero() {
		t.Errorf("system: %+v", y)
	}
	t.Logf("%s, %s, %d disks, failed %v", y.OS, y.Packages, len(y.Disks), y.Failed)

	// Services.
	us, err := Units(ctx, h, "service")
	ok("units", err)
	find := func(n string) *Unit {
		if i := slices.IndexFunc(us, func(u Unit) bool { return u.Name == n }); i >= 0 {
			return &us[i]
		}
		return nil
	}
	if find("nginx.service") == nil {
		t.Fatalf("no nginx among %d units", len(us))
	}
	ok("start", UnitAction(ctx, h, "nginx.service", "restart"))
	ok("enable", UnitAction(ctx, h, "nginx.service", "enable"))
	d, err := UnitOf(ctx, h, "nginx.service")
	ok("unit", err)
	if d.Active != "active" || d.Startup != "enabled" || d.PID == 0 || !strings.Contains(d.Text, "[Service]") || d.Own || d.Since.IsZero() || d.Command == "" {
		t.Errorf("nginx: %+v", d)
	}
	_, err = UnitOf(ctx, h, "nothing-here.service")
	no("missing unit", err, "has no")
	no("carrier", UnitAction(ctx, h, "cr.service", "stop"), "through")
	ok("override", SaveUnit(ctx, h, "nginx.service", "[Service]\nNice=5\n", true))
	if d, _ = UnitOf(ctx, h, "nginx.service"); !strings.Contains(d.Override, "Nice=5") {
		t.Errorf("override: %q", d.Override)
	}
	ok("override gone", SaveUnit(ctx, h, "nginx.service", "", true))
	ok("own unit", SaveUnit(ctx, h, "vmtest.service", "[Service]\nExecStart=/bin/sleep 1000\n", false))
	no("bad unit", SaveUnit(ctx, h, "vmtest.service", "[Service]\nType=nonsense\n", false), "refuses")
	if d, err = UnitOf(ctx, h, "vmtest.service"); err != nil || !strings.Contains(d.Text, "sleep 1000") || !d.Own {
		t.Errorf("the old unit is not back: %+v %v", d, err)
	}
	ok("start own", UnitAction(ctx, h, "vmtest.service", "start"))

	// Processes.
	ps, err := Processes(ctx, h)
	ok("processes", err)
	i := slices.IndexFunc(ps, func(p Process) bool { return strings.Contains(p.Command, "sleep 1000") })
	if i < 0 || ps[i].User != "root" {
		t.Fatalf("no sleep among %d processes", len(ps))
	}
	ok("renice", Renice(ctx, h, ps[i].PID, 7))
	ok("signal", Signal(ctx, h, ps[i].PID, "TERM"))
	no("pid 1", Signal(ctx, h, 1, "KILL"), "itself")
	ok("delete unit", DeleteUnit(ctx, h, "vmtest.service"))
	no("packaged unit", DeleteUnit(ctx, h, "nginx.service"), "package")

	// Logs.
	p, err := Journal(ctx, h, LogQuery{Priority: -1, Lines: 50})
	ok("journal", err)
	if len(p.Entries) == 0 || p.Cursor == "" || p.Entries[0].Time.Year() < 2020 {
		t.Errorf("journal: %d entries, cursor %q", len(p.Entries), p.Cursor)
	}
	_, err = sh(ctx, h, `logger -t vmtest "a line to be found 4711" 2>/dev/null || echo "<5>vmtest: a line to be found 4711" | systemd-cat -t vmtest; journalctl --sync 2>/dev/null; true`)
	ok("logger", err)
	p2, err := Journal(ctx, h, LogQuery{Priority: -1, After: p.Cursor, Text: "FOUND 4711"})
	ok("journal after", err)
	if len(p2.Entries) != 1 || p2.Entries[0].Source != "vmtest" {
		t.Errorf("the new line: %+v", p2.Entries)
	}
	_, err = LogFiles(ctx, h)
	ok("log files", err)
	_, err = TailLog(ctx, h, "/var/log/../../etc/shadow", "", 10)
	no("a log outside", err, "/var/log")
	_, err = JournalUse(ctx, h)
	ok("journal use", err)

	// Users.
	yes, key := true, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoKey someone"
	about := "Some 'One'"
	ok("new user", SaveUser(ctx, h, UserChange{Name: "vmuser", About: &about, Password: `p'a"s$s w0rd!Xq`, Admin: &yes}, true))
	no("again", SaveUser(ctx, h, UserChange{Name: "vmuser"}, true), "already")
	users, groups, shells, err := Accounts(ctx, h)
	ok("accounts", err)
	i = slices.IndexFunc(users, func(u User) bool { return u.Name == "vmuser" })
	if i < 0 || !users[i].Admin || users[i].Password != "set" || users[i].About != about || users[i].System || len(groups) == 0 || len(shells) == 0 {
		t.Fatalf("user: %+v", users)
	}
	never, no1 := "2030-01-31", false
	ok("change user", SaveUser(ctx, h, UserChange{Name: "vmuser", Admin: &no1, Locked: &yes, Expires: &never}, false))
	users, _, _, _ = Accounts(ctx, h)
	i = slices.IndexFunc(users, func(u User) bool { return u.Name == "vmuser" })
	if users[i].Admin || users[i].Password != "locked" || users[i].Expires.Format("2006-01-02") != never {
		t.Errorf("changed user: %+v", users[i])
	}
	ok("key", SetKey(ctx, h, "vmuser", key, true))
	ok("key twice", SetKey(ctx, h, "vmuser", key, true))
	ks, err := Keys(ctx, h, "vmuser")
	if err != nil || len(ks) != 1 || ks[0] != key {
		t.Errorf("keys: %v %v", ks, err)
	}
	ok("key gone", SetKey(ctx, h, "vmuser", key, false))
	if ks, _ = Keys(ctx, h, "vmuser"); len(ks) != 0 {
		t.Errorf("keys left: %v", ks)
	}
	ok("group", SaveGroup(ctx, h, "vmgroup", []string{"vmuser"}, true))
	ok("group gone", DeleteGroup(ctx, h, "vmgroup"))

	// cron and timers.
	ok("cron", SaveCron(ctx, h, "vmuser", "# mine\n5 4 * * * /bin/true\n"))
	no("bad cron", SaveCron(ctx, h, "vmuser", "every day /bin/true\n"), "")
	tabs, has, err := CronTabs(ctx, h)
	if err != nil || !has || !slices.ContainsFunc(tabs, func(c CronTab) bool { return c.Owner == "vmuser" && c.Jobs == 1 }) {
		t.Errorf("cron: %+v %v %v", tabs, has, err)
	}
	ok("cron gone", SaveCron(ctx, h, "vmuser", ""))
	ok("timer", SaveTimer(ctx, h, Timer{Name: "vmtimer", Calendar: "*-*-* 03:00", Command: `echo "100% $HOME" > /tmp/vmtimer.out`, Missed: true}))
	no("bad timer", SaveTimer(ctx, h, Timer{Name: "vmtimer", Calendar: "sometimes", Command: "true"}), "not a time")
	if d, err = UnitOf(ctx, h, "vmtimer.timer"); err != nil || d.Next.IsZero() || d.Startup != "enabled" {
		t.Errorf("timer: %+v %v", d, err)
	}
	ok("run timer", UnitAction(ctx, h, "vmtimer.service", "start"))
	if out, _ := sh(ctx, h, "cat /tmp/vmtimer.out"); !strings.HasPrefix(string(out), "100% ") {
		t.Errorf("the timer wrote %q", out)
	}
	ok("timer gone", DeleteUnit(ctx, h, "vmtimer.timer"))
	ok("timer service gone", DeleteUnit(ctx, h, "vmtimer.service"))
	ok("user gone", DeleteUser(ctx, h, "vmuser", true))
	no("root", DeleteUser(ctx, h, "root", true), "root")

	// Files.
	const dir = "/srv/vm test"
	ok("folder", Change(ctx, h, FileChange{Action: "folder", Paths: []string{dir + "/a"}}))
	big := bytes.Repeat([]byte("0123456789abcdef"), 100_000) // more than one piece
	ok("upload", Upload(ctx, h, dir+"/a/big", bytes.NewReader(big), false))
	no("upload over", Upload(ctx, h, dir+"/a/big", bytes.NewReader(big), false), "already")
	var got bytes.Buffer
	ok("download", Download(ctx, h, dir+"/a/big", &got))
	if !bytes.Equal(got.Bytes(), big) {
		t.Errorf("%d of %d bytes came back", got.Len(), len(big))
	}
	ok("copy", Change(ctx, h, FileChange{Action: "copy", Paths: []string{dir + "/a"}, To: dir + "/b"}))
	no("copy over", Change(ctx, h, FileChange{Action: "copy", Paths: []string{dir + "/a/big"}, To: dir + "/b/big"}), "already")
	ok("mode", Change(ctx, h, FileChange{Action: "mode", Paths: []string{dir + "/b"}, Mode: "750", Owner: "root:root", Deep: true}))
	ok("pack", Change(ctx, h, FileChange{Action: "pack", Paths: []string{dir + "/a", dir + "/b"}, To: dir + "/all.tar.gz"}))
	ok("unpack", Change(ctx, h, FileChange{Action: "unpack", Paths: []string{dir + "/all.tar.gz"}, To: dir + "/c"}))
	fs, err := Folder(ctx, h, dir+"/c")
	if err != nil || len(fs) != 2 || !fs[1].Folder || fs[1].Mode != "0750" {
		t.Errorf("folder: %+v %v", fs, err)
	}
	if fs, err = Folder(ctx, h, dir+"/c/b"); err != nil || len(fs) != 1 || fs[0].Mode != "0640" || fs[0].Size != int64(len(big)) {
		t.Errorf("inside: %+v %v", fs, err)
	}
	_, err = Folder(ctx, h, "/not/there")
	no("missing folder", err, "not there")
	no("delete /etc", Change(ctx, h, FileChange{Action: "delete", Paths: []string{"/etc/"}}), "belongs to the system")
	ok("delete", Change(ctx, h, FileChange{Action: "delete", Paths: []string{dir}}))

	// The editor: versions, somebody else's change, and a configuration that does not work.
	const conf = "/etc/nginx/nginx.conf"
	_, _ = sh(ctx, h, `rm -rf /var/lib/virtomir-admin`)
	x, err := ReadText(ctx, h, conf)
	if err != nil || !x.Exists || x.Check != "nginx -t" {
		t.Fatalf("nginx.conf: %+v %v", x, err)
	}
	no("broken nginx.conf", SaveText(ctx, h, conf, "nonsense {", x.Hash), "Not saved")
	ok("nginx.conf", SaveText(ctx, h, conf, x.Content+"# changed\n", x.Hash))
	no("changed meanwhile", SaveText(ctx, h, conf, "x", x.Hash), "changed on the server")
	z, err := ReadText(ctx, h, conf)
	if err != nil || z.Content != x.Content+"# changed\n" || len(z.Versions) != 1 || z.Mode != x.Mode || z.Owner != x.Owner {
		t.Fatalf("after: %v versions %v, %s %s", err, z.Versions, z.Mode, z.Owner)
	}
	old, err := Version(ctx, h, conf, z.Versions[0])
	if err != nil || old != x.Content {
		t.Errorf("the version is not what it was: %v", err)
	}
	ok("back", SaveText(ctx, h, conf, old, z.Hash))
	no("broken sudoers", SaveText(ctx, h, "/etc/sudoers.d/vmtest", "nobody can\n", ""), "Not saved")
	if n, err := ReadText(ctx, h, "/etc/sudoers.d/vmtest"); err != nil || n.Exists {
		t.Errorf("a broken new file stayed: %+v %v", n, err)
	}

	// Kernel and general settings, as far as a container has them.
	if ss, err := Sysctls(ctx, h, "vm.swappiness"); err != nil || len(ss) == 0 {
		t.Errorf("sysctl: %v %v", ss, err)
	}
	if ms, err := Modules(ctx, h); err != nil || len(ms) == 0 {
		t.Errorf("modules: %v", err)
	}
	zones, _, err := Zones(ctx, h)
	ok("zones", err)
	_ = zones
}

// TestLivePackages installs and removes a small package; it needs the network.
func TestLivePackages(t *testing.T) {
	via := strings.Fields(os.Getenv("VIRTOMIR_LIVE_ADMIN"))
	if len(via) == 0 {
		t.Skip("VIRTOMIR_LIVE_ADMIN names no system to change")
	}
	h := inside{via}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	u, err := Waiting(ctx, h, true)
	if err != nil || u.Manager == "" {
		t.Fatalf("updates: %+v %v", u, err)
	}
	t.Logf("%s: %d updates, checked %s, automatic %q", u.Manager, len(u.Packages), u.Checked, u.Automatic)
	for i, p := range u.Packages {
		if p.New == "" {
			t.Errorf("no new version: %+v", p)
		}
		if i < 3 {
			t.Logf("%+v", p)
		}
	}
	all, err := Installed(ctx, h)
	if err != nil || len(all) < 50 || all[0].Version == "" || all[len(all)-1].Size == 0 {
		t.Fatalf("installed: %d %v", len(all), err)
	}
	found, err := Search(ctx, h, "tree")
	if err != nil || len(found) == 0 || found[0].Name != "tree" || found[0].Installed {
		t.Fatalf("search: %+v %v", found[:min(len(found), 3)], err)
	}
	var out bytes.Buffer
	if err := PackageJob(ctx, h, "install", []string{"tree"}, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	if found, err = Search(ctx, h, "tree"); err != nil || !found[0].Installed {
		t.Errorf("tree is not there: %+v %v", found[0], err)
	}
	if err := PackageJob(ctx, h, "remove", []string{"tree"}, &out); err != nil {
		t.Errorf("remove: %v", err)
	}
	if err := PackageJob(ctx, h, "install", []string{"no-such-package-4711"}, &out); err == nil {
		t.Error("a package that does not exist was installed")
	}
	if rs, err := Repos(ctx, h); err != nil || len(rs) == 0 || rs[0].File == "" {
		t.Errorf("repositories: %+v %v", rs, err)
	}
}

// inside runs programs behind a command like "podman exec -i vm".
type inside struct{ via []string }

func (inside) Carrier() []string { return []string{"cr.service"} }

func (i inside) Do(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, i.via[0], append(slices.Clone(i.via[1:]), c.Argv...)...)
	cmd.Stdin = bytes.NewReader(c.In)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if x, ok := err.(*exec.ExitError); ok {
		return Result{out.Bytes(), errb.Bytes(), x.ExitCode()}, nil
	}
	return Result{Out: out.Bytes(), Err: errb.Bytes()}, err
}

// TestLiveSoftware makes sites on the Nginx of the same system.
func TestLiveSoftware(t *testing.T) {
	via := strings.Fields(os.Getenv("VIRTOMIR_LIVE_ADMIN"))
	if len(via) == 0 {
		t.Skip("VIRTOMIR_LIVE_ADMIN names no system to change")
	}
	h, ctx := inside{via}, t.Context()
	l, err := Softwares(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(l, func(s SoftwareState) bool { return s.ID == "nginx" })
	if !l[i].Installed || len(l[i].Units) == 0 || len(l[i].Configs) == 0 {
		t.Errorf("nginx: %+v", l[i])
	}
	for _, s := range l {
		if !s.Offered && s.ID != "mongodb" {
			t.Logf("no package of %s", s.ID)
		}
	}
	_ = SiteAction(ctx, h, "vmtest", "delete")
	site := Site{Name: "vmtest", Domains: []string{"vmtest.example"}, Kind: "files", Target: "/var/www/vmtest", Port: 8099}
	if err := SaveSite(ctx, h, site); err != nil {
		t.Fatal(err)
	}
	if out, err := sh(ctx, h, `curl -fsS -H 'Host: vmtest.example' http://127.0.0.1:8099/`); err != nil || !strings.Contains(string(out), "vmtest") {
		t.Errorf("the site answers %q, %v", out, err)
	}
	get := func() *Site {
		ss, err := Sites(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(ss, func(s Site) bool { return s.Name == "vmtest" }); i >= 0 {
			return &ss[i]
		}
		return nil
	}
	if s := get(); s == nil || !s.Ours || !s.Enabled || s.Port != 8099 {
		t.Errorf("site: %+v", s)
	}
	broken := site
	broken.Certificate, broken.Key = "/etc/none.pem", "/etc/none.key"
	if err := SaveSite(ctx, h, broken); err == nil || !strings.Contains(err.Error(), "Nginx says") {
		t.Errorf("a site without its certificate: %v", err)
	}
	if s := get(); s == nil || s.Certificate != "" {
		t.Errorf("the broken site stayed: %+v", s)
	}
	if err := SiteAction(ctx, h, "vmtest", "disable"); err != nil {
		t.Error(err)
	}
	if s := get(); s == nil || s.Enabled {
		t.Errorf("disabled: %+v", s)
	}
	if err := SiteAction(ctx, h, "vmtest", "delete"); err != nil || get() != nil {
		t.Errorf("delete: %v, %+v", err, get())
	}
}
