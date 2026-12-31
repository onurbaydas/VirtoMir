# VirtoMir and virt-manager

[virt-manager](https://virt-manager.org/) is the classic desktop application for libvirt. It runs on your computer and
connects to libvirt locally or over SSH. VirtoMir runs on the server and is used in a browser. Both work on the same
libvirt machines, so you can use one next to the other.

| | VirtoMir | virt-manager |
|---|---|---|
| Runs | On the server, used in any browser, also on a phone | On a Linux desktop |
| Needs on the server | One service | Nothing but libvirt |
| Machine settings | Every libvirt setting, with an XML diff before saving | Most, with an XML editor |
| Several users | Linux accounts, LDAP, OpenID Connect, roles, rights on single machines | Whoever may use libvirt |
| History of changes | Yes, with restore | No |
| Backups and schedules | Yes | No |
| Metrics | 30 days | A live graph |
| High availability | Yes | No |
| API, Terraform, Ansible | A REST API of its own | libvirt's API |

## Choose virt-manager when

- the machines run on the desktop you sit at;
- you are the only one who uses them;
- you do not want another service on the server.

## Choose VirtoMir when

- the server has no desktop, or you want to reach it from anywhere;
- several people share it and should not all be root;
- you want backups, alerts and history without putting them together yourself.
