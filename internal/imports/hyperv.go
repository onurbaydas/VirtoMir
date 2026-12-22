package imports

// Hyper-V: PowerShell over the SSH server Windows has had since Server 2019 (and which Server
// 2025 installs by itself), and the VHD and VHDX files over its SFTP.

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type hyperV struct {
	address string
	run     runner
	files   map[string]uint64 // path → size, from the last list
}

func (h *hyperV) close() {}

// Short, because cmd.exe takes 8191 characters: see TestHyperVScript.
const hyperVList = `$ProgressPreference='SilentlyContinue';$ErrorActionPreference='Stop'
[Console]::OutputEncoding=[Text.Encoding]::UTF8
$r=@(Get-VM|%{$v=$_;$f=$null;$t=$false
if($v.Generation -eq 2){$f=Get-VMFirmware -VM $v;try{$t=(Get-VMSecurity -VM $v).TpmEnabled}catch{}}
[pscustomobject]@{id="$($v.Id)";name=$v.Name;state="$($v.State)";cpus=$v.ProcessorCount;memory=$v.MemoryStartup;gen=$v.Generation
secureBoot="$($f.SecureBoot)";template="$($f.SecureBootTemplate)";tpm=[bool]$t
first="$($f.BootOrder|?{$_.BootType -eq 'Drive'}|select -First 1 -Expand Device|select -Expand Path)"
disks=@(Get-VMHardDiskDrive -VM $v|%{$h=$null;try{$h=Get-VHD -Path $_.Path}catch{}
[pscustomobject]@{name="$($_.ControllerType) $($_.ControllerNumber):$($_.ControllerLocation)";path="$($_.Path)";size=[long]$h.Size;file=[long]$h.FileSize;parent="$($h.ParentPath)"}})
nics=@(Get-VMNetworkAdapter -VM $v|%{[pscustomobject]@{switch="$($_.SwitchName)";mac="$($_.MacAddress)";vlan=[int]$_.VlanSetting.AccessVlanId}})}})
ConvertTo-Json -InputObject $r -Depth 6 -Compress`

func encodedPowerShell(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return "powershell -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(b)
}

func (h *hyperV) list(ctx context.Context) ([]Machine, error) {
	cmd := sshTo(h.address)(encodedPowerShell(hyperVList))
	out, err := h.run(ctx, "", cmd[0], cmd[1:]...)
	if err != nil {
		return nil, err
	}
	ms, err := parseHyperV(out)
	h.files = map[string]uint64{}
	for _, m := range ms {
		for _, d := range m.Disks {
			h.files[d.ref] = d.bytes
		}
	}
	return ms, err
}

var windowsPath = regexp.MustCompile(`^[A-Za-z]:\\[^*?"<>|\[\]\x00-\x1f]+\.(?i:vhdx?)$`)

func parseHyperV(out []byte) ([]Machine, error) {
	var rows []struct {
		ID, Name, State, SecureBoot, Template, First string
		CPUs, Gen                                    int
		Memory                                       uint64
		TPM                                          bool
		Disks                                        []struct {
			Name, Path, Parent string
			Size, File         uint64
		}
		NICs []struct {
			Switch, MAC string
			VLAN        int
		}
	}
	i := strings.IndexByte(string(out), '[') // a profile may greet first
	if i < 0 {
		return nil, sourcef("Hyper-V did not answer with a list. Is its PowerShell module installed?")
	}
	if err := json.Unmarshal(out[i:], &rows); err != nil {
		return nil, sourcef("Hyper-V's answer cannot be read: %v", err)
	}
	var ms []Machine
	for _, r := range rows {
		m := Machine{ID: r.ID, Name: r.Name, State: map[string]string{"Off": "off", "Running": "running"}[r.State], VCPUs: r.CPUs, MemoryMiB: r.Memory >> 20,
			UEFI: r.Gen == 2, SecureBoot: r.SecureBoot == "On", TPM: r.TPM}
		if m.State == "" {
			m.State = "other" // saved, paused, …: its memory is not on the disks
		}
		switch {
		case r.Template == "MicrosoftWindows" && m.SecureBoot, strings.Contains(strings.ToLower(r.Name), "win"):
			m.OS = "windows"
		case r.Template == "MicrosoftUEFICertificateAuthority":
			m.OS = "linux"
		}
		if m.TPM {
			m.Notes = append(m.Notes, tpmNote)
		}
		if m.UEFI && m.OS != "windows" {
			m.Notes = append(m.Notes, "Its UEFI boot entries stay behind. If it does not find its system, pick the boot file once in the firmware's menu.")
		}
		if m.OS != "windows" {
			m.Notes = append(m.Notes, initramfsNote)
		}
		for _, d := range r.Disks {
			switch {
			case d.Parent != "" || strings.HasSuffix(strings.ToLower(d.Path), ".avhdx") || strings.HasSuffix(strings.ToLower(d.Path), ".avhd"):
				m.Blocked = "It has checkpoints: delete them in Hyper-V Manager, which merges them into the disk."
			case !windowsPath.MatchString(d.Path):
				m.Blocked = fmt.Sprintf("The disk %s (%s) is not a VHD or VHDX file on a drive of that host.", d.Name, d.Path)
			}
			disk := Disk{Name: d.Name, CapacityBytes: d.Size, ref: d.Path, bus: "sata", bytes: d.File}
			if d.Path == r.First {
				m.Disks = append([]Disk{disk}, m.Disks...)
			} else {
				m.Disks = append(m.Disks, disk)
			}
		}
		for _, n := range r.NICs {
			nic := NIC{Network: n.Switch, MAC: macFrom(n.MAC)}
			if nic.Network == "" {
				nic.Network = "not connected"
			}
			if n.VLAN > 0 {
				nic.Network += fmt.Sprintf(" (VLAN %d)", n.VLAN)
			}
			m.NICs = append(m.NICs, nic)
		}
		ms = append(ms, m)
	}
	return ms, nil
}

const initramfsNote = "Its disks become SATA disks. A Red Hat, Fedora or SUSE system may only start with its rescue entry the first time; run dracut -f --regenerate-all there."

// macFrom turns 00155D012A03 into 00:15:5d:01:2a:03; a dynamic one never used is all zeros.
func macFrom(s string) string {
	s = strings.ToLower(strings.NewReplacer(":", "", "-", "").Replace(s))
	if len(s) != 12 || strings.Trim(s, "0") == "" {
		return ""
	}
	return strings.Join([]string{s[:2], s[2:4], s[4:6], s[6:8], s[8:10], s[10:]}, ":")
}

func (h *hyperV) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	if !windowsPath.MatchString(ref) {
		return virt.ImportSource{}, invalidf("%q is not a VHD or VHDX file.", ref)
	}
	file := filepath.Join(dir, "disk"+strings.ToLower(filepath.Ext(ref)))
	args, dest := sshOptions(h.address, "-P")
	stop := make(chan struct{})
	defer close(stop)
	go watchFile(file, h.files[ref], report, stop)
	batch := fmt.Sprintf("get \"/%s\" \"%s\"\n", strings.ReplaceAll(ref, `\`, "/"), file)
	if _, err := h.run(ctx, batch, "sftp", append(args, "-b", "-", "--", dest)...); err != nil {
		return virt.ImportSource{}, err
	}
	return virt.ImportSource{Path: file, Done: func() { _ = removeFile(file) }}, nil
}
