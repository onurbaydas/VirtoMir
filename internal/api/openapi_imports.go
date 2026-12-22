package api

// OpenAPI for machines from other platforms (ADR-0085).

func init() {
	moreBodies = append(moreBodies, importsBody)
	moreSchemas = append(moreSchemas, importsSchemas)
	inventory := listOf("machines", "ImportableMachine")
	inventory["properties"].(map[string]any)["fingerprint"] = map[string]any{"type": "string",
		"description": "instead of machines: the SHA-256 fingerprint of a certificate no authority signed; send it back as fingerprint once you compared it"}
	responseSchemas["POST /api/v1/imports/inventory"] = inventory
	responseSchemas["GET /api/v1/clouds"] = listOf("clouds", "CloudAccount")
	responseSchemas["PUT /api/v1/clouds"] = listOf("clouds", "CloudAccount")
	responseSchemas["POST /api/v1/imports/bundles"] = map[string]any{"type": "object", "properties": map[string]any{
		"path": map[string]any{"type": "string", "description": "the address for the inventory; deleted after the import, or after a day"}}}
}

func importConnection() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{
		"kind":     map[string]any{"type": "string", "enum": []string{"proxmox", "xen", "hyperv", "libvirt", "ovirt", "nutanix", "openstack", "vmx", "virtualbox", "parallels", "utm", "vma", "xva", "hyperv-export", "incus", "kubevirt", "aws", "azure", "gcp", "oci"}},
		"address":  map[string]any{"type": "string", "description": "proxmox, hyperv, libvirt: user@host[:port], over SSH with root's key; xen, ovirt, nutanix: host[:port]; openstack: the auth_url; vmx, virtualbox, parallels, utm, vma, xva, hyperv-export: a folder on this host; empty for the others"},
		"username": str, "password": map[string]any{"type": "string", "description": "xen, ovirt, nutanix, openstack (the secret of an application credential); not kept"},
		"fingerprint": map[string]any{"type": "string", "description": "of certificates no authority signed, separated by commas"},
		"region":      map[string]any{"type": "string", "description": "openstack, when the cloud has several"},
		"account":     map[string]any{"type": "string", "description": "aws, azure, gcp, oci: the name of a saved account; incus, kubevirt: the hypervisor's id"},
	}
}

func importsBody(p string) (map[string]any, bool) {
	str := map[string]any{"type": "string"}
	props := importConnection()
	switch p {
	case "/api/v1/clouds":
		return schemaRef("CloudAccount"), true
	case "/api/v1/domains/{uuid}/copy-to-cloud":
		return map[string]any{"type": "object", "properties": map[string]any{"account": str}}, true
	case "/api/v1/domains/{uuid}/copy-to-hypervisor":
		return map[string]any{"type": "object", "properties": map[string]any{"hypervisor": str, "name": str, "network": str, "storage": str,
			"group": map[string]any{"type": "string", "description": "Incus project or Kubernetes namespace"}}}, true
	case "/api/v1/vmware/library/import":
		return map[string]any{"type": "object", "properties": map[string]any{"item": str, "pool": str, "name": str, "template": map[string]any{"type": "boolean"}}}, true
	case "/api/v1/imports/inventory":
	case "/api/v1/imports/machines":
		props["machine"] = map[string]any{"type": "string", "description": "its id in the inventory"}
		props["name"], props["pool"] = str, str
		props["os"] = map[string]any{"type": "string", "enum": []string{"linux", "windows", "other"}}
		props["networks"] = map[string]any{"type": "object", "additionalProperties": str, "description": "network at the source → network:<name>, bridge:<name> or none"}
	default:
		return nil, false
	}
	return map[string]any{"type": "object", "properties": props}, true
}

func importsSchemas() map[string]any {
	str, integer, boolean := map[string]any{"type": "string"}, map[string]any{"type": "integer"}, map[string]any{"type": "boolean"}
	list := func(items map[string]any) map[string]any { return map[string]any{"type": "array", "items": items} }
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	return map[string]any{"CloudAccount": obj(map[string]any{
		"name": str, "kind": map[string]any{"type": "string", "enum": []string{"aws", "azure", "gcp", "oci"}}, "region": str,
		"id":      map[string]any{"type": "string", "description": "access key ID, client ID or user OCID"},
		"tenant":  map[string]any{"type": "string", "description": "azure: directory ID; oci: tenancy OCID"},
		"project": map[string]any{"type": "string", "description": "azure: subscription ID; oci: compartment OCID"},
		"group":   map[string]any{"type": "string", "description": "azure: the resource group new disks go to"},
		"bucket":  map[string]any{"type": "string", "description": "gcp, oci: where files pass through"}, "fingerprint": str,
		"secret": map[string]any{"type": "string", "description": "shown masked; the mask sent back keeps it"},
	}), "ImportableMachine": obj(map[string]any{
		"id": str, "name": str, "host": str, "state": map[string]any{"type": "string", "enum": []string{"running", "off", "other"}},
		"os":    map[string]any{"type": "string", "enum": []string{"linux", "windows", ""}},
		"vcpus": integer, "memoryMiB": integer, "uefi": boolean, "secureBoot": boolean, "tpm": boolean,
		"disks": list(obj(map[string]any{"name": str, "capacityBytes": integer})),
		"nics":  list(obj(map[string]any{"network": str, "mac": str})),
		"notes": list(str), "blocked": map[string]any{"type": "string", "description": "why it cannot be brought over as it is"},
	})}
}
