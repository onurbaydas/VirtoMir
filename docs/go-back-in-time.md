# Going back in time

*Experimental: tried with a real QEMU and made-up machines, not yet with libvirt under load, on NFS or through a
real power cut.*

VirtoMir can keep what a machine writes to its disks and give you the disks as they were at a moment you choose.
Find it on the machine's **Backups** tab under **Go back in time**. It does not replace backups: the journal
covers hours or days, and it is one copy.

## Two ways to record

| | Every write | A state every few minutes |
|---|---|---|
| Moments to choose | each single write | one per interval, 1 minute at the shortest |
| Cost for the machine | each write waits until the journal has it | a short pass over what changed |
| Disks | any image or block device that is not encrypted or shared | qcow2 only |
| Lost when this host loses power | about the last second; the panel shows how much now | up to one interval |

All disks of a machine share one journal, so a moment is the same moment on every disk. Memory is not kept: a
machine made from a moment starts as after a power cut, and its programs repair what they were writing.

## What it takes

- A started directory or NFS pool. Choose other storage than the disks are on; the panel warns if it is the same.
- Room for a full copy of what the disks hold, plus the journal. You set how many hours to keep and a size limit.
  When either is reached, the oldest moments are folded into the full copy.
- The first copy reads all disks once. Recording goes on by itself when the machine or the host restarts.

If the journal is too slow, full or gone, the machine is not held up for long: after a quarter of a second
recording stops, the machine runs on and an alert says so. VirtoMir then tries again, compares the disks with the
copy and stores only the differences. Nothing can be chosen between the break and the end of that comparison.

## Going back

- **New machine from this moment** leaves the original alone. The new machine is not started, and its network is
  unplugged unless you say otherwise.
- **Put this machine back** needs the machine to be off. Its disks are not overwritten: it gets new images and the
  old ones stay in the pool, so **Undo** switches back. Delete them yourself when you no longer need them. It works
  for disks that are image files, without snapshots and without a saved memory state.
- **Bookmarks** name a moment, for example before an update. They end with the journal's time limit.

## When a host fails

With the journal on an NFS pool that other hosts also have, its machines can be made again elsewhere:

1. Make sure the failed host is off. VirtoMir cannot switch it off for you here.
2. Open **Backups** on another host. Machines recorded by other hosts are listed there; choose **Take over**.
   VirtoMir watches the journal for a few seconds and refuses if the other host still writes it.
3. Choose **Make the machine here**, with the identity of the original, and start it.

This is a restart with at most about a second lost, not a machine that runs on. Running on without a restart needs
memory checkpoints many times a second and a comparison of both copies' network traffic (QEMU calls it COLO).
libvirt has no support for it, and some distributions build QEMU without all of its parts. VirtoMir shows what the
host's QEMU has and does not offer the feature.

## Good to know

- While every write is recorded, libvirt allows no backup, snapshot, saving of memory, live migration or disk
  change. VirtoMir pauses recording for these and compares the disks afterwards, which reads them fully.
- The same comparison follows a restart or update of VirtoMir.
- After a live migration, switch recording on again on the new host.
- Encrypted disks are refused, because the journal would hold them in readable form. So are containers and disks
  shared by several machines.
- The journal lies in `.virtomir-journal` inside the pool, readable only by root. Protect that storage like the disks.
