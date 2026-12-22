package api

// OpenAPI for machines from other platforms (ADR-0085).

func init() {
	moreBodies = append(moreBodies, importsBody)
	moreSchemas = append(moreSchemas, importsSchemas)
	inventory := listOf("machines", "ImportableMachine")
	inventory["properties"].(map[string]any)["fingerprint"] = map[string]any{"type": "string",
		"description": "instead of machines: the SHA-256 fingerprint of a certificate no authority signed; send it back as fingerprint once you compared it"}
	responseSchemas["POST /api/v1/imports/inventory"] = inventory
}

func importConnection() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{
		"kind":     map[string]any{"type": "string", "enum": []string{"proxmox", "xen", "hyperv", "vmx"}},
		"address":  map[string]any{"type": "string", "description": "proxmox, hyperv: user@host[:port], over SSH with root's key; xen: host[:port]; vmx: a folder on this host"},
		"username": str, "password": map[string]any{"type": "string", "description": "xen only; not kept"}, "fingerprint": str,
	}
}

func importsBody(p string) (map[string]any, bool) {
	str := map[string]any{"type": "string"}
	props := importConnection()
	switch p {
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
	return map[string]any{"ImportableMachine": obj(map[string]any{
		"id": str, "name": str, "host": str, "state": map[string]any{"type": "string", "enum": []string{"running", "off", "other"}},
		"os":    map[string]any{"type": "string", "enum": []string{"linux", "windows", ""}},
		"vcpus": integer, "memoryMiB": integer, "uefi": boolean, "secureBoot": boolean, "tpm": boolean,
		"disks": list(obj(map[string]any{"name": str, "capacityBytes": integer})),
		"nics":  list(obj(map[string]any{"network": str, "mac": str})),
		"notes": list(str), "blocked": map[string]any{"type": "string", "description": "why it cannot be brought over as it is"},
	})}
}
