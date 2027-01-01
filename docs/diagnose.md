# A panel that explains itself

Experimental: tested with made-up measurements and hosts, not yet on a range of real ones. Nothing here changes a host by itself, and
nothing is sent to an outside service: every answer comes from fixed rules.

## Why is it slow?

The card on a machine's page and on the overview looks when you press **Find out**. It names the most likely cause in one sentence,
one remedy, and the measurements it concluded that from. How sure it is, is said too: very likely, likely or possible.

It looks at processor limits and pinning, time spent waiting for a processor, memory, the balloon and the host's swap, disk limits, cache
modes and controllers, long snapshot chains, full or slow storage pools, neighbours on the same storage, network limits and lost packets,
copies that are running, and what was changed shortly before the machine left its usual range.

- A button applies the remedy only where that is one safe change, such as removing the machine's own limit. Everything else opens the page
  where it can be changed.
- When it finds nothing it says so and lists what it measured. The cause may then be inside the operating system: it does not look there.
- The waiting time of vCPUs and the swap of a machine are read from `/proc` of its host, and only for machines on that host.
- "Usual" needs metric history; without it, that part is left out and the card says so.

## Incidents

Alerts that began close together and share a machine, host, pool or network are shown as one incident, with the likely root first and
what was changed in the two hours before. Alerts that only came at the same time, without anything in common, stay apart.

## What happens if…

Pick a host, a storage pool or a network. The calculation shows what stops, what goes on elsewhere and why, whether the remaining hosts
keep the majority, which published ports, DNS zones, backups and replications are affected, and what would help.
**Is it enough when any one host dies?** places the running machines of each host on the others.

It is a calculation from the current state. It counts memory, placement rules, networks and where the disks are; it does not count
processor load, and a real failover can differ. Hosts that do not answer are named and left out.

## API

All are `GET`, for the viewer role; the first also for people who may see only that machine.

| Path | Answer |
|---|---|
| `/api/v1/domains/{uuid}/diagnosis` | causes, hints, changes and measurements of a machine |
| `/api/v1/host/diagnosis` | the same for the host |
| `/api/v1/incidents` | incidents of all hosts |
| `/api/v1/whatif?kind=host\|pool\|network&host=&name=&planned=true` | the calculation; `planned` moves machines away first |
| `/api/v1/whatif/capacity` | whether the others have room when any one host dies |
| `/api/v1/inventory` | what the calculation is made from |

Sentences come as an English template with values: `{"t": "Give it {n} vCPUs", "v": {"n": "4"}}`.
