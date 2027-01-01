# Storage rules and encrypted disks

*Experimental. Found under Operations → Storage rules; a machine's disks are encrypted on its Hardware tab.*

## Rules

A rule says what the disks of a machine must be like: how many copies the storage keeps, the tier (nvme, ssd, hdd),
which pools are allowed, whether they are encrypted, and limits on IOPS and MB/s. Pick the rule from the list next to a
machine, or next to one of its disks. VirtoMir compares once a minute and shows each disk that does not fit, with the
button that corrects it: move it to a pool that meets the whole rule, set the limit, or encrypt it.

VirtoMir cannot see how many copies the storage below a pool keeps. Say it once under **Copies each pool keeps**;
until then such a rule reports "not known" and never guesses.

## Busy and idle disks

With pools of at least two tiers (set on the Storage page), disks that were busy for days are proposed for a faster pool
and idle ones for a cheaper pool. **Only propose** leaves the decision to you; **By itself** moves a few disks a day in
the hours you allow, and leaves a moved disk where it is for some days. Running machines keep running.

## Slowed neighbours

When the disks of a pool wait much longer than usual and one disk does most of the work there, VirtoMir names it. In
**By itself** mode it limits that disk for some minutes and then puts its own limits back. A restart of the machine
lifts the limit too.

## Encrypted disks

Shut the machine down, open Hardware → Disk encryption and press **Encrypt**. The disk is copied into a new LUKS
encrypted image, compared with the old one, and the machine is switched to it. The old, readable image is kept until you
delete it, which is possible once the machine has run from the new one. Until then **Go back to it** undoes the change.

- The key is fetched when the machine starts. If its key service does not answer, the machine does not start and says so; nothing is lost.
- Backups VirtoMir makes of an encrypted disk are encrypted with the same key and are always full backups. **Backups made before the disk was encrypted are still readable**: delete them if that matters.
- Machines on other members of the cluster get the keys with them when they move. Disks are not copied live between hosts.
- Not possible with encrypted disks, because it would write them out readable: clones, templates, exports, snapshots kept in files, moving a disk to another pool, starting a machine from its backup.
- Suspending to disk writes the machine's memory to the host unencrypted.

### Where keys are kept

| Kind | What the host has |
| --- | --- |
| This host | An encrypted file in the state folder. Root on the host can read it |
| Vault or OpenBao, transit | Keys wrapped by a key that never leaves the service |
| Vault or OpenBao, key/value | Nothing; the keys are in the service |
| KMIP key server | Nothing; the keys are on the server, reached with a client certificate |

**Lock** a key and its machine no longer starts. **Change key** gives the disk a new one while the machine is off; older
backups need the earlier keys until you forget them. **Destroy** makes the disk and its backups unreadable for good.

**Write a recovery file** after every change and keep it, and its password, apart from the backups. It is the only way
back when the key service or this host is lost.

## Not there yet

Attestation of confidential machines before they get a key, hardware security modules over PKCS#11, encryption of disks
on LVM, ZFS or Ceph pools.

## Disks over the network (NVMe over TCP)

*Experimental. Storage → NVMe/TCP.*

A host can **offer** a volume to other computers, which then see an NVMe disk as if it were built in, and can **connect** to
disks that other computers or storage boxes offer.

**Offer a disk** makes a raw volume in a pool of this host, offers it on one address and lets the chosen hosts of the
cluster connect, all in one step. On those hosts the disk appears in the same dialog: **Make an LVM pool** puts machines on
it. VirtoMir installs `nvme-cli` there if it is missing.

- Other computers need their NVMe name, the line in `/etc/nvme/hostnqn`. **How to connect** then shows the command for them.
- Everybody who connects has to know a secret of their own (DH-HMAC-CHAP). Kernels that cannot ask for one (older
  than Linux 6.0, or built without it) are refused, rather than offering the disk to everybody in the network.
- **The data is not encrypted on the way.** Choose the address of a network that only your hosts are in.
- Port 4420/tcp has to be open in the firewall of the host that offers. VirtoMir does not change that firewall.
- One disk is for one computer, unless the software on it is made for shared disks. Two hosts with the same LVM or
  file system on it destroy it.
- While a volume is offered, no machine can have it, and it cannot be deleted or resized. Offering ends only
  when no host of the cluster uses the disk any more.
- After a restart everything is set up again. Hosts that were connected wait for the disk and go on where they
  stopped; until then, programs that read or write it stand still.
- The disk is only as safe as the host that offers it: if that host fails, it is gone until the host is back. For copies on
  several hosts use Ceph or LINSTOR.
