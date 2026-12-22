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
}

func hypervisorBody(p string) (map[string]any, bool) {
	str := map[string]any{"type": "string"}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	switch {
	case p == "/api/v1/hypervisors/remotes":
		return obj(map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"incus", "xen", "bhyve", "ch"}}, "name": str,
			"address": map[string]any{"type": "string", "description": "user@host[:port], reached over SSH with root's key; incus: host:port, only where the token's addresses cannot be reached"},
			"token":   map[string]any{"type": "string", "description": "incus: what \"incus config trust add virtomir\" prints on that host"}}), true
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
		"group": map[string]any{"type": "string", "description": "Incus project or Kubernetes namespace"}}
	list := refs("HypervisorChoice")
	return map[string]any{
		"Hypervisor": obj(map[string]any{"id": str, "name": str, "address": str, "version": str, "message": str,
			"kind":  map[string]any{"type": "string", "enum": []string{"incus", "ch", "firecracker", "crosvm", "kubevirt", "xen", "bhyve"}},
			"state": map[string]any{"type": "string", "enum": []string{"running", "stopped", "missing"}}}),
		"HypervisorMachine":  obj(row),
		"HypervisorDisk":     obj(map[string]any{"name": str, "source": str, "sizeBytes": integer, "readOnly": boolean}),
		"HypervisorNIC":      obj(map[string]any{"name": str, "network": str, "mac": str}),
		"HypervisorSnapshot": obj(map[string]any{"name": str, "created": at}),
		"HypervisorMachineDetail": obj(row, map[string]any{"disks": refs("HypervisorDisk"), "nics": refs("HypervisorNIC"), "actions": strs, "console": boolean,
			"canSnapshot": boolean, "snapshots": refs("HypervisorSnapshot"),
			"definition": map[string]any{"type": "string", "description": "the hypervisor's own XML, YAML or JSON; for admins only"}}),
		"HypervisorChoice": obj(map[string]any{"value": str, "label": str, "types": strs}),
		"HypervisorOptions": obj(map[string]any{"types": list, "images": list, "kernels": list, "networks": list, "storages": list, "groups": list,
			"sshKey": boolean, "autostart": boolean, "missing": str, "download": str}),
		"HypervisorMachineSpec": obj(map[string]any{"name": str, "type": str, "image": str, "kernel": str, "vcpus": integer, "memoryMiB": integer, "diskGiB": integer,
			"network": str, "storage": str, "group": str, "sshKey": str, "autostart": boolean, "start": boolean}),
	}
}
