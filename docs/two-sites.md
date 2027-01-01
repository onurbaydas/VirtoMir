# Two sites

Hosts of one cluster can stand in two buildings, so that a fire, a flood or a power cut in one of
them does not stop everything. VirtoMir knows which host stands where, keeps machines apart by
building, and says beforehand what would happen if a whole building were gone.

## Say where each host stands

Open **Cluster → High availability** and type a name in the **Site** column of each host ("north",
"Ankara 2"). That is all. As soon as two names exist, the page shows **If a whole site goes**:

| Column | What it says |
| --- | --- |
| Votes left | The votes the other hosts keep when this site is gone, and how many they need |
| Its machines | Whether its protected machines restart at the other site, wait for an admin, or stay down |

**If it went…** plays it through with the machines of now: which machine would start where and in
which order, and which ones find no room. Nothing is done.

The site is a host label (`site`), so placement rules see it too.

## What two sites need

**A witness at a third place.** With the same number of hosts on both sides neither side has a
majority alone. A lease witness (`virtomird -witness :8421` on any small machine at a third place,
entered as `lease://host:8421`) votes for one side at a time. If it stands at one of the two sites,
say so under **The witness stands**: its vote goes with that site, and the page then counts it that way.

**The same number of hosts on both sides.** With three hosts here and one there, the one never has a
majority.

**A watchdog on every host.** Machines only restart elsewhere once their old host is certainly off. A BMC
loses its power together with its building and cannot answer. VirtoMir asks it first; if it does not
answer, the armed watchdog counts as proof after its time is up: a host without a majority stops its
protected machines, and if it cannot, the watchdog resets it. Without a watchdog the machines wait until an admin confirms that the hosts are off.

**Disks both sides can reach.** High availability restarts a machine from the disks it had. Use
storage that keeps a copy at each site, such as Ceph with a rule that spreads copies over buildings
or a mirrored storage system. VirtoMir does not check this. For disks that are copied every few
minutes instead, see ZFS replication and its own failover, which may lose the last minutes.

## Where a machine restarts

1. On its preferred host, if it has one and there is room.
2. On another host of its own site, close to its disks and users.
3. At the other site.

Placement rules come before all of this.

## Keep machines apart by site

Under **Cluster → Placement**, a rule that keeps machines apart or together has a choice **Apart by**: host,
site, or any other label your hosts carry, such as `rack`. Two domain controllers
"apart by site" never run in the same building while the other one has room. A host without the label
counts as a place of its own.

If a rule cannot be kept after a site is lost, high availability restarts the machine anyway and writes that
down: running in the wrong place is better than not running.

## Over the API

```
PUT  /api/v1/ha/nodes/{id}/site        {"site": "north"}   ("" takes it away)
GET  /api/v1/ha/status                 sites: votes, quorum and who waits for an admin
POST /api/v1/ha/sites/{site}/simulate  what would start where
```

Every host of the cluster needs a version that knows sites; an older one ignores them, also when it is the
one that restarts machines.
