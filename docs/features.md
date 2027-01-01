# VirtoMir features

Everything VirtoMir does, in one list. The [README](../README.md) has the short version, screenshots and how to install it.

## How the interface is organised

What you use every day on one host is always in front: **Overview, Machines, Storage, Networks, Backups, Alerts and Hardware**. Everything else is one click deeper, never gone:

- The sidebar's **Operations** group (insights, reports, compliance, content library, activity), **Datacenter** group (cluster, Ceph, SDN, physical network, Kubernetes, bare metal; open by default once hosts are joined) and **Self-service** group (projects, catalog) fold open on demand. Experimental pages are marked *beta*. The command palette (Ctrl+K) reaches every page.
- A machine has six tabs: **Overview, Console, Settings, Hardware, Snapshots, Backups**. Its firewall, change history, timeline and XML are under **Advanced**.
- The new-machine wizard asks only what every machine needs. Projects, resource pools, GPU pools, SDN subnets, IP pools and storage policies appear when they are set up.
- Host-wide settings (updates, sign-in with LDAP/OIDC, quotas, integrations, the host setup) are on **Host settings**, the gear in the sidebar footer (admins only). Your own role, two-step sign-in and API tokens are on **Account**.

## Features

### Machines

- Live overview of host and machines, updated every second
- **Nothing to install by hand**: a feature that needs a tool the host lacks (restic, FRR, dnsmasq + iPXE, cephadm + podman) shows an **Install it** button (in a cluster: **Install on every host**, on each member that lacks it); VirtoMir runs apt or dnf itself and shows the progress as a task
- New-machine wizard: install from an ISO, start from a **cloud image with cloud-init** (user, password, SSH keys), or boot an existing disk. Linux, Windows (UEFI + Secure Boot + TPM 2.0) and "other" profiles with sensible defaults
- Start, shut down, reboot, pause, force off, hard reset, **save to disk** (resume exactly where it was) — one by one or **in bulk**
- Rename, **clone** (full copies, new identity, runs in the background), delete (optionally with its own disks — never shared ones)
- **Templates**: turn a machine into a template — a running one with the guest agent is made anonymous (machine ID and SSH host keys, or sysprep on Windows), shut down and converted by VirtoMir itself — and create new machines from it in seconds — **linked clones** (store only their own changes) or full copies, with optional cloud-init
- **Inside a running machine**, through the QEMU guest agent: its system, addresses, users and disk usage, a new password, **run a command** and see its output, and **copy a file in or out** (up to 256 MiB). Administrators only, always written to the activity log with the command or path, and `-guest-exec=false` turns commands and files off for the whole host
- **Console in the browser**: graphical over VNC (noVNC) or **SPICE** (spice-html5: resolution follows the window, shared clipboard with the guest agent) and serial, also full-screen
- **Settings form** for CPU (topology, model), memory (balloon), boot order, firmware — with a **"review changes" XML diff** before saving; vCPUs and memory are applied live where possible
- **Tuning**: CPU and emulator pinning, huge pages, NUMA memory policy
- **XML editor** for everything else, validated by libvirt
- **Configuration history**: every version of a machine's definition, recorded from libvirt's events — also changes made with `virsh`, live-only changes on running machines, and a warning when `/etc/libvirt/qemu/*.xml` was edited but not loaded — with a diff and one-click restore
- **Timeline**: everything that happened to a machine in one list — what was done through VirtoMir and by whom, changes made outside it, when it started, stopped, crashed or was paused and why (a full pool, a kernel panic, a shutdown from inside the guest), its snapshots, backups and alerts — with a jump to the exact change. The answer to "it worked yesterday: what changed?"
- **Hardware**: add/remove disks and network adapters (hot-plug), insert/eject ISOs, **grow disks**
- **Storage QoS & SLAs**: guarantee and cap I/O bandwidth (`read_bytes_sec`, `write_bytes_sec`) and IOPS (`read_iops_sec`, `write_iops_sec`, burst ceilings) per virtual disk using QEMU `<iotune>`, applied live without guest downtime
- **Storage rules** *(experimental)*: say what the disks of a machine must be like (copies, tier, pools, limits, encryption); VirtoMir shows what does not fit and [corrects it with one click](storage-rules.md). Busy disks are proposed for fast pools and idle ones for cheap pools, or moved at night, and a disk that slows its neighbours down can be limited for a while
- **Disks encrypted with your own keys** *(experimental)*: LUKS per disk, keys on the host, in Vault or OpenBao, or on a KMIP key server; lock, change or destroy a key, backups stay encrypted, and a [password-protected recovery file](storage-rules.md) for when the key service is gone
- **Confidential Computing**: machines with encrypted memory (**AMD SEV / SEV-SNP**, **Intel TDX**) on hosts whose CPU and firmware offer it; VirtoMir reads what the host supports from libvirt and only offers that
- **System Containers**: Linux system containers on libvirt LXC next to the virtual machines — Debian, Ubuntu or Alpine from images.linuxcontainers.org (checked against SHA-256), unprivileged (container root is an unprivileged user on the host), on the same virtual networks, with live CPU and memory, the text console, start, shut down, reboot and delete (needs `libvirt-daemon-driver-lxc`). Snapshots and backups, a cold move to another host, CPU and disk weights, a graphics card shared with the host *(not tested on a real card)*, and nesting (Docker inside) when an admin allows it
- **Containers from registry images** without Docker: name an image of Docker Hub, GHCR or another registry (`nginx`, `ghcr.io/owner/app:1.2`) and it runs as a container next to the machines, on the same networks, with its variables, command, output and restart rule. Every layer is checked against its digest
- **Profiles**: settings that many machines share (CPU, memory, networks, extra disks, firewall, high availability, cloud-init). Change the profile, see what differs on each machine, apply it to all; running machines take what they can at once. A disk is never taken away
- **Application containers (Docker, Podman, containerd)**: the engines a host already has, on one Containers page next to its LXC containers. VirtoMir keeps nothing of its own: it asks the engine, so what you do with `docker`, `podman`, `nerdctl` or Compose shows up by itself. Start, stop, restart, pause; a new container from just an image name (ports, volumes, host folders, variables, limits and network from lists); live CPU and memory, the log, a shell in the browser; images, volumes and networks with who uses them; Compose projects started and stopped as one; clean-up of what is unused. Docker and Podman are installed with one click. Reading is for viewers (the values of environment variables are hidden from everyone but admins), start/stop and logs for operators, creating, deleting and shells for admins. Ceph daemons and Kubernetes pods are shown but not changed from here. containerd needs `nerdctl` for changes (without it containers are only listed); Podman before 5 cannot keep changed limits and says so. Rootless engines of single users are not shown.
- **Servers of other platforms** (Datacenter → Servers and platforms → *Add server*): give an address, a user and a password; VirtoMir finds out what runs there and manages it, next to this host's own machines. A scan finds the servers of the network
  - **Proxmox VE 9.3**, **XCP-ng 8.3** and plain **KVM/libvirt hosts** were tried on real installations of one host each; **VMware vSphere/ESXi**, **Hyper-V**, **oVirt**, **Nutanix AHV** and **OpenStack** are experimental: tried against stand-ins of their API only
  - The certificate or SSH key is shown before the password goes anywhere, and a changed one is refused. Proxmox VE's password is exchanged for an API token of its own; over SSH it is used once, to leave a key. What is kept is encrypted. A vCenter, a Proxmox VE cluster or an XCP-ng pool brings all its hosts
  - One list with search and a filter by platform. A server that does not answer keeps its last known machines, marked, and raises an alert
  - What each platform can do: power, create, clone, change CPU, memory, disks and network, snapshots, the screen or a text console in the browser, charts, move to another host of the same cluster. What it cannot is not offered
  - Backups by hand or on the same schedules, with the same retention and off-site copies; a backup opens as a new KVM machine. *Copy here* and *Copy to* move machines between the platforms and KVM without typing the sign-in again
  - Roles, projects, quotas and rights on single machines, the activity log and the reports cover them; so do the [command line](cli.md), the Terraform data source `virtomir_platform_machines` and the Ansible module `virtomir_platform_machine`
  - **A KVM host can also get VirtoMir itself**: it is installed over SSH from the package repository and joins the cluster
  - Not possible: live migration between platforms, and changes on an ESXi with the free licence, whose API only reads
- **Machines of public clouds** (experimental): add an account of **AWS, Azure, Google Cloud, Oracle Cloud, Hetzner, DigitalOcean, Vultr, Akamai (Linode) or Scaleway**, and its machines are in the same list as all the others, with **what they cost a month** at list prices and the sum per account. Make new ones by region, size and price, change the size, take snapshots, open ports in the cloud's firewall and keep a public address ([accounts, rights and limits](clouds.md)); tested against made-up answers of every cloud, not with real accounts yet
- **A host that only manages others**: the packages no longer need libvirt or QEMU. `apt install --no-install-recommends virtomir`, `dnf install --setopt=install_weak_deps=False virtomir`, or `install.sh --manager-only`; the pages for local machines hide themselves until libvirt is there
- **Other hypervisors** (Datacenter → Servers and platforms → Hypervisors): machines that do not run on this host's QEMU/KVM, on a page of their own, with the state, addresses, power, a console in the browser, create and delete. The hypervisor keeps the truth, so what its own tools do shows up by itself. QEMU/KVM stays the one with everything (backups, hardware changes, live migration)
  - **Incus**: its containers and virtual machines in every project, with snapshots; new ones from Incus' public images; also the Incus of another host, connected with a trust token *(not tested on a real remote one)*. Containers were tried on a real Incus, its virtual machines not yet
  - **Cloud Hypervisor** (experimental): through libvirt's `ch` driver, on KVM or, where the host is the root partition of Microsoft's hypervisor (`/dev/mshv`), on that
  - **Firecracker** (experimental): microVMs from a kernel and a root file system; VirtoMir downloads Firecracker and its Ubuntu image (pinned by SHA-256) and runs each machine in its own locked-down systemd unit. They live in `/var/lib/virtomir-microvm` and stay when VirtoMir is removed
  - **crosvm** (experimental): the same, with a `crosvm` you installed
  - **KubeVirt** (experimental): the machines of a Kubernetes cluster, through this host's own (k3s, RKE2, kubeadm) or a kubeconfig you paste; new ones from KubeVirt's container disks, on a data volume
  - **Xen** and **bhyve** (experimental): through libvirt, usually on a host of their own (bhyve needs FreeBSD), reached over SSH with this host's root key
- **PCI/USB passthrough** with an IOMMU group view and safety checks (devices the host needs are refused, with the reason); when the IOMMU is off, one click puts it on the kernel command line of this host or of every host (GRUB, grubby or systemd-boot; VirtoMir checks the generated boot entry before it asks for the reboot), then a reboot; a host whose kernel has it on already is left alone
- More devices from the Hardware tab: **shared folders** (virtiofs), **vGPU slices** (mediated devices, created on the Hardware page), **clipboard sharing**, video model and **up to 4 monitors**, watchdog, TPM 2.0, random number generator — hot-plugged where possible, otherwise from the next start (and it says which)
- Expert **QEMU command line** (extra arguments and environment), clearly marked as such
- **Import**: OVA appliances, a libvirt domain XML, or a disk image already on the host
- **The whole machine as one file**: export disks, firmware settings, TPM and definition as `.vm.tar.zst`, also while it runs, and import it here or elsewhere ([the format](machine-archive.md)); or copy it straight to **another VirtoMir** outside the cluster
- **From VMware** (experimental): read the inventory of a vCenter or a standalone ESXi host and convert its machines with `virt-v2v` — not tested on real VMware hardware yet, only against VMware's API simulator
  - **Running machines**: the disks are copied while they work; at the switch-over, right away or at a time you choose, they are shut down there (VMware Tools must run in them), the last changes are copied and they start here. Needs Changed Block Tracking and room for the disks twice until it is done; not from vSAN or vVols, and not with snapshots
  - **Templates and content libraries** of vCenter become templates here
- **From Proxmox VE, XCP-ng / XenServer, Hyper-V and VMware Workstation, Fusion or Player** (experimental): lists the machines, says what stands in the way of each (running, checkpoints, paravirtualized, on another node) and copies the switched-off ones you tick: disks, processors, memory, BIOS or UEFI, Secure Boot, TPM and adapters with their MAC addresses, onto the networks or bridges you choose. The source is only read
  - Proxmox VE over SSH, from any storage it has (LVM-thin, ZFS, Ceph, files, linked clones), with the UEFI boot entries
  - XCP-ng, XenServer and Citrix Hypervisor through their own API; the password is not kept, and an unknown certificate is shown for you to compare
  - Hyper-V over the SSH server of Windows (VHD and VHDX)
  - VMware Workstation, Fusion and Player from the machine's folder on this host, split disks and snapshot chains included
  - **oVirt / RHV, Nutanix AHV, OpenStack, another libvirt host** (also HPE VM Essentials), and VirtualBox, Parallels and UTM folders, sent from your computer if need be
  - **Backup files**: Proxmox's `vzdump`, Xen's `.xva` and Hyper-V exports, without the old host
  - **Public clouds** (copies): AWS, Azure, Google Cloud and Oracle Cloud, and copies back to them as an image ([which rights it needs](clouds.md))
  - **Copies to Incus and KubeVirt** connected here
  - Tried with a real SSH server, `qemu-nbd`, `qemu-img`, libvirt and PowerShell, and against stand-ins of every other platform's API; not yet against a real Proxmox, Xen, Hyper-V, oVirt, Nutanix or OpenStack, nor with a paid cloud account
- **Snapshots** as a tree: take, revert, delete
- **Backups**: live (no downtime) or offline, restore as a new machine; **automatic snapshots and backups** on a schedule with retention; the schedules go with a machine that moves to another host; the Backups page lists the machines without automatic backups (one click protects them) and the automatic backups whose last run failed
  - **Consistent**: with the QEMU guest agent in the machine, its file systems are flushed and frozen for the moment a live backup begins (Windows does it through VSS, so SQL Server and the like write out too). Every backup says whether that worked, and why not if it did not
  - **Scripts before and after**: the guest agent runs them itself. On Linux put executables into `/etc/qemu/fsfreeze-hook.d/` (called with `freeze` before and `thaw` after, for example to lock and unlock a MySQL server) and turn them on in `/etc/qemu/qemu-ga.conf`: `[general]`, then `fsfreeze-hook=/etc/qemu/fsfreeze-hook`. Snapshots need none of this: they keep the memory too
- **Off-site copies** with **restic, Borg, Kopia, Proxmox Backup Server or rclone** — to S3 (or MinIO, Wasabi, Ceph RGW …), Backblaze B2, Azure, Google Cloud Storage, SFTP, a REST server, a Borg server or a disk, and with rclone to Google Drive, OneDrive and 70 others; every scheduled backup can be copied right after it is made, with its own retention, and brought back with one click. All but plain rclone remotes are encrypted
  - **Locked copies**: on S3 with Object Lock nobody can delete a copy for the days you choose, not even with this host's keys; append-only repositories are respected
  - Proxmox Backup Server was only tried against a stand-in of its client so far. Its encryption key is made on this host: download it and keep it elsewhere
- **Restore tests**: on a schedule the newest backup is restored, started without a network, checked and deleted again; a backup that does not come up raises an alert
- **Start from a backup** *(experimental, [how it works](instant.md))*: a machine runs from its backup within seconds, without copying it first; the backup is never written to. Move it to its pool while it runs, or throw it away
- **Files, mail and databases out of a backup** *(experimental, [how it works](instant.md))*: a file or folder, one message or a whole mailbox (Maildir, mbox), a database or a single table of MariaDB, MySQL, PostgreSQL or MongoDB, without restoring the machine
- **Go back in time** *(experimental, [how it works](go-back-in-time.md))*: every write of a machine, or a state every few minutes, is kept for hours or days on other storage; choose a moment on a slider and get a new machine of it, or put the machine back with its present disks kept. With a second copy on another member of the cluster, or on an NFS pool, another host can make the machine again after a crash, with about a second lost; if its memory is kept too, it runs on there from the last saved moment instead of starting anew
- **Proof that backups work** *(experimental)*: backups of one machine, several or a recovery plan start in a network that leads nowhere; their ports, services and web pages are asked through the guest agent, the screen is photographed, and a dated report is kept. By hand or on a schedule
- **Backups that look encrypted** *(experimental)*: each new backup is compared with the machine's own past; when it looks like ransomware was there, the last clean backup is named and kept
- **Backup API** for other backup software: whole disks or only what changed since the last time, over HTTPS with a token that can do nothing else ([the API](backup-api.md), [which products](backup-products.md)); with a plug-in for **Bareos**
- **Firewall per machine**: in/out rules by protocol, port and IPv4/IPv6 address, default policies and anti-spoofing — enforced on the host (libvirt network filters), so the guest cannot switch it off; applied live
- **As code**: the new-machine form shows its exact API request (curl, Ansible) and an equivalent `virt-install`

### Monitoring

- Per machine: CPU, per-vCPU load, disk throughput / IOPS / latency, network traffic, guest-reported memory
- Host CPU, memory, physical disk and network throughput
- **History** for 1 h, 6 h, 24 h, 7 days and 30 days — kept by VirtoMir itself, no Prometheus needed
- …and a **Prometheus endpoint** (`/api/v1/metrics`) for those who have one, with ready-made **Grafana dashboards** (host overview, one machine; also on grafana.com as [26096](https://grafana.com/grafana/dashboards/26096-virtomir-overview/) and [26097](https://grafana.com/grafana/dashboards/26097-virtomir-machine/)) and **Prometheus alert rules** in [`contrib/`](../contrib/README.md); the whole API is described by **OpenAPI** (`/api/v1/openapi.json`)
- **SNMP** for LibreNMS, PRTG, SolarWinds and the like: host, machines, pools and cluster members below the host's own `snmpd`, with a [MIB](../contrib/snmp), and alerts as traps (v2c, or v3 signed and encrypted). The MIB uses a placeholder enterprise number until VirtoMir has one of its own from IANA
- **Alerts** with sensible defaults (host overloaded, machine crashed, pool filling up, BGP neighbour lost, libvirt down) — to a webhook, Slack, Discord, ntfy, e-mail or as an SNMP trap
- **Host hardware**: vendor, model, BIOS, temperatures, fans and power from the host's own sensors; GPUs with load, memory, temperature and power (NVIDIA, AMD)
- **Busiest machines** right now, and "would N more machines fit?" from live numbers (with an N+1 check in a cluster)
- **Reports**: capacity, machine inventory and backup compliance over the whole cluster — HTML (prints to PDF), CSV or JSON, on demand or on a schedule; **documentation that writes itself**: hosts, networks, storage and every machine with its description, disks, addresses and backups, and what changed since the last one, as HTML or Markdown for a wiki
- **Insights**: capacity forecasts (when a host or pool runs full), right-sizing suggestions for machines that ask for more than they use, and alerts when a machine's metrics leave their usual range
- **Hardware health** *(experimental, [how it works](host-health.md))*: disks, memory, fans, temperatures, power supplies, pools and links judged by their trend: what will probably fail, how soon, and a notice. In a cluster a failing host can be emptied, by hand or, if you switch that on, by itself
- **Switch empty hosts off** (experimental): and on again through the BMC or Wake-on-LAN, by hand or by itself when the others have room or fill up; machines can be moved together first so that a host gets empty ([details](host-health.md#switching-empty-hosts-off))
- **Application checks** *(experimental)*: a port, a web address, a service or a heartbeat of a machine; when it stops answering the service is restarted, then the machine, then it moves to another host, with daily limits
- **Why is it slow?** *(beta, [how it works](diagnose.md))*: one sentence with the likely cause, one remedy and the measurements behind it, for a machine or a host; a button applies it where that is one safe change
- **Incidents** *(beta)*: alerts that belong together as one, with the likely root first and what was changed shortly before
- **What happens if…** *(beta)*: what stops and what goes on when a host, storage pool or network is switched off, and whether the other hosts have room when any one dies
- **Compliance**: security checks of every host (sVirt confinement, SSH root login, host firewall, kernel pointer hiding, core dumps, time sync) with the FIPS mode shown, and a tamper-evident activity log that can be verified; what this host can show for KVKK, ISO/IEC 27001 and PCI DSS, control by control, and what is left to you ([details](standards.md))
- **Boot trust** *(experimental, [how it works](attestation.md))*: the hosts of a cluster check each other's TPM and raise an alert when one started another firmware, boot loader, kernel or command line than what was accepted; confidential machines (AMD SEV-SNP, Intel TDX) prove with their processor that the host cannot look in; `virtomir attest` does both from your own computer
- **Approvals** *(experimental)*: deleting machines, disks or backups, switching firewalls off, changing users and other powerful actions can wait for a [second administrator](approvals.md); each runs once, with the rights the requester has then, and running one without approval alerts everybody
- **Rights for a limited time**: “operate this machine until 18:00”, given by an administrator or asked for with a reason; they end by themselves
- **Transparent Memory Deduplication (KSM)**: monitor and control Kernel Samepage Merging (`/sys/kernel/mm/ksm`), automatically sharing identical memory pages across virtual machines and displaying live saved GiB
- **Log forwarding**: every entry of the activity log also goes to syslog / a SIEM (**RFC 5424** over UDP, TCP or TLS: Splunk, QRadar, rsyslog), **Graylog** (GELF), **Grafana Loki** or **Elasticsearch / OpenSearch**, with host, user, action and machine as searchable fields
- **A cloud as the second site** (experimental): copies of chosen machines lie ready in AWS, Azure, Google Cloud or Oracle Cloud and are started there with a click; rules make extra machines in any of nine clouds while this host is busy, and delete them afterwards ([Cloud standby](cloud-standby.md))
- **Containers elsewhere** (experimental): Docker and Podman of other hosts over TLS, Kubernetes clusters by kubeconfig or found in the cloud accounts (EKS, GKE, AKS) with logs, shells and YAML, services of Cloud Run and ECS, and sign-ins to private registries ([Containers elsewhere](containers-elsewhere.md))
- **Desktops for people** (experimental): a pool makes desktops from a template and keeps some ready; each person opens theirs in the browser, and it is kept for them or made anew every time ([Desktops](desktops.md))
- **Language models** on your own card or processor: one click sets Ollama up in a container, programs reach it through VirtoMir with a key that can do nothing else; and a **queue for GPU jobs** that start when a card is free ([Models and GPU jobs](gpu-work.md))
- **Electricity**: what each host draws (from its BMC, mainboard or processor, or worked out from the load), which machine causes how much of it, kWh per day, cost and CO₂ ([Electricity](energy.md))
- **Uptime checks**: `GET /readyz` (no sign-in) says whether libvirt answers, the state directory is writable and, with high availability, whether there is quorum; a heartbeat to **Healthchecks.io**, **Better Stack** or **Uptime Kuma** every minute lets them notice a dead host that nothing can reach
- **OpenTelemetry**: `-otel-endpoint` pushes the metrics, the activity log, alerts, and traces of API requests and background jobs (a slow migration or backup shows in Jaeger or Tempo) to any OTLP/HTTP collector; a Zabbix template and configs for Telegraf, Netdata, Datadog, New Relic, Elastic and Grafana Cloud are in [`contrib/`](../contrib/README.md)

### Storage & networks

- **Image catalogue**: pick Debian, Ubuntu, Fedora, AlmaLinux, Rocky Linux, Alpine, Arch or openSUSE by name; the host downloads the newest official build, checks it against the published checksum and keeps it ([details](image-catalog.md))
- Storage pools and volumes, **ISO / cloud image upload** with progress, grow volumes
- **Bridged networks on any host interface** (wired, Wi-Fi, bonds, VLANs, internal bridges): a wired port gets a bridge made for it; on **Wi-Fi** machines are bridged the way VirtualBox and VMware Workstation do it: they get their address from the LAN's own DHCP server and are seen on the LAN by it, while their frames go out with the host's MAC address (IPv4 only; the host watches its gateway and removes the bridge if it ever loses it)
- Virtual networks (NAT, isolated, routed, bridged) with **IPv4 and IPv6** (SLAAC, DHCPv6, NAT66), DHCP leases with machine names, **reserved addresses**
- **Traffic** (experimental, [guide](traffic.md)): a map of who talks to whom, firewall rules proposed from it, segments by tag that watch before they block, and an answer to "why does it not get through?"; every change undoes itself unless it is kept
- **Port forwards**: a port of the host leads to a machine, and follows it when its address changes
- **DNS for the machines' names**: `web1.vms.example.com` for every machine of the cluster, answered by VirtoMir; your DNS server delegates or copies the zone
- **Shared firewall rule sets**: written once, given to many machines, in effect on all of them at once
- **Cross-Host VXLAN Overlay (SDN)**: one layer-2 network spanning several hosts, tunnelled over their existing network (UDP 4789) without switch changes; created cluster-wide, every member gets the others as peers and one host is the gateway (NAT, DHCP); VirtoMir keeps the tunnel devices in place, also after a reboot. The traffic between the hosts can be **encrypted with WireGuard**, keys included *(not tested on real hosts yet)*
- **Software-defined networking on OVN** *(experimental; tried with a real OVN on one host, not on a cluster)*: per-project **VPCs** with subnets (IPv4, IPv6 or both), OVN-native DHCP and a distributed router, static routes, an **external gateway** with SNAT, **floating IPs**, **security groups** (stateful rules, default deny, rules between groups), **load balancers** with TCP/UDP health checks and **IPsec** for the Geneve tunnels; a machine's adapter can be put on a VPC subnet when it is created or later
- **Asynchronous ZFS Storage Replication**: datasets and zvols replicated to another host on a schedule with incremental `zfs send -i | ssh … zfs receive`, old replication snapshots pruned on both sides; a copy of the data elsewhere without a SAN. VirtoMir sets up the root SSH key on the target itself: over the cluster for a member, with root's password there (asked once, never kept) for any other host. If the source dies, its machines **start from the last copy** on the target, and replicate back when it returns *(not tested on real ZFS hosts yet)*
- **Host wiring** at a glance: physical ports, bonds, VLANs, bridges and which machines are plugged in
- **Create bridges, bonds and VLAN interfaces on the host** — through netplan, NetworkManager or systemd-networkd, whichever the host uses; a bridge can take over the host's own address. Every change must be confirmed within two minutes, or the host undoes it by itself (so a change that cuts you off heals itself)
- **Packet capture** on any host interface (tcpdump): watch it live or download a `.pcap` for Wireshark
- **Download images from a URL** straight into a pool, verified against a SHA-256; find **unused disk images**
- **NFS, iSCSI and Ceph RBD storage**, and one pool on every host of a cluster in a single step
- **btrfs, CephFS and LINSTOR/DRBD pools**: copying a machine is instant on btrfs; LINSTOR writes every disk to two or three hosts at once *(CephFS and LINSTOR not tested on real clusters)*
- **S3 buckets for projects** on a Ceph gateway, MinIO or another S3 server, each with its own key and size limit
- **Network storage found by itself**: NFS exports, SMB shares and iSCSI targets on the LAN, Fibre Channel ports and SAN LUNs (multipath switched on when a LUN has several paths) are listed; one click connects them (iSCSI CHAP, SMB sign-in, mounts that survive a reboot) and makes a pool
- **Pools of a chosen size from free space**: carved from an empty disk, a volume group's free extents or a zpool (a dataset with a quota), formatted and mounted below `/srv/virtomir`; removing the pool gives the space back
- **Datastore browser** for every pool of files: browse, upload, download, copy, move, rename and delete, never outside the pool, and never a file a machine uses
- **Content library**: ISO images, cloud images and templates kept in versions, synced to the other hosts and deployed as new machines from there
- **LVM and ZFS**: use an existing volume group or zpool, or build a new volume group from empty disks (a disk with data on it is refused, never overwritten); **LVM thin pools**, whose volumes only take what is written, with the real free space watched
- **VLANs** on Open vSwitch bridges (per network or per adapter), and one network on every host in a single step
- **Hyper-converged Ceph** *(experimental)*: bootstrap a Ceph cluster on the VirtoMir hosts with cephadm, add members and their disks as OSDs (only empty disks: anything with partitions, a file system, an LVM/ZFS/RAID label, held open by the kernel or used by a storage pool is refused), watch health, capacity, placement groups and the OSD tree, create replicated or erasure-coded RBD pools that become storage pools on every host, and set `noout` while a host is serviced; Ceph health raises alerts
- **Storage policies**: name the pool new disks go to by intent ("fast", "cold"), with a cluster-wide default
- **Storage efficiency**: what ZFS and Ceph compression and deduplication save, and their settings (dedup only after confirming its memory cost); compact a stopped machine's disk image (virt-sparsify); new disks pass the guest's TRIM to the host
- **Storage tiers**: label pools NVMe, SSD or HDD and move a disk to a tier, live
- **NVMe over TCP** *(experimental, [how it works](storage-rules.md#disks-over-the-network-nvme-over-tcp))*: offer volumes of a host to other hosts as NVMe disks, each with a secret of its own and connected in the same step; discover and connect disks of storage targets (reconnected after a reboot) and turn them into pools
- **IP pools**: fixed addresses for machines made from cloud images (set through cloud-init), the same pools on every host so addresses never collide, reservations for anything else; an address that something on the network already uses is never given out, and shown
- **Dynamic DNS**: machines with a pool address get A/AAAA and PTR records (RFC 2136 updates signed with TSIG — BIND, Knot, PowerDNS, Windows DNS), removed when the machine is deleted
- **BGP and EVPN through FRR** *(experimental)*: announce a host's networks to your routers, and its VXLAN overlays with EVPN; VirtoMir writes only its own section of FRR's configuration and shows the sessions. It fills in what it can see (neighbours, networks), lets FRR check the change first, and puts the old settings back if FRR does not take them
- **SR-IOV** *(experimental)*: set the virtual functions of a network card (kept across reboots) and make a network of it, where every machine gets its own virtual function

### Connections

*Experimental: not yet tried with real servers.* [Connections](connections.md) between the servers VirtoMir manages: private WireGuard networks, all with all or through one server, also for servers behind NAT; phones and laptops with a QR code and an end date; sites published under a domain with nginx or Caddy, Let's Encrypt, sign-in, limits and a web application firewall (OWASP rules, watching first or stopping attacks); servers in a tailnet of Tailscale or your own Headscale; IPsec tunnels to firewalls of other makers, with the settings for the other side; databases, mail, DNS and other TCP and UDP services shared by several machines or with spares that step in, also on two servers that share an address; servers as a way out for others (SOCKS5 and HTTP proxy); tunnels from servers nobody can call; servers reached through another server. Changes that would cut a server off undo themselves.

### Operating systems

*Beta.* The [operating systems](servers.md) of this host, of its machines and of any Linux server over SSH, managed from one place without installing anything in them: services, processes, logs, packages, users, schedules, files and a shell; disks, network, firewall and security; containers and Compose projects inside machines; web servers, databases, shared folders, VPN, DNS, mail and directories. Changes that could cut a server off undo themselves unless they are confirmed. Tried on Debian, Fedora, AlmaLinux, openSUSE, Arch and Alpine; Windows 11 and Windows Server 2025 answer through the guest agent with services, processes, logs, updates and a shell.

### Several hosts

- Install VirtoMir on each host and join them with a **one-time join code** — no shared database, no extra services; if one host is down, the others carry on
- Manage every host from any of them: **cluster overview** with live host cards and all machines in one list, host switcher, consoles and live charts of any host
- **Single-Pane Fleet Deck & DRS**: every machine of the cluster in one list, and a Distributed Resource Scheduler that measures the load skew, honours affinity/anti-affinity rules, recommends live migrations you apply with one click — or, fully automated, carries them out itself — and suggests the best host for a new machine
- **Move or copy…**: one list of every place a machine can go (hosts, clouds, other platforms, another VirtoMir), what going there means, and what each connected cloud would cost a month ([Move or copy a machine](moving.md))
- **Move machines between hosts**: stopped ones are copied, running ones are **live-migrated** — without copying disks on shared NFS storage, or copying them live
- Alerts, activity and backups of all hosts in one place, history charts of every host side by side; roles apply on every host
- Alert rules, notifications and the backup location saved **the same on every host** in one step
- A **CPU model every host supports**, so machines can live-migrate between different CPUs
- **High availability**: protected machines are restarted on another host when theirs dies — with quorum (and an optional witness; for two hosts a lease witness, `virtomird -witness :8421` on a third machine, which votes for one side only when the hosts lose sight of each other; for a minute after it starts it votes for none), and only after the dead host is certainly off: through its BMC (IPMI or Redfish), its watchdog (VirtoMir loads the kernel's software watchdog where there is no hardware one), or an admin's confirmation. Priorities, preferred hosts, a "what if this host died" preview. Hosts in two buildings: name the **site** of each and see whether the other one keeps quorum and would restart the machines; rules can keep machines apart by site or rack ([Two sites](two-sites.md))
- **Maintenance**: move every running machine off a host in one go
- **Rolling cluster upgrade**: pre-checks (quorum, room to evacuate, versions), then one host at a time — machines live-migrate away, VirtoMir (and optionally the OS packages, with a reboot) is updated, the host comes back and takes its machines again; pause, resume or abort between steps
- **GPU pools**: the cluster's GPUs grouped by how machines get them (whole card by passthrough, a vGPU type, a MIG profile); a new machine asks for "2 of l40s" and is placed on the member that has them free, within its project's GPU quota
- **Resource pools**: nested limits on vCPUs, memory and disk space per storage pool, enforced on every create, resize and move
- **Placement rules**: keep machines together or apart, or on hosts with a label (rack, zone) — as a must or a should; checked on create, move, DRS and HA
- **Disaster recovery** *(experimental)*: protection groups replicated to another host, recovery plans with boot order, test failover on clones, real failover and failback

### Projects & self-service

- **Projects**: tenants with members and roles, limits on machines, vCPUs, memory, disk and GPUs, and the pools and networks they may use; operators of a project manage only its machines
- **Self-service catalog**: blueprints people order machines from, with approval, leases that expire (and can be extended) and showback prices
- **Workflows** *(experimental, [how it works](workflows.md))*: steps in order (power, snapshot, backup, command in a machine, wait until it answers, call, message, ask a person), started by hand, at a time, by an alert or by another system, with other steps for when one fails
- **Machines from Git** *(experimental, [how it works](gitops.md))*: describe machines and networks in YAML files of a Git repository; VirtoMir shows what differs from them or applies it by itself, and never deletes. `virtomir plan` and `apply` do the same with local files, and your present machines can be saved as such a file
- **Environments** *(experimental, [how it works](environments.md))*: copy machines that belong together as one, at the same moment and with the same addresses on a network of their own; they end by themselves
- **A copy for every branch**: a push at GitHub or GitLab makes a copy of the environment, deleting the branch deletes it
- **Try a change first**: updates, a new release, a script or another size on a copy, with what is different afterwards, then the same on the real machine after a snapshot
- **Customers and invoices** ([how it works](customers.md)): projects belong to customers, whose portal can have its own title, colour, logo and domain
  - Metering of every machine, price lists with validity dates, discounts and tax; invoices numbered without gaps and credit notes, as HTML, CSV or JSON. No payments, and no electronic invoices in the legal sense
  - Budgets per project with warnings at 50, 80 and 100 percent; new orders can be refused once one is used up, and what runs keeps running

### Security

- Sign in with your Linux account (**PAM**); only root and members of the `libvirt` group
- **Roles** from Linux groups: admin (`libvirt`), operator (`virtomir-operator`: run machines, console, snapshots, backups) and viewer (`virtomir-viewer`)
- **Permissions on single things**: one machine, pool, network, project or operating system for one user or group (view, console, operate, edit, delete, back up), also for people without any other role; they find what they may use under *My machines*
- **LDAP / Active Directory** and **OpenID Connect** ("Sign in with …") besides local accounts, roles from directory groups
- **Two-step sign-in** with any authenticator app (TOTP), with recovery codes; admins can reset it
- **Quotas and self-service**: operators create and manage their own machines within a limit on machines, vCPUs, memory and disk space
- **API tokens** for scripts and automation, limited to their owner's role, or narrowed to single machines, pools, networks or projects
- HTTPS by default (self-signed certificate created on first start, or your own)
- Session timeouts, lockout after failed sign-ins, CSRF protection, **activity log** of every change (CSV export)
- **Attack detection** *(experimental, [how it works](traffic.md#attacks))*: Suricata with the free Emerging Threats rules listens on the host's bridges, names machines that behave as if they were broken into, and raises an alert; it never blocks
- **Updates** in the UI (Host settings → Updates): new GitHub releases, or, when you choose it, every change on `main` (the rolling `edge` build); downloaded, checked against the published SHA-256 and its OpenPGP signature, and installed with apt or dnf. Automatic updates can be switched off; "Check for updates" asks now, and the Update button lights up when there is one

### Automation

- The whole **REST API**, described by OpenAPI, with API tokens
- **[`virtomir`](cli.md), a command-line client**: list, create, start, snapshot, back up and migrate machines of any host from a terminal or a script, with a serial console, JSON and YAML output and shell completion; for Linux, macOS and Windows
- An **Ansible collection** (machines, networks, storage pools, projects, placement rules, snapshots; check mode and idempotent) in [`integrations/ansible`](../integrations/ansible)
- A **Terraform provider** (machines, networks, pools, projects, placement rules) on the [Terraform Registry](https://registry.terraform.io/providers/onurbaydas/virtomir/latest) (`source = "onurbaydas/virtomir"`), developed in [`integrations/terraform-provider-virtomir`](../integrations/terraform-provider-virtomir)
- **For AI assistants**: `virtomir mcp`, a server of the Model Context Protocol with tools for machines, containers and servers; it can only look until you allow changes, and never does more than your API token may ([how](mcp.md))
- **Client libraries** for TypeScript (npm), Java (Maven), .NET (NuGet) and Ruby (gem) on GitHub Packages, in [`sdk`](../sdk); the Kubernetes **CSI driver** and **operator** images on ghcr.io and as Helm charts
- **Bare metal**: a new host that boots from the network gets Debian or Ubuntu and VirtoMir, and joins the cluster by itself *(not tested on real hardware)*
- For **Kubernetes** on VirtoMir machines: load balancers and node zones besides the volumes ([how](../integrations/virtomir-csi/README.md))
- Under other platforms, such as Morpheus, ManageIQ, Foreman, CloudStack and OpenNebula: [what works today](platforms.md)

### Languages

- **English and Turkish** (Türkçe) user interface — the browser's language by default, switchable in the sidebar and on the Account page; the main pages also in **German, Spanish, French, Brazilian Portuguese and Russian**, the rest there in English for now
