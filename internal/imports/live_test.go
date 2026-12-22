package imports

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// TestLive copies real disks through a real SSH server, qemu-nbd and libvirt. The server at
// VIRTOMIR_IMPORT_SSH (root@localhost:2222) has a PVE::Storage module (on Proxmox its own) that
// knows the volume test:disk, a copy of the raw file VIRTOMIR_IMPORT_DISK:
//
//	VIRTOMIR_IMPORT_SSH=… VIRTOMIR_IMPORT_DISK=… go test -run TestLive ./internal/imports
func TestLive(t *testing.T) {
	address, disk := os.Getenv("VIRTOMIR_IMPORT_SSH"), os.Getenv("VIRTOMIR_IMPORT_DISK")
	if address == "" || disk == "" {
		t.Skip("set VIRTOMIR_IMPORT_SSH and VIRTOMIR_IMPORT_DISK")
	}
	want, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	same := func(t *testing.T, src virt.ImportSource) {
		t.Helper()
		format := src.Format
		if format == "" {
			format = "vhdx"
		}
		out := filepath.Join(t.TempDir(), "out")
		qemuImg(t, "convert", "-f", format, "-O", "raw", src.Path, out)
		if got, _ := os.ReadFile(out); !bytes.Equal(got, want) {
			t.Errorf("the disk is not the same (%d bytes, want %d)", len(got), len(want))
		}
	}
	p := &proxmox{ssh: sshTo(address), run: run}

	t.Run("nbd", func(t *testing.T) {
		src, err := p.fetch(ctx, "test:disk", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		same(t, src)
		same(t, src) // a second connection
		src.Done()
		if _, err := p.fetch(ctx, "test:none", "", nil); err == nil || !strings.Contains(err.Error(), "none") {
			t.Errorf("a volume that is not there: %v", err)
		}
		time.Sleep(time.Second)
		if out, _ := exec.Command("sh", "-c", "pgrep -a qemu-nbd | grep virtomir; ls -d /run/virtomir-* 2>/dev/null").Output(); len(out) > 0 {
			t.Errorf("left behind: %s", out)
		}
	})
	t.Run("machine", func(t *testing.T) {
		c := virt.NewClient("/var/run/libvirt/libvirt-sock", slog.New(slog.DiscardHandler))
		defer c.Close()
		fetch := func(ref string) func(context.Context, string, func(string)) (virt.ImportSource, error) {
			return func(ctx context.Context, dir string, report func(string)) (virt.ImportSource, error) {
				return p.fetch(ctx, ref, dir, report)
			}
		}
		spec := virt.ImportSpec{Name: "import-live", Pool: "default", OS: "linux", VCPUs: 1, MemoryMiB: 256, UEFI: true,
			Disks: []virt.ImportDisk{{Bus: "scsi", Fetch: fetch("test:disk")}, {Bus: "sata", Fetch: fetch("test:disk")}},
			Vars:  &virt.ImportDisk{Fetch: fetch("test:vars")}, NICs: []virt.NICSpec{{Network: "default", MAC: "52:54:00:12:34:56"}}}
		res, err := c.ImportMachine(ctx, spec, func(s string) { t.Log(s) })
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("virsh", "dumpxml", "import-live").Output(); err != nil {
			t.Error(err)
		} else {
			t.Logf("%s", out)
		}
		t.Log("machine", res.UUID)
	})
}

// TestHyperVPowerShell runs the inventory in a real PowerShell with stand-ins for Hyper-V's
// commands. VIRTOMIR_PWSH names the program.
func TestHyperVPowerShell(t *testing.T) {
	pwsh := os.Getenv("VIRTOMIR_PWSH")
	if pwsh == "" {
		t.Skip("set VIRTOMIR_PWSH")
	}
	fakes := `
function Get-VM { [pscustomobject]@{Id=[guid]'11111111-2222-3333-4444-555555555555';Name='Dé vm';State='Off';ProcessorCount=2;MemoryStartup=2147483648;Generation=2}
 [pscustomobject]@{Id=[guid]'11111111-2222-3333-4444-555555555556';Name='old';State='Running';ProcessorCount=1;MemoryStartup=1073741824;Generation=1} }
function Get-VMFirmware($VM) { [pscustomobject]@{SecureBoot='On';SecureBootTemplate='MicrosoftWindows';BootOrder=@([pscustomobject]@{BootType='Network'},[pscustomobject]@{BootType='Drive';Device=[pscustomobject]@{Path='C:\b.vhdx'}})} }
function Get-VMSecurity($VM) { throw 'no key protector' }
function Get-VMHardDiskDrive($VM) { foreach($p in 'C:\a.vhdx','C:\b.vhdx') { [pscustomobject]@{ControllerType='SCSI';ControllerNumber=0;ControllerLocation=0;Path=$p} } }
function Get-VHD($Path) { if ($Path -eq 'C:\a.vhdx') { throw 'in use' }; [pscustomobject]@{Size=100;FileSize=50;ParentPath=$null} }
function Get-VMNetworkAdapter($VM) { [pscustomobject]@{SwitchName='LAN';MacAddress='00155D012A03';VlanSetting=[pscustomobject]@{AccessVlanId=5}} }
`
	enc := strings.Fields(encodedPowerShell(fakes + hyperVList))
	if _, err := base64.StdEncoding.DecodeString(enc[len(enc)-1]); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(pwsh, enc[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	ms, err := parseHyperV(out)
	if err != nil || len(ms) != 2 {
		t.Fatalf("%v: %s", err, out)
	}
	if m := ms[0]; m.Name != "Dé vm" || m.OS != "windows" || !m.SecureBoot || m.TPM || m.Disks[0].ref != `C:\b.vhdx` || m.Disks[0].CapacityBytes != 100 || m.NICs[0].Network != "LAN (VLAN 5)" {
		t.Errorf("%+v\n%s", m, out)
	}
	if ms[1].UEFI || ms[1].State != "running" {
		t.Errorf("%+v", ms[1])
	}
}
