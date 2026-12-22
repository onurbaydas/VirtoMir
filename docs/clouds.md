# Public clouds

VirtoMir copies machines in both directions between this host and AWS, Azure, Google Cloud and
Oracle Cloud. **Experimental:** the code follows the clouds' published APIs and is tested against
stand-ins, not yet against every cloud's real service. Try it with a machine you can lose first.

- **Here:** Machines → Import → Another platform → the cloud. Only instances that are stopped are
  copied, and they are only read. The copy stays off until you start it.
- **There:** a machine's menu → Copy to a cloud…. The result is an image (AWS, Google, Oracle) or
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

An IAM user with an access key. Copies go through the EBS direct APIs: no bucket and no
`vmimport` role. Policy:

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
from inside is not enough.

### Google Cloud

A service account with a JSON key, and a bucket in the same project. Roles: *Compute Admin* (or
Compute Viewer plus image and disk use), *Storage Object Admin* on the bucket, and *Cloud Build
Editor*. Google hands out no disk directly; its own image export, run by Cloud Build, writes it to
the bucket. For that the Cloud Build API has to be on, and its service account needs what
[Google's guide](https://cloud.google.com/compute/docs/images/export-image) lists.

### Oracle Cloud

A user with an API key (its private key without a passphrase) and a bucket. Policy, for a group
`virtomir` and a compartment `prod`:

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
