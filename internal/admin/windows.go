package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Windows is a server that runs Windows, through its guest agent: services, processes, the
// event log and updates. What needs a UNIX shell says that it is not there.
type Windows struct{ Host }

func (w Windows) Do(ctx context.Context, c Cmd) (Result, error) {
	if len(c.Argv) > 0 && strings.HasPrefix(c.Argv[0], "/") {
		return Result{}, refusedf("on Windows, VirtoMir manages services, processes, the event log, updates and power; this is only for Linux")
	}
	return w.Host.Do(ctx, c)
}

func (Windows) Carrier() []string { return []string{"QEMU-GA", "sshd", "RpcSs", "EventLog"} }

// ps runs a PowerShell script that answers with JSON; args are $a[0], $a[1] …
func (w Windows) ps(ctx context.Context, into any, script string, args ...string) error {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’").Replace(a) + "'"
	}
	full := "$ProgressPreference='SilentlyContinue';$ErrorActionPreference='Stop';[Console]::OutputEncoding=[Text.Encoding]::UTF8;$a=@(" + strings.Join(quoted, ",") + ")\ntry{\n" + script + "\n}catch{[Console]::Error.WriteLine($_.Exception.GetBaseException().Message);exit 1}"
	u := utf16.Encode([]rune(full))
	b := make([]byte, 0, len(u)*2)
	for _, x := range u {
		b = append(b, byte(x), byte(x>>8))
	}
	r, err := w.Host.Do(ctx, Cmd{Argv: []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", base64.StdEncoding.EncodeToString(b)}})
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return failed(r)
	}
	if into == nil {
		return nil
	}
	out := strings.TrimPrefix(strings.TrimSpace(string(r.Out)), "\ufeff")
	if out == "" {
		out = "[]"
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		return refusedf("Windows answered with something else than expected: %s", lastWords(out))
	}
	return nil
}

const winTime = `function T($d){if($d){$d.ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')}else{'0001-01-01T00:00:00Z'}}
`

func (w Windows) look(ctx context.Context) (System, error) {
	y := System{}
	err := w.ps(ctx, &y, winTime+`$o=Get-CimInstance Win32_OperatingSystem;$c=Get-CimInstance Win32_ComputerSystem;$p=@(Get-CimInstance Win32_Processor)
$d=@(Get-CimInstance Win32_LogicalDisk -Filter 'DriveType=3'|%{@{device=$_.DeviceID;type="$($_.FileSystem)";path=$_.DeviceID+'\';totalBytes=[int64]$_.Size;usedBytes=[int64]($_.Size-$_.FreeSpace)}})
$ip=@(Get-CimInstance Win32_NetworkAdapterConfiguration -Filter 'IPEnabled=true'|%{$n=$_;for($i=0;$i -lt $n.IPAddress.Count;$i++){if($n.IPAddress[$i] -notlike 'fe80*'){$n.IPAddress[$i]}}})
$f=@(Get-CimInstance Win32_Service -Filter "StartMode='Auto' AND State='Stopped'"|?{$_.ExitCode -ne 0 -and $_.ExitCode -ne 1077}|%{$_.Name})
$r=(Test-Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired') -or (Test-Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending')
@{hostname=$env:COMPUTERNAME;os="$($o.Caption)".Trim();osId='windows';kernel="$($o.Version)";arch="$($o.OSArchitecture)";boot=(T $o.LastBootUpTime);now=(T (Get-Date));timezone=(Get-TimeZone).Id;locale=(Get-Culture).Name;cpus=[int]$c.NumberOfLogicalProcessors;cpuModel="$($p[0].Name)".Trim();load=@(0,0,0);memoryBytes=[int64]$o.TotalVisibleMemorySize*1024;memoryUsedBytes=[int64]($o.TotalVisibleMemorySize-$o.FreePhysicalMemory)*1024;swapBytes=[int64]$o.SizeStoredInPagingFiles*1024;swapUsedBytes=[int64]($o.SizeStoredInPagingFiles-$o.FreeSpaceInPagingFiles)*1024;disks=$d;addresses=$ip;failedUnits=$f;rebootRequired=$r;sessions=@();systemd=$false;packageManager='windows-update'}|ConvertTo-Json -Depth 4 -Compress`)
	for _, l := range []*[]string{&y.Addresses, &y.Failed, &y.Sessions} {
		if *l == nil {
			*l = []string{}
		}
	}
	if y.Disks == nil {
		y.Disks = []Disk{}
	}
	return y, err
}

func (w Windows) units(ctx context.Context) ([]Unit, error) {
	var l []struct{ Name, DisplayName, State, StartMode string }
	if err := w.ps(ctx, &l, `ConvertTo-Json -Compress -InputObject @(Get-CimInstance Win32_Service|Select-Object Name,DisplayName,State,StartMode)`); err != nil {
		return nil, err
	}
	out := []Unit{}
	for _, s := range l {
		u := Unit{Name: s.Name, Type: "service", Description: s.DisplayName, Active: "inactive", Sub: strings.ToLower(s.State), Startup: map[string]string{"Auto": "enabled", "Disabled": "masked"}[s.StartMode], Carrier: slices.Contains(w.Carrier(), s.Name)}
		if s.State == "Running" {
			u.Active = "active"
		}
		if u.Startup == "" {
			u.Startup = "disabled"
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b Unit) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

var winServiceRE = regexp.MustCompile(`^[^\\/'"` + "`" + `$\r\n]{1,256}$`)

func (w Windows) unitOf(ctx context.Context, name string) (UnitDetail, error) {
	us, err := w.units(ctx)
	if err != nil {
		return UnitDetail{}, err
	}
	i := slices.IndexFunc(us, func(u Unit) bool { return strings.EqualFold(u.Name, name) })
	if i < 0 {
		return UnitDetail{}, notFoundf("there is no service %s", name)
	}
	d := UnitDetail{Unit: us[i], DropIns: []string{}, NeededBy: []string{}, Triggers: []string{}, Documents: []string{}, After: []string{}, Requires: []string{}}
	var x struct {
		PID                int
		Path, User         string
		Requires, NeededBy []string
	}
	if err := w.ps(ctx, &x, `$n=$a[0];$s=Get-CimInstance Win32_Service|?{$_.Name -eq $n};$g=Get-Service -Name $n
@{PID=[int]$s.ProcessId;Path="$($s.PathName)";User="$($s.StartName)";Requires=@($g.ServicesDependedOn|%{$_.Name});NeededBy=@($g.DependentServices|%{$_.Name})}|ConvertTo-Json -Compress`, d.Name); err != nil {
		return d, err
	}
	d.PID, d.Command, d.User = x.PID, x.Path, x.User
	d.Requires, d.NeededBy = append(d.Requires, x.Requires...), append(d.NeededBy, x.NeededBy...)
	return d, nil
}

func (w Windows) unitAction(ctx context.Context, name, action string) error {
	if !winServiceRE.MatchString(name) {
		return invalidf("%q is not a service", name)
	}
	do := map[string]string{"start": `Start-Service -Name $a[0]`, "stop": `Stop-Service -Name $a[0] -Force`, "restart": `Restart-Service -Name $a[0] -Force`,
		"enable": `Set-Service -Name $a[0] -StartupType Automatic`, "disable": `Set-Service -Name $a[0] -StartupType Manual`, "mask": `Set-Service -Name $a[0] -StartupType Disabled`, "unmask": `Set-Service -Name $a[0] -StartupType Manual`}[action]
	if do == "" {
		return invalidf("a service on Windows does not know %q", action)
	}
	if action != "start" && action != "enable" && slices.ContainsFunc(w.Carrier(), func(c string) bool { return strings.EqualFold(c, name) }) {
		return refusedf("VirtoMir reaches this server through %s", name)
	}
	return w.ps(ctx, nil, do, name)
}

func (w Windows) processes(ctx context.Context) ([]Process, error) {
	var l []Process
	err := w.ps(ctx, &l, `$n=[Environment]::ProcessorCount;$b=@{};Get-Process|%{$b[$_.Id]=$_.CPU};Start-Sleep -Milliseconds 1000
$u=@{};Get-CimInstance Win32_Process|%{$u[[int]$_.ProcessId]=$_}
ConvertTo-Json -Compress -InputObject @(Get-Process|?{$_.Id -ne 0}|%{$c=$u[$_.Id];$s=0;try{$s=[int64]((Get-Date)-$_.StartTime).TotalSeconds}catch{}
@{pid=$_.Id;parent=[int]$c.ParentProcessId;user='';state='';nice=0;threads=$_.Threads.Count;cpuPercent=[math]::Max(0,[math]::Round(($_.CPU-$b[$_.Id])*100,1));memoryBytes=[int64]$_.WorkingSet64;seconds=$s;command=$(if($c.CommandLine){"$($c.CommandLine)"}else{$_.ProcessName})}})`)
	if l == nil {
		l = []Process{}
	}
	return l, err
}

// journal leaves out what the guest agent writes: it notes every program VirtoMir starts
// through it, also those that read the log.
func (w Windows) journal(ctx context.Context, q LogQuery) (LogPage, error) {
	if q.Lines <= 0 || q.Lines > 1000 {
		q.Lines = 200
	}
	level := 5
	if q.Priority >= 0 {
		level = min(max(q.Priority-1, 1), 5) // journal's 3 and worse are Windows' 2 and worse
	}
	p := LogPage{Entries: []LogEntry{}}
	after := "0"
	if regexp.MustCompile(`^\d{1,20}$`).MatchString(q.After) {
		after = q.After
	}
	err := w.ps(ctx, &p.Entries, winTime+`$lv=[int]$a[0];$w=@();if($lv -lt 4){$w+='('+((1..$lv|%{"Level=$_"}) -join ' or ')+')'}
if($a[2] -notlike '*qemu*'){$w+="Provider[@Name!='qemu-ga']"}
$after=[int64]$a[3];if($after -gt 0){$w+="TimeCreated[@SystemTime>='"+(New-Object DateTime $after,'Utc').ToString('o')+"']"}
$x=$(if($w){'*[System['+($w -join ' and ')+']]'}else{'*'})
$e=@(Get-WinEvent -LogName System,Application -FilterXPath $x -MaxEvents ([int]$a[1]*3) -ErrorAction SilentlyContinue|?{(-not $a[2]) -or "$($_.Message)".IndexOf($a[2],[StringComparison]::OrdinalIgnoreCase) -ge 0 -or $_.ProviderName -like ('*'+$a[2]+'*')}|?{$_.TimeCreated.ToUniversalTime().Ticks -gt $after}|Select-Object -First ([int]$a[1]))
[array]::Reverse($e);$m=@{1=2;2=3;3=4;0=6;4=6;5=7}
ConvertTo-Json -Compress -InputObject @($e|%{@{time=$_.TimeCreated.ToUniversalTime().ToString('o');priority=$m[[int]$_.Level];source=$_.ProviderName;unit=$_.LogName;pid=[int]$_.ProcessId;message="$($_.Message)"}})`,
		strconv.Itoa(level), strconv.Itoa(q.Lines), q.Text, after)
	p.Cursor = after
	if n := len(p.Entries); n > 0 {
		p.Cursor = strconv.FormatInt(ticks(p.Entries[n-1].Time), 10)
	}
	return p, err
}

// ticks counts as .NET does: 100 ns since the year 1.
func ticks(t time.Time) int64 { return t.Unix()*1e7 + int64(t.Nanosecond())/100 + 621355968000000000 }

// winUpdates looks for what is not installed. The download size Windows gives for its monthly
// update counts every variant (97 GB and more), so sizes from 10 GB on are left out.
const winUpdates = `$s=New-Object -ComObject Microsoft.Update.Session;$q=$s.CreateUpdateSearcher();$r=$q.Search("IsInstalled=0 and IsHidden=0 and Type='Software'")
`

func (w Windows) waiting(ctx context.Context) (Updates, error) {
	u := Updates{Manager: "windows-update", Checked: time.Now().UTC(), Packages: []Package{}}
	err := w.ps(ctx, &u.Packages, winUpdates+`ConvertTo-Json -Compress -InputObject @($r.Updates|%{$k=@($_.KBArticleIDs|%{"KB$_"}) -join ' ';@{name=$(if($k){$k}else{$_.Identity.UpdateID});summary=$_.Title;newVersion='';sizeBytes=$(if($_.MaxDownloadSize -lt 10GB){[int64]$_.MaxDownloadSize}else{0});installed=$false;security=[bool](@($_.Categories|?{$_.CategoryID -eq '0fa1201d-4330-4fa8-8ae9-b877473b6441'}).Count -or $_.MsrcSeverity)}})`)
	if err == nil {
		if y, e := w.look(ctx); e == nil {
			u.Reboot = y.Reboot
		}
	}
	return u, err
}

func (w Windows) packageJob(ctx context.Context, action string, names []string, out io.Writer) error {
	if action != "upgrade" && action != "security" {
		return refusedf("on Windows, VirtoMir installs updates, not programs")
	}
	fmt.Fprintln(out, "Windows looks for updates, downloads and installs them; this can take long…")
	var r struct {
		Installed, Failed int
		Reboot            bool
	}
	err := w.ps(ctx, &r, winUpdates+`$c=New-Object -ComObject Microsoft.Update.UpdateColl
foreach($x in $r.Updates){$k=@($x.KBArticleIDs|%{"KB$_"}) -join ' ';if(-not $k){$k=$x.Identity.UpdateID};$sec=@($x.Categories|?{$_.CategoryID -eq '0fa1201d-4330-4fa8-8ae9-b877473b6441'}).Count -or $x.MsrcSeverity
if($a[0] -eq 'security' -and -not $sec){continue};if($a.Count -gt 1 -and $a[1..($a.Count-1)] -notcontains $k){continue};if(-not $x.EulaAccepted){$x.AcceptEula()};[void]$c.Add($x)}
if($c.Count -eq 0){'{"Installed":0,"Failed":0,"Reboot":false}';return}
$d=$s.CreateUpdateDownloader();$d.Updates=$c;[void]$d.Download();$i=$s.CreateUpdateInstaller();$i.Updates=$c;$z=$i.Install();$ok=0;for($n=0;$n -lt $c.Count;$n++){if($z.GetUpdateResult($n).ResultCode -in 2,3){$ok++}}
@{Installed=$ok;Failed=$c.Count-$ok;Reboot=[bool]$z.RebootRequired}|ConvertTo-Json -Compress`, append([]string{action}, names...)...)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d installed, %d failed%s\n", r.Installed, r.Failed, map[bool]string{true: "; Windows wants to restart"}[r.Reboot])
	if r.Failed > 0 {
		return refusedf("%d updates were not installed; the event log says why", r.Failed)
	}
	return nil
}

func (w Windows) power(ctx context.Context, action string) error {
	return w.ps(ctx, nil, `& shutdown.exe $(if($a[0] -eq 'reboot'){'/r'}else{'/s'}) /t 2 /c VirtoMir|Out-Null;if($LASTEXITCODE){throw "shutdown.exe ended with $LASTEXITCODE"}`, action)
}

// WindowsPath is how a file of Windows is called there: /C:/Users is C:\Users.
func WindowsPath(p string) (string, error) {
	if err := checkPath(p); err != nil {
		return "", err
	}
	p = strings.TrimPrefix(path.Clean(p), "/")
	if len(p) < 2 || p[1] != ':' || len(p) > 2 && p[2] != '/' || strings.ContainsAny(p[2:], ":*?\"<>|") {
		return "", invalidf("a path on Windows looks like /C:/Users")
	}
	if len(p) == 2 {
		p += "/"
	}
	return strings.ReplaceAll(p, "/", `\`), nil
}

// folder lists a folder; / has the drives.
func (w Windows) folder(ctx context.Context, dir string) ([]File, error) {
	list := []File{}
	if dir == "/" {
		err := w.ps(ctx, &list, `ConvertTo-Json -Compress @(Get-CimInstance Win32_LogicalDisk -Filter 'DriveType=3'|%{@{name=$_.DeviceID;path='/'+$_.DeviceID;type='folder';folder=$true}})`)
		return list, err
	}
	p, err := WindowsPath(dir)
	if err != nil {
		return nil, err
	}
	err = w.ps(ctx, &list, winTime+`if(-not (Test-Path -LiteralPath $a[0] -PathType Container)){throw "$($a[0]) is not a folder that is there"}
ConvertTo-Json -Compress @(Get-ChildItem -LiteralPath $a[0] -Force|Select-Object -First 5000|%{$d=[bool]$_.PSIsContainer;@{name=$_.Name;type=$(if($d){'folder'}else{'file'});folder=$d;sizeBytes=[int64]$(if($d){0}else{$_.Length});changed=(T $_.LastWriteTime)}})`, p)
	for i := range list {
		list[i].Path = path.Join(dir, list[i].Name)
	}
	slices.SortStableFunc(list, func(a, b File) int { return boolCompare(!a.Folder, !b.Folder) })
	return list, err
}
