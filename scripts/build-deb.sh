#!/bin/sh
# Builds a Debian/Ubuntu package on Linux: web UI + virtomird with PAM (cgo).
#   scripts/build-deb.sh 0.2.0             → out/virtomir_0.2.0_<arch>.deb (+ .sha256)
#   SKIP_WEB=1 scripts/build-deb.sh 0.2.0  → reuse an existing web/dist
# Needs: go, node/npm (unless SKIP_WEB), gcc, libpam0g-dev, dpkg-deb.
#
# Installs: /usr/bin/virtomird, the systemd unit virtomird.service (enabled and started),
# /etc/pam.d/virtomir and /etc/default/virtomird (listen address, flags). Settings live in
# /var/lib/virtomir and survive upgrades; "apt purge virtomir" deletes them.
set -eu

VERSION=${1:-$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null | sed 's/^v//' || echo 0.0.0)}
# Debian: "~" sorts a candidate before its release; a build from main (1.1.1-19-gabc1234)
# comes after its tag, so its commits are added with "+" (1.1.1+19.gabc1234).
VERSION=$(printf %s "$VERSION" | sed -E 's/^v//; s/-([0-9]+)-(g[0-9a-f]+)(-dirty)?$/+\1.\2/; s/-/~/g')
ROOT=$(cd "$(dirname "$0")/.." && pwd)
ARCH=$(dpkg --print-architecture)
NAME="virtomir_${VERSION}_${ARCH}"
OUT=${OUT:-$ROOT/out} # set OUT to a Linux filesystem when the tree is on NTFS (WSL)
PKG="$OUT/$NAME"

if [ "${SKIP_WEB:-0}" != 1 ]; then
	echo "==> web UI"
	(cd "$ROOT/web" && npm ci --no-fund --no-audit && npm run build)
fi
[ -f "$ROOT/web/dist/index.html" ] || { echo "web/dist is empty: build the UI first" >&2; exit 1; }

echo "==> virtomird $VERSION ($ARCH, PAM)"
rm -rf "$PKG"
mkdir -p "$OUT" "$PKG/DEBIAN" "$PKG/usr/bin" "$PKG/lib/systemd/system" "$PKG/etc/pam.d" "$PKG/etc/default" "$PKG/usr/share/doc/virtomir"
(cd "$ROOT" && CGO_ENABLED=1 go build -tags pam -trimpath \
	-ldflags "-s -w -X main.version=$VERSION" -o "$PKG/usr/bin/virtomird" ./cmd/virtomird)
mkdir -p "$PKG/usr/share/man/man8"
# The command-line client is plain Go: one static binary, no PAM and no cgo.
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$PKG/usr/bin/virtomir" ./cmd/virtomir)
mkdir -p "$PKG/usr/share/bash-completion/completions"
"$PKG/usr/bin/virtomir" completion bash >"$PKG/usr/share/bash-completion/completions/virtomir"
sh "$ROOT/scripts/manpage.sh" "$PKG/usr/bin/virtomird" "$VERSION" | gzip -9n >"$PKG/usr/share/man/man8/virtomird.8.gz"
cp "$ROOT/packaging/virtomir.pam" "$PKG/etc/pam.d/virtomir"
cat >"$PKG/etc/default/virtomird" <<'EOF'
# Flags for virtomird (see "virtomird -h"). Restart after changing:
#   systemctl restart virtomird
#
# -listen 127.0.0.1:8420   only local access (e.g. behind a reverse proxy)
# -tls files -tls-cert /etc/ssl/… -tls-key /etc/ssl/…   your own certificate
# -auth-group libvirt,sudo  members of these groups (and root) are admins (default: libvirt,wheel,sudo)
# -update-repo ""          turn off the update check (Host settings → Updates)
VIRTOMIRD_ARGS="-listen 0.0.0.0:8420"
# Only for a private release repository: a GitHub token that may read it.
#VIRTOMIR_GITHUB_TOKEN=
EOF

cat >"$PKG/lib/systemd/system/virtomird.service" <<'EOF'
[Unit]
Description=VirtoMir - web control deck for libvirt
Documentation=https://github.com/onurbaydas/VirtoMir
After=network-online.target libvirtd.service virtqemud.service
Wants=network-online.target

[Service]
# Runs as root: it talks to the system libvirt socket, checks passwords via PAM and, for HA,
# may use the hardware watchdog and the BMC tools.
EnvironmentFile=-/etc/default/virtomird
# virtomird reports ready once it listens and pings the watchdog; a hung daemon is restarted.
Type=notify
WatchdogSec=60
ExecStart=/usr/bin/virtomird $VIRTOMIRD_ARGS
StateDirectory=virtomir
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
ProtectHome=read-only
# VirtoMir sets up root's SSH key for ZFS replication; the rest of /root stays read-only.
ExecStartPre=+/bin/mkdir -p -m 0700 /root/.ssh
ReadWritePaths=-/root/.ssh
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF

cp "$ROOT/README.md" "$PKG/usr/share/doc/virtomir/README.md"
cp "$ROOT/LICENSE" "$PKG/usr/share/doc/virtomir/LICENSE"
cat >"$PKG/usr/share/doc/virtomir/copyright" <<'EOF'
Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/
Upstream-Name: VirtoMir
Source: https://github.com/onurbaydas/VirtoMir

Files: *
Copyright: Onur Baydas
License: AGPL-3.0-or-later
 On Debian systems the full text is in /usr/share/common-licenses/AGPL-3 if present,
 and at https://www.gnu.org/licenses/agpl-3.0.html.
EOF

SIZE=$(du -sk "$PKG" | cut -f1)
cat >"$PKG/DEBIAN/control" <<EOF
Package: virtomir
Version: $VERSION
Architecture: $ARCH
Maintainer: Onur Baydas <41346713+onurbaydas@users.noreply.github.com>
Installed-Size: $SIZE
Section: admin
Priority: optional
Homepage: https://github.com/onurbaydas/VirtoMir
Depends: libc6 (>= 2.34), libpam0g, libpam-runtime, adduser, openssh-client
Recommends: libvirt-daemon-system, qemu-system-x86 | qemu-system-arm, qemu-utils, ovmf, swtpm, swtpm-tools, ethtool, tcpdump, virtiofsd, restic
Suggests: ipmitool, nfs-common, open-iscsi, ceph-common, openvswitch-switch, lvm2, zfsutils-linux, libvirt-daemon-driver-storage-zfs
Description: detailed web control deck for KVM/QEMU virtual machines
 VirtoMir is a web UI and API for libvirt hosts: machines with consoles, snapshots,
 backups, templates and live metrics; storage, networks and passthrough; several
 hosts as one cluster with live migration and high availability.
 .
 It also manages the machines of other servers: Proxmox VE, VMware, Hyper-V, XCP-ng
 and more. Installed with --no-install-recommends it brings no libvirt or QEMU and
 only does that.
 .
 It installs next to an existing libvirt; nothing about the host's distribution
 changes. Open https://<host>:8420/ and sign in as root or an administrator (sudo
 or libvirt group), or as a member of virtomir-operator / virtomir-viewer.
EOF

printf '/etc/default/virtomird\n/etc/pam.d/virtomir\n' >"$PKG/DEBIAN/conffiles"

cat >"$PKG/DEBIAN/postinst" <<'EOF'
#!/bin/sh
set -e
if [ "$1" = configure ]; then
	for g in virtomir-operator virtomir-viewer; do
		getent group "$g" >/dev/null || addgroup --system --quiet "$g"
	done
	if [ -d /run/systemd/system ]; then
		systemctl daemon-reload
		systemctl enable virtomird.service >/dev/null 2>&1 || true
		if [ -n "$2" ]; then
			systemctl try-restart virtomird.service || true # upgrade
		else
			# First install: nothing left for the admin to do by hand.
			if systemctl cat virtqemud.socket >/dev/null 2>&1; then
				for u in virtqemud virtnetworkd virtstoraged virtnodedevd virtproxyd; do
					systemctl enable --now "$u.socket" >/dev/null 2>&1 || true
				done
			else
				systemctl enable --now libvirtd.service >/dev/null 2>&1 || true
			fi
			# libvirt's "default" NAT network: started and set to start with the host.
			if command -v virsh >/dev/null 2>&1 && virsh -q -c qemu:///system net-info default >/dev/null 2>&1; then
				virsh -q -c qemu:///system net-autostart default >/dev/null 2>&1 || true
				virsh -q -c qemu:///system net-start default >/dev/null 2>&1 || true
			fi
			# Firewall: open the web UI port if ufw or firewalld is on.
			if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
				ufw allow 8420/tcp >/dev/null 2>&1 || true
			elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
				firewall-cmd --permanent --add-port=8420/tcp >/dev/null 2>&1 || true
				firewall-cmd --add-port=8420/tcp >/dev/null 2>&1 || true
			fi
			systemctl start virtomird.service || true
		fi
	fi
	addr=$(hostname -I 2>/dev/null | cut -d' ' -f1)
	echo "VirtoMir: open https://${addr:-<this-host>}:8420/ (self-signed certificate) and sign in"
	echo "          as root or an administrator (sudo or libvirt group)."
	echo "          It listens on every network interface. Local access only: set"
	echo "          -listen 127.0.0.1:8420 in /etc/default/virtomird, or limit port 8420 in the firewall."
fi
exit 0
EOF

cat >"$PKG/DEBIAN/prerm" <<'EOF'
#!/bin/sh
set -e
if [ -d /run/systemd/system ] && [ "$1" = remove ]; then
	systemctl disable --now virtomird.service >/dev/null 2>&1 || true
fi
exit 0
EOF

cat >"$PKG/DEBIAN/postrm" <<'EOF'
#!/bin/sh
set -e
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
fi
if [ "$1" = purge ]; then
	# Settings, certificate, metric history, backups index. Virtual machines are not touched.
	rm -rf /var/lib/virtomir
fi
exit 0
EOF

chmod 0755 "$PKG/DEBIAN/postinst" "$PKG/DEBIAN/prerm" "$PKG/DEBIAN/postrm" "$PKG/usr/bin/virtomird" "$PKG/usr/bin/virtomir"
find "$PKG" -type d -exec chmod 0755 {} +
find "$PKG/etc" "$PKG/lib" "$PKG/usr/share" -type f -exec chmod 0644 {} +

echo "==> package"
dpkg-deb --root-owner-group --build "$PKG" "$OUT/$NAME.deb" >/dev/null
(cd "$OUT" && sha256sum "$NAME.deb" >"$NAME.deb.sha256")
rm -rf "$PKG"
echo "==> $OUT/$NAME.deb"
