# Environments

*Experimental: the parts that need a real hypervisor have not been tried on hardware yet.*

An environment is a set of machines that belong together, such as a web server, its application and its
database. VirtoMir copies them as one, at the same moment, and the copy uses the same addresses on a network of
its own. Nothing inside has to be set up again. Find it under **Self-service → Environments**.

## Define one

Choose the machines from the list, or a project or a profile whose machines belong to it. Give each machine a
start group: group 0 starts first, and the next group waits until the checks of the one before pass. Checks are
written in one line: `80` (the port answers), `http 443` (a web page answers), `service nginx`, `agent`.

The limits say how many copies there may be, how many per person, and how long one may live. Operators may make
copies only when the environment allows it. They look after their own copies.

## Copy it

The machines go on running. Their file systems are settled through the guest agent where there is one, and all
of them are paused for a moment so that their disks belong to the same point in time.

| Disk | Copied as |
|---|---|
| of a template | an overlay on the template |
| on btrfs or XFS with reflinks | a file that shares unchanged blocks |
| of a running machine elsewhere | a full copy made while it runs |
| of a stopped machine elsewhere | a full copy |

The copy reaches neither the originals nor your network.

- **Way in:** a TCP port of the host (21000-21999) leads to a machine of the copy.
- **Way out:** none, unless you allow it. Then the copy may fetch from public addresses through an HTTP proxy at
  its gateway, port 3128. Private addresses stay out of reach. Programs in the copy have to be told to use it.

A copy is deleted with its disks when its time is over. Extend it before that, up to the environment's limit.

## A copy for every branch

Turn on *A copy for every Git branch that is pushed*, name the repository and the branches, save, and make the
webhook secret. Enter the address and the secret at GitHub or GitLab, with the content type `application/json` and
the push event. The first push makes the copy, later pushes run the script again and give it more time, and
deleting the branch deletes the copy. The script runs as root in the machine you chose and gets
`VIRTOMIR_BRANCH`, `VIRTOMIR_COMMIT` and `VIRTOMIR_REPO`.

Anybody who may push to those branches decides what runs in the copy, so choose the branches accordingly.
A pipeline can ask `GET /api/v1/env-copies/{id}` with an API token until `state` is `ready`.

## Try a change first

*Try a change* copies one machine, or the environment around it, and makes the change there: all updates, the next
release of Debian or Ubuntu, a script, or another number of CPUs and another size of memory. You see the checks
and what is different in packages, services and ports. *Do it on the real one* then takes a snapshot and makes
the same change on the machine. When a check fails it can go back by itself. Going back loses what the machine
wrote after the snapshot.

## Limits

- Machines of this host with disks in files. Containers and disks shared between machines are not copied.
- Passed-through devices and shared folders are left out of the copy; its log says so. A TPM starts empty.
- IPv4 only, ways in for TCP only, and no routing between the networks of a copy.
- Comparing and updating need the guest agent and Linux. On Fedora and RHEL, SELinux may keep the agent from
  installing updates or running scripts.
- If the daemon is killed while a copy is being made, disk files may be left behind in the storage pool.
