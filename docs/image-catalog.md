# The image catalogue

**New machine → Cloud image** lists the official cloud images of Debian, Ubuntu, Fedora, AlmaLinux, Rocky Linux,
Alpine, Arch and openSUSE by name. Pick one and create the machine: the host asks the distribution for the newest
build, downloads it into the machine's storage pool, checks it and copies it for the machine. The file is kept, so the
next machine is ready in seconds; when a newer build comes out it replaces the kept one.

- **Checked.** Every image is compared with the SHA-256 or SHA-512 checksum its distribution publishes, and refused if it
  differs. Ubuntu also signs its checksums, and VirtoMir verifies that signature with Ubuntu's key, which is built in.
- **Offline.** If the distribution cannot be reached, the build the pool already has is used. *Storage → Upload image →
  Official image* fetches one ahead of time.
- The list shows what exists for the host's architecture (x86-64 or ARM64).

In the API, Terraform, Ansible and the [command line](cli.md), `catalog:<id>` stands where the path of a cloud image
would: `"baseImage": "catalog:debian-13"`. `GET /api/v1/images` lists the IDs.

## Your own images, or a mirror

`-image-catalog` names a JSON file or an https:// address with more entries. They come first, and one with the same
ID replaces the built-in entry, for example to point `debian-13` at a mirror in your network:

```json
[
  {
    "id": "debian-13",
    "name": "Debian 13 (our mirror)",
    "sources": {
      "amd64": {
        "dir": "https://mirror.example.com/debian/trixie/latest/",
        "sums": "SHA512SUMS",
        "file": "debian-13-genericcloud-amd64.qcow2"
      }
    }
  }
]
```

`sums` is the checksum file in `dir`; it is required. When a name changes with every build, write a regular expression
that starts with `^`: the highest version that matches is taken, `sums` from the directory's listing and `file` from the
checksum file. [`internal/images/catalog.json`](../internal/images/catalog.json) has examples of every form.
