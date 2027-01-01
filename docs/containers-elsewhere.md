# Containers elsewhere

**Datacenter → Containers elsewhere** brings together containers that do not run on this host or on a server you signed in to over SSH. It is experimental and for administrators.

| What | How it is added |
|---|---|
| Docker or Podman of another host | address and client certificates (TLS) |
| A Kubernetes cluster | its kubeconfig |
| EKS, GKE and AKS clusters | nothing to do: found in the cloud accounts under *Servers and platforms* |
| Cloud Run and ECS services | nothing to do: found in the same accounts |
| Registries with private images | user name and access token |

Only the sign-ins are kept, encrypted, in VirtoMir's state folder. Everything else is asked for when you look.

## Docker or Podman of another host

If you can sign in to the host over SSH, use *Operating systems* instead: nothing has to be set up there.

Otherwise Docker has to listen on a TCP port with TLS and client certificates, as [Docker describes](https://docs.docker.com/engine/security/protect-access/). Enter `host:2376` and choose `ca.pem`, `cert.pem` and `key.pem`. VirtoMir connects once before it saves the host.

An engine without client certificates, or on the unencrypted port 2375, is refused: whoever reaches such an engine is root on its host.

After that the host has the same pages as the containers of this host: lists, logs, a shell, new containers, images, volumes and networks. The engine itself cannot be started from here.

## Kubernetes

Paste a kubeconfig that has the certificates inside:

```sh
kubectl config view --raw --flatten --minify
```

One that signs in with a program (`exec`) does not work. Use a token or a certificate; clusters of EKS, GKE and AKS need no kubeconfig at all.

A cluster page shows applications, pods, addresses, nodes and the cluster's warnings. You can start an application from an image, change its image or number of copies, restart or delete it, read logs, open a shell in a pod and apply YAML. *Only check* asks the cluster whether it would accept the YAML and changes nothing.

Namespaces that belong to the cluster (`kube-…`, `gke-…`) are hidden at first, and their applications can only be restarted. What the sign-in may not see is named above the list.

**EKS:** the cluster has to know the user of the AWS account. If it answers 401, give that user an access entry in the EKS console (*Access* tab of the cluster).
**AKS:** clusters without local accounts, which only let Entra ID sign in, cannot be opened.
Private clusters can be opened only if this host reaches their address.

## Cloud Run and ECS

The services of all regions are listed with their state and image. You can change the image and the number of copies, roll a service out again and delete it. A new image on ECS makes a new revision of the task definition; the old one stays.

New services can be made on Cloud Run. On ECS they need roles, networks and a cluster first, so they are made in the AWS console and changed from here.

## Registries

A sign-in is tried before it is saved. It is used when an image is downloaded by

- Docker and Podman on this host, on servers under *Operating systems* and on hosts added here,
- containers VirtoMir makes from an image,
- Kubernetes, for applications started from here: the sign-in is stored in the cluster as a pull secret next to the application.

ECR, Artifact Registry and Azure registries of a saved cloud account are signed in to by themselves. containerd (`nerdctl`) does not use saved sign-ins.

## What was tried

Docker 29 over TLS and a k3s 1.34 cluster were used for real. EKS, GKE, AKS, Cloud Run, ECS and the cloud registries were only tested against stand-ins that answer like the clouds.
