#!/bin/sh
# EXPERIMENTAL: builds an RPM (Fedora, RHEL/Rocky/Alma 10) from the same binary as the .deb.
#   scripts/build-rpm.sh 0.5.0             → out/virtomir-0.5.0-1.<arch>.rpm (+ .sha256)
#   SKIP_WEB=1 scripts/build-rpm.sh 0.5.0  → reuse an existing web/dist
# Needs: go, node/npm (unless SKIP_WEB), gcc, PAM headers, rpmbuild (Debian/Ubuntu: apt install rpm).
#
# The binary links against the build host's glibc: built on Ubuntu 24.04 it needs glibc 2.39
# (Fedora 40+, RHEL 10). In-app updates only install .deb packages; update RPM hosts with dnf.
set -eu

VERSION=${1:-$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null | sed 's/^v//' || echo 0.0.0)}
# RPM: "~" sorts a candidate before its release, "^" a build from main after its tag.
VERSION=$(printf %s "$VERSION" | sed -E 's/^v//; s/-([0-9]+)-(g[0-9a-f]+)(-dirty)?$/^\1.\2/; s/-/~/g')
ROOT=$(cd "$(dirname "$0")/.." && pwd)
OUT=${OUT:-$ROOT/out}
case $(go env GOARCH) in
amd64) ARCH=x86_64 ;;
arm64) ARCH=aarch64 ;;
*) echo "unsupported architecture $(go env GOARCH)" >&2; exit 1 ;;
esac
TOP=$(mktemp -d)
trap 'rm -rf "$TOP"' EXIT

if [ "${SKIP_WEB:-0}" != 1 ]; then
	echo "==> web UI"
	(cd "$ROOT/web" && npm ci --no-fund --no-audit && npm run build)
fi
[ -f "$ROOT/web/dist/index.html" ] || { echo "web/dist is empty: build the UI first" >&2; exit 1; }

echo "==> virtomird $VERSION ($ARCH, PAM)"
SRC="$TOP/files"
mkdir -p "$SRC" "$OUT"
(cd "$ROOT" && CGO_ENABLED=1 go build -tags pam -trimpath \
	-ldflags "-s -w -X main.version=$VERSION" -o "$SRC/virtomird" ./cmd/virtomird)
# The command-line client is plain Go: one static binary, no PAM and no cgo.
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$SRC/virtomir" ./cmd/virtomir)
"$SRC/virtomir" completion bash >"$SRC/virtomir.bash"
sh "$ROOT/scripts/manpage.sh" "$SRC/virtomird" "$VERSION" | gzip -9n >"$SRC/virtomird.8.gz"
# Fedora/RHEL PAM stack: system-auth instead of Debian's common-auth.
cat >"$SRC/virtomir.pam" <<'EOF'
#%PAM-1.0
# PAM service for VirtoMir sign-in.
auth       include      system-auth
account    include      system-auth
EOF
# shellcheck disable=SC2016 # $VIRTOMIRD_ARGS is for systemd to expand, not this shell
sed 's|ExecStart=/usr/local/bin/virtomird -listen .*|EnvironmentFile=-/etc/sysconfig/virtomird\nExecStart=/usr/bin/virtomird $VIRTOMIRD_ARGS|' \
	"$ROOT/packaging/virtomird.service" >"$SRC/virtomird.service"
cp "$ROOT/README.md" "$ROOT/LICENSE" "$ROOT/packaging/virtomir.cil" "$SRC/"

cat >"$TOP/virtomir.spec" <<EOF
Name:           virtomir
Version:        $VERSION
Release:        1
Summary:        Detailed web control deck for KVM/QEMU virtual machines (experimental package)
License:        AGPL-3.0-or-later
URL:            https://github.com/onurbaydas/VirtoMir
Requires:       pam, systemd, openssh-clients
Requires(post): policycoreutils
# Without them (dnf --setopt=install_weak_deps=False) it only manages other servers.
Recommends:     libvirt-daemon-kvm, libvirt-daemon-config-network, qemu-kvm, qemu-img
Recommends:     edk2-ovmf, swtpm, swtpm-tools, ethtool, tcpdump, virtiofsd, restic
%global debug_package %{nil}
%global __strip /bin/true

%description
VirtoMir is a web UI and API for libvirt hosts: machines with consoles, snapshots,
backups, templates and live metrics; storage, networks and passthrough; several hosts
as one cluster with live migration and high availability.

%install
install -Dm0755 $SRC/virtomird %{buildroot}/usr/bin/virtomird
install -Dm0755 $SRC/virtomir %{buildroot}/usr/bin/virtomir
install -Dm0644 $SRC/virtomir.bash %{buildroot}/usr/share/bash-completion/completions/virtomir
install -Dm0644 $SRC/virtomird.service %{buildroot}/usr/lib/systemd/system/virtomird.service
install -Dm0644 $SRC/virtomir.pam %{buildroot}/etc/pam.d/virtomir
mkdir -p %{buildroot}/etc/sysconfig
install -Dm0644 $SRC/README.md %{buildroot}/usr/share/doc/virtomir/README.md
install -Dm0644 $SRC/LICENSE %{buildroot}/usr/share/licenses/virtomir/LICENSE
install -Dm0644 $SRC/virtomir.cil %{buildroot}/usr/share/virtomir/virtomir.cil
install -Dm0644 $SRC/virtomird.8.gz %{buildroot}/usr/share/man/man8/virtomird.8.gz
%files
/usr/bin/virtomird
/usr/bin/virtomir
/usr/share/bash-completion/completions/virtomir
/usr/lib/systemd/system/virtomird.service
%config(noreplace) /etc/pam.d/virtomir
%ghost %config(noreplace) %attr(0644,root,root) /etc/sysconfig/virtomird
/usr/share/doc/virtomir/README.md
/usr/share/licenses/virtomir/LICENSE
/usr/share/virtomir/virtomir.cil
/usr/share/man/man8/virtomird.8.gz

%post
$(cat "$ROOT/packaging/setup.sh")
for g in virtomir-operator virtomir-viewer; do getent group \$g >/dev/null || groupadd -r \$g; done
# SELinux: libvirt's daemons must see virtomird's /proc entry, and QEMU relabels backups.
if selinuxenabled >/dev/null 2>&1; then
  semodule -i /usr/share/virtomir/virtomir.cil >/dev/null 2>&1 || echo "VirtoMir: the SELinux module did not load" >&2
  install -d -m 0750 /var/lib/virtomir/backups
  restorecon -R /var/lib/virtomir/backups >/dev/null 2>&1 || :
fi
systemctl daemon-reload >/dev/null 2>&1 || :
if [ \$1 -eq 1 ]; then
  virtomir_config /etc/sysconfig/virtomird
  systemctl enable virtomird.service >/dev/null 2>&1 || :
  : >/run/virtomir-new
fi

# After every package of the transaction: libvirt may come later in it than VirtoMir.
%posttrans
$(cat "$ROOT/packaging/setup.sh")
if [ -e /run/virtomir-new ]; then
  rm -f /run/virtomir-new
  virtomir_libvirt
  systemctl start virtomird.service >/dev/null 2>&1 || :
  virtomir_hello /etc/sysconfig/virtomird
fi

%preun
if [ \$1 -eq 0 ]; then systemctl disable --now virtomird.service >/dev/null 2>&1 || :; fi

%postun
systemctl daemon-reload >/dev/null 2>&1 || :
if [ \$1 -eq 0 ]; then semodule -r virtomir >/dev/null 2>&1 || :; fi
if [ \$1 -ge 1 ]; then systemctl try-restart virtomird.service >/dev/null 2>&1 || :; fi
EOF

echo "==> package"
rpmbuild --quiet -bb --target "$ARCH" --define "_topdir $TOP/rpm" "$TOP/virtomir.spec"
RPM=$(find "$TOP/rpm/RPMS" -name '*.rpm' | head -n1)
NAME=$(basename "$RPM")
cp "$RPM" "$OUT/$NAME"
(cd "$OUT" && sha256sum "$NAME" >"$NAME.sha256")
echo "==> $OUT/$NAME"
