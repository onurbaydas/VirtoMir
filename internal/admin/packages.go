package admin

import (
	"context"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Package is a package of the distribution.
type Package struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	New       string `json:"newVersion,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Size      int64  `json:"sizeBytes,omitempty"`
	Security  bool   `json:"security,omitempty"`
	Installed bool   `json:"installed"`
}

// Updates is what waits to be installed.
type Updates struct {
	Manager  string    `json:"manager"`
	Checked  time.Time `json:"checked,omitzero"`
	Packages []Package `json:"packages"`
	Reboot   bool      `json:"rebootRequired"`
	// Automatic: off, security or all; empty where it cannot be set from here.
	Automatic string `json:"automatic"`
}

var pkgRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._:~@-]{0,199}$`)

func checkPackages(names []string) error {
	if len(names) == 0 || len(names) > 200 {
		return invalidf("name the packages")
	}
	for _, n := range names {
		if !pkgRE.MatchString(n) {
			return invalidf("%q is not a package name", n)
		}
	}
	return nil
}

const noPM = `p=$(pm); [ -n "$p" ] || { echo "VirtoMir does not know this distribution's packages." >&2; exit 1; }
export DEBIAN_FRONTEND=noninteractive ZYPP_LOCK_TIMEOUT=120
`

// Installed lists the packages that are installed, or finds others by name and description.
func Installed(ctx context.Context, h Host) ([]Package, error) {
	out, err := sh(ctx, h, pmScript+noPM+`case $p in
apt-get) dpkg-query -W -f '${db:Status-Abbrev}\t${Package}\t${Version}\t${Installed-Size}\t${binary:Summary}\n' | grep ^ii | cut -f2- ;;
dnf|yum|zypper) rpm -qa --qf '%{NAME}\t%{EPOCHNUM}:%{VERSION}-%{RELEASE}\t%{SIZE}B\t%{SUMMARY}\n' | sed 's/\t0:/\t/' ;;
pacman) pacman -Qi | awk -F' : ' '/^Name/{n=$2}/^Version/{v=$2}/^Description/{d=$2}/^Installed Size/{print n"\t"v"\t"$2"\t"d}' ;;
apk) apk info -v 2>/dev/null | sed -E 's/^(.*)-([^-]+-r[0-9]+)$/\1\t\2\t\t/' ;;
esac`)
	if err != nil {
		return nil, err
	}
	list := []Package{}
	for _, l := range lines(string(out)) {
		f := append(strings.SplitN(l, "\t", 4), "", "", "")
		list = append(list, Package{Name: f[0], Version: f[1], Size: pkgSize(f[2]), Summary: f[3], Installed: true})
	}
	slices.SortFunc(list, func(a, b Package) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// pkgSize: dpkg counts KiB, rpm bytes (marked B), pacman writes "1.20 MiB".
func pkgSize(s string) int64 {
	s = strings.TrimSpace(s)
	if b, ok := strings.CutSuffix(s, "B"); ok && !strings.Contains(s, " ") {
		n, _ := strconv.ParseInt(b, 10, 64)
		return n
	}
	num, unit, _ := strings.Cut(s, " ")
	n, _ := strconv.ParseFloat(num, 64)
	return int64(n * map[string]float64{"": 1 << 10, "B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30}[unit])
}

// Search finds packages in the repositories.
func Search(ctx context.Context, h Host, q string) ([]Package, error) {
	q = strings.TrimSpace(q)
	if len(q) < 2 || len(q) > 100 || strings.HasPrefix(q, "-") || strings.ContainsAny(q, "\n\r") {
		return nil, invalidf("search for at least two letters")
	}
	out, err := sh(ctx, h, pmScript+noPM+`case $p in
apt-get) apt-cache search -- "$1" | sed 's/ - /\t/' ;;
dnf|yum) $p -q search "$1" 2>/dev/null | sed -nE 's/^ ?([^ =:]+)\.[^. :]+( : |\t+ ?)(.*)$/\1\t\3/p' ;;
zypper) zypper --non-interactive --no-refresh search -- "$1" | awk -F'|' 'NR>2 && NF>3{gsub(/^ +| +$/,"",$2);gsub(/^ +| +$/,"",$3); if($2!="Name") print $2"\t"$3}' ;;
pacman) pacman -Ss -- "$1" | awk '/^[^ ]/{split($1,a,"/");n=a[2];next}{sub(/^ +/,"");print n"\t"$0}' ;;
apk) apk search -v -- "$1" | sed -E 's/^(.*)-[^-]+-r[0-9]+ - /\1\t/' ;;
esac | sort -u | head -5000
echo @@have
case $p in apt-get) dpkg-query -W -f '${db:Status-Abbrev} ${Package}\n' | sed -n 's/^ii *//p' ;; dnf|yum|zypper) rpm -qa --qf '%{NAME}\n' ;; pacman) pacman -Qq ;; apk) apk info ;; esac`, q)
	if err != nil {
		return nil, err
	}
	s := sections(out)
	have := map[string]bool{}
	for _, l := range lines(s["have"]) {
		have[strings.TrimSpace(l)] = true
	}
	list := []Package{}
	for _, l := range lines(s[""]) {
		n, d, _ := strings.Cut(l, "\t")
		if n = strings.TrimSpace(n); pkgRE.MatchString(n) {
			list = append(list, Package{Name: n, Summary: strings.TrimSpace(d), Installed: have[n]})
		}
	}
	low := strings.ToLower(q)
	rank := func(p Package) int {
		switch n := strings.ToLower(p.Name); {
		case n == low:
			return 0
		case strings.HasPrefix(n, low):
			return 1
		case strings.Contains(n, low):
			return 2
		}
		return 3
	}
	slices.SortStableFunc(list, func(a, b Package) int { return rank(a) - rank(b) })
	return list[:min(len(list), 300)], nil
}

// Waiting lists the updates; refresh asks the repositories first.
func Waiting(ctx context.Context, h Host, refresh bool) (Updates, error) {
	if w, ok := h.(Windows); ok {
		return w.waiting(ctx)
	}
	out, err := sh(ctx, h, pmScript+noPM+`echo @@pm; echo $p
if [ "$1" = true ]; then case $p in
apt-get) apt-get -q update >/dev/null || exit 1 ;;
dnf|yum) $p -q makecache >/dev/null || exit 1 ;;
zypper) zypper --non-interactive refresh >/dev/null || exit 1 ;;
apk) apk update >/dev/null || exit 1 ;;
esac; fi
echo @@list; case $p in
apt-get) apt-get -s -o Debug::NoLocking=true dist-upgrade | sed -n 's/^Inst //p' ;;
dnf|yum) $p -q check-update 2>/dev/null || [ $? = 100 ] ;;
zypper) zypper --non-interactive --no-refresh list-updates ;;
pacman) if command -v checkupdates >/dev/null 2>&1; then checkupdates 2>/dev/null; else # checkupdates is not installed; the server's own lists stay as they are, or single packages could no longer be installed
  t=$(mktemp -d); chmod 755 "$t"; ln -s /var/lib/pacman/local "$t/local"; pacman -Sy --dbpath "$t" --logfile /dev/null >/dev/null 2>&1; pacman -Qu --dbpath "$t" 2>/dev/null; rm -rf "$t"; fi ;;
apk) apk version -l '<' ;;
esac
echo @@security; case $p in dnf|yum) $p -q updateinfo list --security 2>/dev/null || $p -q updateinfo list security 2>/dev/null ;; zypper) zypper --non-interactive --no-refresh list-patches --category security 2>/dev/null ;; esac
echo @@at; stat -c %Y /var/lib/apt/periodic/update-success-stamp /var/lib/apt/lists/partial /var/cache/libdnf5 /var/cache/dnf /var/cache/zypp/solv /var/lib/pacman/sync /var/cache/apk 2>/dev/null | sort -rn | head -1
echo @@reboot; [ ! -f /run/reboot-required ] || echo yes
echo @@auto; case $p in
apt-get) if ! command -v unattended-upgrade >/dev/null 2>&1; then echo off; else apt-config dump 2>/dev/null | grep -q '^APT::Periodic::Unattended-Upgrade "[1-9]' && { [ -f /etc/apt/apt.conf.d/52virtomir-all ] && echo all || echo security; } || echo off; fi ;;
dnf) if systemctl is-enabled dnf-automatic.timer dnf5-automatic.timer dnf-automatic-install.timer 2>/dev/null | grep -q '^enabled'; then grep -qsE '^ *upgrade_type *= *security' /etc/dnf/automatic.conf && echo security || echo all; else echo off; fi ;;
esac; true`, strconv.FormatBool(refresh))
	if err != nil {
		return Updates{}, err
	}
	return parseUpdates(out), nil
}

var aptInst = regexp.MustCompile(`^(\S+) (?:\[(\S+)\] )?\((\S+) (.*?)(?: \[[^\]]*\])?\)`)

func parseUpdates(out []byte) Updates {
	s := sections(out)
	u := Updates{Manager: strings.TrimSpace(s["pm"]), Reboot: strings.TrimSpace(s["reboot"]) != "", Automatic: strings.TrimSpace(s["auto"]), Packages: []Package{}}
	if at, err := strconv.ParseInt(strings.TrimSpace(s["at"]), 10, 64); err == nil {
		u.Checked = time.Unix(at, 0).UTC()
	}
	for _, l := range lines(s["list"]) {
		f := strings.Fields(l)
		p := Package{Installed: true}
		switch u.Manager {
		case "apt-get":
			m := aptInst.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			p.Name, p.Version, p.New, p.Security = m[1], m[2], m[3], strings.Contains(strings.ToLower(m[4]), "security")
			p.Installed = m[2] != ""
		case "dnf", "yum":
			if strings.HasPrefix(strings.ToLower(l), "obsoleting") {
				return u
			}
			if len(f) != 3 || !strings.Contains(f[0], ".") {
				continue
			}
			p.Name, p.New = f[0][:strings.LastIndex(f[0], ".")], strings.TrimPrefix(f[1], "0:")
			p.Security = strings.Contains(s["security"], " "+p.Name+"-"+p.New+".") || strings.Contains(s["security"], "\t"+p.Name+"-"+p.New+".")
		case "zypper":
			c := strings.Split(l, "|")
			if len(c) < 6 || strings.TrimSpace(c[2]) == "Name" {
				continue
			}
			p.Name, p.Version, p.New = strings.TrimSpace(c[2]), strings.TrimSpace(c[3]), strings.TrimSpace(c[4])
		case "pacman":
			if len(f) < 4 {
				continue
			}
			p.Name, p.Version, p.New = f[0], f[1], f[3]
		case "apk":
			if len(f) < 3 || f[1] != "<" {
				continue
			}
			// name-1.2-r3: the version is what follows the last dash but one.
			if i := strings.LastIndex(f[0], "-"); i > 0 {
				if j := strings.LastIndex(f[0][:i], "-"); j > 0 {
					p.Name, p.Version, p.New = f[0][:j], f[0][j+1:], f[2]
				}
			}
		}
		if p.Name != "" {
			u.Packages = append(u.Packages, p)
		}
	}
	return u
}

// PackageJob installs, removes or updates; what is written to w is its progress.
//
//	install, remove, purge: names · upgrade: names, or everything · security: security updates
func PackageJob(ctx context.Context, h Host, action string, names []string, w io.Writer) error {
	if x, ok := h.(Windows); ok {
		return x.packageJob(ctx, action, names, w)
	}
	switch action {
	case "install", "remove", "purge":
		if err := checkPackages(names); err != nil {
			return err
		}
	case "upgrade":
		if len(names) > 0 {
			if err := checkPackages(names); err != nil {
				return err
			}
		}
	case "security", "autoremove", "clean":
		names = nil
	default:
		return invalidf("packages know install, remove, purge, upgrade, security, autoremove and clean, not %q", action)
	}
	if action == "remove" || action == "purge" {
		for _, n := range names {
			if slices.Contains([]string{"qemu-guest-agent", "openssh-server", "virtomir", "systemd", "libc6", "glibc", "bash", "dash", "sudo", "dpkg", "rpm", "apt", "dnf"}, n) {
				return refusedf("%s keeps this server reachable or running; it is not removed from here", n)
			}
		}
	}
	// It runs in a unit of its own: an update of sshd, the agent or VirtoMir itself would else
	// end the update half way.
	script := pmScript + noPM + `a=$1; shift
o="-o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -o DPkg::Lock::Timeout=120"
case $p:$a in
apt-get:install) set -- apt-get -q -y $o install -- "$@" ;;
apt-get:remove) set -- apt-get -q -y $o remove -- "$@" ;;
apt-get:purge) set -- apt-get -q -y $o purge -- "$@" ;;
apt-get:upgrade) if [ $# = 0 ]; then set -- apt-get -q -y $o --with-new-pkgs upgrade; else set -- apt-get -q -y $o install --only-upgrade -- "$@"; fi ;;
apt-get:security) l=$(apt-get -s -o Debug::NoLocking=true dist-upgrade | sed -n 's/^Inst \([^ ]*\) \[.*[Ss]ecurity.*/\1/p'); [ -n "$l" ] || { echo "No security updates are waiting."; exit 0; }; set -- apt-get -q -y $o install --only-upgrade -- $l ;;
apt-get:autoremove) set -- apt-get -q -y $o autoremove ;;
apt-get:clean) set -- apt-get clean ;;
dnf:install|yum:install) set -- $p -y install "$@" ;;
dnf:remove|yum:remove|dnf:purge|yum:purge) set -- $p -y remove "$@" ;;
dnf:upgrade|yum:upgrade) set -- $p -y upgrade "$@" ;;
dnf:security|yum:security) set -- $p -y upgrade --security ;;
dnf:autoremove|yum:autoremove) set -- $p -y autoremove ;;
dnf:clean|yum:clean) set -- $p clean packages ;;
zypper:install) set -- zypper --non-interactive install --auto-agree-with-licenses -- "$@" ;;
zypper:remove|zypper:purge) set -- zypper --non-interactive remove -- "$@" ;;
zypper:upgrade) if [ $# = 0 ]; then set -- zypper --non-interactive update; else set -- zypper --non-interactive update -- "$@"; fi ;;
zypper:security) set -- zypper --non-interactive patch --category security ;;
zypper:clean) set -- zypper clean ;;
pacman:install) set -- /bin/sh -c 'pacman -S --noconfirm --needed -- "$@" || { echo "Arch keeps only the newest version of a package: if one was not found, install the waiting updates first."; exit 1; }' sh "$@" ;;
pacman:remove) set -- pacman -R --noconfirm -- "$@" ;;
pacman:purge) set -- pacman -Rns --noconfirm -- "$@" ;;
pacman:upgrade) [ $# = 0 ] || { echo "Arch updates everything at once: updating single packages breaks it." >&2; exit 1; }; set -- pacman -Syu --noconfirm ;;
pacman:clean) set -- pacman -Sc --noconfirm ;;
apk:install) set -- apk add -- "$@" ;;
apk:remove|apk:purge) set -- apk del -- "$@" ;;
apk:upgrade) set -- apk upgrade "$@" ;;
*) echo "$p has no $a." >&2; exit 1 ;;
esac
if [ -d /run/systemd/system ] && command -v systemd-run >/dev/null 2>&1; then
  # A unit of its own, so that it ends even when this connection does. The unit opens the pipe
  # itself: with SELinux, D-Bus refuses to hand over the pipes of others.
  d=$(mktemp -d /run/virtomir-job.XXXXXX) && mkfifo -m 600 "$d/o" || exit 1
  exec 3<>"$d/o"; cat "$d/o" 3>&- & c=$!
  # Its end is written down, not waited for with --wait: a package that reloads systemd makes
  # systemd-run miss it, and wait for ever.
  u=virtomir-job-${d##*.}.service
  systemd-run --quiet --collect --unit="$u" --setenv=DEBIAN_FRONTEND=noninteractive --setenv=ZYPP_LOCK_TIMEOUT=120 --setenv=LC_ALL=C --setenv=HOME=/root "--property=ExecStopPost=/bin/sh -c 'printenv EXIT_STATUS >$d/r'" -- /bin/sh -c 'exec </dev/null >"$$0" 2>&1; exec "$$@"' "$d/o" "$@" 3>&- 2>&1; r=$?
  if [ $r = 0 ]; then
    n=0
    while [ ! -s "$d/r" ] && [ $n -lt 5 ]; do
      sleep 0.3
      case $(systemctl show --value -p ActiveState -- "$u" 2>/dev/null) in inactive | failed) n=$((n + 1)) ;; *) n=0 ;; esac
    done
    r=$(cat "$d/r" 2>/dev/null); case $r in '' | *[!0-9]*) echo "The package manager was stopped (${r:-no result})."; r=1 ;; esac
  fi
  exec 3>&-; wait $c; rm -rf "$d"; exit $r
fi
exec "$@" 2>&1`
	return stream(ctx, h, script, w, append([]string{action}, names...)...)
}

// SetAutomatic lets the distribution install updates by itself: off, security or all.
func SetAutomatic(ctx context.Context, h Host, mode string) error {
	if !slices.Contains([]string{"off", "security", "all"}, mode) {
		return invalidf("automatic updates are off, security or all")
	}
	_, err := sh(ctx, h, pmScript+noPM+`set -e
case $p in
apt-get)
  if [ "$1" = off ]; then echo 'APT::Periodic::Unattended-Upgrade "0";' >/etc/apt/apt.conf.d/52virtomir-auto; rm -f /etc/apt/apt.conf.d/52virtomir-all; exit 0; fi
  command -v unattended-upgrade >/dev/null 2>&1 || apt-get -q -y -o DPkg::Lock::Timeout=120 install unattended-upgrades >/dev/null
  printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' >/etc/apt/apt.conf.d/52virtomir-auto
  if [ "$1" = all ]; then echo 'Unattended-Upgrade::Origins-Pattern { "origin=*"; };' >/etc/apt/apt.conf.d/52virtomir-all; else rm -f /etc/apt/apt.conf.d/52virtomir-all; fi
  systemctl enable --now apt-daily.timer apt-daily-upgrade.timer >/dev/null 2>&1 || true ;;
dnf)
  t=dnf-automatic.timer; pkg=dnf-automatic; if [ -e /usr/bin/dnf5 ]; then t=dnf5-automatic.timer; pkg=dnf5-plugin-automatic; fi
  if [ "$1" = off ]; then systemctl disable --now $t dnf-automatic-install.timer >/dev/null 2>&1 || true; exit 0; fi
  dnf -q -y install $pkg >/dev/null
  f=/etc/dnf/automatic.conf; [ -e $f ] || { mkdir -p /etc/dnf; { cat /usr/share/dnf5/dnf5-plugins/automatic.conf 2>/dev/null || echo '[commands]'; } >$f; }
  k=default; [ "$1" = all ] || k=security
  for kv in "upgrade_type=$k" apply_updates=yes download_updates=yes; do n=${kv%%=*}; if grep -qE "^ *$n *=" $f; then sed -i -E "s/^ *$n *=.*/$n = ${kv#*=}/" $f; else sed -i "/^\[commands\]/a $n = ${kv#*=}" $f; fi; done
  systemctl enable --now $t >/dev/null ;;
*) echo "Automatic updates are set up from here on Debian, Ubuntu, Fedora and RHEL." >&2; exit 1 ;;
esac`, mode)
	return err
}

// Repo is a package source.
type Repo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	File    string `json:"file"`
	Enabled bool   `json:"enabled"`
}

// Repos lists the package sources.
func Repos(ctx context.Context, h Host) ([]Repo, error) {
	out, err := sh(ctx, h, pmScript+noPM+`case $p in
apt-get) grep -HsnE '^ *#? *deb(-src)? ' /etc/apt/sources.list /etc/apt/sources.list.d/*.list | awk '{i=index($0,":"); f=substr($0,1,i-1); r=substr($0,i+1); j=index(r,":"); t=substr(r,j+1); on=1; if(t ~ /^ *#/){on=0; sub(/^ *# */,"",t)}; print t"\t"t"\t"f"\t"on}'
  for f in /etc/apt/sources.list.d/*.sources; do [ -f "$f" ] || continue; awk -v f="$f" 'BEGIN{RS="";FS="\n"}{u="";s="";c="";on=1;for(i=1;i<=NF;i++){if($i~/^URIs:/){u=substr($i,7)}if($i~/^Suites:/){s=substr($i,9)}if($i~/^Components:/){c=substr($i,13)}if(tolower($i)~/^enabled: *no/){on=0}}if(u!="")print u" "s"\t"u" "s" "c"\t"f"\t"on}' "$f"; done ;;
dnf|yum|zypper) for f in /etc/yum.repos.d/*.repo /etc/zypp/repos.d/*.repo; do [ -f "$f" ] || continue; awk -v f="$f" 'function o(){if(id!="")print id"\t"n"\t"f"\t"on} /^\[/{o();id=substr($0,2,length($0)-2);n=id;on=1} /^name *=/{sub(/^name *= */,"");n=$0} /^enabled *= *0/{on=0} END{o()}' "$f"; done ;;
pacman) awk '/^\[/{s=substr($0,2,length($0)-2);if(s!="options")print s"\t"s"\t/etc/pacman.conf\t1"}' /etc/pacman.conf ;;
apk) awk '{on=1;t=$0;if(t~/^#/){on=0;sub(/^# */,"",t)}if(t!="")print t"\t"t"\t/etc/apk/repositories\t"on}' /etc/apk/repositories ;;
esac; true`)
	if err != nil {
		return nil, err
	}
	list := []Repo{}
	for _, l := range lines(string(out)) {
		if f := strings.Split(l, "\t"); len(f) == 4 {
			list = append(list, Repo{ID: f[0], Name: f[1], File: f[2], Enabled: f[3] == "1"})
		}
	}
	return list, nil
}
