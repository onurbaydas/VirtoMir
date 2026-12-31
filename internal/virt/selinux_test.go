package virt

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNeedsVMLabel(t *testing.T) {
	for label, want := range map[string]bool{
		"system_u:object_r:var_t:s0":               true,
		"system_u:object_r:default_t:s0":           true,
		"system_u:object_r:virt_image_t:s0":        false,
		"unconfined_u:object_r:user_home_t:s0":     true,
		"unconfined_u:object_r:user_home_dir_t:s0": false, // a home directory itself
		"system_u:object_r:etc_t:s0":               false,
		"system_u:object_r:mysqld_db_t:s0":         false, // another service's data
		"":                                         false, // unknown: left alone
	} {
		if got := needsVMLabel(label); got != want {
			t.Errorf("needsVMLabel(%q) = %v, want %v", label, got, want)
		}
	}
}

func TestLabelForVMs(t *testing.T) {
	oldOn, oldLabel, oldRun := selinuxOn, fileLabel, labelRunner
	t.Cleanup(func() { selinuxOn, fileLabel, labelRunner = oldOn, oldLabel, oldRun })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var ran []string
	semanage := true
	labelRunner = func(_ context.Context, name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if name == "semanage" && !semanage {
			return context.Canceled // not installed
		}
		return nil
	}
	selinuxOn = func() bool { return true }
	fileLabel = func(string) string { return "system_u:object_r:var_t:s0" }

	LabelForVMs(log, "/srv/vms/")
	want := []string{"semanage fcontext -a -t virt_image_t /srv/vms(/.*)?", "restorecon -R /srv/vms"}
	if strings.Join(ran, "|") != strings.Join(want, "|") {
		t.Errorf("ran %q, want %q", ran, want)
	}

	// Without semanage: what nothing claims is labelled, the disk of a running machine is not.
	dir := t.TempDir()
	for _, n := range []string{"new.qcow2", "running.qcow2", "other.qcow2"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fileLabel = func(p string) string {
		return "system_u:object_r:" + map[string]string{"running.qcow2": "svirt_image_t:s0:c340,c445", "other.qcow2": "virt_content_t:s0"}[filepath.Base(p)] + "default_t:s0"
	}
	ran, semanage = nil, false
	LabelForVMs(log, dir)
	if last, want := ran[len(ran)-1], "chcon -h -t virt_image_t -- "+dir+" "+dir+"/new.qcow2"; last != want {
		t.Errorf("without semanage the last command is %q, want %q", last, want)
	}
	fileLabel = func(string) string { return "system_u:object_r:var_t:s0" }

	ran = nil
	LabelForVMs(log, "/srv/vm.s|x")
	if len(ran) == 0 || ran[0] != `semanage fcontext -a -t virt_image_t /srv/vm\.s\|x(/.*)?` {
		t.Errorf("regex characters of the folder are not escaped: %q", ran)
	}

	for _, dir := range []string{"/srv", "/", "relative/dir", ""} {
		ran = nil
		LabelForVMs(log, dir)
		if len(ran) > 0 {
			t.Errorf("%q was relabelled: %q", dir, ran)
		}
	}
	fileLabel = func(string) string { return "system_u:object_r:virt_image_t:s0" }
	ran = nil
	LabelForVMs(log, "/srv/vms")
	if len(ran) > 0 {
		t.Errorf("a folder already labelled was touched: %q", ran)
	}
	selinuxOn = func() bool { return false }
	fileLabel = func(string) string { return "system_u:object_r:var_t:s0" }
	LabelForVMs(log, "/srv/vms")
	if len(ran) > 0 {
		t.Errorf("a host without SELinux was touched: %q", ran)
	}
}
