# Operating systems

*Beta.* **Operations → Operating systems** manages what runs *inside*: this host, its machines, and other Linux servers.
Nothing is installed on them.

## How a server is reached

| Server | Way in | What you do |
|---|---|---|
| This host | directly | nothing |
| A machine with the QEMU guest agent | through the agent, also without a network | nothing |
| A machine whose agent runs no programs | SSH | sign in once |
| Any other Linux server | SSH | add its address |

SSH asks for the password once. VirtoMir shows the identity of the server before the password is sent, leaves this host's key
there and forgets the password; only where `sudo` asks for one is it kept, encrypted.

Two things need SSH even for a machine of this host:

- **Fedora, RHEL and their relatives**: SELinux keeps the guest agent from seeing or changing much, and RHEL's agent does not run
  programs at all. VirtoMir says so and offers the sign-in.
- **A terminal**: the guest agent runs commands, but has no terminal.

**Windows** machines answer through the guest agent with services, processes, the event log, updates and a shell.

## What is there

- **System**: name, time, language, kernel settings and modules, restart; services and timers (also new ones), processes,
  the journal and log files, packages, updates and repositories, automatic updates, users, groups, SSH keys, cron,
  files with an editor, upload and download, a shell
- **Disks**: partitions, file systems, `fstab`, network folders, swap, LVM with snapshots, software RAID, quotas, SMART, iSCSI
- **Network**: addresses, routes, DNS, VLANs, bonds and bridges through netplan, NetworkManager, systemd-networkd, ifupdown or
  wicked; open ports and who listens; firewalld or ufw
- **Security**: SSH settings, certificates (Let's Encrypt or your own), Fail2ban, SELinux and AppArmor, and a check of the
  settings that matter most
- **Containers** of Docker, Podman and containerd inside the machines, also all servers in one list, and Compose projects with
  a check for newer images
- **Software**: Nginx sites, Apache, Caddy, HAProxy, PHP; MariaDB/MySQL, PostgreSQL, Redis, MongoDB with users, queries, dumps and
  restores; Samba, NFS, FTP; WireGuard, BIND, Postfix, OpenLDAP, Samba AD
- **Several at once**: updates, a service, a command or a file on the servers you tick
- **Watching**: tick *Watch* and failed services, full disks, certificates about to expire and waiting updates become alerts

## What keeps you safe

- A change to the **network, the firewall or SSH** is on trial: unless you keep it within 90 seconds, the server itself puts the
  old state back, also when nothing can reach it any more.
- Every edited file shows a diff first, is checked by its own program where there is one (`nginx -t`, `sshd -t`, `visudo -c` …), and
  keeps its earlier versions to go back to.
- A disk that is mounted, part of LVM, RAID or a pool, or that holds data is refused; so is stopping or removing what the
  connection hangs on.
- Every change is in the activity log.

## Who may

Administrators. Others get single servers, on the server's page under *Permissions*: *See* (system, services, updates) or *Operate* (also start and
stop services, install updates, read logs and processes). Everything that is as good as root stays with administrators. Rights on a
machine or on the whole cluster do not reach inside.

`-server-admin=false` turns all of it off for a host. `-guest-exec=false` turns off only the way through the guest agent.

## Differences between systems

- **Alpine and others with OpenRC** in place of systemd: services, logs (from syslog) and changes on trial work the same. Timers and
  units of your own need systemd. Disk tools Alpine leaves out (`lsblk`, `wipefs`, `sfdisk`) are installed with the first change.
- **RHEL, AlmaLinux, Rocky**: software that is not in their own repositories comes from EPEL, which VirtoMir adds when you install it.
  They have no package of Docker; Podman takes its place, also for Compose projects.
  Their Samba is built without the domain controller, so Samba AD is not offered.
- **MongoDB** comes from MongoDB's own repository, which is added when you install it, and only where MongoDB makes packages: Debian,
  Ubuntu LTS, the RHEL family and SLES 15. Elsewhere it is not offered.
- **Samba AD** is not offered on Arch. A domain brings its own DNS server, so none may run on that server before.
- **OpenLDAP**: where the example configuration has the well-known password `secret`, VirtoMir takes it out before the first start.

## Tested on

Each of these was tried on a real system, in a virtual machine:

| | Basics, services, network cut-off | Disks | Security, databases | Containers | MongoDB | Samba AD, OpenLDAP | Certificates (ACME) |
|---|---|---|---|---|---|---|---|
| Debian 13 | yes | yes | yes | yes | yes | yes | yes |
| Fedora 44 | yes | yes | yes | yes | – | no | no |
| AlmaLinux 10 | yes | yes | yes | Podman | yes | OpenLDAP | yes |
| openSUSE Leap 16.1 | yes | yes | yes | yes | – | yes | yes |
| Arch | yes | yes | yes | yes | – | OpenLDAP | yes |
| Alpine 3.24 | yes | yes | yes | yes | – | yes | yes |

"–": not offered there; "no": not tried. Windows 11 and Windows Server 2025 (Core) were tried through the guest agent. The certificates
came from a test server that speaks the protocol of Let's Encrypt, not from Let's Encrypt itself. RHEL itself, Ubuntu and SLES were not
tried.
