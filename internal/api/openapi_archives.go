package api

import "strings"

func init() {
	moreBodies = append(moreBodies, archiveBody)
	moreSchemas = append(moreSchemas, archiveSchemas)
	responseSchemas["GET /api/v1/archives"] = schemaRef("ArchiveTargets")
	responseSchemas["GET /api/v1/remotes"] = listOf("remotes", "Remote")
}

func archiveBody(p string) (map[string]any, bool) {
	str := map[string]any{"type": "string"}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	switch {
	case p == "/api/v1/remotes":
		return schemaRef("Remote"), true
	case p == "/api/v1/archives/check":
		return obj(map[string]any{"pool": str, "volume": str, "url": str}), true
	case p == "/api/v1/domains/import-archive":
		return obj(map[string]any{"pool": str, "volume": str, "url": str, "options": schemaRef("ArchiveImport")}), true
	case strings.HasSuffix(p, "/copy-to"):
		return obj(map[string]any{"remote": str, "options": schemaRef("ArchiveImport")}), true
	case strings.HasPrefix(p, "/api/v1/domains/") && strings.HasSuffix(p, "/export"):
		return obj(map[string]any{"pool": str}), true
	}
	return nil, false
}

func archiveSchemas() map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	num, strs := map[string]any{"type": "integer"}, map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	list := func(items map[string]any) map[string]any { return map[string]any{"type": "array", "items": items} }
	return map[string]any{
		"ArchiveImport": obj(map[string]any{
			"name": str("empty: the name in the archive"), "pool": str("where the disks go"),
			"networks":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "network of the archive → network:<name>, bridge:<name> or none"},
			"keepIdentity": map[string]any{"type": "boolean", "description": "keep the UUID and MAC addresses, when the original will not run any more"},
		}),
		"Remote": obj(map[string]any{"name": str(""), "url": str("https://host:8420"), "token": str("write-only; shown masked"),
			"fingerprint": str("SHA-256 of a self-signed certificate")}),
		"ArchiveTargets": obj(map[string]any{
			"host": str(""), "networks": strs, "machines": strs,
			"pools":    list(obj(map[string]any{"name": str(""), "availableBytes": num})),
			"archives": list(obj(map[string]any{"pool": str(""), "volume": str(""), "sizeBytes": num})),
		}),
	}
}
