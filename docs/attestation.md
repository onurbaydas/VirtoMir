# What hosts and machines started

*Experimental. Found under Operations → Compliance → Boot trust, and with `virtomir attest`.*

Somebody who got into a host can change its kernel or boot loader and have the changed system say that all is
well. A chip that is not part of that system can tell: while a host starts, its **TPM 2.0** writes down the
firmware, the boot loader, the kernel and its command line, and signs that on request.

## Hosts of a cluster

Nothing has to be set up. Every ten minutes each host asks every other one for a signed statement and compares it
with what it remembers.

| State | Meaning |
|---|---|
| Trusted | The TPM is the same as before, and the host started what was accepted |
| Changed | The TPM is the same, but something else was started; the page says which part, and where the firmware's log allows it, which file |
| Another TPM | Another computer, or its board was replaced |
| No proof | The answer was forged or old, or the TPM of a host that had one is gone |
| No TPM | There is none, and there never was. This raises no alert |
| Not measured | There is a TPM, but the firmware writes nothing into it |
| Not reachable | The host did not answer; nothing is known |

*Changed*, *Another TPM* and *No proof* raise the alert **Another host does not prove that it started what was accepted**.

- **The first state seen is accepted by itself.** If a host was broken into before that, this does not show it.
- **After an update** of the kernel or firmware and a restart, a host is *Changed*. An administrator looks at the
  difference and presses **Accept**. Up to 16 accepted states are remembered for each host, so going back to an older kernel
  needs no new consent.
- GRUB notes in `grubenv` how the last start went, and that file is measured too. After a crash a host can therefore be
  *Changed* although nobody touched it; the page then names that file. Accepted once, it stays accepted.
- **Every host has a memory of its own**, and looks for itself before it believes that something was accepted. A host
  cannot accept its own state, neither directly nor through another one.
- The page shows the view of the host you opened. If you doubt that one, open another.

## A single host, or a whole cluster in doubt

A host cannot judge itself. The [command-line client](cli.md) does it from your computer:

```
virtomir attest                 # all hosts; the first time it remembers them
virtomir attest hv-02 --accept  # after an update that was yours
```

What it saw is kept in `attestation.json` next to the client's configuration. The command ends with code 1 if a
host cannot be trusted, so it can run from a timer.

## Confidential machines

A machine with **AMD SEV-SNP** or **Intel TDX** can prove more: its processor signs that the memory is encrypted, that
the host may not look in, and what the machine was started from. The hardware tab of such a machine has **Check now**;
the machine needs Linux 6.7 or newer and the guest agent. SEV without SNP has no such report.

That check runs on the host the machine runs on. To leave the host out of it, run
`virtomir attest machine NAME` on your own computer: it makes up the question, and checks the signature there.

To check a signature, the certificate of the processor is fetched from AMD (`kdsintf.amd.com`) or Intel
(`api.trustedservices.intel.com`), which learn the processor's ID that way. If the site cannot be reached, the page says what was not checked.

With SEV-SNP the report covers the machine's firmware, but not its kernel. With TDX it covers both.

## What it does not show

- What happened **after** the start. A program that got in later through a hole changes nothing in the TPM.
- Files on the disk, other than boot loader, kernel, first file system and command line. The last two are covered when the
  boot loader measures them, as GRUB and systemd-boot do with UEFI.
- Whether the TPM is a real one: the maker in its certificate is shown, but not checked. A virtual TPM proves only as much as
  the computer that provides it.
- A confidential machine's report says that *a* machine on a genuine processor was started from this. It does not say
  that it is the one your data goes to.
