package hypervisors

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// powershell is the script in an encoded command line.
func powershell(t *testing.T, command string) string {
	t.Helper()
	f := strings.Fields(command)
	raw, err := base64.StdEncoding.DecodeString(strings.Trim(f[len(f)-1], `'"`))
	if err != nil {
		t.Fatalf("%v in %q", err, command)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	return string(utf16.Decode(u))
}

// TestHyperV answers the driver's scripts in place of a Windows host. With VIRTOMIR_DUMP_PS set
// to a folder the scripts are left there, to be read by a real PowerShell.
func TestHyperV(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte(`#!/bin/sh
n=$(ls "$HVDIR" | grep -c cmd)
for last; do :; done
printf %s "$last" > "$HVDIR/$n.cmd"
cat > "$HVDIR/$n.in"
if [ -s "$HVDIR/fail" ]; then cat "$HVDIR/fail" >&2; exit 1; fi
echo "Welcome to HV01"
cat "$HVDIR/answer"
`), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HVDIR", dir)
	answer := func(s string) { must(t, os.WriteFile(filepath.Join(dir, "answer"), []byte(s), 0o600)) }
	last := func() (script, in string) {
		n := 0
		for ; ; n++ {
			if _, err := os.Stat(filepath.Join(dir, fmt.Sprint(n, ".cmd"))); err != nil {
				break
			}
		}
		c, err := os.ReadFile(filepath.Join(dir, fmt.Sprint(n-1, ".cmd")))
		must(t, err)
		i, err := os.ReadFile(filepath.Join(dir, fmt.Sprint(n-1, ".in")))
		must(t, err)
		return powershell(t, string(c)), string(i)
	}
	h, ctx := newHyperV(Remote{Kind: HyperV, Name: "hv", Address: "Administrator@hv01"}), t.Context()

	answer(`{"OS":"Microsoft Windows Server 2025","Version":"10.0.26100"}`)
	if in := h.Info(ctx); in.State != "running" || in.Version != "10.0.26100" {
		t.Errorf("info %+v", in)
	}
	const vm = `{"ID":"` + vmID + `","Name":"web","State":"%s","Start":"Start","CPUs":2,"Gen":2,"Startup":2147483648,"Assigned":1073741824,"CPU":25,"Created":"2026-01-01T00:00:00Z","IPs":["10.0.0.5"],"Host":"HV01"}`
	answer(`{"CPUs":8,"VM":` + fmt.Sprintf(vm, "Running") + `,"Disks":[{"Name":"SCSI 0:0","Path":"C:\\web.vhdx","Size":42949672960,"CD":false}],"NICs":[{"Name":"Network Adapter","Switch":"LAN","MAC":"00155D010203"}],"Snapshots":[{"Name":"s1","Created":"2026-01-02T00:00:00Z"}],"Text":"Name : web\r\n"}`)
	d, err := h.Machine(ctx, vmID)
	must(t, err)
	if d.State != "running" || d.MemoryMiB != 2048 || d.Disks[0].SizeBytes != 40<<30 || d.NICs[0].MAC != "00:15:5d:01:02:03" || len(d.Snapshots) != 1 || d.Usage.CPUPercent != 100 || !d.Autostart {
		t.Errorf("detail %+v %+v", d, d.Usage)
	}
	name := "x'; Remove-Item C:\\ -Recurse #" // what people type is data, never part of a script
	_, _ = h.Clone(ctx, vmID, "copy", func(string) {})
	if s, in := last(); !strings.Contains(s, "Export-VM") || !strings.Contains(in, `"Name":"copy"`) {
		t.Errorf("clone: %s %s", s, in)
	}
	_ = h.Snapshot(ctx, vmID, "restore", name)
	if s, in := last(); strings.Contains(s, "C:\\ -Recurse") || !strings.Contains(in, "Remove-Item") {
		t.Errorf("restore: %s %s", s, in)
	}
	must(t, h.Snapshot(ctx, vmID, "take", "s2"))
	must(t, h.Snapshot(ctx, vmID, "delete", "s2"))
	for a := range hvActions {
		must(t, h.Action(ctx, vmID, a))
	}
	must(t, h.Delete(ctx, vmID))
	answer(strings.Replace(`{"CPUs":8,"VM":`+fmt.Sprintf(vm, "Off")+`,"Disks":[{"Name":"SCSI 0:0","Path":"C:\\web.vhdx","Size":42949672960}],"NICs":[],"Snapshots":[]}`, "\n", "", -1))
	must(t, h.Change(ctx, vmID, Change{VCPUs: 4, GrowDisk: "SCSI 0:0", GrowToGiB: 80}))
	if _, in := last(); !strings.Contains(in, `web.vhdx`) || !strings.Contains(in, `"growToGiB":80`) {
		t.Errorf("change: %s", in)
	}
	answer(`{}`)
	_, _ = h.Inventory(ctx)
	answer(`[]`)
	_, _ = h.Machines(ctx)
	_, _ = h.Options(ctx)
	must(t, os.WriteFile(filepath.Join(dir, "fail"), []byte("Hyper-V was unable to find a virtual machine with id"), 0o600))
	if _, err := h.Machine(ctx, vmID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a machine that is gone: %v", err)
	}
	if err := h.Action(ctx, "x;y", "start"); err == nil {
		t.Error("an ID that is none")
	}
	if out := os.Getenv("VIRTOMIR_DUMP_PS"); out != "" {
		all, _ := filepath.Glob(filepath.Join(dir, "*.cmd"))
		for _, f := range all {
			c, _ := os.ReadFile(f)
			must(t, os.WriteFile(filepath.Join(out, strings.TrimSuffix(filepath.Base(f), "cmd")+"ps1"), []byte(powershell(t, string(c))), 0o600))
		}
	}
}
