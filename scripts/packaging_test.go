// Package scripts checks what the installers do to a host, and above all what they leave alone.
package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPurgeKeepsUserData runs the purge of install.sh (the .deb has the same part) on a folder
// like a used host's.
func TestPurgeKeepsUserData(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	part := regexp.MustCompile(`(?s)# ---- purge.*# ---- end of purge ----\n`).FindString(read(t, "install.sh"))
	if part == "" {
		t.Fatal("install.sh has no purge part")
	}
	state := filepath.Join(t.TempDir(), "state")
	elsewhere := t.TempDir()
	keep := []string{"backups/web/disk.qcow2", "containers/c1/rootfs/etc/passwd", "instant/a/overlay", "billing/invoices/1.json",
		"config-history/a.xml", "something-new/file", "offsite.json", "diskkeys.sealed", "diskkeys.sealed.key"}
	gone := []string{"tokens.json", "history.gob", "tls/key.pem", "timeline/a.jsonl", "updates/config.json", "activity.jsonl", "hypervisors.secrets"}
	for _, f := range append(append([]string{}, keep...), gone...) {
		p := filepath.Join(state, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Empty folders of a container belong to it; a link leads to data on another disk.
	if err := os.MkdirAll(filepath.Join(state, "containers/c1/rootfs/proc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(state, "more-backups")); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		out, err := exec.Command("sh", "-euc", "STATE=$1\n"+part+"purge_state", "sh", state).CombinedOutput()
		if err != nil {
			t.Fatalf("purge: %v\n%s", err, out)
		}
		return string(out)
	}
	out := run()
	for _, f := range append(keep, "containers/c1/rootfs/proc", "more-backups") {
		if _, err := os.Lstat(filepath.Join(state, f)); err != nil {
			t.Errorf("purge deleted %s", f)
		}
	}
	for _, f := range gone {
		if _, err := os.Lstat(filepath.Join(state, f)); err == nil {
			t.Errorf("purge left %s", f)
		}
	}
	if !strings.Contains(out, "backups") || !strings.Contains(out, state) {
		t.Errorf("purge does not say what it kept: %q", out)
	}
	// Without data of the user nothing stays behind.
	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(state, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	run()
	if _, err := os.Stat(state); err == nil {
		t.Error("an empty state folder stayed")
	}
}

// TestInstallersLeaveTheHostAlone: firewall, libvirt networks and the root account are the admin's.
func TestInstallersLeaveTheHostAlone(t *testing.T) {
	change := regexp.MustCompile(`ufw allow|firewall-cmd|net-autostart|net-start|rm -rf (-- )?"?(/var/lib/virtomir|\$STATE)"?\s`)
	for _, f := range []string{"install.sh", "build-deb.sh", "build-rpm.sh", "../packaging/setup.sh", "../packaging/copr/virtomir.spec.in"} {
		if m := change.FindString(read(t, f)); m != "" {
			t.Errorf("%s does %q", f, m)
		}
	}
	for _, f := range []string{"../packaging/setup.sh", "../packaging/virtomird.service"} {
		if !strings.Contains(read(t, f), "-listen 127.0.0.1:8420 -root-login=false") {
			t.Errorf("%s does not start with the safe flags", f)
		}
	}
	if strings.Contains(read(t, "../packaging/setup.sh"), "%") {
		t.Error("packaging/setup.sh has a percent sign, which rpm reads as a macro")
	}
}

// TestLibvirtIsSetUpFirst: a package manager may set VirtoMir up before libvirt. Started then, libvirt
// has no user for its machines, fails again and again, and systemd gives up on it.
func TestLibvirtIsSetUpFirst(t *testing.T) {
	deb := read(t, "build-deb.sh")
	for _, want := range []string{"interest-noawait virtomir-start", "dpkg-trigger --no-await virtomir-start", `[ "$1" = triggered ]`, "virtomir_unlock",
		// In the installer of a new system no systemd runs, and the service has to start at the first boot.
		`[ ! -d /run/systemd/system ] || systemctl enable virtomird.service`} {
		if !strings.Contains(deb, want) {
			t.Errorf("build-deb.sh lacks %q", want)
		}
	}
	for _, f := range []string{"build-rpm.sh", "../packaging/copr/virtomir.spec.in"} {
		post, trans, ok := strings.Cut(read(t, f), "\n%posttrans\n")
		if !ok {
			t.Errorf("%s has no posttrans part", f)
			continue
		}
		_, post, _ = strings.Cut(post, "\n%post\n")
		if regexp.MustCompile(`(?m)^\s*virtomir_libvirt$|enable --now|systemctl start`).MatchString(post) {
			t.Errorf("%s starts something before the other packages are set up", f)
		}
		trans, _, _ = strings.Cut(trans, "\n%preun\n")
		if !strings.Contains(trans, "virtomir_libvirt") || !strings.Contains(trans, "systemctl start virtomird.service") {
			t.Errorf("%s does not start VirtoMir after the transaction", f)
		}
	}
}

// The client's image copies only the packages the client needs; a new import has to be added there.
func TestClientImageHasItsPackages(t *testing.T) {
	docker := read(t, "../packaging/cli/Dockerfile")
	cmd := exec.Command("go", "list", "-deps", "./cmd/virtomir")
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if dir, ok := strings.CutPrefix(p, "github.com/onurbaydas/virtomir/"); ok && !strings.Contains(docker, "COPY "+dir+" "+dir+"\n") {
			t.Errorf("packaging/cli/Dockerfile does not copy %s", dir)
		}
	}
}
