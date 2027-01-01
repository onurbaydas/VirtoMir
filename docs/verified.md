# Verified on, and how releases are made

What VirtoMir has been run on, and what every change goes through before it reaches you. Each row was run on the
real software, not on a mock.

## In production

A bare-metal Ubuntu 22.04 server with bonded network cards (libvirt 8.0, QEMU 6.2) runs four production machines under VirtoMir.

## Hosts

| | Verified |
|---|---|
| Host systems | Debian 13, Ubuntu 22.04 and 26.04, Fedora 44 |
| Packages | The `.deb` on Debian 13 and the `.rpm` on Fedora 44, from the signed repositories |
| Clusters | Two Debian 13 hosts with nested KVM: joining, live migration, a rolling update with machines moving away and back |
| Installation over the network | An empty UEFI machine gets Debian 13 and VirtoMir, and joins the cluster |
| Private networks (OVN) | DHCP, routing, security groups, load balancer, floating addresses and live migration across two hosts |
| NVMe over TCP | A volume offered to another host; the connection survives a restart of the target while it is written to |
| Going back in time | A host is switched off hard; its machine runs on at the other one with its disks and its memory |
| Boot trust | Hosts with a virtual TPM 2.0 check each other and report a changed kernel |

## Other platforms

| | Verified |
|---|---|
| Servers of other platforms | Proxmox VE 9.3, XCP-ng 8.3, plain KVM over SSH |
| Operating systems over SSH | Debian 13, Fedora 44, AlmaLinux 10, openSUSE Leap 16.1, Arch, Alpine 3.24 ([by function](servers.md#tested-on)) |
| Operating systems through the guest agent | Windows 11, Windows Server 2025 |
| Containers | Docker 29 over TLS, k3s 1.34, Podman, Incus containers |
| GPU jobs | NVIDIA with Podman |
| Tunnels | IPsec between Debian 13 and Fedora 44, Headscale 0.29 |

Integrations that are not listed, among them the public clouds, are covered by automated tests against the vendor's documented
API. Ran VirtoMir on something else? [Add it with a test report](https://github.com/onurbaydas/VirtoMir/issues/new?template=test_report.yml).

## What every change goes through

- More than 1,600 automated Go tests, run with the race detector, and tests and type checks of the web interface
- Static analysis with CodeQL, `go vet` and ShellCheck
- [OpenSSF Scorecard](https://scorecard.dev/viewer/?uri=github.com/onurbaydas/VirtoMir) and the [OpenSSF Best Practices badge](https://www.bestpractices.dev/projects/16980), both public

## What every release carries

- Checksums signed with the key of the package repositories; VirtoMir refuses an update whose signature does not fit
- Binaries for amd64 and arm64, built by GitHub Actions from the tagged source
- Source code under the AGPL-3.0, with every build log public

## How it treats your host

- It never changes machines by itself: it reads what libvirt has and changes what you ask for
- Every version of a machine's definition is kept, with the difference and a way back
- Network changes undo themselves if the connection is lost
- New installations listen on the host itself only, and `root` cannot sign in
- Removing the package leaves machines, disks, networks and backups where they are

Security reports are answered within 72 hours: [security policy](https://github.com/onurbaydas/VirtoMir/security/policy).
