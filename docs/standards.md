# KVKK, ISO 27001 and PCI DSS

*Experimental. Found under Operations → Compliance, for administrators.*

The tab lists the controls a virtualization host has a part in, and puts next to each what this host can show:
the security checks of the host and facts of VirtoMir itself. It is no certificate. A standard also asks about
people, rooms, contracts and the systems inside the machines, and only an auditor can say that it is met.

| Mark | Meaning |
|---|---|
| Shown | Everything VirtoMir looks at for this control is in order |
| Partly | Some of it is, for example four of five machines are backed up |
| Missing | At least one thing is not in order |
| Not known | Something could not be read; it never counts as fine |
| Up to you | VirtoMir has nothing to show for it |

Under almost every control is a line **Left to you**: what the control asks for besides.

## What is looked at

- **Sign-in**: everybody has an account of their own; administrators who signed in within 90 days have a one-time
  code in VirtoMir. Codes asked for by your sign-in provider are not seen here.
- **Connection**: VirtoMir is reached over TLS.
- **Activity log**: there is one, and its chain of checksums adds up.
- **Second administrator**: [approvals](approvals.md) are switched on.
- **Alerts**: they go to an e-mail address or another channel.
- **Machines**: an automatic backup that is not late, a restore test that worked within 100 days, disks encrypted
  by VirtoMir, a firewall of their own, high availability. Templates do not count. Encryption done inside a machine
  or by the storage is not seen.
- **Host**: the checks of the first tab, such as updates, firewall, SSH and time.

In a cluster the tab is about the host you are looking at; choose another one in the sidebar.

**Download as CSV** gives one line per control with the evidence and the time it was looked at.

## The lists

- **KVKK**: the technical measures in table 4.1 of the "Kişisel Veri Güvenliği Rehberi" of the Turkish data
  protection authority, all 17 of them.
- **ISO/IEC 27001:2022**: 17 controls of Annex A.
- **PCI DSS v4.0.1**: 16 requirements. The names are shortened; the wording of the standard counts.
