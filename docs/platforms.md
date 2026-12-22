# VirtoMir below other platforms

Cloud management platforms and provisioning tools can drive VirtoMir through what it offers to
everybody: one REST API over HTTPS, described at `/api/v1/openapi.json` (OpenAPI 3.1).

## What to connect

| Tool | Use |
| --- | --- |
| Terraform, OpenTofu | the [provider](../integrations/terraform-provider-virtomir) |
| Ansible, AWX | the [collection](../integrations/ansible) |
| Packer | the [plugin](../integrations/packer-plugin-virtomir) |
| Kubernetes | the [CSI driver, load balancers and node zones](../integrations/virtomir-csi) and the [operator](../integrations/virtomir-operator) |
| a program of your own | the [client libraries](../sdk), or one generated from the OpenAPI document |
| a shell script | the [command line](cli.md) |

Give each of them an API token of its own (**Account → API tokens**), limited to what it manages: a token
can be narrowed to a project, a network, a storage pool or single machines, and it can expire. In a cluster
any host answers for all of them; `/api/v1/hosts/{host}/…` is the same endpoint on another member.

## The calls a platform needs

| | |
| --- | --- |
| Inventory | `GET /cluster`, `/domains`, `/storage/pools`, `/networks`, and `/stream`, live values once a second (server-sent events) |
| Create | `POST /domains` from an image, an ISO, a template or an empty disk |
| Power | `POST /domains/{uuid}/actions/{action}` |
| Snapshots | `GET`, `POST /domains/{uuid}/snapshots`, `POST …/{name}/revert`, `DELETE …/{name}` |
| Long work | answers 202 with a job: ask `GET /jobs/{id}` until its `state` is `succeeded` or `failed` |

Errors are always `{"error": "…"}` with a sentence that can be shown to people. 422 means that the request
does not make sense, 409 that it is refused as things are now.

## HPE Morpheus, HPE VM Essentials

- **Morpheus over VirtoMir**: there is no cloud plugin yet. Morpheus runs Terraform and Ansible as tasks and
  in catalogue items; with the provider or the collection above it orders and removes machines here.
- **Away from VM Essentials**: its hosts run KVM and libvirt. *Machines → Import → Another platform → KVM / libvirt*
  reads the machines over SSH and copies them.

## ManageIQ, Red Hat CloudForms

There is no provider plugin yet. Use the Ansible collection in ManageIQ's embedded Ansible, or a catalogue
item of type Terraform.

## Foreman, Red Hat Satellite

Foreman's own **Libvirt** compute resource works with the libvirt of a VirtoMir host
(`qemu+ssh://root@host/system`). Machines that Foreman makes appear in VirtoMir at once, because both read
the same libvirt; its networks and pools are the ones you see in VirtoMir. What VirtoMir adds, such as
projects, quotas and permissions, does not bind Foreman, which goes to libvirt directly.

## Apache CloudStack, OpenNebula

Both manage KVM hosts by themselves and keep their own record of every machine. Two rules:

- **One owner for each host.** Do not add a host with machines of yours to CloudStack: its agent rewrites
  libvirt's settings and it expects to be alone. Run VirtoMir on other hosts.
- **VirtoMir may watch.** Installed on such a host it shows the platform's machines with charts, alerts and
  their console. Do not change them there: the platform does not learn of it, and puts back or loses the
  change. Sign in with the viewer role to be safe, and leave VirtoMir's high availability off.

Machines leave both platforms through *Machines → Import → Another platform →
KVM / libvirt*, once they are stopped there.

## Writing a plugin

A plugin for one of these platforms lives in a repository of its own, in the platform's language, and needs a
running instance of the platform to be tested. VirtoMir's side is ready: the calls above, tokens with a
narrow scope, and names that do not change within `/api/v1`. Open an issue if a call is missing.
