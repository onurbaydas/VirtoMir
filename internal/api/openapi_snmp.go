package api

func init() {
	moreBodies = append(moreBodies, func(p string) (map[string]any, bool) {
		if p != "/api/v1/host/snmp" {
			return nil, false
		}
		return schemaRef("SNMPSettings"), true
	})
	moreSchemas = append(moreSchemas, func() map[string]any {
		str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
		flag := func(d string) map[string]any { return map[string]any{"type": "boolean", "description": d} }
		return map[string]any{"SNMPSettings": map[string]any{"type": "object", "properties": map[string]any{
			"enabled": flag("serve VirtoMir's objects through snmpd"), "community": str("empty: snmpd's own access rules"),
			"from": str("address or network that may ask"), "listen": str("read-only: where snmpd answers"),
			"installed": flag("read-only"), "connected": flag("read-only: snmpd talks to VirtoMir"), "error": str("read-only"),
			"engineId": str("read-only: sender of SNMPv3 traps"), "root": str("read-only: the MIB's OID"),
		}}}
	})
	responseSchemas["GET /api/v1/host/snmp"] = schemaRef("SNMPSettings")
	responseSchemas["PUT /api/v1/host/snmp"] = schemaRef("SNMPSettings")
}
