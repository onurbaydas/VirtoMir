# VirtoMir CSI driver

Persistent volumes for Kubernetes clusters that run on [VirtoMir](https://github.com/onurbaydas/VirtoMir) machines. A volume is a volume of a VirtoMir storage pool. It is attached to the node's machine as a virtio disk while the machine runs, then formatted and mounted inside the node.

- The **controller** (one per cluster) creates and deletes volumes and attaches and detaches them through the VirtoMir API. It needs an API token of an admin.
- The **node plugin** (on every node) finds the disk by its serial number (`/dev/disk/by-id/virtio-vmcsi-…`), formats it (ext4 by default, or xfs) and mounts it. The node ID is the machine's UUID, which libvirt gives the machine as its SMBIOS system UUID.

The access modes are ReadWriteOnce and ReadWriteOncePod, as filesystem or raw block volumes. A disk belongs to one machine at a time, so ReadWriteMany is not possible. Expansion and snapshots are not supported yet.

## Install

With Helm:

```sh
helm install virtomir-csi virtomir-csi --repo https://onurbaydas.github.io/VirtoMir/charts \
  --namespace virtomir-csi --create-namespace \
  --set virtomir.url=https://hv1:8420,virtomir.token=vmt_...,virtomir.insecure=true,storageClass.pool=default
```

Or with the manifests:


The image is published for amd64 and arm64 with every release: `ghcr.io/onurbaydas/virtomir-csi:<version>` and `:latest` (the manifest below uses `:latest`; pin a version for production). To build it yourself:

```sh
docker build -t ghcr.io/onurbaydas/virtomir-csi:dev integrations/virtomir-csi
```

Create the namespace and the secret, then apply the driver and a StorageClass:

```sh
kubectl create namespace virtomir-csi
kubectl -n virtomir-csi create secret generic virtomir \
  --from-literal=url=https://hv1:8420 \
  --from-literal=token=vmt_... \
  --from-literal=insecure=true   # the host's self-signed certificate
kubectl apply -f deploy/virtomir-csi.yaml
kubectl apply -f deploy/storageclass.yaml   # set parameters.pool first
```

The controller must reach the VirtoMir API from inside the cluster. On a NAT network that is the host's address on the network, for example `https://192.168.122.1:8420`.

## Load balancers and node zones

`deploy/virtomir-cloud.yaml` runs the same image as a small cloud controller (optional; apply it after the driver, it uses the same namespace and secret):

- **Services of type LoadBalancer** get a virtual IP on VirtoMir's OVN load balancers, one per port, with the ready nodes behind it. The nodes must be in a subnet of a VPC (Networks → SDN). The addresses come from `100.64.200.1-100.64.200.254`, which every machine of the VPC reaches; set `VIRTOMIR_LB_RANGE` to addresses of the outside network to reach Services from there. A Service asks for one address with the annotation `virtomir.io/vip`.
- **Nodes** get the VirtoMir host they run on as `topology.kubernetes.io/zone` (it follows a live migration), a provider ID, and their address when the kubelet runs with `--cloud-provider=external`.

On k3s, turn its own load balancer off first (`--disable servicelb`). Services of another `loadBalancerClass` than `virtomir.io/ovn` are left alone.

## StorageClass parameters

| Parameter | Meaning |
|-----------|---------|
| `pool` | The VirtoMir storage pool for the volumes (required). |
| `host` | The cluster member whose pool it is. The default is the host the URL names. |
| `format` | `qcow2` (default) or `raw`. Use `raw` for LVM, iSCSI and Ceph RBD pools. |

When the nodes run on several members, the pool must be shared (NFS, Ceph RBD or iSCSI) and have the same name on every member, because a volume can only be attached where its pool is.

## Volume IDs

A volume ID is `host/pool/name`, where `-` stands for the host the URL names, for example `-/images/pvc-e6ea39b0-…`. The disk serial is derived from the ID, so the controller and the node find the same disk without asking each other.
