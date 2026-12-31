package admin

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Block is a disk, a partition or what is built on them.
type Block struct {
	Path     string   `json:"path"`
	Kind     string   `json:"kind"` // disk, part, lvm, raid1, crypt, rom …
	Size     int64    `json:"sizeBytes"`
	FS       string   `json:"fs,omitempty"`
	Label    string   `json:"label,omitempty"`
	UUID     string   `json:"uuid,omitempty"`
	Model    string   `json:"model,omitempty"`
	Serial   string   `json:"serial,omitempty"`
	Table    string   `json:"table,omitempty"` // gpt, dos
	Rotates  bool     `json:"rotates"`
	ReadOnly bool     `json:"readOnly"`
	Mounts   []string `json:"mounts"`
	Children []Block  `json:"children"`
	// Free at the end of a disk with partitions.
	Free int64 `json:"freeBytes,omitempty"`
}

// Mount is a line of fstab, or a file system that is mounted without one.
type Mount struct {
	Source  string `json:"source"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Options string `json:"options"`
	Mounted bool   `json:"mounted"`
	Boot    bool   `json:"boot"` // in fstab
	Total   int64  `json:"totalBytes,omitempty"`
	Used    int64  `json:"usedBytes,omitempty"`
}

// VolumeGroup is LVM's.
type VolumeGroup struct {
	Name    string          `json:"name"`
	Size    int64           `json:"sizeBytes"`
	Free    int64           `json:"freeBytes"`
	Disks   []string        `json:"disks"`
	Volumes []LogicalVolume `json:"volumes"`
}

// LogicalVolume is a volume in a group.
type LogicalVolume struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Size   int64  `json:"sizeBytes"`
	Origin string `json:"origin,omitempty"` // of a snapshot
	Attr   string `json:"attr"`
}

// Array is a RAID of md.
type Array struct {
	Name    string   `json:"name"`
	Level   string   `json:"level"`
	State   string   `json:"state"`
	Members []string `json:"members"`
	Failed  []string `json:"failed"`
	Health  string   `json:"health"` // [UU_]
	Sync    string   `json:"sync,omitempty"`
}

// Smart is what a disk says about itself.
type Smart struct {
	Disk    string `json:"disk"`
	Passed  bool   `json:"passed"`
	Known   bool   `json:"known"`
	Celsius int    `json:"celsius,omitempty"`
	Hours   int64  `json:"hours,omitempty"`
	Worn    int    `json:"wornPercent,omitempty"`
	Bad     int64  `json:"badSectors,omitempty"`
}

// Storage is all of it.
type Storage struct {
	Blocks []Block       `json:"blocks"`
	Mounts []Mount       `json:"mounts"`
	Swap   []Mount       `json:"swap"`
	Groups []VolumeGroup `json:"groups"`
	Arrays []Array       `json:"arrays"`
	Smart  []Smart       `json:"smart"`
	ISCSI  []string      `json:"iscsi"` // sessions
	// Tools that are there: lsblk, lvm, mdadm, smartctl, iscsiadm, nfs, cifs, quota, xfs, btrfs, growpart.
	Tools []string `json:"tools"`
}

// Only with NAME does lsblk answer with a tree.
const storageScript = `echo @@lsblk; lsblk -J -b -o NAME,PATH,TYPE,PARTTYPE,SIZE,FSTYPE,LABEL,UUID,MODEL,SERIAL,PTTYPE,ROTA,RO,MOUNTPOINT 2>/dev/null
echo; echo @@fstab; grep -vE '^[ \t]*(#|$)' /etc/fstab 2>/dev/null
echo @@mounts; cat /proc/self/mounts; echo @@df; df -PkT 2>/dev/null | tail -n +2; echo @@swaps; tail -n +2 /proc/swaps
echo @@vgs; vgs --reportformat json --units b --nosuffix -o vg_name,vg_size,vg_free 2>/dev/null; echo; echo @@pvs; pvs --reportformat json -o pv_name,vg_name 2>/dev/null
echo; echo @@lvs; lvs --reportformat json --units b --nosuffix -o lv_name,vg_name,lv_path,lv_size,origin,lv_attr 2>/dev/null
echo; echo @@md; cat /proc/mdstat 2>/dev/null; echo @@iscsi; iscsiadm -m session 2>/dev/null
echo @@tools; for t in lsblk:lsblk vgs:lvm mdadm:mdadm smartctl:smartctl iscsiadm:iscsiadm mount.nfs:nfs mount.cifs:cifs setquota:quota mkfs.xfs:xfs mkfs.btrfs:btrfs growpart:growpart parted:parted sfdisk:sfdisk; do command -v "${t%%:*}" >/dev/null 2>&1 && echo "${t##*:}"; done
if command -v smartctl >/dev/null 2>&1; then for d in $(lsblk -dnro PATH,TYPE | awk '$2=="disk"{print $1}'); do case $d in /dev/zram*|/dev/nbd*|/dev/loop*) continue ;; esac; echo "@@smart $d"; smartctl -n standby -j -H -A "$d" 2>/dev/null; echo; done; fi; true`

// StorageOf looks at disks, file systems, LVM, RAID and iSCSI.
func StorageOf(ctx context.Context, h Host) (Storage, error) {
	out, err := sh(ctx, h, storageScript)
	if err != nil {
		return Storage{}, err
	}
	return parseStorage(out), nil
}

// loose is a value that older tools print as text.
type loose string

func (l *loose) UnmarshalJSON(b []byte) error {
	*l = loose(strings.Trim(string(b), `"`))
	if *l == "null" {
		*l = ""
	}
	return nil
}
func (l loose) int() int64 { n, _ := strconv.ParseInt(string(l), 10, 64); return n }
func (l loose) yes() bool  { return l == "1" || l == "true" }

type lsblkRow struct {
	Path, Type, FSType, Label, UUID, Model, Serial, PTType, PartType, Mountpoint string
	Size, Rota, RO                                                               loose
	Children                                                                     []lsblkRow
}

func (r lsblkRow) block() Block {
	b := Block{Path: r.Path, Kind: r.Type, Size: r.Size.int(), FS: r.FSType, Label: r.Label, UUID: r.UUID, Model: strings.TrimSpace(r.Model), Serial: strings.TrimSpace(r.Serial), Table: r.PTType,
		Rotates: r.Rota.yes(), ReadOnly: r.RO.yes(), Mounts: []string{}, Children: []Block{}}
	if r.Mountpoint != "" {
		b.Mounts = append(b.Mounts, r.Mountpoint)
	}
	var used int64
	for _, c := range r.Children {
		b.Children = append(b.Children, c.block())
		if c.Type == "part" {
			used += c.Size.int()
		}
	}
	if r.PartType == "21686148-6449-6e6f-744e-656564454649" {
		b.Kind, b.ReadOnly = "boot", true // BIOS boot: the server starts from it
	}
	if b.Kind == "disk" && b.Table != "" {
		if free := b.Size - used; free > 8<<20 {
			b.Free = free
		}
	}
	return b
}

// unescape undoes the octal escapes of fstab and /proc/mounts.
func unescape(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

func parseStorage(out []byte) Storage {
	s := sections(out)
	st := Storage{Blocks: []Block{}, Mounts: []Mount{}, Swap: []Mount{}, Groups: []VolumeGroup{}, Arrays: []Array{}, Smart: []Smart{}, ISCSI: lines(s["iscsi"]), Tools: lines(s["tools"])}
	var bl struct{ Blockdevices []lsblkRow }
	_ = json.Unmarshal([]byte(s["lsblk"]), &bl)
	for _, r := range bl.Blockdevices {
		if r.Type != "loop" && r.Size.int() > 0 {
			st.Blocks = append(st.Blocks, r.block())
		}
	}
	size := map[string][2]int64{}
	for _, l := range lines(s["df"]) {
		if f := strings.Fields(l); len(f) >= 7 {
			t, _ := strconv.ParseInt(f[2], 10, 64)
			u, _ := strconv.ParseInt(f[3], 10, 64)
			size[strings.Join(f[6:], " ")] = [2]int64{t << 10, u << 10}
		}
	}
	swaps := map[string]bool{}
	for _, l := range lines(s["swaps"]) {
		if f := strings.Fields(l); len(f) >= 4 {
			t, _ := strconv.ParseInt(f[2], 10, 64)
			u, _ := strconv.ParseInt(f[3], 10, 64)
			swaps[f[0]] = true
			st.Swap = append(st.Swap, Mount{Source: f[0], Type: f[1], Mounted: true, Total: t << 10, Used: u << 10})
		}
	}
	mounted := map[string]Mount{}
	for _, l := range lines(s["mounts"]) {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		p := unescape(f[1])
		mounted[p] = Mount{Source: unescape(f[0]), Path: p, Type: f[2], Options: f[3], Mounted: true, Total: size[p][0], Used: size[p][1]}
	}
	for _, l := range lines(s["fstab"]) {
		f := append(strings.Fields(l), "", "", "", "")
		p := unescape(f[1])
		if f[2] == "swap" {
			if !swaps[f[0]] {
				st.Swap = append(st.Swap, Mount{Source: f[0], Type: "swap", Boot: true, Options: f[3]})
			} else if i := slices.IndexFunc(st.Swap, func(m Mount) bool { return m.Source == f[0] }); i >= 0 {
				st.Swap[i].Boot = true
			}
			continue
		}
		m := Mount{Source: unescape(f[0]), Path: p, Type: f[2], Options: f[3], Boot: true}
		if on, ok := mounted[p]; ok {
			m.Mounted, m.Total, m.Used = true, on.Total, on.Used
			if m.Type == "auto" {
				m.Type = on.Type
			}
			delete(mounted, p)
		}
		st.Mounts = append(st.Mounts, m)
	}
	for _, m := range mounted {
		if strings.HasPrefix(m.Source, "/dev/") && !strings.HasPrefix(m.Source, "/dev/loop") || slices.Contains([]string{"nfs", "nfs4", "cifs", "fuse.sshfs", "zfs"}, m.Type) {
			st.Mounts = append(st.Mounts, m)
		}
	}
	slices.SortFunc(st.Mounts, func(a, b Mount) int { return strings.Compare(a.Path, b.Path) })
	var vg, pv, lv struct {
		Report []struct {
			VG []struct {
				Name string `json:"vg_name"`
				Size loose  `json:"vg_size"`
				Free loose  `json:"vg_free"`
			}
			PV []struct {
				Name string `json:"pv_name"`
				VG   string `json:"vg_name"`
			}
			LV []struct {
				Name   string `json:"lv_name"`
				VG     string `json:"vg_name"`
				Path   string `json:"lv_path"`
				Size   loose  `json:"lv_size"`
				Origin string `json:"origin"`
				Attr   string `json:"lv_attr"`
			}
		}
	}
	_ = json.Unmarshal([]byte(s["vgs"]), &vg)
	_ = json.Unmarshal([]byte(s["pvs"]), &pv)
	_ = json.Unmarshal([]byte(s["lvs"]), &lv)
	for _, r := range vg.Report {
		for _, g := range r.VG {
			x := VolumeGroup{Name: g.Name, Size: g.Size.int(), Free: g.Free.int(), Disks: []string{}, Volumes: []LogicalVolume{}}
			for _, r := range pv.Report {
				for _, p := range r.PV {
					if p.VG == g.Name {
						x.Disks = append(x.Disks, p.Name)
					}
				}
			}
			for _, r := range lv.Report {
				for _, v := range r.LV {
					if v.VG == g.Name {
						x.Volumes = append(x.Volumes, LogicalVolume{v.Name, v.Path, v.Size.int(), v.Origin, v.Attr})
					}
				}
			}
			st.Groups = append(st.Groups, x)
		}
	}
	st.Arrays = parseMD(s["md"])
	for k, text := range s {
		d, ok := strings.CutPrefix(k, "smart ")
		if !ok {
			continue
		}
		var j struct {
			Status *struct{ Passed bool } `json:"smart_status"`
			Temp   struct{ Current int }  `json:"temperature"`
			On     struct{ Hours int64 }  `json:"power_on_time"`
			NVMe   struct {
				Used int `json:"percentage_used"`
			} `json:"nvme_smart_health_information_log"`
			ATA struct {
				Table []struct {
					ID  int
					Raw struct{ Value int64 }
				}
			} `json:"ata_smart_attributes"`
		}
		_ = json.Unmarshal([]byte(text), &j)
		x := Smart{Disk: d, Known: j.Status != nil, Passed: j.Status != nil && j.Status.Passed, Celsius: j.Temp.Current, Hours: j.On.Hours, Worn: j.NVMe.Used}
		for _, a := range j.ATA.Table {
			if a.ID == 5 || a.ID == 197 || a.ID == 198 {
				x.Bad += a.Raw.Value
			}
		}
		st.Smart = append(st.Smart, x)
	}
	slices.SortFunc(st.Smart, func(a, b Smart) int { return strings.Compare(a.Disk, b.Disk) })
	return st
}

func parseMD(s string) []Array {
	list := []Array{}
	for _, l := range lines(s) {
		if name, rest, ok := strings.Cut(l, " : "); ok && strings.HasPrefix(name, "md") {
			a := Array{Name: "/dev/" + name, Members: []string{}, Failed: []string{}}
			for i, f := range strings.Fields(rest) {
				dev, _, member := strings.Cut(f, "[")
				switch {
				case i == 0:
					a.State = f
				case member:
					a.Members = append(a.Members, "/dev/"+dev)
					if strings.Contains(f, "(F)") {
						a.Failed = append(a.Failed, "/dev/"+dev)
					}
				case strings.HasPrefix(f, "raid") || f == "linear":
					a.Level = f
				}
			}
			list = append(list, a)
			continue
		}
		if len(list) == 0 {
			continue
		}
		a := &list[len(list)-1]
		if m := regexp.MustCompile(`\[([U_]+)\]`).FindString(l); m != "" {
			a.Health = m
		}
		if strings.Contains(l, "%") {
			a.Sync = strings.TrimSpace(strings.TrimLeft(l, " [=>.]"))
		}
	}
	return list
}

// StorageChange is one change of disks and file systems.
type StorageChange struct {
	Action string `json:"action"`
	// Device, and Devices where it takes several.
	Device  string   `json:"device"`
	Devices []string `json:"devices"`
	Path    string   `json:"path"`
	FS      string   `json:"fs"`
	Label   string   `json:"label"`
	Options string   `json:"options"`
	Name    string   `json:"name"`
	Group   string   `json:"group"`
	Level   string   `json:"level"`
	Size    int64    `json:"sizeMiB"` // 0: all that is free
	User    string   `json:"user"`
	Pass    string   `json:"password"`
	Boot    bool     `json:"boot"`
	// Erase confirms that what is on the device goes.
	Erase bool `json:"erase"`
}

var (
	devRE    = regexp.MustCompile(`^/dev/[A-Za-z0-9][A-Za-z0-9/_.+:-]*$`)
	lvNameRE = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+-]{0,63}$`)
	optRE    = regexp.MustCompile(`^[A-Za-z0-9_=.,:@/%+-]*$`)
	fsTypes  = []string{"ext4", "xfs", "btrfs", "vfat", "swap"}
	// systemPaths are not unmounted from here.
	systemPaths = []string{"/", "/boot", "/boot/efi", "/usr", "/var", "/etc", "/dev", "/proc", "/sys", "/run"}
)

// idleScript refuses a device that anything uses, and one with content unless that may go.
const idleScript = `for t in lsblk wipefs sfdisk; do command -v $t >/dev/null 2>&1 && continue # without them nothing below could tell whether a disk is in use
  ! command -v apk >/dev/null 2>&1 || apk add -q $t >&2; command -v $t >/dev/null 2>&1 || { echo "$t is not installed on this server: nothing was changed." >&2; exit 1; }; done
atboot() { [ -d /run/systemd/system ] || [ ! -e "/etc/init.d/$1" ] || rc-update -q add "$1" "$2" >/dev/null 2>&1; true; } # OpenRC starts these only when told
idle() { [ -b "$1" ] || { echo "$1 is not a disk of this server." >&2; exit 44; }
[ "$(lsblk -dnro PARTTYPE "$1" 2>/dev/null)" != 21686148-6449-6e6f-744e-656564454649 ] || { echo "$1 is the small partition this server starts from (BIOS boot)." >&2; exit 1; }
m=$(lsblk -nro MOUNTPOINT "$1" | grep . | head -3 | tr '\n' ' '); [ -z "$m" ] || { echo "$1 is in use: $m" >&2; exit 1; }
for x in $(lsblk -nro PATH "$1"); do n=$(basename "$(readlink -f "$x")"); [ -z "$(ls /sys/class/block/$n/holders 2>/dev/null)" ] || [ "$2" = holders ] || { echo "$x is part of LVM, RAID or encryption." >&2; exit 1; }
if command -v fuser >/dev/null 2>&1 && fuser -s "$x" 2>/dev/null; then echo "A program has $x open." >&2; exit 1; fi; case "$(blkid -p -s TYPE -o value "$x" 2>/dev/null)" in LVM2_member) [ -z "$(pvs --noheadings -o vg_name "$x" 2>/dev/null | tr -d ' ')" ] || { echo "$x belongs to an LVM volume group." >&2; exit 1; } ;; linux_raid_member) echo "$x belongs to a RAID." >&2; exit 1 ;; zfs_member) echo "$x belongs to a ZFS pool." >&2; exit 1 ;; ceph_bluestore) echo "$x belongs to Ceph." >&2; exit 1 ;; esac
if [ -d /etc/libvirt ]; then for l in "$x" $(udevadm info -q symlink -r "$x" 2>/dev/null); do ! grep -rqsF -e "'$l'" -e ">$l<" /etc/libvirt/qemu /etc/libvirt/storage || { echo "A virtual machine or a storage pool of this host uses $x." >&2; exit 1; }; done; fi; done; }
empty() { [ "$2" = yes ] && return; e=$(lsblk -nro PATH,FSTYPE "$1" | awk '$2!=""{print $1 " (" $2 ")"}' | head -4 | tr '\n' ' '); [ -n "$e" ] || [ "$(lsblk -nro PATH "$1" | wc -l)" -le 1 ] || e="partitions"; [ -z "$e" ] || { echo "There is something on $1: $e" >&2; exit 45; }; }
settle() { if command -v udevadm >/dev/null 2>&1; then udevadm settle -t 10; partprobe "$1" 2>/dev/null; return 0; fi
  # Without udev (Alpine) sfdisk has told the kernel; reading the table again would take the devices away for a moment.
  sleep 1; for i in 1 2 3 4 5 6 7 8 9; do ok=1; for p in /sys/class/block/"$(basename "$1")"/*/partition; do [ ! -e "$p" ] || [ -b "/dev/$(basename "$(dirname "$p")")" ] || ok=; done; [ -z "$ok" ] || return 0; sleep 1; done; }
fstab() { command -v findmnt >/dev/null 2>&1 || return 0; why=$(findmnt --verify --tab-file "$1" 2>&1) || { echo "$why" | tail -4 >&2; return 1; }; }
keep() { v=` + versionsDir + `/etc/fstab; umask 077; mkdir -p "$v"; cp -p /etc/fstab "$v/$(date +%Y%m%dT%H%M%S)"; umask 022; }
`

// ChangeStorage does it. Nothing that is mounted, open or part of something else is touched,
// and what holds data only with Erase.
func ChangeStorage(ctx context.Context, h Host, c StorageChange) error {
	devs := c.Devices
	if c.Device != "" {
		devs = append([]string{c.Device}, devs...)
	}
	network := c.Action == "mount" && (c.FS == "nfs" || c.FS == "nfs4" || c.FS == "cifs")
	for _, d := range devs {
		if !network && !devRE.MatchString(d) && !(c.Action == "swapoff" && plainRE.MatchString(d)) || strings.Contains(d, "..") {
			return invalidf("%q is not a device", d)
		}
	}
	if c.Path != "" {
		if err := checkPath(c.Path); err != nil {
			return err
		}
		if strings.ContainsAny(c.Path, "\n\t\\") {
			return invalidf("this path cannot be used here")
		}
	}
	if !optRE.MatchString(c.Options) {
		return invalidf("the options are words with commas, like noatime,nofail")
	}
	if c.Label != "" && !regexp.MustCompile(`^[A-Za-z0-9_.-]{1,12}$`).MatchString(c.Label) {
		return invalidf("a label has up to 12 letters, digits and dashes")
	}
	if c.Size < 0 || c.Size > 1<<40 {
		return invalidf("that is not a size")
	}
	for _, n := range []string{c.Name, c.Group} {
		if n != "" && !strings.HasPrefix(c.Action, "iscsi") && !lvNameRE.MatchString(n) {
			return invalidf("%q is not a name for this", n)
		}
	}
	need := func(ok bool, what string) error {
		if !ok {
			return invalidf("%s", what)
		}
		return nil
	}
	erase, size := map[bool]string{true: "yes"}[c.Erase], strconv.FormatInt(c.Size, 10)
	var script string
	var args []string
	var err error
	switch c.Action {
	case "format":
		if err = need(c.Device != "" && slices.Contains(fsTypes, c.FS), "choose a device and a file system"); err != nil {
			return err
		}
		args = []string{c.Device, erase, c.FS, c.Label}
		script = `idle "$1"; empty "$1" "$2"; command -v "mk$( [ "$3" = swap ] && echo swap || echo "fs.$3")" >/dev/null || { echo "The tools for $3 are not installed on this server." >&2; exit 1; }
wipefs -aq "$1" && case $3 in swap) mkswap ${4:+-L "$4"} "$1" ;; ext4) mkfs.ext4 -q -F ${4:+-L "$4"} "$1" ;; vfat) mkfs.vfat ${4:+-n "$4"} "$1" ;; *) mkfs.$3 -f -q ${4:+-L "$4"} "$1" ;; esac >/dev/null; r=$?; settle "$1"; exit $r`
	case "table":
		args, script = []string{c.Device, erase}, `idle "$1"; empty "$1" "$2"; [ "$(lsblk -dnro TYPE "$1")" = disk ] || { echo "$1 is not a whole disk." >&2; exit 1; }; wipefs -aq "$1" && echo 'label: gpt' | sfdisk -q "$1"; r=$?; settle "$1"; exit $r`
	case "partition":
		args = []string{c.Device, size}
		script = `[ -b "$1" ] || { echo "$1 is not a disk of this server." >&2; exit 44; }; [ "$(lsblk -dnro TYPE "$1")" = disk ] || { echo "$1 is not a whole disk." >&2; exit 1; }
[ -n "$(lsblk -dnro PTTYPE "$1")" ] || { idle "$1"; empty "$1" ""; echo 'label: gpt' | sfdisk -q "$1" || exit 1; }
s=,; [ "$2" = 0 ] || s="size=${2}MiB"; echo "$s" | sfdisk -q --append --no-reread --force "$1"; r=$?; settle "$1"; exit $r`
	case "unpartition":
		args, script = []string{c.Device, erase}, `idle "$1"; empty "$1" "$2"; [ "$(lsblk -dnro TYPE "$1")" = part ] || { echo "$1 is not a partition." >&2; exit 1; }
n=$(cat "/sys/class/block/$(basename "$1")/partition"); d=/dev/$(lsblk -dnro PKNAME "$1"); wipefs -aq "$1"; sfdisk -q --no-reread --force --delete "$d" "$n"; r=$?; settle "$d"; exit $r`
	case "grow": // the partition and the file system take the room behind them
		args = []string{c.Device}
		script = `[ -b "$1" ] || { echo "$1 is not a disk of this server." >&2; exit 44; }
if [ "$(lsblk -dnro TYPE "$1")" = part ]; then n=$(cat "/sys/class/block/$(basename "$1")/partition"); d=/dev/$(lsblk -dnro PKNAME "$1"); echo ',+' | sfdisk -q --no-reread --force -N "$n" "$d" || exit 1; partx -u "$d" 2>/dev/null || partprobe "$d" 2>/dev/null; settle "$d"; fi
m=$(lsblk -dnro MOUNTPOINT "$1"); case $(lsblk -dnro FSTYPE "$1") in ext*) resize2fs "$1" ;; xfs) [ -n "$m" ] || { echo "XFS grows only while it is mounted." >&2; exit 1; }; xfs_growfs "$m" ;; btrfs) [ -n "$m" ] || { echo "Btrfs grows only while it is mounted." >&2; exit 1; }; btrfs filesystem resize max "$m" ;; LVM2_member) pvresize "$1" ;; *) true ;; esac >/dev/null`
	case "mount":
		if err = need(c.Device != "" && c.Path != "" && !slices.Contains(systemPaths, strings.TrimRight(c.Path, "/")+map[bool]string{true: "/"}[c.Path == "/"]), "choose what to mount and a folder that is not the system's own"); err != nil {
			return err
		}
		if network {
			if !regexp.MustCompile(`^(//[A-Za-z0-9._-]+/[^\s'"\\,]+|\[?[A-Za-z0-9._:-]+\]?:/[^\s'"\\,]*)$`).MatchString(c.Device) || strings.HasPrefix(c.Device, "//") != (c.FS == "cifs") {
				return invalidf("a share looks like server:/folder (NFS) or //server/share (Samba)")
			}
			if strings.ContainsAny(c.User+c.Pass, "\r\n") {
				return invalidf("the user name and the password are one line each")
			}
		} else if c.FS != "" && !regexp.MustCompile(`^[a-z0-9]{2,12}$`).MatchString(c.FS) {
			return invalidf("%q is not a file system", c.FS)
		}
		args = []string{c.Device, c.Path, c.FS, c.Options, map[bool]string{true: "yes"}[c.Boot], map[bool]string{true: "yes"}[c.User != ""]}
		script = `src=$1; dir=$2; fs=$3; o=$4
mountpoint -q -- "$dir" 2>/dev/null && { echo "Something is mounted on $dir already." >&2; exit 1; }
[ ! -d "$dir" ] || [ -z "$(ls -A -- "$dir")" ] || { echo "$dir is not empty: its files would be hidden." >&2; exit 1; }
esc=$(printf %s "$dir" | sed 's/ /\\040/g'); P=$esc awk '$1!~/^#/&&$2==ENVIRON["P"]{f=1} END{exit !f}' /etc/fstab && { echo "$dir is in /etc/fstab already." >&2; exit 1; }
case $fs in nfs|nfs4) command -v mount.nfs >/dev/null || { echo "The NFS client (nfs-common or nfs-utils) is not installed on this server." >&2; exit 1; }; o="${o:+$o,}_netdev,nofail" ;;
cifs) command -v mount.cifs >/dev/null || { echo "cifs-utils is not installed on this server." >&2; exit 1; }; o="${o:+$o,}_netdev,nofail"
  if [ -n "$6" ]; then umask 077; mkdir -p /etc/virtomir; cr=/etc/virtomir/cifs-$(printf %s "$dir" | tr -c 'A-Za-z0-9' _); cat >"$cr"; umask 022; o="$o,credentials=$cr"; else o="$o,guest"; fi ;;
*) [ -b "$src" ] || { echo "$src is not a disk of this server." >&2; exit 44; }; fs=${fs:-$(blkid -s TYPE -o value "$src")}; [ -n "$fs" ] || { echo "$src has no file system yet: format it first." >&2; exit 1; }; u=$(blkid -s UUID -o value "$src"); [ -z "$u" ] || src=UUID=$u; o="${o:+$o,}nofail" ;; esac
m=$(printf %s "$o" | sed 's/,*nofail//;s/^,//'); mkdir -p -- "$dir" && why=$(mount -t "$fs" -o "${m:-defaults}" -- "$src" "$dir" 2>&1) || { echo "$why" >&2; rm -f ${cr:+"$cr"}; rmdir -- "$dir" 2>/dev/null; exit 1; }
[ "$5" = yes ] || exit 0; keep; t=$(mktemp); cat /etc/fstab >"$t"; [ -z "$(tail -c1 "$t")" ] || echo >>"$t"; printf '%s %s %s %s 0 %s\n' "$(printf %s "$src" | sed 's/ /\\040/g')" "$esc" "$fs" "${o:-defaults}" "$( [ "$fs" = ext4 ] && echo 2 || echo 0)" >>"$t"
fstab "$t" && cat "$t" >/etc/fstab; r=$?; rm -f "$t"; case $fs in nfs*|cifs) atboot netmount default ;; esac; systemctl daemon-reload 2>/dev/null; exit $r`
	case "unmount":
		if err = need(c.Path != "" && !slices.Contains(systemPaths, strings.TrimRight(c.Path, "/")) && c.Path != "/", "the system needs this one"); err != nil {
			return err
		}
		args = []string{c.Path, map[bool]string{true: "yes"}[!c.Boot]}
		script = `if mountpoint -q -- "$1"; then why=$(umount -- "$1" 2>&1) || { echo "$why" >&2; command -v fuser >/dev/null && fuser -vm "$1" 2>&1 | tail -4 >&2; exit 1; }; fi
[ "$2" = yes ] || exit 0; keep; t=$(mktemp); esc=$(printf %s "$1" | sed 's/ /\\040/g'); P=$esc awk '$1~/^#/||$2!=ENVIRON["P"]' /etc/fstab >"$t" && cat "$t" >/etc/fstab; rm -f "$t"; systemctl daemon-reload 2>/dev/null; true`
	case "swapfile":
		if err = need(plainRE.MatchString(c.Path) && c.Size >= 64, "a swap file has a path and at least 64 MiB"); err != nil {
			return err
		}
		args = []string{c.Path, size}
		script = `[ ! -e "$1" ] || { echo "$1 is already there." >&2; exit 1; }; d=$(dirname "$1"); [ "$(df -Pk "$d" | awk 'NR==2{print int($4/1024)}')" -gt $(($2 + 512)) ] || { echo "There is not enough free space in $d." >&2; exit 1; }
umask 077; if [ "$(stat -f -c %T "$d")" = btrfs ]; then btrfs filesystem mkswapfile -s "${2}m" "$1" >/dev/null || exit 1; else dd if=/dev/zero of="$1" bs=1M count="$2" status=none && mkswap "$1" >/dev/null || { rm -f "$1"; exit 1; }; fi
swapon "$1" || { rm -f "$1"; exit 1; }; keep; echo "$1 none swap sw 0 0" >>/etc/fstab`
	case "swapon":
		args, script = []string{c.Device}, `[ "$(blkid -s TYPE -o value "$1")" = swap ] || { echo "$1 is not formatted as swap." >&2; exit 1; }; swapon "$1" || exit 1; keep; echo "UUID=$(blkid -s UUID -o value "$1") none swap sw 0 0" >>/etc/fstab`
	case "swapoff":
		args, script = []string{c.Device}, `free=$(awk '/^MemAvailable/{print $2}' /proc/meminfo); used=$(awk -v d="$1" '$1==d{print $4}' /proc/swaps); [ "${used:-0}" -lt "$free" ] || { echo "What is in this swap does not fit into memory." >&2; exit 1; }
! grep -q "^$1 " /proc/swaps || swapoff "$1" || exit 1; keep; u=$(blkid -s UUID -o value "$1" 2>/dev/null); t=$(mktemp); awk -v d="$1" -v u="UUID=$u" '!($3=="swap"&&($1==d||$1==u))' /etc/fstab >"$t" && cat "$t" >/etc/fstab; rm -f "$t"; [ ! -f "$1" ] || rm -f -- "$1"`
	case "vgcreate", "vgextend":
		if err = need(c.Group != "" && len(devs) > 0, "name the volume group and choose its disks"); err != nil {
			return err
		}
		args = append([]string{c.Action, c.Group, erase}, devs...)
		script = `a=$1; g=$2; e=$3; shift 3; for d; do idle "$d"; empty "$d" "$e"; done; for d; do wipefs -aq "$d" && pvcreate -qq -y "$d" || exit 1; done; $a -qq "$g" "$@" && atboot lvm boot`
	case "vgremove":
		args, script = []string{c.Group}, `[ -z "$(lvs --noheadings "$1" 2>/dev/null)" ] || { echo "$1 still has volumes." >&2; exit 1; }; p=$(pvs --noheadings -o pv_name -S vg_name="$1"); vgremove -qq "$1" && pvremove -qq $p`
	case "lvcreate":
		if err = need(c.Group != "" && c.Name != "", "name the volume"); err != nil {
			return err
		}
		args = []string{c.Group, c.Name, size, c.FS}
		if c.FS != "" && !slices.Contains(fsTypes, c.FS) {
			return invalidf("%q is not a file system", c.FS)
		}
		script = `if [ "$3" = 0 ]; then s="-l 100%FREE"; else s="-L ${3}m"; fi; lvcreate -qq -y -Wy $s -n "$2" "$1" >/dev/null || exit 1; [ -z "$4" ] || case $4 in swap) mkswap "/dev/$1/$2" ;; ext4) mkfs.ext4 -q "/dev/$1/$2" ;; *) "mkfs.$4" "/dev/$1/$2" ;; esac >/dev/null`
	case "lvgrow":
		args, script = []string{c.Device, size}, `[ -b "$1" ] || exit 44; if [ "$2" = 0 ]; then s="-l +100%FREE"; else s="-L +${2}m"; fi; lvextend -qq -r $s "$1" >/dev/null`
	case "lvsnapshot":
		args, script = []string{c.Device, c.Name, size}, `[ -b "$1" ] || exit 44; lvcreate -qq -s -n "$2" -L "${3}m" "$1" >/dev/null`
	case "lvrevert":
		args, script = []string{c.Device}, `[ -b "$1" ] || exit 44; lvconvert -qq -y --merge "$1" >&2`
	case "lvremove":
		if err = need(c.Erase, "confirm that the data on the volume goes"); err != nil {
			return err
		}
		args, script = []string{c.Device}, `idle "$1" holders; lvremove -qq -f "$1"`
	case "mdcreate":
		least := map[string]int{"raid0": 2, "raid1": 2, "raid5": 3, "raid6": 4, "raid10": 4}[c.Level]
		if err = need(least > 0 && len(devs) >= least, "a RAID has a level (raid0, 1, 5, 6, 10) and enough disks for it"); err != nil {
			return err
		}
		args = append([]string{c.Level, erase}, devs...)
		script = `l=$1; e=$2; shift 2; command -v mdadm >/dev/null || { echo "mdadm is not installed on this server." >&2; exit 1; }; for d; do idle "$d"; empty "$d" "$e"; done; for d; do wipefs -aq "$d"; done
n=0; while [ -e /dev/md$n ]; do n=$((n+1)); done; mdadm --create /dev/md$n --run --level="$l" --metadata=1.2 --raid-devices=$# "$@" >&2 || exit 1
f=/etc/mdadm.conf; [ ! -d /etc/mdadm ] || f=/etc/mdadm/mdadm.conf; mdadm --detail --brief /dev/md$n >>$f; if command -v update-initramfs >/dev/null; then update-initramfs -u >/dev/null 2>&1; elif command -v dracut >/dev/null; then dracut -f >/dev/null 2>&1; fi; atboot mdadm-raid boot`
	case "mdadd", "mdremove":
		if err = need(len(devs) == 2, "choose the RAID and the disk"); err != nil {
			return err
		}
		args = append([]string{erase}, devs...)
		script = map[string]string{"mdadd": `idle "$3"; empty "$3" "$1"; wipefs -aq "$3"; mdadm "$2" --add "$3" >&2`,
			"mdremove": `mdadm "$2" --fail "$3" >&2; mdadm "$2" --remove "$3" >&2 && wipefs -aq "$3"`}[c.Action]
	case "mdstop":
		if err = need(c.Erase, "confirm that the data on the RAID goes"); err != nil {
			return err
		}
		args, script = []string{c.Device}, `idle "$1"; m=$(mdadm --detail "$1" | awk '$NF~/^\/dev\//&&NR>1{print $NF}' | grep -vx "$1"); u=$(mdadm --detail --brief "$1" | sed 's/.*UUID=//'); mdadm --stop "$1" >&2 || exit 1; sleep 1; for d in $m; do i=0; until mdadm --zero-superblock "$d" 2>/dev/null || [ $i -ge 5 ]; do i=$((i+1)); sleep 1; done; wipefs -aq "$d"; settle "$d"; done; for f in /etc/mdadm.conf /etc/mdadm/mdadm.conf; do [ ! -f $f ] || sed -i "/$u/d" $f; done`
	case "scrub":
		args, script = []string{c.Device}, `echo check >"/sys/block/$(basename "$1")/md/sync_action"`
	case "iscsi":
		if err = need(regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]+$`).MatchString(c.Name+c.Group) && c.Name != "", "give the address of the iSCSI server"); err != nil {
			return err
		}
		args = []string{c.Name}
		script = `command -v iscsiadm >/dev/null || { echo "The iSCSI initiator (open-iscsi or iscsi-initiator-utils) is not installed on this server." >&2; exit 1; }; systemctl start iscsid 2>/dev/null; iscsiadm -m discovery -t sendtargets -p "$1" >&2 && iscsiadm -m node -p "$1" --login >&2 && iscsiadm -m node -p "$1" --op update -n node.startup -v automatic`
	case "iscsi-logout":
		if err = need(regexp.MustCompile(`^(iqn|eui|naa)\.[A-Za-z0-9.:_-]+$`).MatchString(c.Name), "choose the iSCSI target"); err != nil {
			return err
		}
		args, script = []string{c.Name}, `iscsiadm -m node -T "$1" --logout >&2 && iscsiadm -m node -T "$1" -o delete`
	case "smarttest":
		args, script = []string{c.Device}, `command -v smartctl >/dev/null || { echo "smartmontools is not installed on this server." >&2; exit 1; }; smartctl -t short "$1" >/dev/null; r=$?; [ $((r & 7)) = 0 ] || { echo "The disk does not take a self-test." >&2; exit 1; }`
	default:
		return invalidf("disks do not know %q", c.Action)
	}
	if script == "" || len(args) == 0 || args[0] == "" && c.Action != "mdadd" && c.Action != "mdremove" {
		return invalidf("choose what this is about")
	}
	var in []byte
	if network && c.User != "" {
		in = []byte("username=" + c.User + "\npassword=" + c.Pass + "\n")
	}
	if strings.HasPrefix(c.Action, "vg") || strings.HasPrefix(c.Action, "lv") {
		script = `command -v lvm >/dev/null || { echo "LVM is not installed on this server: install the package lvm2 first." >&2; exit 1; }
` + script
	}
	_, err = run(ctx, h, in, idleScript+script, args...)
	return err
}

// Quota is a user's limit on a file system.
type Quota struct {
	User string `json:"user"`
	Path string `json:"path"`
	Used int64  `json:"usedMiB"`
	Soft int64  `json:"softMiB"`
	Hard int64  `json:"hardMiB"`
}

// Quotas lists the limits of every file system that has them on.
func Quotas(ctx context.Context, h Host) ([]Quota, error) {
	out, err := sh(ctx, h, `command -v repquota >/dev/null 2>&1 || { echo "The package quota is not installed on this server." >&2; exit 44; }
awk '$4~/(usrquota|uquota|usrjquota|,quota)/{print $2}' /proc/self/mounts | while IFS= read -r m; do echo "@@$m"; repquota -u "$m" 2>/dev/null | awk 'f{print} /^-+$/{f=1}'; done; true`)
	if err != nil {
		return nil, err
	}
	l := []Quota{}
	for m, t := range sections(out) {
		for _, x := range lines(t) {
			f := strings.Fields(x)
			if m == "" || len(f) < 5 {
				continue
			}
			n := func(i int) int64 { v, _ := strconv.ParseInt(strings.TrimSuffix(f[i], "*"), 10, 64); return v >> 10 }
			l = append(l, Quota{User: f[0], Path: m, Used: n(2), Soft: n(3), Hard: n(4)})
		}
	}
	slices.SortFunc(l, func(a, b Quota) int { return strings.Compare(a.Path+a.User, b.Path+b.User) })
	return l, nil
}

// SetQuota limits a user on a file system; on one without quotas it says how to turn them on.
func SetQuota(ctx context.Context, h Host, q Quota) error {
	if err := checkPath(q.Path); err != nil {
		return err
	}
	if !userRE.MatchString(q.User) || q.Soft < 0 || q.Hard < 0 || q.Hard > 0 && q.Soft > q.Hard {
		return invalidf("a limit has a user, and a warning at or below the limit")
	}
	_, err := sh(ctx, h, `command -v setquota >/dev/null 2>&1 || { echo "The package quota is not installed on this server." >&2; exit 1; }
awk -v p="$2" '$2==p&&$4~/quota/{f=1} END{exit !f}' /proc/self/mounts || { echo "Quotas are off on $2: add usrquota to its options in /etc/fstab and mount it again." >&2; exit 1; }
setquota -u "$1" "$3" "$4" 0 0 "$2"`, q.User, q.Path, strconv.FormatInt(q.Soft<<10, 10), strconv.FormatInt(q.Hard<<10, 10))
	return err
}
