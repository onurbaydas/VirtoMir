# What a first installation sets up. Shared by the .deb and the two .rpm (the build scripts put
# it into theirs). No percent signs in here: rpm would read them as macros.
# It leaves the host's firewall, its libvirt networks and its root account as they are: those
# are the admin's to decide.

# virtomir_config FILE: the flags of a new installation. One that is there stays.
virtomir_config() {
	[ ! -e "$1" ] || return 0
	cat >"$1" <<'CONF'
# Flags for virtomird (see "virtomird -h"). Restart after changing:
#   systemctl restart virtomird
#
# -listen 127.0.0.1:8420   only this host reaches it. For other computers: -listen 0.0.0.0:8420,
#                          and let TCP port 8420 through your firewall
# -root-login=false        root cannot sign in, members of sudo, wheel and libvirt can;
#                          true lets root in
# -tls files -tls-cert /etc/ssl/... -tls-key /etc/ssl/...   your own certificate
# -auth-group libvirt,sudo members of these groups are admins (default: libvirt,wheel,sudo)
# -update-repo ""          turn off the update check (Host settings, Updates)
VIRTOMIRD_ARGS="-listen 127.0.0.1:8420 -root-login=false"
# Only for a private release repository: a GitHub token that may read it.
#VIRTOMIR_GITHUB_TOKEN=
CONF
	chmod 0644 "$1"
}

# virtomir_libvirt: start libvirt where nothing of it runs yet.
virtomir_libvirt() {
	for s in libvirt-sock virtqemud-sock; do [ ! -S "/run/libvirt/$s" ] || return 0; done
	if systemctl cat virtqemud.socket >/dev/null 2>&1; then
		# Modular daemons (Fedora, RHEL, newer Debian); VirtoMir talks to them directly.
		for u in virtqemud virtnetworkd virtstoraged virtnodedevd virtinterfaced virtsecretd virtnwfilterd virtproxyd; do
			systemctl enable --now "$u.socket" >/dev/null 2>&1 || true
		done
	else
		systemctl enable --now libvirtd.service >/dev/null 2>&1 || true
	fi
}

# virtomir_unlock: libvirt that systemd gave up on because it was started too early, before its own
# package had made the user of its machines (installations of 1.6.0 on Debian and Ubuntu).
virtomir_unlock() {
	[ "$(systemctl show -p Result --value libvirtd.service 2>/dev/null)" = start-limit-hit ] || return 0
	systemctl reset-failed libvirtd.service libvirtd.socket libvirtd-ro.socket libvirtd-admin.socket >/dev/null 2>&1 || true
	systemctl start libvirtd.service >/dev/null 2>&1 || true
}

# virtomir_hello FILE: where it is, how to reach it from elsewhere, and who may sign in.
virtomir_hello() {
	case "$(grep '^VIRTOMIRD_ARGS=' "$1" 2>/dev/null)" in
	*"-listen 127."* | *"-listen localhost"*)
		echo "VirtoMir: open https://127.0.0.1:8420/ on this host (self-signed certificate)."
		echo "  From another computer, through SSH:  ssh -L 8420:127.0.0.1:8420 $(uname -n)"
		echo "  Or let your network reach it, and open TCP port 8420 in your firewall yourself:"
		echo "    sudo sed -i 's/127.0.0.1:8420/0.0.0.0:8420/' $1 && sudo systemctl restart virtomird"
		;;
	*) echo "VirtoMir: open https://$(hostname -I 2>/dev/null | cut -d' ' -f1):8420/ (self-signed certificate)." ;;
	esac
	case "$(grep '^VIRTOMIRD_ARGS=' "$1" 2>/dev/null)" in
	*-root-login=false*)
		admins=
		for u in $(getent group sudo wheel libvirt 2>/dev/null | cut -d: -f4 | tr ',' ' '); do
			[ "$(id -u "$u" 2>/dev/null || echo 0)" -lt 1000 ] || admins="$admins $u"
		done
		if [ -n "$admins" ]; then
			echo "  Sign in with your Linux account (groups sudo, wheel or libvirt). root cannot sign in."
		else
			echo "  root cannot sign in, and no other account is an administrator yet. Make one:"
			echo "    sudo useradd -m -G libvirt admin && sudo passwd admin"
			echo "  or let root in: -root-login=true in $1"
		fi
		;;
	*) echo "  Sign in as root or an administrator (groups sudo, wheel or libvirt)." ;;
	esac
}
