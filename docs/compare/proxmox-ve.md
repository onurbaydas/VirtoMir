# VirtoMir and Proxmox VE

Both manage KVM virtual machines in the browser. The difference is where they start: **Proxmox VE is an operating
system for the whole server. VirtoMir is a package you install on the Linux that server already runs.**

| | VirtoMir | Proxmox VE |
|---|---|---|
| Installation | A package for Debian, Ubuntu, Fedora, RHEL and openSUSE | Its own distribution based on Debian; it can also be put on a plain Debian, which it then takes over with its own kernel |
| Below it | libvirt and QEMU of your distribution | Its own management stack, QEMU and kernel |
| Machines made with `virsh` or virt-manager | Appear as they are | Have to be imported |
| Containers | LXC through libvirt; Docker, Podman and containerd | LXC, integrated deeply; made from OCI images too (since 9.1) |
| Several hosts | Join with a one-time code, pinned HTTPS between them | Corosync cluster |
| High availability | Yes, not yet tried on real BMC hardware | Yes, in production for many years |
| Backups | Live, scheduled, off-site with restic, Borg, Kopia, rclone or Proxmox Backup Server | vzdump and Proxmox Backup Server, with deduplication |
| Ceph | Uses existing clusters and can set one up | Integrated, in production for many years |
| Manages the other | Adds Proxmox VE servers and shows and runs their machines | No |
| Paid support | No | Yes, by subscription |
| License | AGPL-3.0 | AGPL-3.0 |

## Choose Proxmox VE when

- the server is only there for virtualization and you can set it up for that;
- you need a product with many years in production, paid support and a large community;
- you depend on Proxmox Backup Server's deduplicated backups or on integrated Ceph at scale.

## Choose VirtoMir when

- the server already runs a Linux you want to keep, with services of its own;
- you already have machines in libvirt, or use tools that speak libvirt;
- you want every libvirt setting reachable, with a diff before saving and a history of every change;
- you want Proxmox VE, plain KVM hosts and other platforms on one page.

VirtoMir is young and written by one person. Its status, and what has been tried on real systems, is in the
[README](https://github.com/onurbaydas/VirtoMir#readme).

## Both together

VirtoMir adds a Proxmox VE server by its address. Its machines are then listed next to your KVM machines, with power,
console, snapshots, backups and hardware. Machines can also be copied from Proxmox VE to KVM and back. See
[all features](../features.md).
