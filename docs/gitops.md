# Machines from Git

*Experimental. Found under Operations → Machines from Git, for administrators.*

Describe virtual machines and networks in YAML files, keep the files in a Git repository, and VirtoMir makes the host
fit them. Every change is then a commit: reviewed, dated, and easy to take back.

## Start

1. Press **Save my machines as YAML**. The file describes what you have now, so putting it into a repository changes nothing.
2. Put the file into a repository on GitHub, GitLab or any Git server that speaks HTTPS.
3. Press **Add a repository**. A private one needs an access token that may read it; the token is kept encrypted.
4. Machines that exist already are shown as *not from here*. Press **Take it over** for those the repository should look after.

VirtoMir looks every 3 minutes, and right after a push if you set up the webhook. **Only show it** lists what differs
and waits for **Apply**; **Apply it by itself** does it without asking.

## A file

Any number of `.yaml` files, and any number of descriptions in each, separated by `---`. Files and folders that start
with a dot are skipped.

```yaml
kind: Network
name: shop
subnet: 10.40.0.0/24
---
kind: Machine
name: shop-web-1
image: debian-13
vcpus: 2
memoryMiB: 4096
diskGiB: 40
network: shop
autostart: true
cloudInit:
  user: admin
  sshKeys:
    - ssh-ed25519 AAAAC3Nza... you@laptop
  packages: [nginx]
backup:
  at: "03:00"
  keep: 14
firewall:
  rules:
    - {ports: 22, remote: 192.168.1.0/24}
    - {ports: 443}
```

### Machine

| Field | Meaning |
|---|---|
| `name` | Needed. One machine per name |
| `host` | The cluster member it is made on; without it, the host that watches the repository |
| `vcpus`, `memoryMiB`, `diskGiB` | Needed to make a machine. Disks only grow |
| `image` | A name of the image catalogue such as `debian-13`, or the full path of an image on the host |
| `iso` | Instead of `image`: the full path of an installation CD |
| `os` | `linux` (default), `windows` or `other` |
| `firmware` | `uefi` (default) or `bios` |
| `pool`, `project` | Where its disk goes, and the project it belongs to |
| `network`, `bridge` | The network (`default` unless you say otherwise, `none` for no adapter), or a bridge of the host |
| `cloudInit` | `user`, `sshKeys`, `hostname`, `packages`, or a whole `userData`. For images |
| `description`, `autostart` | As on the machine's page |
| `running` | `true` or `false` keeps it on or off. Without it a new machine is started once, and after that it is up to you |
| `backup` | `every` (`daily`, `weekly`, `hours`), `at`, `weekday`, `hours`, `keep`, `keepDaily`, `keepWeekly`, `keepMonthly`, `keepYearly`, `fullEvery` |
| `firewall` | `defaultIn` (`drop`), `defaultOut` (`accept`), `antiSpoof`, and `rules` with `ports`, `protocol` (`tcp`), `remote`, `direction` (`in`), `action` (`accept`), `comment` |

What a file leaves out is left as it is. `image`, `iso`, `os`, `firmware`, `pool`, `network`, `project` and `cloudInit`
count only when the machine is made; VirtoMir says so when they change later. CPUs and memory that a running machine
cannot take count from its next start.

### Network

`name`, `mode` (`nat`, `route`, `isolated`, `bridge`), `subnet`, `dhcp`, `dhcpStart`, `dhcpEnd`, `bridge`, `host`.
A network that exists is compared but never changed, because machines hang on it.

## What it never does by itself

- **Delete.** A machine whose description leaves the repository stays and is shown as *no longer in Git*.
- **Take over a machine** that it did not make.
- **Make a deleted machine again.** The new one would be empty, so it asks.
- **Guess.** One mistake in any file, and nothing of that commit is applied; the file and line are shown. When a cluster member does not answer, machines that might be there are left alone.
- **Go around approvals.** What needs [a second administrator](approvals.md) is refused and has to be done on the machine's page.

A new machine is made switched off, gets its firewall and backups, and only then starts.

## From the command line

The same files work without a repository, with the [command-line client](cli.md):

```sh
virtomir plan -f machines/     # what would happen
virtomir apply -f machines/    # do it, after a question
```

Here you see the plan before you agree, so machines of the same name are changed without taking them over first.

## Safety

Whoever can push to the branch can make and change machines, so protect it like the host: require reviews, and give the
token only the right to read. Passwords are refused in files. VirtoMir reads the repository with `git` but never checks
it out, follows no redirects, and ignores links in it. Every change is in the activity log under the repository's name.
