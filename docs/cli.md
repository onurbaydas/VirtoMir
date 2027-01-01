# `virtomir`, the command-line client

`virtomir` does the everyday work from a terminal or a script: list, create, start, snapshot, back up and
migrate machines, and open their serial console. It talks to the same REST API as the web interface, so it
can do what the API token's role may do, and everything it does is in the activity log.

## Install

The `.deb`, `.rpm` and tarball installs put it on the host next to `virtomird`. For your own computer, take
`virtomir-cli_…` for Linux, macOS or Windows from the [releases](https://github.com/onurbaydas/VirtoMir/releases);
it is one file without dependencies. Package managers have it too:

```bash
# Homebrew (macOS, Linux)
brew tap onurbaydas/virtomir https://github.com/onurbaydas/VirtoMir && brew install virtomir
# Scoop (Windows)
scoop bucket add virtomir https://github.com/onurbaydas/VirtoMir; scoop install virtomir
# Nix
nix profile install github:onurbaydas/VirtoMir
```

## Connect

Make an API token in VirtoMir (**Account → API tokens**), then:

```bash
virtomir remote add lab https://hv-01:8420
```

It asks for the token. If the host uses VirtoMir's own certificate, it shows the certificate's fingerprint,
and after you confirm it, only that certificate is accepted. `virtomir remote list`, `use` and `remove`
manage several servers, and `--remote NAME` picks one for a single command. The settings, tokens included,
are in `~/.config/virtomir/config.json`, readable only by you.

In a script or a CI job, set `VIRTOMIR_URL`, `VIRTOMIR_TOKEN` and, for a self-signed certificate,
`VIRTOMIR_FINGERPRINT` instead.

## Use

```bash
virtomir list                                   # every machine of every host
virtomir create web-1 --image debian-13 --user admin --ssh-key ~/.ssh/id_ed25519.pub --start
virtomir console web-1                          # Ctrl+] leaves
virtomir exec web-1 -- systemctl status nginx   # through the guest agent; exits with the program's code
virtomir snapshot create web-1 before-upgrade
virtomir snapshot restore web-1 before-upgrade
virtomir backup web-1
virtomir migrate web-1 hv-02                    # live while it runs
virtomir plan -f machines/                     # what these YAML files would make or change (gitops.md)
virtomir apply -f machines/                    # do it, after a question
virtomir stop web-1                             # asks the system to shut down; force-off cuts the power
virtomir export web-1                           # the whole machine as web-1.vm.tar.zst
virtomir import web-1.vm.tar.zst --name web-2   # here or on another VirtoMir
virtomir delete web-1 --disks
virtomir server list                            # operating systems: hosts, their machines, servers over SSH
virtomir server services web-1 --failed
virtomir server update web-1 web-2 --security
virtomir server run web-1 web-2 -- uptime       # as root; exits with the highest exit code
```

- One connection covers the whole cluster. When two hosts have a machine of the same name, write
  `HOST/NAME`.
- Machines of servers added to VirtoMir (Proxmox VE, VMware …) are in the list too, with their platform. Power,
  `console`, `snapshot`, `backup` and `delete --disks` work on them, and `migrate` takes the name of another host of
  the same platform. When names repeat, use `HOST/NAME` or the ID, `proxmox@pve-01:100`.
- `--image` takes a name of the [image catalogue](image-catalog.md) (`debian-13`, `ubuntu-24.04` …), which the
  host downloads by itself, or, like `--iso`, the name of a file in one of the storage pools.
- Backups, migrations and new machines are followed to their end; Ctrl+C stops waiting, not the work.
- `export` also takes a running machine. With `-` instead of a file it writes to standard output, so a machine
  can go straight to another installation: `virtomir export web-1 - | virtomir --remote other import -`.
  `--pool POOL` writes the file into a storage pool of the host instead. What is in the file:
  [the machine archive](machine-archive.md).
- `server` needs a token of an administrator, and `host` as a name means the host that answers. What it reaches:
  [operating systems](servers.md).
- What cannot be undone asks first. Without a terminal it is refused unless you add `--yes`.

`virtomir help` lists every command.

## AI assistants

`virtomir mcp` lets an assistant that speaks the Model Context Protocol use VirtoMir; without further flags it can
only look. See [VirtoMir for AI assistants](mcp.md).

## Scripts

`--format json` and `--format yaml` print the API's fields. Results go to standard output, progress and
errors to standard error.

| Exit code | Meaning |
|---|---|
| 0 | done |
| 1 | refused, or it failed; the reason is on standard error |
| 2 | wrong usage |
| 3 | no such machine, snapshot or file |

```bash
for vm in $(virtomir list --format json | jq -r '.[] | select(.state == "running") | .name'); do
	virtomir snapshot create "$vm" nightly || echo "$vm failed" >&2
done
```

## Shell completion

The packages install it for bash. Otherwise:

```bash
source <(virtomir completion bash)
```

`virtomir completion zsh` and `virtomir completion fish` print theirs; the first lines say where to put them.
