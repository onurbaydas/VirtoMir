# Host health and application checks

**Experimental.** The rules are tested with recorded and made-up readings, not with hardware that
was really failing, and the application checks with stand-ins for the guest agent. Keep backups.

## Health of the hardware

Operations → Hardware health shows what this host's hardware says about itself. VirtoMir looks
every 15 minutes, keeps hourly values for 3 days and daily ones for about 200 days, and judges
the **growth** of error counters, not only their value.

| Part | Read from |
| --- | --- |
| Disks (SATA, SAS, NVMe) | `smartctl` (package smartmontools): replaced and unreadable sectors, wear, spare blocks, temperature, the disk's own verdict. Disks that sleep are not woken |
| Memory | the kernel's ECC counters |
| Temperatures, fans | the kernel's sensors, and the server's controller through `ipmitool` |
| Power supplies | `ipmitool` |
| Pools | ZFS and Linux RAID: missing disks, repaired errors |
| Network links | damaged packets and links that go up and down |

Every finding is one sentence with an urgency: act now, within days, within weeks, or keep an eye
on it. New findings of the first three kinds go to your alert channels. A source that cannot be
read is named on the page with the package that is missing.

## Moving the machines away

In a cluster the page shows where every running machine would go and moves them without switching
them off. It does not start when one of them has no room elsewhere; placement rules of the kind
"must" are kept. Hosts that are failing themselves take no machines. Containers and machines with
a passed-through device stay, and are named.

Off unless switched on: do this by itself. It needs an "act now" finding that puts the whole host
at risk, seen by two looks in a row, and happens at most once in 24 hours, never during a rolling
upgrade. Nothing stops other machines from being placed on the host afterwards: repair it, or
take it out of DRS.

## Application checks

On a machine's page, Advanced: what has to work, and what to do when it does not.

- **A port is open**, **a web address answers**: asked from the host at the machine's own
  addresses. Certificates are not verified.
- **A service runs**: asked through the guest agent (systemd or OpenRC).
- **Heartbeat**: the application touches `/run/virtomir/heartbeat/<name>` in the guest.

After several failures in a row (3 by default) the steps are taken in order, each with time to
take effect: restart the service (at most 6 times in 24 hours), restart the machine (3), move it
to another host (1). Then a person is told and nothing more happens until the application works
again. An answer that cannot be had (no guest agent, no known address) is "unknown" and never
leads to a step.

Nothing is done while the machine is off or paused, while a backup, restore, move or copy runs on
the host, during a rolling upgrade, or while a machine it depends on is down. A dependency on
another host is not seen. The checks are kept on every member of the cluster and go on where the
machine moves to.
