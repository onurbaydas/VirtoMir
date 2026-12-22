# Bareos

A plug-in for the Bareos file daemon that backs up VirtoMir's machines without an agent in them:
full jobs read what the disks hold, incremental jobs only what changed since the last good job.
It uses the [backup API](../../docs/backup-api.md). The machines keep running.

The logic is tested against a stand-in for the file daemon and the API; it has **not run on a real
Bareos installation yet**. Try a restore before you rely on it, and tell us in
[#83](https://github.com/onurbaydas/VirtoMir/issues/83).

## Set up

1. On any Bareos client that reaches VirtoMir (its host, or the Bareos server itself), install
   `bareos-filedaemon-python3-plugin` and copy both files to the plug-in folder:

   ```bash
   sudo cp bareos-fd-virtomir.py BareosFdPluginVirtoMir.py /usr/lib/bareos/plugins/
   ```

   In the client's `bareos-fd.d/client/myself.conf`: `Plugin Directory = "/usr/lib/bareos/plugins"` and
   `Plugin Names = "python3"`. Restart `bareos-filedaemon`.
2. In VirtoMir: *Backups → Other backup software → Create a backup token*. Save it on the client in
   `/etc/bareos/virtomir.token`, readable only by the file daemon.
3. In the director:

   ```
   FileSet {
     Name = "virtomir"
     Include {
       Options { Signature = XXH128 }
       Plugin = "python3:module_name=bareos-fd-virtomir:url=https\://192.0.2.10\:8420:token_file=/etc/bareos/virtomir.token:fingerprint=AB12…"
     }
   }
   ```

   A colon inside a value is written `\:`. Machines on other members of a cluster: one FileSet per host, with its address.

| Option | |
| --- | --- |
| `url`, `token_file` | needed |
| `fingerprint` | SHA-256 of VirtoMir's self-signed certificate, without colons (shown with the new token); or `cafile` |
| `machines` | names, separated by commas; every machine without it |
| `exclude` | names to leave out |

*Differential* jobs read everything, like full ones.

## Restore

Restore all files of a machine (below `/@VIRTOMIR/<name>/`), and say where they go in *Plugin Options*:

- `python3:module_name=bareos-fd-virtomir:pool=default:name=web-01-restored` makes a machine of them. Not
  started. More: `networks=network\:lan>bridge\:br0`, `keep_identity=yes`.
- Without `pool` the disks are written as raw images below the job's *Where* folder, next to `machine.xml`.
