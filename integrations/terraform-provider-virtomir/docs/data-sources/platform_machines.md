# data "virtomir_platform_machines"

The machines of the servers and other hypervisors added to VirtoMir (Proxmox VE, VMware, Hyper-V, …).

```hcl
data "virtomir_platform_machines" "pve" {
  platform = "proxmox@pve-01" # optional
  name     = "web"            # optional
}
```

`machines` is a list of `platform`, `id`, `name`, `state`, `vcpus`, `memory_mb`, `host` and `addresses`.
While a server does not answer, its machines are the last known ones and their `state` is `unknown`.
