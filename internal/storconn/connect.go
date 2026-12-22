package storconn

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Base is where network shares are mounted (/srv/virtomir/<pool>, like carved pools).
	Base = "/srv/virtomir"
	// UnitDir holds the mount units of SMB shares.
	UnitDir = "/etc/systemd/system"
	// CredDir keeps SMB passwords, readable by root only.
	CredDir = "/etc/virtomir/smb"
)

// Prepare installs and starts what a protocol needs and lets QEMU use it under SELinux.
func Prepare(ctx context.Context, r Runner, kind string) error {
	if err := Ensure(ctx, r, kind); err != nil {
		return err
	}
	switch kind {
	case KindISCSI:
		// The initiator daemon: socket-activated on Fedora/RHEL, a service on Debian.
		if _, err := r.Run(ctx, "systemctl", "enable", "--now", "iscsid.socket"); err != nil {
			if _, err := r.Run(ctx, "systemctl", "enable", "--now", "iscsid.service"); err != nil {
				return fmt.Errorf("start the iSCSI initiator (iscsid): %w", err)
			}
		}
	case KindNFS:
		selinuxBool(ctx, r, "virt_use_nfs")
	case KindSMB:
		selinuxBool(ctx, r, "virt_use_samba")
	}
	return nil
}

// PrepareBase makes Base with its SELinux label (virtomir.cil) before libvirt or a mount
// puts a pool below it; made by libvirt it would be var_t, which its daemons may not use.
func PrepareBase(ctx context.Context, r Runner) {
	if err := os.MkdirAll(Base, 0o755); err == nil {
		_, _ = r.Run(ctx, "restorecon", Base)
	}
}

// selinuxBool turns on an SELinux boolean for good; without SELinux there is none.
func selinuxBool(ctx context.Context, r Runner, name string) {
	if _, err := r.Run(ctx, "selinuxenabled"); err != nil {
		return
	}
	_, _ = r.Run(ctx, "setsebool", "-P", name, "1")
}

var nameJunk = regexp.MustCompile(`[^A-Za-z0-9]+`)

// PoolName names a pool after what it connects: smb-nas-vms, nfs-10-0-0-5-srv-vm, … A name
// that is taken gets a number.
func PoolName(f Found, taken func(string) bool) string {
	server := f.Server
	if f.Host != "" {
		server, _, _ = strings.Cut(f.Host, ".") // the host part of its DNS name
	}
	what := f.Name
	if f.Kind == KindFC || f.Kind == KindLUN { // a device: fc-mpatha, lun-sdd
		return uniqueName(strings.ToLower(f.Kind+"-"+nameJunk.ReplaceAllString(filepath.Base(what), "-")), taken)
	}
	if f.Kind == KindISCSI {
		if _, after, ok := strings.Cut(what, ":"); ok {
			what = after // the target's own part of the IQN
		}
	}
	base := strings.Trim(nameJunk.ReplaceAllString(strings.ToLower(f.Kind+"-"+server+"-"+what), "-"), "-")
	if len(base) > 48 {
		base = strings.TrimRight(base[:48], "-")
	}
	return uniqueName(base, taken)
}

func uniqueName(base string, taken func(string) bool) string {
	name := base
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

var smbFromRE = regexp.MustCompile(`(?m)^# Storage pool connected by VirtoMir to (.+)\.$`)

// poolRE is what a pool mounted below Base may be called: its name becomes a directory, a
// credentials file and a mount unit, so it is one plain path element.
var poolRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,63}$`)

// unitValue writes s as the value of a unit file setting: systemd expands % there.
func unitValue(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// MountSMB mounts a share below Base on every boot and returns the directory. The password
// sits in a root-only file under CredDir, never in the unit. A mount that fails leaves
// nothing behind: no directory, unit or password file, so it can be tried again.
func MountSMB(ctx context.Context, r Runner, pool, server, share string, c Credentials) (_ string, err error) {
	if !poolRE.MatchString(pool) {
		return "", invalidf("%q cannot name a pool: use letters, digits, '.', '_', '+' and '-'", pool)
	}
	if strings.ContainsAny(server+share+c.Username+c.Password, "\n\r\x00") {
		return "", invalidf("the server, share, user name and password cannot hold line breaks")
	}
	dir := filepath.Join(Base, pool)
	if _, err := os.Stat(dir); err == nil {
		return "", invalidf("%s already exists", dir)
	}
	if err := checkSMBLogin(ctx, r, server, share, c); err != nil {
		return "", err
	}
	var undo []func()
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
		}
	}()
	auth := "guest" // no user: an anonymous session
	if c.Username != "" {
		if err := os.MkdirAll(CredDir, 0o700); err != nil {
			return "", err
		}
		cred := filepath.Join(CredDir, pool)
		undo = append(undo, func() { _ = os.Remove(cred) })
		if err := os.WriteFile(cred, []byte(credText(c)), 0o600); err != nil {
			return "", err
		}
		auth = "credentials=" + cred
	}
	uid, gid := qemuIDs()
	what := "//" + server + "/" + share
	return mountOnBoot(ctx, r, pool, what, what, "cifs", fmt.Sprintf("%s,uid=%s,gid=%s,file_mode=0660,dir_mode=0770", auth, uid, gid), &undo)
}

// MountCephFS mounts a Ceph file system (or a folder of it) below Base on every boot. The
// key sits in a root-only file under CredDir.
func MountCephFS(ctx context.Context, r Runner, pool, fsName, folder string, monitors []string, user, key string) (_ string, err error) {
	if !poolRE.MatchString(pool) {
		return "", invalidf("%q cannot name a pool: use letters, digits, '.', '_', '+' and '-'", pool)
	}
	if !poolRE.MatchString(fsName) || !poolRE.MatchString(user) {
		return "", invalidf("give the Ceph file system's name and a user name")
	}
	if folder == "" {
		folder = "/"
	}
	if !strings.HasPrefix(folder, "/") || strings.Contains(folder, "..") || strings.ContainsAny(folder+key, "\n\r\x00") || strings.TrimSpace(key) == "" {
		return "", invalidf("give a folder of the file system, such as /vms, and the user's key")
	}
	var mons []string
	for _, m := range monitors {
		if !monitorRE.MatchString(m) {
			return "", invalidf("%q is not a monitor address", m)
		}
		if !strings.Contains(m, ":") {
			m += ":6789"
		}
		mons = append(mons, m)
	}
	if len(mons) == 0 {
		return "", invalidf("name at least one Ceph monitor")
	}
	if _, err := os.Stat(filepath.Join(Base, pool)); err == nil {
		return "", invalidf("%s already exists", filepath.Join(Base, pool))
	}
	var undo []func()
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
		}
	}()
	if err := os.MkdirAll(CredDir, 0o700); err != nil {
		return "", err
	}
	cred := filepath.Join(CredDir, pool)
	undo = append(undo, func() { _ = os.Remove(cred) })
	if err := os.WriteFile(cred, []byte(strings.TrimSpace(key)+"\n"), 0o600); err != nil {
		return "", err
	}
	return mountOnBoot(ctx, r, pool, strings.Join(mons, ",")+":"+folder, "Ceph file system "+fsName, "ceph", "name="+user+",secretfile="+cred+",fs="+fsName, &undo)
}

var monitorRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]{1,5})?$`)

// mountOnBoot writes and starts the mount unit of a pool below Base.
func mountOnBoot(ctx context.Context, r Runner, pool, what, title, fsType, options string, undo *[]func()) (string, error) {
	dir := filepath.Join(Base, pool)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	*undo = append(*undo, func() { _ = os.Remove(dir) })
	b, err := r.Run(ctx, "systemd-escape", "-p", "--suffix=mount", dir)
	unit := strings.TrimSpace(string(b))
	if err != nil || unit == "" {
		return "", fmt.Errorf("name the mount unit for %s: %v", dir, err)
	}
	text := fmt.Sprintf(`# Storage pool connected by VirtoMir to %s.
[Unit]
Description=VirtoMir storage pool %s
Wants=network-online.target
After=network-online.target

[Mount]
What=%s
Where=%s
Type=%s
Options=%s,nofail,_netdev

[Install]
WantedBy=remote-fs.target
`, title, unitValue(pool), unitValue(what), unitValue(dir), fsType, unitValue(options))
	unitFile := filepath.Join(UnitDir, unit)
	*undo = append(*undo, func() {
		_, _ = r.Run(ctx, "systemctl", "disable", "--now", unit)
		_ = os.Remove(unitFile)
		_, _ = r.Run(ctx, "systemctl", "daemon-reload")
	})
	if err := os.WriteFile(unitFile, []byte(text), 0o644); err != nil {
		return "", err
	}
	if _, err := r.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return "", err
	}
	if _, err := r.Run(ctx, "systemctl", "enable", "--now", unit); err != nil {
		return "", fmt.Errorf("mount %s: %w", title, err)
	}
	return dir, nil
}

// ErrAuth: the server wants a user name and password, or refused the ones given.
var ErrAuth = fmt.Errorf("%w: the server asks for a user name and password, or refused the ones given", ErrInvalid)

// checkSMBLogin signs in to the share once before it is mounted, so a wrong password is
// told as such instead of as a failed mount unit.
func checkSMBLogin(ctx context.Context, r Runner, server, share string, c Credentials) error {
	args := []string{"//" + server + "/" + share, "-c", "exit"}
	if c.Username == "" {
		args = append(args, "-N")
	} else {
		auth, err := authFile(c)
		if err != nil {
			return err
		}
		defer os.Remove(auth)
		args = append(args, "-A", auth)
	}
	if out, err := r.Run(ctx, "smbclient", args...); err != nil {
		if authError(err.Error() + string(out)) { // smbclient reports on standard output
			return ErrAuth
		}
		return fmt.Errorf("sign in to //%s/%s: %w", server, share, err)
	}
	return nil
}

// AuthFailed turns a login refused by an iSCSI target into ErrAuth.
func AuthFailed(err error) error {
	if err != nil && authError(err.Error()) {
		return ErrAuth
	}
	return err
}

// qemuIDs are the user and group QEMU runs as (qemu on Fedora/RHEL, libvirt-qemu on
// Debian/Ubuntu): files on a share belong to them, as nothing can be chowned there.
func qemuIDs() (string, string) {
	for _, name := range []string{"qemu", "libvirt-qemu"} {
		if u, err := user.Lookup(name); err == nil {
			return u.Uid, u.Gid
		}
	}
	return "0", "0"
}

// UnmountSMB undoes MountSMB; a pool that is no SMB share VirtoMir mounted is ErrNotSMB.
func UnmountSMB(ctx context.Context, r Runner, pool string) error {
	if !poolRE.MatchString(pool) {
		return ErrNotSMB
	}
	dir := filepath.Join(Base, pool)
	b, err := r.Run(ctx, "systemd-escape", "-p", "--suffix=mount", dir)
	unit := strings.TrimSpace(string(b))
	if err != nil || unit == "" {
		return fmt.Errorf("name the mount unit for %s: %v", dir, err)
	}
	unitFile := filepath.Join(UnitDir, unit)
	text, err := os.ReadFile(unitFile)
	if err != nil || !smbFromRE.Match(text) {
		return ErrNotSMB
	}
	if _, err := r.Run(ctx, "systemctl", "disable", "--now", unit); err != nil {
		return err
	}
	if err := os.Remove(unitFile); err != nil {
		return err
	}
	_, _ = r.Run(ctx, "systemctl", "daemon-reload")
	_ = os.Remove(filepath.Join(CredDir, pool))
	_ = os.Remove(dir)
	return nil
}

// ErrNotSMB: the pool is no share VirtoMir mounted.
var ErrNotSMB = fmt.Errorf("%w: this pool is no SMB share VirtoMir connected", ErrInvalid)

// SMBShare is the share ("//server/share") the pool is, when VirtoMir mounted it; else "".
func SMBShare(ctx context.Context, r Runner, pool string) string {
	if !poolRE.MatchString(pool) {
		return ""
	}
	b, err := r.Run(ctx, "systemd-escape", "-p", "--suffix=mount", filepath.Join(Base, pool))
	if err != nil {
		return ""
	}
	text, err := os.ReadFile(filepath.Join(UnitDir, strings.TrimSpace(string(b))))
	if err != nil {
		return ""
	}
	if m := smbFromRE.FindSubmatch(text); m != nil {
		return string(m[1])
	}
	return ""
}
