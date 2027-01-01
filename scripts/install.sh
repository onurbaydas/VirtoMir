#!/bin/sh
# VirtoMir installer: puts virtomird, its PAM service and a systemd unit on this host.
#
#   sudo ./install.sh                         # from an unpacked release (this directory)
#   sudo ./install.sh --from virtomir_v0.1.0_linux_amd64.tar.gz
#   sudo ./install.sh --download              # latest GitHub release (gh CLI for private repos)
#   sudo ./install.sh --listen 0.0.0.0:8420   # other computers may reach it (default: this host only)
#   sudo ./install.sh --manager-only          # no libvirt here: only manages other servers
#   sudo ./install.sh --uninstall [--purge]   # remove (--purge also deletes the settings; never backups)
#
# Re-running it upgrades in place and keeps settings, flags, certificate and metric history.
set -eu

REPO=onurbaydas/VirtoMir
BIN=/usr/local/bin/virtomird
CLI=/usr/local/bin/virtomir
MANPAGE=/usr/local/share/man/man8/virtomird.8
UNIT=/etc/systemd/system/virtomird.service
PAMFILE=/etc/pam.d/virtomir
STATE=/var/lib/virtomir
LISTEN="" # new installation: 127.0.0.1:8420; upgrade: as it is
FROM=""
DOWNLOAD=0
UNINSTALL=0
PURGE=0
SKIP_CHECKS=0
MANAGER_ONLY=0

say() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

# ---- purge (the .deb takes this part into its own script) ----
# Deletes VirtoMir's own settings and history. What belongs to the user stays, whatever it is:
# backups, containers, writes kept for going back in time, invoices, old versions of machines,
# and the keys without which encrypted disks and off-site copies could not be read.
purge_state() {
	[ -d "$STATE" ] || return 0
	for f in "$STATE"/* "$STATE"/.[!.]*; do
		[ -f "$f" ] || continue # a link to a folder is where somebody put their data
		case ${f##*/} in
		offsite.json* | diskkeys.sealed*) ;;
		*) rm -f -- "$f" ;;
		esac
	done
	for d in tls timeline updates ha netboot restic-cache storagerules energy traffic; do
		rm -rf -- "${STATE:?}/$d"
	done
	rm -f -- "$STATE/billing/usage/now.json" # the hour being counted
	rmdir "$STATE"/billing/*/ 2>/dev/null || true # empty folders, and none inside your data
	rmdir "$STATE"/*/ 2>/dev/null || true
	rmdir "$STATE" 2>/dev/null || true
	if [ -d "$STATE" ]; then
		# shellcheck disable=SC2012 # only names of our own, for people to read
		echo "VirtoMir: your data stays in $STATE: $(ls "$STATE" | tr '\n' ' ')"
		echo "          Delete it yourself when you are sure you need none of it."
	fi
}
# ---- end of purge ----

while [ $# -gt 0 ]; do
	case "$1" in
	--from) FROM=${2:?--from needs a file or directory}; shift ;;
	--download) DOWNLOAD=1 ;;
	--listen) LISTEN=${2:?--listen needs an address}; shift ;;
	--uninstall) UNINSTALL=1 ;;
	--purge) PURGE=1 ;;
	--skip-checks) SKIP_CHECKS=1 ;;
	--manager-only) MANAGER_ONLY=1 ;;
	-h | --help) sed -n '2,13p' "$0"; exit 0 ;;
	*) die "unknown option $1 (see --help)" ;;
	esac
	shift
done

[ "$(id -u)" = 0 ] || die "run as root (sudo $0 $*)"
[ "$(uname -s)" = Linux ] || die "VirtoMir runs on Linux hosts"
command -v systemctl >/dev/null || die "systemd is required"

if [ "$UNINSTALL" = 1 ]; then
	say "Removing VirtoMir"
	systemctl disable --now virtomird.service 2>/dev/null || true
	rm -f "$UNIT" "$BIN" "$CLI" "$PAMFILE" "$MANPAGE"
	systemctl daemon-reload
	if command -v semodule >/dev/null && semodule -l 2>/dev/null | grep -qx virtomir; then
		semodule -r virtomir >/dev/null 2>&1 || true
	fi
	if [ "$PURGE" = 1 ]; then
		purge_state
		say "Removed the settings, the certificate and the metric history"
	else
		say "Kept $STATE; --purge removes the settings in it, never backups and containers"
	fi
	say "Done. Your virtual machines and libvirt were not touched."
	exit 0
fi

# ---- Checks ---------------------------------------------------------------------------
if [ "$SKIP_CHECKS" = 0 ] && [ "$MANAGER_ONLY" = 0 ]; then
	libvirt_up() { [ -S /var/run/libvirt/libvirt-sock ] || [ -S /run/libvirt/libvirt-sock ]; }
	start_libvirt() {
		if systemctl cat virtqemud.socket >/dev/null 2>&1; then
			# Modular daemons (Fedora, RHEL, newer Debian): virtproxyd gives the classic socket.
			for u in virtqemud virtnetworkd virtstoraged virtnodedevd virtproxyd; do
				systemctl enable --now "$u.socket" >/dev/null 2>&1 || true
			done
		else
			systemctl enable --now libvirtd.service >/dev/null 2>&1 || true
		fi
		sleep 1
	}
	if ! libvirt_up; then
		start_libvirt
	fi
	if ! libvirt_up; then
		say "Installing libvirt and QEMU/KVM"
		if command -v apt-get >/dev/null; then
			DEBIAN_FRONTEND=noninteractive apt-get install -y qemu-system libvirt-daemon-system qemu-utils ovmf swtpm ||
				die "could not install libvirt"
		elif command -v dnf >/dev/null; then
			dnf install -y @virtualization qemu-img edk2-ovmf swtpm || die "could not install libvirt"
		elif command -v zypper >/dev/null; then
			zypper --non-interactive install -t pattern kvm_server kvm_tools || die "could not install libvirt"
		elif command -v pacman >/dev/null; then # Arch Linux, Manjaro
			# iptables or iptables-nft is part of every Arch install; dnsmasq serves the default network.
			pacman -S --needed --noconfirm qemu-full libvirt edk2-ovmf swtpm dnsmasq ||
				die "could not install libvirt (if packages were not found, bring the system up to date first: pacman -Syu)"
		else
			die "install libvirt and QEMU/KVM with your package manager, then run this again"
		fi
		start_libvirt
		libvirt_up || die "libvirt does not start (systemctl status libvirtd virtqemud.socket)"
	fi
	command -v qemu-img >/dev/null || warn "qemu-img is missing: backups and disk copies need it (package qemu-utils or qemu-img)."
	command -v ethtool >/dev/null || warn "ethtool is missing: machines bridged to Wi-Fi may get an address but no DNS or web (package ethtool)."
	[ -e /dev/kvm ] || warn "/dev/kvm is missing: virtual machines will run without hardware acceleration (slow)."
fi

ARCH=$(uname -m)
case "$ARCH" in
x86_64) ARCH=amd64 ;;
aarch64) ARCH=arm64 ;;
esac

# ---- Get the release files ------------------------------------------------------------
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

if [ "$DOWNLOAD" = 1 ]; then
	say "Downloading the latest release for linux/$ARCH"
	if command -v gh >/dev/null && gh auth status >/dev/null 2>&1; then
		gh release download -R "$REPO" -p "*_linux_${ARCH}.tar.gz*" -D "$WORK" ||
			die "download failed (is there a release for linux/$ARCH?)"
	else
		command -v curl >/dev/null || die "curl or gh is required for --download"
		URL=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" |
			grep -o "https://[^\"]*_linux_${ARCH}\.tar\.gz" | head -n1) ||
			die "no public release found; for a private repository install and sign in to the gh CLI, or use --from"
		curl -fsSL -o "$WORK/release.tar.gz" "$URL"
		curl -fsSL -o "$WORK/release.tar.gz.sha256" "$URL.sha256" ||
			warn "no checksum published for this release: the download is NOT verified"
	fi
	for f in "$WORK"/*.tar.gz; do
		FROM=$f
		break
	done
fi

if [ -z "$FROM" ]; then
	FROM=$(cd "$(dirname "$0")" && pwd) # unpacked release next to this script
fi

if [ -f "$FROM" ]; then
	if [ -f "$FROM.sha256" ]; then
		say "Verifying checksum"
		expected=$(cut -d' ' -f1 <"$FROM.sha256")
		actual=$(sha256sum "$FROM" | cut -d' ' -f1)
		[ "$expected" = "$actual" ] || die "checksum mismatch for $FROM"
	fi
	tar -xzf "$FROM" -C "$WORK"
	SRC=$(find "$WORK" -maxdepth 2 -name virtomird -type f -exec dirname {} \; | head -n1)
else
	SRC=$FROM
fi
if [ -z "${SRC:-}" ] || [ ! -x "$SRC/virtomird" ]; then
	die "no virtomird binary found in $FROM"
fi

# ---- Install --------------------------------------------------------------------------
UPGRADE=0
[ -f "$BIN" ] && UPGRADE=1

say "Installing $BIN"
install -m 0755 "$SRC/virtomird" "$BIN.new"
mv -f "$BIN.new" "$BIN"
if [ -f "$SRC/virtomir" ]; then # tarballs from before the command-line client have none
	install -m 0755 "$SRC/virtomir" "$CLI"
fi
if [ -f "$SRC/virtomird.8" ]; then # tarballs from before the manual page have none
	install -D -m 0644 "$SRC/virtomird.8" "$MANPAGE"
fi
say "Installing PAM service $PAMFILE"
if [ -f /etc/pam.d/common-auth ]; then
	install -m 0644 "$SRC/virtomir.pam" "$PAMFILE" # Debian / Ubuntu
else
	cat >"$PAMFILE" <<'EOF'
#%PAM-1.0
# PAM service for VirtoMir sign-in (Fedora / RHEL / Arch style).
auth     include system-auth
account  include system-auth
EOF
	chmod 0644 "$PAMFILE"
fi

# An upgrade keeps the flags of the unit that is there: its address above all, which people use.
OLDSTART=""
if [ "$UPGRADE" = 1 ] && [ -f "$UNIT" ]; then
	OLDSTART=$(grep -m1 '^ExecStart=' "$UNIT" || true)
fi
cp "$SRC/virtomird.service" "$UNIT.new"
if [ -n "$OLDSTART" ]; then
	grep -v '^ExecStart=' "$SRC/virtomird.service" | while IFS= read -r l; do
		printf '%s\n' "$l"
		if [ "$l" = "[Service]" ]; then printf '%s\n' "$OLDSTART"; fi
	done >"$UNIT.new"
fi
if [ -n "$LISTEN" ]; then
	sed -i "/^ExecStart=/s|-listen [^ ]*|-listen $LISTEN|" "$UNIT.new"
fi
mv -f "$UNIT.new" "$UNIT"
START=$(grep -m1 '^ExecStart=' "$UNIT")
LISTEN=$(printf '%s\n' "$START" | sed -n 's/.*-listen[ =]\([^ ]*\).*/\1/p')
LISTEN=${LISTEN:-127.0.0.1:8420} # virtomird's own default
say "Installed the systemd unit (listening on $LISTEN)"
chmod 0644 "$UNIT"
install -d -m 0750 "$STATE"
# SELinux: libvirt's daemons must see virtomird's /proc entry, and QEMU relabels backups.
if command -v selinuxenabled >/dev/null && selinuxenabled && [ -f "$SRC/virtomir.cil" ]; then
	say "Installing SELinux module virtomir"
	if semodule -i "$SRC/virtomir.cil"; then
		install -d -m 0750 "$STATE/backups"
		restorecon -R "$STATE/backups" || true
	else
		warn "the SELinux module did not load: libvirt may refuse virtomird (\"Cannot find start time for pid\")"
	fi
fi
systemctl daemon-reload
if [ "$UPGRADE" = 1 ]; then
	systemctl restart virtomird.service
else
	systemctl enable --now virtomird.service
fi

sleep 1
systemctl is-active --quiet virtomird.service || {
	journalctl -u virtomird.service -n 20 --no-pager >&2 || true
	die "virtomird did not start (log above)"
}

# ---- Tell the user where to go --------------------------------------------------------
HOST=$(hostname -I 2>/dev/null | awk '{print $1}')
PORT=${LISTEN##*:}
case "$LISTEN" in 127.* | localhost:*) HOST=127.0.0.1 ;; esac
echo
say "VirtoMir is running: https://${HOST:-$(uname -n)}:$PORT/"
case "$START" in
*-root-login=false*) echo "    Sign in as an administrator (groups sudo, wheel or libvirt). root cannot sign in; -root-login=true in $UNIT lets it." ;;
*) echo "    Sign in as root or an administrator (groups sudo, wheel or libvirt)." ;;
esac
case "$LISTEN" in
127.* | localhost:*)
	echo "    Only this host reaches it. From another computer: ssh -L $PORT:127.0.0.1:$PORT $(uname -n)"
	echo "    Or run this installer again with --listen 0.0.0.0:$PORT, and open TCP port $PORT in your firewall."
	;;
*) echo "    Other computers reach it when your firewall lets TCP port $PORT through; the installer leaves the firewall as it is." ;;
esac
echo "    The certificate is self-signed: your browser will ask you to confirm it once."
echo "    Replace it with -tls files -tls-cert … -tls-key … in $UNIT if you have a real one."

echo "    Logs: journalctl -u virtomird -f    Uninstall: sudo $0 --uninstall"
