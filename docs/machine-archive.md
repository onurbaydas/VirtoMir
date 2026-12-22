# The machine archive

`Export` on a machine's page, `virtomir export` and `GET /api/v1/domains/{uuid}/export` write a machine as
one file, `<name>.vm.tar.zst`. Any VirtoMir can import it. It is a tar file compressed with zstd, so its
contents are not locked in:

```bash
tar --zstd -xf web-01.vm.tar.zst
```

(GNU tar; the disks are sparse files, and stay sparse.)

| Entry | |
| --- | --- |
| `virtomir.json` | the manifest, first in the file |
| `domain.xml` | libvirt's definition of the machine |
| `nvram.fd` | UEFI variables: boot entries, Secure Boot keys (UEFI machines) |
| `tpm/…` | the state of the software TPM, if there is one |
| `disks/vda.raw` … | the disks, raw |

The manifest:

| Field | Meaning |
| --- | --- |
| `format`, `version` | `virtomir-machine`, `1` |
| `created`, `name`, `uuid`, `vcpus`, `memoryMiB`, `firmware`, `tpm` | what it is |
| `disks` | `target`, `file`, `sizeBytes`, and `dataBytes`: how much of it holds data |
| `networks` | `network:<name>` or `bridge:<name>` of the adapters, in order |
| `live`, `consistency` | copied while it ran: `frozen` (the guest agent paused the file systems) or `crash` (like after a power cut) |
| `notes` | what is not in the file |

- The file **holds everything the machine knows**, the TPM's keys included. Keep it like a disk image.
- A running machine is exported without stopping it. Snapshots stay behind.
- On import VirtoMir takes only the virtual hardware of `domain.xml`. Passed-through devices, shared
  folders, own QEMU arguments and pinning belong to the old host and are left out; the import says so.
- An imported machine gets a new UUID and new MAC addresses, unless you say that the original is gone.
