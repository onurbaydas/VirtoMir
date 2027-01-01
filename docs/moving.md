# Move or copy a machine

A machine's menu has one entry for every way out: **Move or copy…**. It lists each place this VirtoMir
knows, what going there means for the machine, and what it would cost.

| Where | What happens | Needs |
| --- | --- | --- |
| A host of this cluster | It moves. Running: it keeps running and pauses only for a moment. Off: its disks are copied | The host is in the cluster |
| A cloud | A copy is made there: an image (AWS, Google, Oracle) or managed disks (Azure) | An account ([Clouds](clouds.md)) |
| Another platform | A copy is made there, switched off, with a new address: Proxmox VE, XCP-ng, Incus or KubeVirt | The platform is added ([Platforms](platforms.md)) |
| Another VirtoMir | A copy is made there | Its address and an API token ([Machine archive](machine-archive.md)) |

A copy leaves the machine here as it is. Do not run both with the same address: switch this one off before
you start the copy.

## What it costs

For each cloud account the list shows the cheapest size that has at least the machine's vCPUs and
memory and its processor type, in the first region of the account. This works for all nine clouds, also for
those VirtoMir cannot copy machines to.

- They are list prices for a month that runs all the time, without traffic, tax and discounts.
- A size whose own disk is large enough is preferred. Otherwise it says that the disk costs extra.
- Currencies are not converted. Hetzner asks for euros, most others for dollars.
- Where a cloud does not say its price, the list says so instead of guessing.

If the price of electricity is entered ([Electricity](energy.md)), the list also says what the machine's
electricity costs here. That is not all a server costs: the hardware, the room and your time are not in it.
