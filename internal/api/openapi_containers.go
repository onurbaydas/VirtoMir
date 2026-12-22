package api

import "strings"

// OpenAPI for application containers on Docker, Podman and containerd (ADR-0083).

func init() {
	moreBodies = append(moreBodies, containerBody)
	moreSchemas = append(moreSchemas, containerSchemas)
	collected := func(key, item string) map[string]any {
		l := listOf(key, item)
		l["properties"].(map[string]any)["errors"] = map[string]any{"type": "object", "description": "engine → why its part of the list is missing"}
		return l
	}
	responseSchemas["GET /api/v1/engines"] = listOf("engines", "ContainerEngine")
	responseSchemas["GET /api/v1/engines/images"] = collected("images", "ContainerImage")
	responseSchemas["GET /api/v1/engines/volumes"] = collected("volumes", "ContainerVolume")
	responseSchemas["GET /api/v1/engines/networks"] = collected("networks", "ContainerNetwork")
	responseSchemas["GET /api/v1/containers"] = collected("containers", "Container")
	responseSchemas["GET /api/v1/containers/stats"] = collected("stats", "ContainerStats")
	responseSchemas["GET /api/v1/containers/{engine}/{id}"] = schemaRef("ContainerDetail")
	responseSchemas["GET /api/v1/containers/{engine}/{id}/logs"] = map[string]any{"type": "string", "description": "the log as text; ?tail=500, ?follow=true, ?timestamps=true"}
}

func containerBody(p string) (map[string]any, bool) {
	str := map[string]any{"type": "string"}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	if !strings.HasPrefix(p, "/api/v1/engines/") && !strings.HasPrefix(p, "/api/v1/containers/") {
		return nil, false
	}
	switch {
	case p == "/api/v1/containers/{engine}":
		return schemaRef("ContainerSpec"), true
	case strings.HasSuffix(p, "/settings"):
		return schemaRef("ContainerSettings"), true
	case strings.HasSuffix(p, "/images"):
		return obj(map[string]any{"image": str}), true
	case strings.HasSuffix(p, "/volumes"):
		return obj(map[string]any{"name": str}), true
	case strings.HasSuffix(p, "/networks"):
		return obj(map[string]any{"name": str, "subnet": str, "internal": map[string]any{"type": "boolean"}}), true
	}
	return map[string]any{"type": "object"}, true
}

func containerSchemas() map[string]any {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	boolean := map[string]any{"type": "boolean"}
	strs := map[string]any{"type": "array", "items": str}
	at := map[string]any{"type": "string", "format": "date-time"}
	engine := map[string]any{"type": "string", "enum": []string{"docker", "podman", "containerd"}}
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
	settings := map[string]any{"restart": map[string]any{"type": "string", "enum": []string{"no", "on-failure", "always", "unless-stopped"}},
		"memoryMiB": map[string]any{"type": "integer", "description": "0: no limit"}, "cpus": map[string]any{"type": "number", "description": "0: no limit"}}
	row := map[string]any{"engine": engine, "id": str, "name": str, "image": str,
		"state":  map[string]any{"type": "string", "enum": []string{"created", "running", "paused", "restarting", "exited", "dead", "unknown"}},
		"health": str, "exitCode": integer, "created": at, "ports": refs("ContainerPort"), "stack": str, "service": str,
		"managedBy": map[string]any{"type": "string", "description": "kubernetes or ceph (not changed from here), systemd, or absent"}}
	return map[string]any{
		"ContainerEngine": obj(map[string]any{"id": engine, "name": str, "state": map[string]any{"type": "string", "enum": []string{"running", "stopped", "missing"}},
			"version": str, "readOnly": boolean, "message": str}),
		"ContainerPort":     obj(map[string]any{"hostIp": str, "hostPort": integer, "containerPort": integer, "protocol": str}),
		"ContainerMount":    obj(map[string]any{"type": str, "source": str, "target": str, "readOnly": boolean}),
		"Container":         obj(row),
		"ContainerSettings": obj(settings),
		"ContainerDetail": obj(row, settings, map[string]any{"started": at, "finished": at, "command": strs, "arguments": strs,
			"env":    map[string]any{"type": "array", "items": str, "description": "NAME=value; the values are hidden from everyone but admins"},
			"labels": map[string]any{"type": "object"}, "mounts": refs("ContainerMount"),
			"networks": map[string]any{"type": "array", "items": obj(map[string]any{"name": str, "address": str})},
			"hostname": str, "user": str, "privileged": boolean, "hostNetwork": boolean}),
		"ContainerSpec": obj(settings, map[string]any{"name": str, "image": str, "command": strs, "env": strs,
			"ports": refs("ContainerPort"), "mounts": refs("ContainerMount"), "network": str}),
		"ContainerStats": obj(map[string]any{"engine": engine, "id": str,
			"cpuPercent":  map[string]any{"type": []string{"number", "null"}, "description": "100 is one whole CPU; null on the first call"},
			"memoryBytes": integer, "memoryLimit": integer, "rxBytes": integer, "txBytes": integer, "pids": integer}),
		"ContainerImage":   obj(map[string]any{"engine": engine, "id": str, "tags": strs, "sizeBytes": integer, "created": at, "usedBy": strs}),
		"ContainerVolume":  obj(map[string]any{"engine": engine, "name": str, "driver": str, "path": str, "usedBy": strs}),
		"ContainerNetwork": obj(map[string]any{"engine": engine, "id": str, "name": str, "driver": str, "subnet": str, "gateway": str, "internal": boolean, "builtIn": boolean}),
	}
}
