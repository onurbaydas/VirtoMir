# VirtoMir and Cockpit

[Cockpit](https://cockpit-project.org/) is a web console for a Linux server; its *Machines* add-on manages libvirt
machines. Both run on the Linux you already have and both use libvirt, so they can be installed side by side and show
the same machines.

| | VirtoMir | Cockpit with Machines |
|---|---|---|
| Purpose | Virtualization first, server administration next to it | Server administration first, machines as an add-on |
| Machine settings | Every libvirt setting, with an XML diff before saving | The common ones |
| History of changes | Every version of a machine's definition, with restore | No |
| Snapshots | Yes, also on a schedule | Yes |
| Backups | Live, scheduled, off-site, with restore tests | No |
| Metrics | Live and 30 days, built in | Live; history with PCP |
| Several hosts | Cluster with live migration and high availability | Moves a machine to another host; no cluster |
| Other platforms | Proxmox VE, XCP-ng, plain KVM; more are experimental | No |
| Server administration | Services, updates, storage, network, firewall and more (beta since 1.5) | Mature, part of many distributions |
| In the distribution's own repositories | No, a signed repository of its own | Yes |

## Choose Cockpit when

- you mainly administer the server, and machines are a side matter;
- you want software from your distribution, supported with it;
- create, start, stop and a console are all you need for machines.

## Choose VirtoMir when

- the machines are what the server is for;
- you need backups, schedules, alerts or more than one host;
- you want to see and change everything libvirt can do without writing XML by hand.
