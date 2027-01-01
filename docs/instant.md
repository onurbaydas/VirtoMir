# Backups that start at once and prove themselves

Experimental: tried with QEMU's tools on real image files and with simulated hosts, not yet on a wide range of hosts.

## Start a machine from a backup

**Backups → Start now…** runs a new machine straight from a backup, without restoring it first. Each of its disks is an
empty qcow2 file in a storage pool with the backup below it: what the machine writes goes to the pool, the backup is only read.
Full, compressed and incremental backups all work.

- **Move to its pool** copies the rest while the machine runs (or while it is off). Afterwards it is an ordinary machine.
- **Throw away** deletes the machine and what it wrote. The backup stays.
- A backup that a machine runs from cannot be deleted, by hand or by retention. A file next to the backup folder
  (`<time>.in-use.<key>.json`) says so, also to other hosts that share the backup location.
- The machine keeps running when VirtoMir restarts; an interrupted move goes on by itself.
- It starts with its network unplugged. With the networks it had, the original has to be off: both have the same addresses inside.

Limits: the disks go to a directory, file system or NFS pool (not LVM, ZFS or Ceph). Devices of the host that were passed through,
shared folders and disks that are not in the backup are left out. UEFI settings and the TPM start empty, as with a restore. Containers
and machines of other platforms have to be restored. A machine with snapshots or backups of its own has to lose them before it moves.
The backup's checksums are not compared first, because that takes as long as a restore: use **Verify** for that.

## Take files, mail or databases out of a backup

**Backups → Look inside…** starts the backup as a machine without a network and shows what is in it. Take what you need; the
machine is thrown away an hour after the last download, or at once with **Done**. The backup itself stays as it is.

- **Files**: any file, or a folder as `.tar.gz`. On Windows files only, one at a time, up to 256 MiB each.
- **Mail**: mailboxes that Dovecot, Postfix, Courier and others keep as Maildir or mbox, also in volumes of containers. Search the
  newest 20,000 messages of a mailbox by sender, receiver or subject, and take one as `.eml` or the whole mailbox. Mail in dbox
  format, in encrypted or zstd-compressed files, and Exchange databases cannot be read this way; take their files instead.
- **Databases**: MariaDB, MySQL, PostgreSQL and MongoDB (as its own archive format) that Linux systems installed as a service: a whole
  database or a single table as a compressed SQL file. The server repairs itself first, because the backup was taken while it ran.
  Databases in containers inside the machine, SQL Server and Oracle are not found.

It needs the guest agent in the machine. Fedora and Red Hat systems keep the agent from reading this; use **Start now…** there. Only
admins see what is inside and take it out, and every download is written to the activity log. While it is open, the machine needs the
memory it had.

## Prove that backups work

A proof starts the newest backups of one or more machines, in order, in networks that lead nowhere (not even to the host), waits
for their systems, checks named services from inside through the guest agent, takes a picture of each screen and deletes everything.
It runs by hand, weekly or monthly, for picked machines or for the machines of a recovery plan in that plan's order. A recovery
plan is proven from backups here; its own test failover uses replicas. Each result is kept with a report to download.

- **passed**: the system came up and every check passed. **failed**: it did not, or a check failed; the restore-test alert is raised.
- **unclear**: it ran, but there is no guest agent, or the agent does not allow programs (the default on Red Hat systems).
- The networks have no DHCP: a system that gets its address that way has none during the proof. The checks do not need one.

## Watch for ransomware

Each new backup is compared with the one before it: how much changed, and how much of it could be read before and looks encrypted
now. Both are measured against the same machine's own past, so nothing is called suspicious before five comparisons. A suspicious
backup raises a notice with the reason, and the last clean backup before it is kept from deletion until somebody decides. It is a
hint from a sample of blocks, not a virus scanner: slow or partial encryption can stay below it, and a disk that was encrypted on
purpose looks the same.
