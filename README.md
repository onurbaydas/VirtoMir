<p align="center"><img src="docs/brand/logo.svg" alt="VirtoMir logo" width="112" height="112"></p>

<h1 align="center">VirtoMir</h1>

<p align="center"><strong>A Detailed Control Deck for Virtual Environments.</strong><br>
A modern web control panel for KVM / QEMU / libvirt that installs on the Linux you already run.</p>

<p align="center">
English ·
<a href="docs/i18n/README.tr.md">Türkçe</a> ·
<a href="docs/i18n/README.de.md">Deutsch</a> ·
<a href="docs/i18n/README.fr.md">Français</a> ·
<a href="docs/i18n/README.es.md">Español</a> ·
<a href="docs/i18n/README.pt-BR.md">Português</a> ·
<a href="docs/i18n/README.it.md">Italiano</a> ·
<a href="docs/i18n/README.pl.md">Polski</a> ·
<a href="docs/i18n/README.nl.md">Nederlands</a> ·
<a href="docs/i18n/README.ru.md">Русский</a> ·
<a href="docs/i18n/README.uk.md">Українська</a> ·
<a href="docs/i18n/README.zh-CN.md">简体中文</a> ·
<a href="docs/i18n/README.zh-TW.md">繁體中文</a> ·
<a href="docs/i18n/README.ja.md">日本語</a> ·
<a href="docs/i18n/README.ko.md">한국어</a> ·
<a href="docs/i18n/README.ar.md">العربية</a>
</p>

<p align="center">
  <a href="https://github.com/onurbaydas/VirtoMir/releases/latest"><img src="https://img.shields.io/github/v/release/onurbaydas/VirtoMir?style=flat&color=e8b931&label=release" alt="Latest release"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/actions/workflows/ci.yml"><img src="https://github.com/onurbaydas/VirtoMir/actions/workflows/ci.yml/badge.svg" alt="CI Status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-AGPL_3.0-blue.svg" alt="License: AGPL-3.0"></a>
  <img src="https://img.shields.io/badge/Linux-amd64%20%C2%B7%20arm64-333?logo=linux&logoColor=white" alt="Linux amd64 and arm64">
  <a href="https://scorecard.dev/viewer/?uri=github.com/onurbaydas/VirtoMir"><img src="https://api.scorecard.dev/projects/github.com/onurbaydas/VirtoMir/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://www.bestpractices.dev/projects/16980"><img src="https://www.bestpractices.dev/projects/16980/badge" alt="OpenSSF Best Practices"></a>
  <a href="https://registry.terraform.io/providers/onurbaydas/virtomir/latest"><img src="https://img.shields.io/badge/Terraform_Registry-onurbaydas%2Fvirtomir-7B42BC?logo=terraform&logoColor=white" alt="Terraform Registry"></a>
  <a href="https://search.opentofu.org/provider/onurbaydas/virtomir/latest"><img src="https://img.shields.io/badge/OpenTofu_Registry-onurbaydas%2Fvirtomir-FFDA18?logo=opentofu&logoColor=black" alt="OpenTofu Registry"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22"><img src="https://img.shields.io/github/issues/onurbaydas/VirtoMir/good%20first%20issue?style=flat&color=7057ff&label=good%20first%20issues" alt="Good First Issues"></a>
</p>

<p align="center">
  <a href="https://github.com/onurbaydas/VirtoMir/stargazers"><img src="https://img.shields.io/github/stars/onurbaydas/VirtoMir?style=social" alt="Star VirtoMir on GitHub"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/fork"><img src="https://img.shields.io/github/forks/onurbaydas/VirtoMir?style=social" alt="Fork VirtoMir"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/subscription"><img src="https://img.shields.io/github/watchers/onurbaydas/VirtoMir?style=social" alt="Watch VirtoMir"></a>
</p>

<p align="center">
  <a href="https://onurbaydas.github.io/VirtoMir/demo/"><b>▶ Live demo</b></a> ·
  <a href="#install">Install</a> ·
  <a href="docs/try-in-a-vm.md">Try it in a VM</a> ·
  <a href="docs/features.md">All features</a> ·
  <a href="#contribute">Contribute</a> ·
  <a href="https://github.com/onurbaydas/VirtoMir/discussions">Discussions</a>
</p>

<table align="center">
<tr><td align="center"><h3>1</h3></td><td align="center"><h3>0</h3></td><td align="center"><h3>0</h3></td><td align="center"><h3>90+</h3></td><td align="center"><h3>16</h3></td><td align="center"><h3>1 s</h3></td></tr>
<tr><td align="center"><sub>binary, UI built in</sub></td><td align="center"><sub>databases</sub></td><td align="center"><sub>agents in your VMs</sub></td><td align="center"><sub>features</sub></td><td align="center"><sub>README languages</sub></td><td align="center"><sub>live charts</sub></td></tr>
</table>

<p align="center"><img src="docs/screenshots/tour.gif" alt="A tour of VirtoMir: overview, a machine, the new-machine wizard, storage, the cluster, high availability, backups and the light theme" width="100%"></p>

VirtoMir tries to be two things at once:

- **Effortless.** Create and run a VM without knowing much about virtualization.
- **Terrifyingly detailed.** Every libvirt setting is reachable, editable and, yes, breakable.

It is a single binary with the web UI built in: no dedicated distribution, no database, no agents inside your machines. Install it on a host that runs KVM, open `https://127.0.0.1:8420/` there, and sign in with your Linux account.

> **Status: 1.7.0.** Tested on Ubuntu 26.04 and Fedora 44, on single hosts and small clusters. It also runs in production on a bare-metal Ubuntu 22.04 server (libvirt 8.0, QEMU 6.2, bonded NICs) with four production machines. High availability has not been tried on real BMC hardware yet, and the VMware import is experimental. Since 1.4 it also manages servers of other platforms: Proxmox VE, XCP-ng and plain KVM hosts were tried on real servers; VMware, Hyper-V, oVirt, Nutanix and OpenStack are experimental. Since 1.5 it also manages what runs inside servers (beta): services, updates, disks, containers and more, [tried on six Linux distributions and Windows](docs/servers.md). New in 1.6 and experimental: machines in public clouds, private networks between servers and published sites, machines that run straight from a backup, and going back to any moment. New in 1.7 and experimental: language models and a queue of jobs on the host's GPUs, pools of desktops, a cloud as the second site, and machines that run on at another host with their memory. Test it before you trust it with production, and tell us what breaks in [#1](https://github.com/onurbaydas/VirtoMir/issues/1).

> [!TIP]
> **Like where this is going? Give it a ⭐.** VirtoMir is built by one person: stars are how other people find it, and they keep it going. To hear about new versions, click **Watch → Custom → Releases**.

> [!NOTE]
> **Tried it? Tell us in 30 seconds, no account needed.** [Open the feedback form](https://tally.so/r/db904z), pick 😀 😐 😞 or 💡 and add a sentence if you like. Inside VirtoMir, the 💬 button at the bottom of the sidebar opens the same form with your versions already filled in. On GitHub? Use [the issue form](https://github.com/onurbaydas/VirtoMir/issues/new?template=quick_feedback.yml) instead.

## Try it in 30 seconds

| | |
|---|---|
| **Just look** | Click through the [online demo](https://onurbaydas.github.io/VirtoMir/demo/): made-up hosts, nothing to install. |
| **Throwaway host** | One command gives you a test VM with VirtoMir inside: [Try VirtoMir without touching your servers](docs/try-in-a-vm.md). |
| **Debian / Ubuntu** | `sudo apt install ./virtomir_1.7.0_amd64.deb` from the [latest release](https://github.com/onurbaydas/VirtoMir/releases/latest), or the [signed repository](#signed-package-repository-apt--dnf). |
| **Fedora / RHEL** | `sudo dnf install ./virtomir-1.7.0-1.x86_64.rpm`, or the [signed repository](#signed-package-repository-apt--dnf). |
| **Fedora / RHEL / openSUSE (Copr)** | `sudo dnf copr enable onurbaydas/virtomir && sudo dnf install virtomir`, built from source on [Fedora Copr](https://copr.fedorainfracloud.org/coprs/onurbaydas/virtomir/); openSUSE: see [below](#signed-package-repository-apt--dnf). |

The package pulls in libvirt and QEMU/KVM if they are missing and starts the service on `127.0.0.1:8420`. It leaves your firewall and networks alone; [Install](#install) says how to let other computers in.

## Why VirtoMir?

| | **VirtoMir** | Cockpit Machines | virt-manager | Proxmox VE |
|---|:---:|:---:|:---:|:---:|
| Installs on the Linux you already run | ✅ | ✅ | ✅ | ❌ it *is* the OS |
| In the browser | ✅ | ✅ | ❌ desktop app | ✅ |
| Every libvirt setting, with an XML diff before saving | ✅ | ➖ basic settings | ✅ | ➖ not libvirt |
| History of every change, with one-click restore | ✅ | ❌ | ❌ | ❌ |
| Live charts and 30 days of history built in | ✅ | ➖ | ❌ | ✅ |
| Snapshots, scheduled backups, off-site copies | ✅ | ➖ snapshots | ➖ snapshots | ✅ |
| Several hosts, live migration, high availability | ✅ | ➖ migration | ➖ migration | ✅ |

VirtoMir sits in the middle: as straightforward as Cockpit, as thorough as raw libvirt XML.

## Highlights

<table>
<tr>
<td width="50%" valign="top">
<h3>🖥️ Machines, in depth</h3>
A wizard that asks only what every machine needs (ISO, cloud image with cloud-init, or an existing disk), and behind it every setting libvirt has: CPU topology and pinning, huge pages, NUMA, PCI/USB passthrough, vGPU, TPM, Secure Boot, a browser console over VNC or SPICE.
<br><br><img src="docs/screenshots/machine-performance.png" alt="A machine with live charts">
</td>
<td width="50%" valign="top">
<h3>🕰️ What changed, and when</h3>
Every version of a machine's definition is kept, also changes made with <code>virsh</code>. The timeline puts lifecycle events, changes, snapshots, backups and alerts in one list: the answer to "it worked yesterday".
<br><br><img src="docs/screenshots/timeline.png" alt="A machine's timeline">
</td>
</tr>
<tr>
<td valign="top">
<h3>💾 Storage and networks</h3>
Directory, LVM (also thin), ZFS, btrfs, NFS, iSCSI, Ceph and LINSTOR pools; NFS, SMB and iSCSI targets found on the LAN and connected in one click. NAT, bridged (also on Wi-Fi, see [how that works](docs/wifi-bridge.md)), VLAN and VXLAN networks, and changes to the host's own network that undo themselves if you lose the connection.
<br><br><img src="docs/screenshots/storage.png" alt="Storage pools">
</td>
<td valign="top">
<h3>🛟 Backups that come back</h3>
Live backups without downtime, schedules with retention, restore as a new machine, checksums verified. Off-site copies with restic, Borg, Kopia, Proxmox Backup Server or rclone, locked against deletion if you like, and restore tests that prove a backup starts.
<br><br><img src="docs/screenshots/backups.png" alt="Backups">
</td>
</tr>
<tr>
<td valign="top">
<h3>🌐 Several hosts, one view</h3>
Join hosts with a one-time code: no shared database, no extra services. Live migration, a scheduler that balances load, maintenance mode, rolling upgrades, and high availability with quorum and fencing.
<br><br><img src="docs/screenshots/ha.png" alt="High availability">
</td>
<td valign="top">
<h3>🔐 Made for a shared host</h3>
Sign-in with Linux accounts (PAM), LDAP/AD or OpenID Connect, two-step sign-in, roles, permissions on single machines, projects with quotas, API tokens and a tamper-evident activity log. HTTPS by default.
<br><br><img src="docs/screenshots/updates.png" alt="Host settings: sign-in with LDAP">
</td>
</tr>
</table>

Everything else, from [the operating systems inside your hosts, machines and servers](docs/servers.md) and Proxmox VE or other platforms' servers on the same page to alerts, reports, Kubernetes clusters and imports from VMware, Proxmox, Hyper-V, Xen, OpenStack and the public clouds, is in **[the full feature list](docs/features.md)**.

<details>
<summary><b>More screenshots</b></summary>

| | |
|---|---|
| ![Overview](docs/screenshots/overview.png) | ![Machines](docs/screenshots/machines.png) |
| ![Machine settings](docs/screenshots/settings.png) | ![Snapshots](docs/screenshots/snapshots.png) |
| ![New machine](docs/screenshots/new-machine.png) | ![Networks](docs/screenshots/networks.png) |
| ![Cluster](docs/screenshots/cluster.png) | ![Resource pools](docs/screenshots/pools.png) |
| ![Reports](docs/screenshots/reports.png) | ![Insights](docs/screenshots/insights.png) |
| ![Light theme](docs/screenshots/light-theme.png) | ![Host settings](docs/screenshots/updates.png) |

<p align="center"><img src="docs/screenshots/mobile.png" alt="On a phone" width="260"></p>

<sub>Screenshots from the <a href="https://onurbaydas.github.io/VirtoMir/demo/">online demo</a> (VirtoMir 1.2, made-up hosts and machines). Dark, light and "match system" themes; works on phones too. The UI speaks English, Turkish, German, Spanish, French, Brazilian Portuguese and Russian.</sub>
</details>

## How it works

```mermaid
flowchart LR
  user["Browser · REST API<br/>Ansible · Terraform"] -- "HTTPS :8420" --> d["virtomird<br/>one Go binary, UI built in"]
  d -- "libvirt socket" --> lv["libvirt"]
  lv --> vm["QEMU/KVM machines<br/>and LXC containers"]
  d -- "UNIX socket" --> ce["Docker, Podman<br/>and containerd"]
  d -. "optional" .-> hv["Incus · Cloud Hypervisor · Firecracker<br/>KubeVirt · Xen · bhyve"]
  lv --> st["Storage pools<br/>dir · LVM · ZFS · btrfs<br/>NFS · iSCSI · Ceph · LINSTOR"]
  lv --> net["Networks<br/>NAT · bridges · VLAN · VXLAN"]
  d -- "PAM · LDAP · OIDC" --> auth["Sign-in"]
  d <-- "pinned HTTPS, one-time join code" --> peer["virtomird on<br/>other hosts"]
  d -- "/api/v1/metrics" --> prom["Prometheus · Grafana<br/>(optional)"]
```

- **One service, `virtomird`**, running as root because it talks to the system libvirt socket and checks passwords through PAM.
- **Its own state in `/var/lib/virtomir`**: certificate, metric history, settings, activity log. No database.
- **It never touches your existing machines on its own.** It reads what libvirt has and changes only what you ask for; every change is in the activity log.
- **It removes cleanly:** `sudo apt purge virtomir` deletes the service and its settings; your machines, disks, networks, backups and containers stay, and it says where.
- **It leaves the host's security to you:** a new installation answers only on `127.0.0.1`, does not let `root` sign in, and never changes your firewall or an existing libvirt network.

## Install

### Signed package repository (apt / dnf)

Releases are published to a signed repository, so updates come with `apt upgrade` / `dnf upgrade` (or the Update button in the UI):

```sh
# Debian / Ubuntu
sudo install -d -m 0755 /etc/apt/keyrings
sudo curl -fsSL -o /etc/apt/keyrings/virtomir.asc https://onurbaydas.github.io/VirtoMir/virtomir.asc
echo "deb [signed-by=/etc/apt/keyrings/virtomir.asc] https://onurbaydas.github.io/VirtoMir/apt stable main" | sudo tee /etc/apt/sources.list.d/virtomir.list
sudo apt update && sudo apt install virtomir

# Fedora / RHEL 10 (experimental)
sudo curl -fsSL -o /etc/yum.repos.d/virtomir.repo https://onurbaydas.github.io/VirtoMir/virtomir.repo
sudo dnf install virtomir

# Fedora 43+, EPEL 10, openSUSE: Fedora Copr, built from source for x86_64 and aarch64
sudo dnf copr enable onurbaydas/virtomir && sudo dnf install virtomir
sudo zypper addrepo https://copr.fedorainfracloud.org/coprs/onurbaydas/virtomir/repo/opensuse-tumbleweed/onurbaydas-virtomir-opensuse-tumbleweed.repo   # Leap 16: opensuse-leap-16.0
sudo zypper install virtomir
```

Then open `https://127.0.0.1:8420/` on the host and sign in as an administrator (groups `sudo`, `wheel` or `libvirt`). The browser asks you to accept the self-signed certificate once. The first admin to sign in is walked through what the host still needs: storage, a backup location, a first image.

A new installation is reachable from the host itself only, and `root` cannot sign in. Both are yours to change:

```sh
ssh -L 8420:127.0.0.1:8420 <host>          # from another computer, without opening anything

# or let your network reach it (/etc/sysconfig/virtomird on Fedora and RHEL), and open TCP 8420 in your firewall
sudo sed -i 's/127.0.0.1:8420/0.0.0.0:8420/' /etc/default/virtomird && sudo systemctl restart virtomird
```

`-root-login=true` in the same file lets `root` in. Hosts that were installed earlier keep their address and their sign-in when they are upgraded.

<details>
<summary><b>Debian / Ubuntu package</b></summary>

```sh
sudo apt install ./virtomir_1.7.0_amd64.deb   # or _arm64.deb; pulls libvirt and QEMU if missing
```

Every package does the host setup itself: it pulls in libvirt and QEMU/KVM, starts libvirt if it is not running, and starts `virtomird` (self-signed HTTPS) on `127.0.0.1:8420`. The firewall and existing libvirt networks are left as they are. Members of `virtomir-operator` and `virtomir-viewer` get fewer rights than admins. Flags (listen address, own certificate) go in `/etc/default/virtomird`, then `sudo systemctl restart virtomird`. `sudo apt purge virtomir` also deletes the settings in `/var/lib/virtomir`, but not the backups, containers, invoices and disk keys there; your machines are never touched. Build the package yourself with `scripts/build-deb.sh <version>` on Debian/Ubuntu (Go, Node, gcc, libpam0g-dev).
</details>

<details>
<summary><b>Fedora / RHEL package (experimental)</b></summary>

```sh
sudo dnf install ./virtomir-1.7.0-1.x86_64.rpm   # or .aarch64.rpm; Fedora 40+ / RHEL 10
```

Same service and port; flags go in `/etc/sysconfig/virtomird`. Update with `dnf` or from the UI. Built with `scripts/build-rpm.sh <version>`. With SELinux on, the package (and `install.sh`) loads a small policy module, `virtomir`: without it libvirt refuses virtomird ("Cannot find start time for pid") and QEMU cannot write backups. Storage pool folders and backup locations outside the usual places are given the label for VM images by VirtoMir itself.
</details>

<details>
<summary><b>Tarball (any Linux with systemd)</b></summary>

If libvirt and QEMU/KVM are missing, the installer adds them with apt or dnf. On openSUSE Leap and Tumbleweed, it installs the `kvm_server` and `kvm_tools` patterns with zypper; on Arch Linux and Manjaro, `qemu-full`, `libvirt`, `edk2-ovmf`, `swtpm` and `dnsmasq` with pacman (not tried on a fresh Arch install yet).

```sh
tar xzf virtomir_v1.7.0_linux_amd64.tar.gz
sudo ./virtomir_v1.7.0_linux_amd64/install.sh
```

The installer puts `virtomird` in `/usr/local/bin`, adds a PAM service (`/etc/pam.d/virtomir`) and a systemd unit, starts it and prints the address; it leaves the firewall as it is. The SELinux policy is loaded only when SELinux is enabled, so the default AppArmor setup needs no SELinux module.

- Reachable from other computers: `sudo ./install.sh --listen 0.0.0.0:8420`, and open TCP port 8420 in your firewall
- Upgrade: run the installer of the new release; it keeps your flags. Remove: `sudo ./install.sh --uninstall` (your VMs are not touched; `--purge` also deletes the settings, never backups).
- From GitHub directly: `sudo ./install.sh --download`.
</details>

<details>
<summary><b>Configuration</b></summary>

`virtomird` flags (in `/etc/default/virtomird`, `/etc/sysconfig/virtomird`, or `ExecStart` in `/etc/systemd/system/virtomird.service`):

| Flag | Default | Meaning |
|---|---|---|
| `-listen` | `127.0.0.1:8420` | address and port; `0.0.0.0:8420` for other computers |
| `-root-login` | `true` (new installations write `false`) | whether `root` can sign in |
| `-auth` | `pam` | `none` disables sign-in — development only |
| `-auth-group` | `libvirt,wheel,sudo` | besides root, who may sign in as admin (comma-separated groups) |
| `-operator-group` | `virtomir-operator` | members may run machines but not change them |
| `-viewer-group` | `virtomir-viewer` | members may look but change nothing |
| `-pam-service` | `virtomir` | PAM service name (`/etc/pam.d/<name>`) |
| `-session-idle` | `2h` | sign a browser out after it was unused this long (at least `1m`) |
| `-session-max` | `24h` | sign a browser out this long after it signed in, used or not (at least `-session-idle`) |
| `-witness` | — | run only as the HA lease witness of a two-host cluster on this address (e.g. `:8421`); the hosts name it `lease://<witness>:8421` |
| `-tls` | `auto` | `auto` (self-signed in `-state-dir`), `files` (`-tls-cert`, `-tls-key`), `off` (behind a TLS proxy) |
| `-tls-cert` | — | certificate file for `-tls files` |
| `-tls-key` | — | private key file for `-tls files` |
| `-fips` | `auto` | `auto` (follows the kernel's `/proc/sys/crypto/fips_enabled`), `on` or `off` (experimental) |
| `-state-dir` | `/var/lib/virtomir` | certificate, metric history, alerts, schedules, activity log, tokens, cluster membership, configuration history, machine timelines, quotas, LDAP/OIDC settings; default backup location (`backups/`) |
| `-name` | hostname | how this host is called in a cluster |
| `-libvirt-socket` | `/var/run/libvirt/libvirt-sock` | libvirt UNIX socket; left at this default, modular libvirt daemons are reached on their own sockets |
| `-update-repo` | `onurbaydas/VirtoMir` | GitHub repository whose releases the Updates card offers (`""` turns the check off; a private one needs `VIRTOMIR_GITHUB_TOKEN`) |
| `-ovn-nb` | the local one | OVN northbound database for the SDN, e.g. `tcp:10.0.0.11:6641` (the SDN is experimental) |
| `-image-catalog` | | your own entries for the cloud image catalogue (a file or https:// address), such as a mirror: [docs/image-catalog.md](docs/image-catalog.md) |
| `-guest-exec` | on | administrators may run programs and copy files in machines through the guest agent (Kubernetes clusters need it); `-guest-exec=false` refuses both |
| `-dr-experimental` | off | turns on disaster recovery (protection groups, recovery plans, failover); not tested on real hosts yet |
| `-otel-endpoint` | — | push metrics, the activity log, alerts and traces to an OpenTelemetry collector over OTLP/HTTP, e.g. `http://collector:4318` (headers such as a token: `OTEL_EXPORTER_OTLP_HEADERS`) |
| `-log-format` | `text` | the daemon's own log: `text` or `json` (one object per line, for [Vector, Fluent Bit or Promtail](contrib/logs/README.md)) |
| `-debug` | off | verbose logging |
| `-version` | — | print the version and exit |
</details>

<details>
<summary><b>Build from source</b></summary>

```sh
git clone https://github.com/onurbaydas/VirtoMir && cd VirtoMir
(cd web && npm ci && npm run build)                            # web UI, embedded into the binary
CGO_ENABLED=1 go build -tags pam -o virtomird ./cmd/virtomird  # needs gcc + libpam0g-dev
# or everything incl. a release tarball:
sh scripts/build-release.sh v1.2.0-dev
```

Without `-tags pam` the binary builds anywhere (also cross-compiled from Windows/macOS), but can only run with `-auth none`. Tags `v*` build and publish a release through GitHub Actions (`.github/workflows/release.yml`).
</details>

Security problems: please report them privately, see [SECURITY.md](SECURITY.md).

<a id="contribute"></a>
## Contribute

VirtoMir is built by one person, together with AI coding agents (their working rules are in [AGENTS.md](AGENTS.md), which is also the best map of the code for people). That is how it grew this fast, and it is why it needs more eyes and hands than a typical side project. **Every pull request is read and answered, and a first one is very welcome.**

**No server needed:** `cd web && npm install && npm run dev:demo` runs the whole UI against a pretend cluster, the same one as the [online demo](https://onurbaydas.github.io/VirtoMir/demo/). The daemon is plain Go: `go test ./...` runs anywhere, without libvirt.

| ⏱️ | Pick one | What you touch |
|---|---|---|
| **As long as you like** | Translate the UI (a partial translation helps too): [German](https://github.com/onurbaydas/VirtoMir/issues/107) · [Spanish](https://github.com/onurbaydas/VirtoMir/issues/108) · [French](https://github.com/onurbaydas/VirtoMir/issues/109) · [Russian](https://github.com/onurbaydas/VirtoMir/issues/110) · [Portuguese](https://github.com/onurbaydas/VirtoMir/issues/111) | one file of strings |
| **An evening** | An alert channel: [Telegram](https://github.com/onurbaydas/VirtoMir/issues/115) · [Matrix](https://github.com/onurbaydas/VirtoMir/issues/116) · [Gotify](https://github.com/onurbaydas/VirtoMir/issues/117) · [Pushover](https://github.com/onurbaydas/VirtoMir/issues/118) · [Teams](https://github.com/onurbaydas/VirtoMir/issues/114) | Go, one function and a test |
| **An evening** | The datastore browser: [sort](https://github.com/onurbaydas/VirtoMir/issues/95) · [filter](https://github.com/onurbaydas/VirtoMir/issues/96) · [drop files to upload](https://github.com/onurbaydas/VirtoMir/issues/97) | Svelte |
| **An evening** | [A `-version` flag](https://github.com/onurbaydas/VirtoMir/issues/100) · [machine list as CSV](https://github.com/onurbaydas/VirtoMir/issues/102) · [a man page](https://github.com/onurbaydas/VirtoMir/issues/104) | Go or docs |
| **A weekend** | install.sh on [openSUSE](https://github.com/onurbaydas/VirtoMir/issues/123) · [an AUR package](https://github.com/onurbaydas/VirtoMir/issues/124) | shell, packaging |
| **Any time** | Tests for the risky paths: [atomic files](https://github.com/onurbaydas/VirtoMir/issues/125) · [systemd watchdog](https://github.com/onurbaydas/VirtoMir/issues/126) · [reports](https://github.com/onurbaydas/VirtoMir/issues/127) · [ZFS replication](https://github.com/onurbaydas/VirtoMir/issues/128) | Go tests |

Not a coder? That helps just as much:

- 💬 **Tell us how it went** in [30 seconds, no account needed](https://tally.so/r/db904z).

- 🧪 **Run it** on Debian, an older Ubuntu, Rocky/Alma or Arch, and tell us what breaks in [#1](https://github.com/onurbaydas/VirtoMir/issues/1).
- 🔧 **Test what we cannot reach**: GPU passthrough, Ceph, real BMCs, VMware.
- 🔍 **Review the security-sensitive parts**: it runs as root and handles sign-in (`internal/auth`, `internal/api`). Report problems privately, see [SECURITY.md](SECURITY.md).
- 🌍 **Improve a translation** of this README in [`docs/i18n`](docs/i18n): they were written with an AI and native speakers will do better.
- 📣 **Tell someone** who runs a homelab or a few KVM hosts.

All [good first issues](https://github.com/onurbaydas/VirtoMir/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) · [CONTRIBUTING.md](CONTRIBUTING.md) · Ideas and questions in [Discussions](https://github.com/onurbaydas/VirtoMir/discussions) · Found a bug? [Open an issue](https://github.com/onurbaydas/VirtoMir/issues/new/choose).

Not on GitHub? Read-only mirrors on [GitLab](https://gitlab.com/onurbaydas/VirtoMir) and [Codeberg](https://codeberg.org/onurbaydas/VirtoMir); issues and pull requests live here.

## Roadmap

**Making what exists solid** comes first, above all the everyday single-host features: data safety (nothing in use is ever deleted, refusals before anything is changed), clear everyday flows with plain errors, advanced features one click deeper, and tests for the risky paths.

These arrived last and need the most real-world testing: servers of VMware, Hyper-V, oVirt, Nutanix and OpenStack, Kubernetes clusters on VirtoMir machines and a CSI driver, bare-metal host onboarding over iPXE, the Packer builder and Kubernetes operator, hyper-converged Ceph, SR-IOV, IP pools and dynamic DNS. Reports in [#1](https://github.com/onurbaydas/VirtoMir/issues/1) help the most.

## Thanks

<p><img src="docs/thanks/mega-bilgisayar.png" alt="Mega Bilgisayar" width="170"><br>With thanks to Mega Bilgisayar.</p>

<p align="center">
  <b>If VirtoMir is useful to you, a star helps others find it.</b><br><br>
  <a href="https://github.com/onurbaydas/VirtoMir/stargazers"><img src="https://img.shields.io/github/stars/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=e8b931&label=Star" alt="Star"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/fork"><img src="https://img.shields.io/github/forks/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=3b5bdb&label=Fork" alt="Fork"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/subscription"><img src="https://img.shields.io/github/watchers/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=2f9e44&label=Watch" alt="Watch"></a>
</p>

## License

VirtoMir is free software: **GNU Affero General Public License v3.0 or later**, see [LICENSE](LICENSE). You may use, study, change and share it; if you offer a changed VirtoMir to others over a network, you must offer them its source code too.

Copyright © 2026 Onur Baydas. For a commercial license without the AGPL's obligations, contact the author through GitHub. Contributions are welcome under the [Contributor License Agreement](CLA.md), which keeps both licenses possible.
