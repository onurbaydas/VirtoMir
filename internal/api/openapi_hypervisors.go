package api

import "strings"

// OpenAPI for the machines of other hypervisors (ADR-0084).

func init() {
	moreBodies = append(moreBodies, hypervisorBody)
	moreSchemas = append(moreSchemas, hypervisorSchemas)
	machines := listOf("machines", "HypervisorMachine")
	machines["properties"].(map[string]any)["errors"] = map[string]any{"type": "object", "description": "hypervisor → why its part of the list is missing"}
	responseSchemas["GET /api/v1/hypervisors"] = listOf("hypervisors", "Hypervisor")
	responseSchemas["GET /api/v1/hypervisors/machines"] = machines
	responseSchemas["GET /api/v1/hypervisors/{hv}/options"] = schemaRef("HypervisorOptions")
	responseSchemas["GET /api/v1/hypervisors/{hv}/machines/{id}"] = schemaRef("HypervisorMachineDetail")
	responseSchemas["GET /api/v1/hypervisors/hosts"] = listOf("hosts", "HypervisorHost")
	responseSchemas["POST /api/v1/hypervisors/detect"] = listOf("found", "HypervisorFound")
	responseSchemas["POST /api/v1/hypervisors/scan"] = listOf("found", "HypervisorFound")
	responseSchemas["GET /api/v1/hypervisors/{hv}/inventory"] = schemaRef("HypervisorInventory")
	responseSchemas["GET /api/v1/hypervisors/{hv}/machines/{id}/link"] = map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}}
}

var remoteKinds = []string{"proxmox", "vmware", "hyperv", "xcpng", "kvm", "ovirt", "nutanix", "openstack", "incus", "xen", "bhyve", "ch"}

var cloudKinds = []string{"aws", "azure", "gcp", "oci", "hetzner", "digitalocean", "vultr", "linode", "scaleway"}

func hypervisorBody(p string) (map[string]any, bool) {
	str := map[string]any{"type": "string"}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	switch {
	case p == "/api/v1/hypervisors/remotes", p == "/api/v1/hypervisors/install":
		return obj(map[string]any{"kind": map[string]any{"type": "string", "enum": remoteKinds}, "name": str,
			"address":        map[string]any{"type": "string", "description": "kvm, hyperv, xen, bhyve, ch: user@host[:port] over SSH; the others: the host name or address, openstack: the auth URL; incus: host:port, only where the token's addresses cannot be reached"},
			"username":       str,
			"password":       map[string]any{"type": "string", "description": "over SSH it only puts this host's key there and is not kept; Proxmox VE: traded for an API token where the user may make one"},
			"region":         map[string]any{"type": "string", "description": "openstack"},
			"fingerprint":    map[string]any{"type": "string", "description": "the certificate that was confirmed; without it the answer is 200 with confirm when nobody vouches for the certificate"},
			"sshFingerprint": map[string]any{"type": "string", "description": "the SSH identity that was confirmed, likewise"},
			"ssh":            map[string]any{"type": "string", "description": "proxmox: root@host, where this host's key already opens it"},
			"token":          map[string]any{"type": "string", "description": "incus: what \"incus config trust add virtomir\" prints on that host"}}), true
	case p == "/api/v1/hypervisors/remotes/{hv}":
		return obj(map[string]any{"username": str, "password": str, "fingerprint": str}), true
	case p == "/api/v1/hypervisors/detect":
		return obj(map[string]any{"address": str}), true
	case p == "/api/v1/hypervisors/scan":
		return obj(map[string]any{}), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/hardware":
		n := map[string]any{"type": "integer"}
		return obj(map[string]any{"vcpus": n, "memoryMiB": n, "growDisk": str, "growToGiB": n, "addDiskGiB": n, "storage": str, "nic": str, "network": str,
			"size": map[string]any{"type": "string", "description": "a cloud's machine: one of the sizes of its options, instead of vcpus and memoryMiB"}}), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/firewall":
		return schemaRef("CloudRule"), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/address":
		return obj(map[string]any{"fixed": map[string]any{"type": "boolean"}}), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/project":
		return obj(map[string]any{"project": str}), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/clone":
		return obj(map[string]any{"name": str}), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/migrate":
		return obj(map[string]any{"node": str}), true
	case p == "/api/v1/hypervisors/{hv}/machines/{id}/import":
		return obj(map[string]any{"name": str, "pool": str, "os": map[string]any{"type": "string", "enum": []string{"", "linux", "windows", "other"}},
			"network": map[string]any{"type": "string", "description": "network:<name>, bridge:<name> or none; empty: this host's usual one"}}), true
	case p == "/api/v1/hypervisors/kubeconfig":
		return obj(map[string]any{"kubeconfig": map[string]any{"type": "string", "description": "empty: this host's own Kubernetes"}}), true
	case p == "/api/v1/hypervisors/{hv}/machines":
		return schemaRef("HypervisorMachineSpec"), true
	case strings.HasPrefix(p, "/api/v1/hypervisors/") && strings.HasSuffix(p, "/snapshots"):
		return obj(map[string]any{"name": str}), true
	case strings.HasPrefix(p, "/api/v1/hypervisors/"):
		return map[string]any{"type": "object"}, true
	}
	return nil, false
}

func hypervisorSchemas() map[string]any {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	boolean := map[string]any{"type": "boolean"}
	strs := map[string]any{"type": "array", "items": str}
	at := map[string]any{"type": "string", "format": "date-time"}
	refs := func(name string) map[string]any { return map[string]any{"type": "array", "items": schemaRef(name)} }
	obj := func(sets ...map[string]any) map[string]any {
		props := map[string]any{}
		for _, set := range sets {
			for k, v := range set {
				props[k] = v
			}
		}
		return map[string]any{"type": "object", "properties": props}
	}
	row := map[string]any{"hypervisor": str, "id": str, "name": str, "type": map[string]any{"type": "string", "enum": []string{"vm", "container", "microvm"}},
		"state": map[string]any{"type": "string", "enum": []string{"running", "paused", "stopped", "starting", "failed", "unknown"}},
		"vcpus": integer, "memoryMiB": integer, "image": str, "addresses": strs, "autostart": boolean, "created": at,
		"group": map[string]any{"type": "string", "description": "Incus project or Kubernetes namespace"},
		"node":  str, "template": boolean, "project": str, "owner": str, "usage": schemaRef("HypervisorUsage"),
		"size": map[string]any{"type": "string", "description": "the cloud's name for its CPUs and memory"}, "currency": str,
		"monthly": map[string]any{"type": "number", "description": "list price of a month without breaks, tax and traffic; missing: not known"}}
	list := refs("HypervisorChoice")
	num := map[string]any{"type": "number"}
	return map[string]any{
		"HypervisorUsage":     obj(map[string]any{"cpuPercent": num, "memoryUsedMiB": integer, "diskRead": num, "diskWrite": num, "netIn": num, "netOut": num}),
		"HypervisorNode":      obj(map[string]any{"name": str, "state": map[string]any{"type": "string", "enum": []string{"online", "maintenance", "offline"}}, "version": str, "cpus": integer, "memoryMiB": integer, "machines": integer, "usage": schemaRef("HypervisorUsage")}),
		"HypervisorStore":     obj(map[string]any{"name": str, "node": str, "type": str, "totalBytes": integer, "usedBytes": integer}),
		"HypervisorNetwork":   obj(map[string]any{"name": str, "node": str, "type": str}),
		"HypervisorInventory": obj(map[string]any{"nodes": refs("HypervisorNode"), "stores": refs("HypervisorStore"), "networks": refs("HypervisorNetwork")}),
		"HypervisorHost": obj(map[string]any{"id": str, "kind": str, "name": str, "address": str, "state": str, "version": str, "message": str, "product": str,
			"seen": at, "error": str, "machines": integer, "running": integer, "nodes": refs("HypervisorNode"), "stores": refs("HypervisorStore")}),
		"HypervisorFound": obj(map[string]any{"kind": map[string]any{"type": "string", "description": "a kind of hypervisor, or virtomir"}, "address": str, "name": str, "sure": boolean, "added": boolean}),
		"Hypervisor": obj(map[string]any{"id": str, "name": str, "address": str, "version": str, "message": str,
			"kind": map[string]any{"type": "string", "enum": append(append([]string{"firecracker", "crosvm", "kubevirt"}, remoteKinds...), cloudKinds...)}, "product": str, "cloud": boolean,
			"state": map[string]any{"type": "string", "enum": []string{"running", "stopped", "missing"}}}),
		"HypervisorMachine":  obj(row),
		"HypervisorDisk":     obj(map[string]any{"name": str, "source": str, "sizeBytes": integer, "readOnly": boolean}),
		"HypervisorNIC":      obj(map[string]any{"name": str, "network": str, "mac": str}),
		"HypervisorSnapshot": obj(map[string]any{"name": str, "created": at}),
		"HypervisorMachineDetail": obj(row, map[string]any{"disks": refs("HypervisorDisk"), "nics": refs("HypervisorNIC"), "actions": strs, "console": boolean,
			"canSnapshot": boolean, "nodes": strs, "can": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"change", "clone", "migrate", "screen", "link", "backup", "import", "delete", "firewall", "address"}}}, "firewall": schemaRef("CloudFirewall"), "fixedAddress": boolean, "snapshots": refs("HypervisorSnapshot"),
			"definition": map[string]any{"type": "string", "description": "the hypervisor's own XML, YAML or JSON; for admins only"}}),
		"HypervisorChoice": obj(map[string]any{"value": str, "label": str, "types": strs, "arch": str}),
		"HypervisorSize":   obj(map[string]any{"name": str, "vcpus": integer, "memoryMiB": integer, "diskGiB": integer, "arch": str, "monthly": num}),
		"CloudRule": obj(map[string]any{"id": str, "protocol": map[string]any{"type": "string", "description": "tcp, udp or icmp; any in answers"}, "ports": map[string]any{"type": "string", "description": "22, 8000-8100, or empty for all"},
			"source": map[string]any{"type": "string", "description": "an address or a network; empty: everybody"}, "note": str, "shared": map[string]any{"type": "boolean", "description": "other machines use it too: it cannot be removed here"}}),
		"CloudFirewall": obj(map[string]any{"on": boolean, "rules": refs("CloudRule")}),
		"HypervisorOptions": obj(map[string]any{"types": list, "images": list, "kernels": list, "networks": list, "storages": list, "groups": list,
			"sshKey": boolean, "autostart": boolean, "missing": str, "download": str, "sshKeyNeeded": boolean,
			"regional": map[string]any{"type": "boolean", "description": "the groups are regions; ask again with ?region= for another one"}, "region": str, "sizes": refs("HypervisorSize"), "currency": str, "chooseDisk": boolean, "minDiskGiB": integer}),
		"HypervisorMachineSpec": obj(map[string]any{"name": str, "type": str, "image": str, "kernel": str, "vcpus": integer, "memoryMiB": integer, "diskGiB": integer,
			"network": str, "storage": str, "group": str, "sshKey": str, "autostart": boolean, "start": boolean, "size": map[string]any{"type": "string", "description": "a cloud: one of the sizes of its options"}}),
	}
}
