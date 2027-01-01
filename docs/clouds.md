# Public clouds

VirtoMir manages the machines of a cloud account next to your own, and copies machines in both
directions between this host and AWS, Azure, Google Cloud and Oracle Cloud. **Experimental:** the
code follows the clouds' published APIs and is tested against stand-ins, not yet with real
accounts. Set a spending limit or alert at the cloud, and start with a machine you can lose.

## Managing cloud machines

Servers and platforms → Add a server → A cloud account. Its machines then show up in the list of
all machines, with what they cost a month.

| Cloud | Kind of sign-in |
| --- | --- |
| Hetzner Cloud | an API token of the project, *Read & Write* |
| DigitalOcean, Vultr, Akamai (Linode) | an API token that may write |
| Scaleway | the secret key of an API key, and the project ID |
| AWS, Azure, Google Cloud, Oracle Cloud | see [Accounts](#accounts) |
| OVHcloud Public Cloud and others built on OpenStack | add it as a server of the platform *OpenStack*, with the address of its Keystone |

- **Machines:** make one (region, size with its price, image, network, your public SSH key),
  start, shut down, restart, switch off, delete. Only a machine that is off can be deleted.
- **Size:** most clouds change it only while the machine is off. Only administrators may, because
  a size is money.
- **Snapshots:** take, go back to one, delete. They cost what the cloud asks for the space.
- **Firewall:** what the cloud lets in. A machine nobody protected has everything open; the first
  rule switches a firewall on that keeps SSH and ping open. Rules that other machines use too are
  shown, but changed only in the cloud's own console. New machines on AWS, Azure and Google start
  with SSH open and the rest closed.
- **Address:** on AWS, Azure, Google, Oracle and Scaleway a machine can keep its public address.
  It stays yours, and is billed, when the machine is deleted: give it back first.
- **Copy here** for the four clouds machines can be copied from.
- Changes that take long go on as a task when you leave the page.

**Prices** are list prices in the cloud's currency for a month of 730 hours, without traffic,
taxes, discounts and free tiers. Where VirtoMir could not get a price it says so instead of
guessing. AWS shows prices only when the user may call `pricing:GetProducts`, Google only when the
Cloud Billing API is on. The bill of the cloud is what counts.

Not here: other disks and networks for an existing machine, load balancers, managed databases, and
a screen; the button *Its console* opens the machine in the cloud's own console. The system inside
is administered under Servers, over SSH.

## Copying machines

- **Here:** Machines → Import → Another platform → the cloud. Only instances that are stopped are
  copied, and they are only read. The copy stays off until you start it.
- **There:** a machine's menu → **Move or copy…** → the cloud (see [Move or copy a machine](moving.md), which also compares
  prices). The result is an image (AWS, Google, Oracle) or
  managed disks (Azure), from which you start an instance there. A running machine is copied as it
  is at that moment.

What is made on the way (snapshots, images, files in a bucket) is deleted again, also when a copy
fails or is cancelled. If the host loses its connection in the middle, look for leftovers named
`virtomir-copy-…` or described as "Made by VirtoMir". The clouds charge for storage and for data
that leaves them.

## Accounts

Make an identity only for VirtoMir, with no more than these rights. The account is saved
encrypted in the state directory (`clouds.enc`, with its key in `clouds.enc.key`, both readable by
root only). The API never returns the secret.

### AWS

An IAM user with an access key. To manage machines it needs:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": [
      "ec2:Describe*", "ec2:RunInstances", "ec2:StartInstances", "ec2:StopInstances", "ec2:RebootInstances", "ec2:TerminateInstances",
      "ec2:ModifyInstanceAttribute", "ec2:ModifyNetworkInterfaceAttribute", "ec2:ModifyVolume", "ec2:CreateReplaceRootVolumeTask",
      "ec2:CreateVolume", "ec2:DeleteVolume", "ec2:AttachVolume", "ec2:DetachVolume",
      "ec2:CreateSnapshot", "ec2:DeleteSnapshot", "ec2:CreateTags",
      "ec2:CreateSecurityGroup", "ec2:DeleteSecurityGroup", "ec2:AuthorizeSecurityGroupIngress", "ec2:RevokeSecurityGroupIngress",
      "ec2:AllocateAddress", "ec2:AssociateAddress", "ec2:DisassociateAddress", "ec2:ReleaseAddress",
      "pricing:GetProducts"
    ],
    "Resource": "*"
  }]
}
```

Leave out what you do not want VirtoMir to do; the rest goes on working. Copies go through the EBS direct APIs: no bucket and no
`vmimport` role. Copying needs this policy, alone or together with the one above:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": [
      "ec2:DescribeInstances", "ec2:DescribeInstanceTypes", "ec2:DescribeVolumes", "ec2:DescribeSnapshots",
      "ec2:CreateSnapshot", "ec2:DeleteSnapshot", "ec2:CreateTags", "ec2:RegisterImage",
      "ebs:ListSnapshotBlocks", "ebs:GetSnapshotBlock",
      "ebs:StartSnapshot", "ebs:PutSnapshotBlock", "ebs:CompleteSnapshot"
    ],
    "Resource": "*"
  }]
}
```

Volumes encrypted with a customer key also need `kms:Decrypt`, `kms:GenerateDataKeyWithoutPlaintext`
and `kms:CreateGrant` on that key.

### Azure

An app registration with a client secret. Give it *Reader* on the subscription, and *Virtual
Machine Contributor* plus *Data Operator for Managed Disks* on the resource groups of the machines
and of the group new disks go to. A machine has to read "Stopped (deallocated)": shutting it down
from inside is not enough. To make and change machines here it needs *Virtual Machine
Contributor* and *Network Contributor* on the resource groups.

### Google Cloud

A service account with a JSON key. *Compute Admin* is enough to manage machines, plus *Service
Account User* when machines run as one. Copying also needs a bucket in the same project. Roles for it: *Compute Admin* (or
Compute Viewer plus image and disk use), *Storage Object Admin* on the bucket, and *Cloud Build
Editor*. Google hands out no disk directly; its own image export, run by Cloud Build, writes it to
the bucket. For that the Cloud Build API has to be on, and its service account needs what
[Google's guide](https://cloud.google.com/compute/docs/images/export-image) lists.

### Oracle Cloud

A user with an API key (its private key without a passphrase); copying also needs a bucket. To
manage machines, for a group `virtomir` and a compartment `prod`:

```
Allow group virtomir to manage instance-family in compartment prod
Allow group virtomir to manage volume-family in compartment prod
Allow group virtomir to manage virtual-network-family in compartment prod
```

To copy machines only:

```
Allow group virtomir to manage instance-images in compartment prod
Allow group virtomir to read instance-family in compartment prod
Allow group virtomir to use virtual-network-family in compartment prod
Allow group virtomir to read volume-family in compartment prod
Allow group virtomir to manage object-family in compartment prod
```

Oracle's images hold the boot volume only: block volumes stay behind, and a machine with several
disks cannot be copied there.

## Before a machine changes places

- **Windows** needs the other side's drivers before the move: the cloud's (ENA and NVMe for AWS,
  VirtIO for Google and Oracle) on the way there. Its licence does not move with it.
- **Network settings** inside the guest often name the old adapter. Cloud images use DHCP; so
  should the machine you copy.
- **UEFI and TPM** are taken over where the cloud has them; a TPM's contents never are. Have
  BitLocker's recovery key at hand.
