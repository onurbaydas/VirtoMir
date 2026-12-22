# VirtoMir with other backup software

VirtoMir backs machines up by itself: schedules, incremental backups, verification and copies to
other places (see the Backups page). Read on if you already own a backup product, or have to use one.

There are three ways:

1. **Agentless**, through the [backup API](backup-api.md): the product reads whole machines from the
   host, later only what changed. It needs a plug-in for VirtoMir in the product.
2. **An agent in the guest**: the product sees an ordinary Windows or Linux computer. Works with
   everything today; you restore files, or the machine from the product's rescue medium.
3. **The backup folder**: VirtoMir writes backups to a folder and the product picks the files up.

| Product | Agentless | Until then |
| --- | --- | --- |
| Bareos | [plug-in in this repository](../contrib/bareos/README.md) | |
| Bacula | `virtomir export` through bpipe, always in full (below) | folder, agent |
| Veeam, Commvault, Veritas NetBackup, Rubrik, Cohesity, Dell NetWorker / PowerProtect, IBM Storage Protect, Storware, Vinchin, NAKIVO, HYCU, Acronis, Arcserve UDP | needs a plug-in by the vendor; the API is there | agent in the guest, or the folder |
| UrBackup, Duplicati, Amanda | no | folder, agent |
| Borg, Kopia, restic, rclone, Proxmox Backup Server, S3 | built in: Backups → Off-site copies | |

**None of the commercial products has been tested with VirtoMir yet.** Way 2 and 3 use nothing of
VirtoMir's that they would have to know, but if you run one, tell us how it went in
[#80](https://github.com/onurbaydas/VirtoMir/issues/80). If you work for a vendor: `docs/backup-api.md` is
stable, and we help.

## An agent in the guest

- Install the product's agent for Windows or Linux as on a physical computer.
- Give the machine a network adapter that reaches the backup server.
- Leave VirtoMir's snapshots alone while the agent runs: going back to an older snapshot confuses
  agents that track changes in the guest. Let the agent make a full backup afterwards.
- For a bare-metal restore: create a machine with the same firmware (BIOS or UEFI) and disks at least as
  big, put the product's rescue ISO into its CD drive and start it. Windows rescue media need the virtio
  drivers; if they lack them, restore to a SATA disk and an e1000e adapter first.

## The backup folder

Turn on automatic backups in VirtoMir and point the product's file agent at the backup folder (shown on
the Backups page), on the host itself.

- Exclude `*.partial` and `.virtomir-flat`: they are unfinished.
- Start the product's job after VirtoMir's schedules, for example at 05:00 for backups at 02:00.
- An incremental backup needs the earlier ones of its chain. Always take the whole folder, not only new
  files; the product's own incremental run does that.
- To restore, put the machine's folder back and choose *Restore* in VirtoMir.

## Bacula

The Bacula file daemon's `bpipe` plugin stores what a program writes. `virtomir export` writes a whole
machine as one file ([its format](machine-archive.md)), also while it runs. On the client, set
`Plugin Directory` in `bacula-fd.conf` and sign the CLI in (`virtomir login`, as root). In the director:

```
FileSet {
  Name = "web-01"
  Include {
    Options { signature = MD5 }
    Plugin = "bpipe:/VIRTOMIR/web-01.vmir:virtomir export web-01 -:virtomir import - --name web-01-restored --pool default"
  }
}
```

Every job is a full one. For incremental jobs use Bareos and its plug-in, or the backup folder.
