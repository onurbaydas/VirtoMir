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

**Windows** machines answer through the guest agent with services, processes, the event log, updates and a shell; tried on Windows 11.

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

## Tested on

Debian 13 and Fedora 44 (SELinux enforcing), each over SSH, as the host itself, and Debian also through its guest agent. Not tested on real
servers: openSUSE, Arch, Alpine, RHEL itself, Windows Server, MongoDB, Samba AD, OpenLDAP and certificates from Let's Encrypt.
