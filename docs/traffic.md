# Traffic: who talks to whom

**Traffic** (Datacenter in the sidebar) shows which machines talk to each other, proposes firewall rules from
it, keeps groups of machines apart, and answers why something does not get through. It is experimental: the
logic is tested, but it has not been tried on many real networks yet.

Operators can look. Only administrators change anything.

## The map

VirtoMir reads the kernel's table of connections every 20 seconds and keeps who connected to whom, on which
port, how often and how much. It keeps 28 days, at most 4,000 different connections a day. Choose a machine on
the map to see only its connections.

What it cannot see, the page says:

- **Machines on the same bridge** talk to each other without the table noticing. *See them too* runs `tcpdump`,
  which reads only the packets that open a TCP connection. Amounts stay unknown for these, and UDP is not seen.
- **Amounts** are missing where the kernel does not count bytes. *Count bytes* turns that on
  (`net.netfilter.nf_conntrack_acct`), also after a restart, for connections that begin afterwards.
- **Very short connections** can fall between two looks.

## Proposed rules

Choose a machine. VirtoMir turns what was seen into the smallest set of rules that keeps it working, and lists
what it left out and why. Take out what does not belong and try the rules. Everything else that wants in is
blocked.

A rare job, such as a yearly report, is missing if it did not run in the chosen period. Look at the list first.

## Every change is a trial

New rules are in force for two minutes. If nobody chooses *Keep it*, the old ones come back, also when you have
locked yourself out. The daemon itself does this. If it is restarted meanwhile, it undoes an overdue trial when
it starts; while it is stopped, nothing is undone. One trial runs at a time.

## Segments

1. **Make a tag**, such as *Database*. Choose its machines, or let machines get it through a profile, a project
   or the beginning of their name.
2. **Protect it.** The form is filled in from what was seen: for example, tag *Web* may connect on tcp 5432.
3. **Watch.** A new segment blocks nothing. It shows which connections of the last 14 days it would have blocked.
4. **Put it in force**, as a trial. If it would block something that was seen, you see the list first.

Segments become shared rule sets of the machines' firewall (named `seg-…`) and follow addresses that change.
They decide what gets **in**; what machines send out is not restricted. A machine whose address is not known yet
is not let in, and the page names it. A rule set holds at most 250 rules.

Tags and segments belong to one host. Machines on other hosts of the cluster count as sources, but a segment
protects only the machines of its own host.

## Attacks

*Look for attacks* installs Suricata on the host and compares what passes over the host's bridges with about 40,000 rules
of Emerging Threats, fetched every day: known attacks, infected machines calling home, scans. Containers' bridges are left out.

- It **only listens**. Nothing is blocked. Suricata runs as a user of its own whose single right is to read packets.
- **From your machines** comes first. A machine in that list may be infected or used by somebody else. VirtoMir raises the alert
  *Machine behaves as if it were broken into* for it, and a workflow can react, for example by taking its network away.
- **From elsewhere** is what comes at your machines. Everything that can be reached from the Internet is tried all day; no alert.
- *Normal here* keeps a rule quiet for one address, *Never report* for all. Findings stay for 28 days.
- It needs about 800 MB of memory. It cannot look into encrypted connections, and does not see Open vSwitch bridges or adapters
  passed through to a machine. It reads traffic per host: switch it on where the machines run.

The rules come from `rules.emergingthreats.net`; the host needs to reach it. Nothing about your network is sent there.

## Why does it not get through?

Choose from, to and a port. VirtoMir reads the machine's state, networks, firewall rules, segments and
security groups, and names the first thing in the way and what to do. Nothing is sent, so a service that does
not listen shows only where VirtoMir can look inside the machine. What it could not check is marked *not known*.
Firewalls in Windows and hand-written nftables rules inside machines are not analysed.
