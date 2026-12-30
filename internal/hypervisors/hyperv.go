package hypervisors

// Hyper-V through PowerShell over the SSH server of Windows, with this host's key. A machine's
// ID is its GUID. Values travel as JSON on the standard input, never inside a script.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

type hyperV struct {
	r Remote
}

func newHyperV(r Remote) *hyperV { return &hyperV{r: r} }

// hvHead reads the arguments into $a. $ErrorActionPreference makes every refusal an error.
const hvHead = `$ProgressPreference='SilentlyContinue';$ErrorActionPreference='Stop'
[Console]::OutputEncoding=[Text.Encoding]::UTF8;[Console]::InputEncoding=[Text.Encoding]::UTF8
$a=[Console]::In.ReadToEnd()|ConvertFrom-Json
try{
`

const hvFoot = `
}catch{[Console]::Error.WriteLine($_.Exception.Message);exit 1}`

// ps runs a script with args as $a and reads the JSON it prints into into.
func (h *hyperV) ps(ctx context.Context, script string, args, into any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	out, err := sshText(ctx, h.r.Address, imports.EncodedPowerShell(hvHead+script+hvFoot), string(raw)+"\n")
	if err != nil {
		if strings.Contains(err.Error(), "unable to find a virtual machine") {
			return fmt.Errorf("%w: Hyper-V has no such machine", ErrNotFound)
		}
		return err
	}
	if into == nil {
		return nil
	}
	i := strings.IndexAny(out, "[{") // a profile may greet first
	if i < 0 {
		return refusedf("Hyper-V did not answer. Is its PowerShell module installed on that host?")
	}
	if err := json.Unmarshal([]byte(out[i:]), into); err != nil {
		return refusedf("Hyper-V's answer cannot be read: %v", err)
	}
	return nil
}

func (h *hyperV) Info(ctx context.Context) Info {
	in := platformInfo(h.r)
	var v struct{ OS, Version string }
	err := h.ps(ctx, `$null=Get-Command Get-VM;$o=Get-CimInstance Win32_OperatingSystem
ConvertTo-Json -Compress @{OS=$o.Caption;Version=$o.Version}`, nil, &v)
	if err != nil {
		in.Message = err.Error()
		return in
	}
	in.State, in.Version, in.Product = "running", v.Version, v.OS
	return in
}

type hvRow struct {
	ID, Name, State, Start string
	CPUs, Gen              int
	Startup, Assigned      int64
	CPU                    float64
	Created                string
	IPs                    []string
	Host                   string
}

const hvRowScript = `function row($v){@{ID="$($v.Id)";Name=$v.Name;State="$($v.State)";Start="$($v.AutomaticStartAction)";CPUs=[int]$v.ProcessorCount;Gen=[int]$v.Generation
Startup=[long]$v.MemoryStartup;Assigned=[long]$v.MemoryAssigned;CPU=[double]$v.CPUUsage;Created=$v.CreationTime.ToUniversalTime().ToString('s')+'Z';Host=$v.ComputerName
IPs=@($v.NetworkAdapters|%{$_.IPAddresses}|?{$_ -and $_ -notlike 'fe80:*'})}}
`

func (h *hyperV) machine(r hvRow) Machine {
	m := Machine{Hypervisor: h.r.ID(), ID: strings.ToLower(r.ID), Name: r.Name, Type: "vm", State: "unknown", VCPUs: r.CPUs, MemoryMiB: r.Startup >> 20,
		Addresses: append([]string{}, r.IPs...), Autostart: r.Start == "Start", Node: r.Host}
	m.Created, _ = time.Parse(time.RFC3339, r.Created)
	switch r.State {
	case "Running":
		m.State = "running"
		// CPUUsage is a share of the whole host; Machines puts it right.
		m.Usage = &Usage{CPUPercent: r.CPU, MemoryUsedMiB: r.Assigned >> 20}
	case "Off":
		m.State = "stopped"
	case "Paused", "Saved":
		m.State = "paused"
	case "Starting", "Stopping", "Saving", "Resuming", "Pausing":
		m.State = "starting"
	default:
		if strings.Contains(r.State, "Critical") {
			m.State = "failed"
		}
	}
	return m
}

func ofHost(u *Usage, hostCPUs, cpus int) {
	if u != nil && hostCPUs > 0 && cpus > 0 {
		u.CPUPercent = min(100, u.CPUPercent*float64(hostCPUs)/float64(cpus))
	}
}

func (h *hyperV) Machines(ctx context.Context) ([]Machine, error) {
	var got struct {
		CPUs int
		VMs  []hvRow
	}
	if err := h.ps(ctx, hvRowScript+`ConvertTo-Json -Compress -Depth 5 @{CPUs=[Environment]::ProcessorCount;VMs=@(Get-VM|%{row $_})}`, nil, &got); err != nil {
		return nil, err
	}
	out := []Machine{}
	for _, r := range got.VMs {
		m := h.machine(r)
		ofHost(m.Usage, got.CPUs, m.VCPUs)
		out = append(out, m)
	}
	return out, nil
}

func (h *hyperV) Inventory(ctx context.Context) (Inventory, error) {
	var got struct {
		Name, Version string
		CPUs, VMs     int
		CPU           float64
		Memory, Free  int64
		Disks         []struct {
			Name        string
			Total, Free int64
		}
		Switches []struct{ Name, Type string }
	}
	err := h.ps(ctx, `$o=Get-CimInstance Win32_OperatingSystem
$c=(Get-CimInstance Win32_PerfFormattedData_HvStats_HyperVHypervisorLogicalProcessor -Filter "Name='_Total'" -EA SilentlyContinue).PercentTotalRunTime
if($null -eq $c){$c=(Get-CimInstance Win32_Processor|measure LoadPercentage -Average).Average}
ConvertTo-Json -Compress -Depth 5 @{Name=$env:COMPUTERNAME;Version=$o.Version;CPUs=[Environment]::ProcessorCount;VMs=@(Get-VM).Count;CPU=[double]$c;Memory=[long]$o.TotalVisibleMemorySize*1KB;Free=[long]$o.FreePhysicalMemory*1KB
Disks=@(Get-Volume|?{$_.DriveLetter -and $_.DriveType -eq 'Fixed'}|%{@{Name="$($_.DriveLetter):";Total=[long]$_.Size;Free=[long]$_.SizeRemaining}})
Switches=@(Get-VMSwitch|%{@{Name=$_.Name;Type="$($_.SwitchType)"}})}`, nil, &got)
	if err != nil {
		return Inventory{}, err
	}
	inv := Inventory{Nodes: []Node{{Name: got.Name, State: "online", Version: got.Version, CPUs: got.CPUs, MemoryMiB: got.Memory >> 20, Machines: got.VMs,
		Usage: &Usage{CPUPercent: got.CPU, MemoryUsedMiB: (got.Memory - got.Free) >> 20}}}}
	for _, d := range got.Disks {
		inv.Stores = append(inv.Stores, Datastore{Name: d.Name, Type: "volume", TotalBytes: uint64(max(0, d.Total)), UsedBytes: uint64(max(0, d.Total-d.Free))})
	}
	for _, s := range got.Switches {
		inv.Networks = append(inv.Networks, Net{Name: s.Name, Type: strings.ToLower(s.Type)})
	}
	return inv, nil
}

var guid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type hvID struct{ ID string }

func hvMachine(id string) (hvID, error) {
	if !guid.MatchString(id) {
		return hvID{}, fmt.Errorf("%w: Hyper-V has no such machine", ErrNotFound)
	}
	return hvID{id}, nil
}

func (h *hyperV) Machine(ctx context.Context, id string) (Detail, error) {
	arg, err := hvMachine(id)
	if err != nil {
		return Detail{}, err
	}
	var got struct {
		CPUs  int
		VM    hvRow
		Disks []struct {
			Name, Path string
			Size       int64
			CD         bool
		}
		NICs      []struct{ Name, Switch, MAC string }
		Snapshots []struct{ Name, Created string }
		Text      string
	}
	err = h.ps(ctx, hvRowScript+`$v=Get-VM -Id $a.ID
$d=@(Get-VMHardDiskDrive -VM $v|%{$s=0;if($_.Path){try{$s=(Get-VHD -Path $_.Path).Size}catch{}};@{Name="$($_.ControllerType) $($_.ControllerNumber):$($_.ControllerLocation)";Path="$($_.Path)";Size=[long]$s;CD=$false}})
$d+=@(Get-VMDvdDrive -VM $v|?{$_.Path}|%{@{Name="DVD $($_.ControllerNumber):$($_.ControllerLocation)";Path="$($_.Path)";Size=0;CD=$true}})
ConvertTo-Json -Compress -Depth 5 @{CPUs=[Environment]::ProcessorCount;VM=(row $v);Disks=$d
NICs=@(Get-VMNetworkAdapter -VM $v|%{@{Name=$_.Name;Switch="$($_.SwitchName)";MAC="$($_.MacAddress)"}})
Snapshots=@(Get-VMSnapshot -VM $v|%{@{Name=$_.Name;Created=$_.CreationTime.ToUniversalTime().ToString('s')+'Z'}})
Text=($v|Format-List *|Out-String -Width 200)}`, arg, &got)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Machine: h.machine(got.VM), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: true, Can: can(h), Definition: strings.TrimSpace(strings.ReplaceAll(got.Text, "\r\n", "\n"))}
	ofHost(d.Usage, got.CPUs, d.VCPUs)
	for _, x := range got.Disks {
		d.Disks = append(d.Disks, Disk{Name: x.Name, Source: x.Path, SizeBytes: uint64(max(0, x.Size)), ReadOnly: x.CD})
	}
	for _, x := range got.NICs {
		d.NICs = append(d.NICs, NIC{Name: x.Name, Network: x.Switch, MAC: imports.MAC(x.MAC)})
	}
	for _, x := range got.Snapshots {
		at, _ := time.Parse(time.RFC3339, x.Created)
		d.Snapshots = append(d.Snapshots, Snapshot{Name: x.Name, Created: at})
	}
	d.Actions = actionsFor(d.State, true)
	return d, nil
}

func (h *hyperV) Options(ctx context.Context) (Options, error) {
	inv, err := h.Inventory(ctx)
	if err != nil {
		return Options{}, err
	}
	o := Options{Types: []Choice{{Value: "gen2", Label: "Generation 2 (UEFI)"}, {Value: "gen1", Label: "Generation 1 (BIOS)"}}, Images: []Choice{{Value: "none", Label: "Nothing: an empty disk"}}, Autostart: true}
	var isos []string
	err = h.ps(ctx, `$p=(Get-VMHost).VirtualMachinePath;$r=@($p,(Get-VMHost).VirtualHardDiskPath,"$env:PUBLIC\Downloads","$env:PUBLIC\Documents","C:\ISO","D:\ISO","C:\ISOs","D:\ISOs")|?{$_ -and (Test-Path $_)}|select -Unique
ConvertTo-Json -Compress @($r|%{Get-ChildItem $_ -Filter *.iso -Recurse -Depth 2 -EA SilentlyContinue}|%{$_.FullName}|select -Unique -First 200)`, nil, &isos)
	if err != nil {
		return o, err
	}
	for _, f := range isos {
		o.Images = append(o.Images, Choice{Value: f, Label: path.Base(strings.ReplaceAll(f, `\`, "/"))})
	}
	for _, s := range inv.Stores {
		o.Storages = append(o.Storages, Choice{Value: s.Name, Label: s.Name})
	}
	for _, n := range inv.Networks {
		o.Networks = append(o.Networks, Choice{Value: n.Name, Label: n.Name})
	}
	if len(o.Networks) == 0 {
		o.Missing = "Hyper-V has no virtual switch yet: make one in its manager first"
	}
	return o, nil
}

func (h *hyperV) Create(ctx context.Context, s Spec, report func(string)) (string, error) {
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(o, 0, 0); err != nil {
		return "", err
	}
	if s.SSHKey != "" {
		return "", invalidf("Hyper-V cannot put an SSH key into a machine")
	}
	if s.DiskGiB == 0 {
		s.DiskGiB = 40
	}
	report("Creating the machine…")
	var got hvID
	err = h.ps(ctx, `if(Get-VM -Name $a.name -EA SilentlyContinue){throw "there is already a machine called $($a.name)"}
$root=(Get-VMHost).VirtualHardDiskPath;if($root.Substring(0,2) -ne $a.storage){$root="$($a.storage)\Hyper-V"}
$disk=Join-Path $root "$($a.name)\$($a.name).vhdx";$null=New-Item -ItemType Directory -Force (Split-Path $disk)
if(Test-Path $disk){throw "there is already a disk $disk"}
$v=$null
try{
$null=New-VHD -Path $disk -SizeBytes ([long]$a.diskGiB*1GB) -Dynamic
$v=New-VM -Name $a.name -Generation $(if($a.type -eq 'gen1'){1}else{2}) -MemoryStartupBytes ([long]$a.memoryMiB*1MB) -VHDPath $disk -SwitchName $a.network
Set-VM -VM $v -ProcessorCount $a.vcpus -AutomaticStartAction $(if($a.autostart){'Start'}else{'Nothing'}) -AutomaticCheckpointsEnabled $false
if($a.image -ne 'none'){
 if($a.type -eq 'gen1'){Set-VMDvdDrive -VMName $a.name -Path $a.image}else{
  $dvd=Add-VMDvdDrive -VM $v -Path $a.image -Passthru
  Set-VMFirmware -VM $v -FirstBootDevice $dvd}}
if($a.type -ne 'gen1' -and $a.image -notmatch 'win'){Set-VMFirmware -VM $v -SecureBootTemplate MicrosoftUEFICertificateAuthority}
}catch{if($v){Remove-VM -VM $v -Force};Remove-Item $disk -EA SilentlyContinue;throw}
if($a.start){Start-VM -VM $v}
ConvertTo-Json -Compress @{ID="$($v.Id)"}`, s, &got)
	return strings.ToLower(got.ID), err
}

var hvActions = map[string]string{
	"start": `Start-VM -VM $v`, "resume": `if($v.State -eq 'Saved'){Start-VM -VM $v}else{Resume-VM -VM $v}`,
	"shutdown": `Stop-VM -VM $v -Force`, "poweroff": `Stop-VM -VM $v -TurnOff -Force`,
	"reboot": `Restart-VM -VM $v -Force -Type Reboot`, "pause": `Suspend-VM -VM $v`,
}

func (h *hyperV) Action(ctx context.Context, id, action string) error {
	arg, err := hvMachine(id)
	if err != nil {
		return err
	}
	do, ok := hvActions[action]
	if !ok {
		return invalidf("no such action")
	}
	return h.ps(ctx, "$v=Get-VM -Id $a.ID\n"+do, arg, nil)
}

// Delete removes the disks too, but only files no other machine uses.
func (h *hyperV) Delete(ctx context.Context, id string) error {
	arg, err := hvMachine(id)
	if err != nil {
		return err
	}
	return h.ps(ctx, `$v=Get-VM -Id $a.ID;if($v.State -ne 'Off'){throw "$($v.Name) is not switched off; stop it first"}
if(Get-VMSnapshot -VM $v){throw "delete its checkpoints first: Hyper-V has to merge them into the disk"}
$d=@(Get-VMHardDiskDrive -VM $v|%{$_.Path}|?{$_ -match '\.vhdx?$'})
$o=@(Get-VM|?{$_.Id -ne $v.Id}|Get-VMHardDiskDrive|%{$_.Path})
Remove-VM -VM $v -Force
$d|?{$o -notcontains $_ -and (Test-Path $_)}|%{Remove-Item $_ -Force}`, arg, nil)
}

func (*hyperV) Console(context.Context, string) (engines.Terminal, error) {
	return nil, refusedf("Hyper-V has no console for browsers; use Hyper-V Manager, or remote desktop or SSH into the machine")
}

func (h *hyperV) Snapshot(ctx context.Context, id, do, name string) error {
	arg, err := hvMachine(id)
	if err != nil {
		return err
	}
	script := map[string]string{
		"take": `if(Get-VMSnapshot -VM $v -Name $a.Name -EA SilentlyContinue){throw "there is already a snapshot $($a.Name)"}
Checkpoint-VM -VM $v -SnapshotName $a.Name`,
		"restore": `$s=@(Get-VMSnapshot -VM $v|?{$_.Name -eq $a.Name});if($s.Count -ne 1){throw "there is no single checkpoint of that name"};Restore-VMSnapshot -VMSnapshot $s[0] -Confirm:$false`,
		"delete":  `$s=@(Get-VMSnapshot -VM $v|?{$_.Name -eq $a.Name});if($s.Count -ne 1){throw "there is no single checkpoint of that name"};Remove-VMSnapshot -VMSnapshot $s[0] -Confirm:$false`,
	}[do]
	if do == "take" {
		if err := snapName(name); err != nil {
			return err
		}
	}
	return h.ps(ctx, "$v=Get-VM -Id $a.ID\n"+script, struct{ ID, Name string }{arg.ID, name}, nil)
}

func (h *hyperV) Change(ctx context.Context, id string, c Change) error {
	d, err := h.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	args := struct {
		Change
		ID, Disk string
	}{Change: c, ID: id}
	for _, x := range d.Disks {
		if x.Name == c.GrowDisk {
			args.Disk = x.Source
		}
	}
	return h.ps(ctx, `$v=Get-VM -Id $a.ID
if($a.vcpus){Set-VMProcessor -VM $v -Count $a.vcpus}
if($a.memoryMiB){Set-VMMemory -VM $v -StartupBytes ([long]$a.memoryMiB*1MB)}
if($a.nic){Get-VMNetworkAdapter -VM $v|?{$_.Name -eq $a.nic}|Connect-VMNetworkAdapter -SwitchName $a.network}
if($a.growToGiB){Resize-VHD -Path $a.Disk -SizeBytes ([long]$a.growToGiB*1GB)}
if($a.addDiskGiB){
 $root=(Get-VMHost).VirtualHardDiskPath;if($root.Substring(0,2) -ne $a.storage){$root="$($a.storage)\Hyper-V"}
 $n=1;do{$f=Join-Path $root "$($v.Name)\$($v.Name)-$n.vhdx";$n++}while(Test-Path $f)
 $null=New-Item -ItemType Directory -Force (Split-Path $f);$null=New-VHD -Path $f -SizeBytes ([long]$a.addDiskGiB*1GB) -Dynamic
 Add-VMHardDiskDrive -VM $v -ControllerType SCSI -Path $f}`, args, nil)
}

// Clone exports the machine next to its disks and imports the copy with an ID of its own.
func (h *hyperV) Clone(ctx context.Context, id, name string, report func(string)) (string, error) {
	arg, err := hvMachine(id)
	if err != nil {
		return "", err
	}
	if err := newName(name); err != nil {
		return "", err
	}
	report("Hyper-V copies the machine…")
	var got hvID
	err = h.ps(ctx, `$v=Get-VM -Id $a.ID;if(Get-VM -Name $a.Name -EA SilentlyContinue){throw "there is already a machine called $($a.Name)"}
$root=(Get-VMHost).VirtualHardDiskPath;$tmp=Join-Path $root "virtomir-$([guid]::NewGuid())";$to=Join-Path $root $a.Name
if(Test-Path $to){throw "there is already a folder $to"}
try{Export-VM -VM $v -Path $tmp
$c=Get-ChildItem $tmp -Recurse -Include *.vmcx,*.xml|?{$_.Directory.Name -eq 'Virtual Machines'}|select -First 1
$n=Import-VM -Path $c.FullName -Copy -GenerateNewId -VhdDestinationPath $to -VirtualMachinePath $to -SnapshotFilePath $to -SmartPagingFilePath $to
Rename-VM -VM $n -NewName $a.Name
Get-VMNetworkAdapter -VM $n|?{-not $_.DynamicMacAddressEnabled}|Set-VMNetworkAdapter -DynamicMacAddress
ConvertTo-Json -Compress @{ID="$($n.Id)"}}finally{Remove-Item $tmp -Recurse -Force -EA SilentlyContinue}`, struct{ ID, Name string }{arg.ID, name}, &got)
	return strings.ToLower(got.ID), err
}

func (h *hyperV) ImportFrom() (imports.Connection, error) {
	return imports.Connection{Kind: imports.HyperV, Address: h.r.Address}, nil
}

// Save has Hyper-V export the machine, which works while it runs, and fetches the folder.
func (h *hyperV) Save(ctx context.Context, id, dir string, report func(string)) (string, error) {
	arg, err := hvMachine(id)
	if err != nil {
		return "", err
	}
	report("Hyper-V exports the machine")
	var got struct{ Path string }
	err = h.ps(ctx, `$v=Get-VM -Id $a.ID;$tmp=Join-Path (Get-VMHost).VirtualHardDiskPath "virtomir-$([guid]::NewGuid())"
try{Export-VM -VM $v -Path $tmp}catch{Remove-Item $tmp -Recurse -Force -EA SilentlyContinue;throw}
ConvertTo-Json -Compress @{Path=$tmp}`, arg, &got)
	if err != nil {
		return "", err
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		_ = h.ps(clean, `if($a.Path -match '\\virtomir-[0-9a-f-]{36}$'){Remove-Item $a.Path -Recurse -Force}`, got, nil)
	}()
	stop := make(chan struct{})
	defer close(stop)
	go watchFolder(dir, report, stop)
	if err := sftpGet(ctx, h.r.Address, "/"+strings.ReplaceAll(got.Path, `\`, "/"), dir); err != nil {
		return "", err
	}
	return imports.HyperVFile, nil
}

// watchFolder says how much has arrived.
func watchFolder(dir string, report func(string), stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(2 * time.Second):
		}
		var n int64
		_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if i, err := d.Info(); err == nil {
					n += i.Size()
				}
			}
			return nil
		})
		report(fmt.Sprintf("Received: %.1f GiB", float64(n)/(1<<30)))
	}
}
