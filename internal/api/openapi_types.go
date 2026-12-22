package api

import (
	"encoding"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/dnszone"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/netfwd"
	"github.com/onurbaydas/virtomir/internal/objstore"
	"github.com/onurbaydas/virtomir/internal/offsite"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/profile"
	"github.com/onurbaydas/virtomir/internal/virt"
	"github.com/onurbaydas/virtomir/internal/vmware"
)

// OpenAPI read off the Go types themselves, so that the description cannot fall behind:
// typeSchema turns a type into the JSON Schema of what encoding/json makes of it.

var (
	timeType      = reflect.TypeFor[time.Time]()
	marshalerType = reflect.TypeFor[json.Marshaler]()
	textType      = reflect.TypeFor[encoding.TextMarshaler]()
)

func schemaFor[T any]() map[string]any { return typeSchema(reflect.TypeFor[T](), nil) }

func typeSchema(t reflect.Type, seen []reflect.Type) map[string]any {
	any1 := map[string]any{}
	switch {
	case t == timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case t.Kind() == reflect.Pointer:
		return typeSchema(t.Elem(), seen)
	case t.Implements(textType):
		return map[string]any{"type": "string"}
	case t.Implements(marshalerType): // its own form: a text such as a role's name, or anything
		if b, err := json.Marshal(reflect.Zero(t).Interface()); err == nil && b[0] == '"' {
			return map[string]any{"type": "string"}
		}
		return any1
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}
		}
		return map[string]any{"type": "array", "items": typeSchema(t.Elem(), seen)}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": typeSchema(t.Elem(), seen)}
	case reflect.Struct:
		for _, s := range seen {
			if s == t {
				return map[string]any{"type": "object"}
			}
		}
		props := map[string]any{}
		structProps(t, append(seen[:len(seen):len(seen)], t), props)
		return map[string]any{"type": "object", "properties": props}
	}
	return any1
}

func structProps(t reflect.Type, seen []reflect.Type, props map[string]any) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-":
			continue
		case f.Anonymous && name == "":
			e := f.Type
			if e.Kind() == reflect.Pointer {
				e = e.Elem()
			}
			if e.Kind() == reflect.Struct {
				inner := map[string]any{}
				structProps(e, seen, inner)
				for k, v := range inner {
					if _, taken := props[k]; !taken {
						props[k] = v
					}
				}
				continue
			}
		case !f.IsExported():
			continue
		}
		if name == "" {
			name = f.Name
		}
		props[name] = typeSchema(f.Type, seen)
	}
}

// typedBodies are request bodies by path, for every method that takes one there.
var typedBodies = map[string]map[string]any{}

func objOf(props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props}
}

func listIn(field string, items map[string]any) map[string]any {
	return objOf(map[string]any{field: map[string]any{"type": "array", "items": items}})
}

func init() {
	str, num, yes := map[string]any{"type": "string"}, map[string]any{"type": "integer"}, map[string]any{"type": "boolean"}
	strs := map[string]any{"type": "array", "items": str}
	job := schemaFor[jobs.Job]()

	get := func(path string, sch map[string]any) { responseSchemas["GET /api/v1"+path] = sch }
	body := func(path string, sch map[string]any) { typedBodies["/api/v1"+path] = sch }

	offsiteState := objOf(map[string]any{"config": schemaFor[offsite.Config](), "status": schemaFor[offsite.Status]()})
	get("/offsite", offsiteState)
	responseSchemas["PUT /api/v1/offsite"] = offsiteState
	body("/offsite", schemaFor[offsite.Config]())
	body("/offsite/check", objOf(map[string]any{"init": yes}))
	responseSchemas["POST /api/v1/offsite/check"] = objOf(map[string]any{"message": str})
	get("/offsite/key", map[string]any{"type": "object", "description": "the encryption key file of proxmox-backup-client"})
	get("/offsite/snapshots", listIn("snapshots", schemaFor[offsite.Snapshot]()))
	body("/offsite/upload", objOf(map[string]any{"backup": str}))
	body("/offsite/restore", objOf(map[string]any{"snapshot": str}))

	get("/permissions", listIn("permissions", schemaFor[perm.Grant]()))
	body("/permissions", schemaFor[perm.Grant]())
	body("/permissions/{id}", schemaFor[perm.Grant]())
	get("/permissions/subjects", objOf(map[string]any{"users": strs, "groups": strs}))
	get("/account/access", schemaFor[MyAccess]())
	get("/tokens", listIn("tokens", schemaFor[auth.Token]()))
	body("/tokens", objOf(map[string]any{
		"name": str, "ttlDays": map[string]any{"type": "integer", "description": "0: no expiry"},
		"role":  map[string]any{"type": "string", "enum": []string{"viewer", "operator", "admin", "backup"}},
		"scope": map[string]any{"type": "array", "items": schemaFor[perm.Rule](), "description": "narrows the token to these objects; the role does not count then"},
	}))

	get("/profiles", listIn("profiles", schemaFor[profile.Profile]()))
	body("/profiles", schemaFor[profile.Profile]())
	body("/profiles/{id}", schemaFor[profile.Profile]())
	results := listIn("machines", schemaFor[ProfileResult]())
	get("/profiles/{id}/machines", results)
	responseSchemas["POST /api/v1/profiles/{id}/apply"] = results
	for _, p := range []string{"/domains/{uuid}/profiles", "/domains/{uuid}/profiles/preview"} {
		body(p, objOf(map[string]any{"profiles": strs}))
	}
	responseSchemas["PUT /api/v1/domains/{uuid}/profiles"] = schemaFor[ProfileResult]()
	responseSchemas["POST /api/v1/domains/{uuid}/profiles/preview"] = schemaFor[ProfileResult]()

	get("/domains/{uuid}/container", schemaFor[virt.ContainerSettings]())
	body("/domains/{uuid}/container", schemaFor[virt.ContainerSettings]())

	forwards := listIn("forwards", schemaFor[netfwd.View]())
	forwards["properties"].(map[string]any)["hostAddresses"] = strs
	get("/port-forwards", forwards)
	body("/port-forwards", schemaFor[netfwd.Forward]())
	body("/port-forwards/{id}", schemaFor[netfwd.Forward]())
	get("/dns-zone", schemaFor[DNSZoneView]())
	responseSchemas["PUT /api/v1/dns-zone"] = schemaFor[DNSZoneView]()
	body("/dns-zone", schemaFor[dnszone.Config]())
	get("/dns-zone/names", listIn("names", schemaFor[dnszone.Host]()))
	get("/network-acls", listIn("acls", schemaFor[NetACLView]()))
	body("/network-acls", schemaFor[netacl.ACL]())
	body("/network-acls/{id}", schemaFor[netacl.ACL]())

	get("/storage/backends", schemaFor[StorageBackends]())
	body("/storage/pools", schemaFor[virt.PoolSpec]())
	get("/storage/pools/{pool}/thin", listIn("thinPools", schemaFor[virt.ThinPool]()))
	body("/storage/pools/{pool}/thin", schemaFor[virt.ThinPoolSpec]())
	get("/storage/zfs/replicas", listIn("replicas", schemaFor[ZFSReplicaView]()))
	body("/storage/zfs/replicas/{uuid}/start", objOf(map[string]any{
		"sourceIsOff": map[string]any{"type": "boolean", "description": "confirms that a source that does not answer is off"}}))

	get("/s3/endpoint", schemaFor[EndpointView]())
	body("/s3/endpoint", schemaFor[objstore.Endpoint]())
	buckets := listIn("buckets", schemaFor[BucketView]())
	buckets["properties"].(map[string]any)["set"] = yes
	buckets["properties"].(map[string]any)["kind"] = str
	get("/s3/buckets", buckets)
	body("/s3/buckets", schemaFor[objstore.Bucket]())
	responseSchemas["POST /api/v1/s3/buckets"] = schemaFor[BucketView]()
	body("/s3/buckets/{name}", objOf(map[string]any{"quotaGiB": num}))
	responseSchemas["PUT /api/v1/s3/buckets/{name}"] = schemaFor[BucketView]()
	get("/s3/buckets/{name}/key", objOf(map[string]any{"endpoint": str, "region": str, "bucket": str, "accessKey": str, "secretKey": str}))
	get("/s3/buckets/{name}/usage", objOf(map[string]any{"bytes": num, "objects": num, "more": yes}))

	get("/vmware/library", listIn("items", schemaFor[vmware.LibraryItem]()))
	body("/vmware/import", schemaFor[importVMwareRequest]())
	body("/vmware/waves", schemaFor[createWaveRequest]())
	body("/vmware/waves/{id}/retry", schemaFor[retryWaveRequest]())
	body("/vmware/preflight", schemaFor[preflightRequest]())

	for _, p := range []string{
		"/offsite/upload", "/offsite/restore", "/baremetal/installer", "/storage/zfs/replicas/{uuid}/start", "/storage/zfs/replicas/{uuid}/reverse",
		"/domains/import-archive", "/domains/{uuid}/copy-to", "/domains/{uuid}/copy-to-cloud", "/domains/{uuid}/copy-to-hypervisor",
		"/domains/{uuid}/export", "/imports/machines", "/vmware/import", "/vmware/waves", "/vmware/waves/{id}/retry", "/vmware/library/import",
		"/hypervisors/{hv}/machines",
	} {
		responseSchemas["POST /api/v1"+p] = job
	}

	moreBodies = append(moreBodies, func(p string) (map[string]any, bool) {
		b, ok := typedBodies[p]
		return b, ok
	})
}
