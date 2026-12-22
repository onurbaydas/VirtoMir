package api

import "strings"

func init() {
	moreBodies = append(moreBodies, backupSessionBody)
	moreSchemas = append(moreSchemas, backupSessionSchemas)
	d := "/api/v1/domains/{uuid}/"
	responseSchemas["GET /api/v1/backup-sessions"] = listOf("sessions", "BackupSession")
	responseSchemas["GET "+d+"backup-sessions"] = listOf("sessions", "BackupSession")
	responseSchemas["POST "+d+"backup-sessions"] = schemaRef("BackupSession")
	responseSchemas["GET "+d+"backup-sessions/{id}"] = schemaRef("BackupSession")
	responseSchemas["GET "+d+"backup-sessions/{id}/disks/{target}/extents"] = schemaRef("SessionExtents")
	responseSchemas["GET "+d+"checkpoints"] = listOf("checkpoints", "BackupCheckpoint")
	responseSchemas["GET /api/v1/restore-sessions"] = listOf("sessions", "BackupSession")
	responseSchemas["POST /api/v1/restore-sessions"] = schemaRef("BackupSession")
	responseSchemas["GET /api/v1/restore-sessions/{id}"] = schemaRef("BackupSession")
}

func backupSessionBody(p string) (map[string]any, bool) {
	switch {
	case p == "/api/v1/restore-sessions":
		return schemaRef("RestoreSpec"), true
	case strings.HasPrefix(p, "/api/v1/restore-sessions/") && strings.HasSuffix(p, "/zero"):
		return schemaRef("SessionExtent"), true
	case strings.HasSuffix(p, "/backup-sessions"):
		return map[string]any{"type": "object", "properties": map[string]any{
			"from": map[string]any{"type": "string", "description": "checkpoint of the last session; empty: everything"}}}, true
	}
	return nil, false
}

func backupSessionSchemas() map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	num := func(d string) map[string]any {
		return map[string]any{"type": "integer", "format": "int64", "description": d}
	}
	flag := func(d string) map[string]any { return map[string]any{"type": "boolean", "description": d} }
	obj := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	list := func(items map[string]any) map[string]any { return map[string]any{"type": "array", "items": items} }
	disks := list(obj(map[string]any{"target": str("vda"), "sizeBytes": num(""), "writtenBytes": num("in a restore session")}))
	return map[string]any{
		"BackupSession": obj(map[string]any{
			"id": str(""), "machine": str(""), "uuid": str(""), "client": str("the token (or user) it belongs to"),
			"started": str(""), "expires": str("moves with every request"), "live": flag("the machine runs"),
			"consistency": str("frozen or crash"), "incremental": flag("the extents list only what changed since from"),
			"from": str(""), "fullReason": str("why everything has to be read although from was given"),
			"checkpoint": str("pass it as from next time"), "checkpointNote": str("why there is none"),
			"domainXml": str("what a restore session needs"), "disks": disks,
		}),
		"SessionExtent":    obj(map[string]any{"offset": num(""), "length": num(""), "zero": flag("reads as zeros")}),
		"SessionExtents":   obj(map[string]any{"extents": list(schemaRef("SessionExtent")), "next": num("offset to go on at; missing at the end")}),
		"BackupCheckpoint": obj(map[string]any{"name": str(""), "client": str(""), "created": str("")}),
		"RestoreSpec": obj(map[string]any{
			"domainXml": str("as the backup session returned it"), "name": str("empty: the name in the definition"), "pool": str("where the disks go"),
			"networks":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "network of the definition → network:<name>, bridge:<name> or none"},
			"keepIdentity": flag("keep the UUID and MAC addresses, when the original is gone"), "disks": disks,
		}),
	}
}
